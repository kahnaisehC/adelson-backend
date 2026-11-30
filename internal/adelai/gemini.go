package adelai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"adelson-backend/internal/config"
	"adelson-backend/internal/store"
	"google.golang.org/genai"
)

// maxRounds limita el trabajo por turno. En la última ronda se obliga al modelo
// a devolver texto para que una cadena de tools no pueda repetirse indefinidamente.
const maxRounds = 4

// modelGenerator es la porción de google.golang.org/genai que usamos. Permite
// inyectar un fake en los tests sin red.
type modelGenerator interface {
	GenerateContent(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
}

// GeminiResponder implementa el loop de function calling. La LLM nunca ve SQL:
// sólo nombres de tools declaradas y los resultados que éstas devuelven.
type GeminiResponder struct {
	cfg    config.Config
	db     *store.Store
	log    *slog.Logger
	finder propertyFinder
	writer preferenceWriter
	models modelGenerator
}

var _ ChatResponder = (*GeminiResponder)(nil)

// NewResponder arma el pipeline del webhook. Un proveedor no configurado nunca
// rompe el arranque: se degrada al responder de eco.
func NewResponder(cfg config.Config, db *store.Store, log *slog.Logger) ChatResponder {
	if log == nil {
		log = slog.Default()
	}
	if cfg.AIProvider != "gemini" || cfg.GeminiAPIKey == "" {
		log.Warn("adelai: IA no configurable, usando responder de eco",
			"provider", cfg.AIProvider,
			"hasApiKey", cfg.GeminiAPIKey != "",
		)
		return EchoResponder{}
	}
	responder := &GeminiResponder{cfg: cfg, db: db, log: log}
	if db != nil {
		responder.finder = db
		responder.writer = db
	}
	return responder
}

func (r *GeminiResponder) Respond(ctx context.Context, in ResponderInput) (ResponderOutput, error) {
	out := ResponderOutput{
		Text:         in.Text,
		Criteria:     in.Criteria,
		Herramientas: []string{},
		Modelo:       r.cfg.AIModel,
		Pendiente:    in.Pendiente,
	}
	log := r.log
	if log == nil {
		log = slog.Default()
	}

	if r.cfg.AITimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.cfg.AITimeout)
		defer cancel()
	}
	models, err := r.generator(ctx)
	if err != nil {
		return out, err
	}

	model := strings.TrimSpace(r.cfg.AIModel)
	if model == "" {
		model = "gemini-2.5-flash"
	}
	finder, writer := r.finder, r.writer
	if finder == nil {
		finder = r.db
	}
	if writer == nil {
		writer = r.db
	}
	tc := newToolContext(in, &out, finder, writer)
	contents := buildContents(in.Text, in.History, r.cfg.AIMaxHistory)
	sawToolError := false

	for round := 0; round < maxRounds; round++ {
		response, err := models.GenerateContent(ctx, model, contents, r.generateConfig(round == maxRounds-1))
		if err != nil {
			return out, fmt.Errorf("adelai: generar contenido (ronda %d): %w", round+1, err)
		}
		calls := response.FunctionCalls()
		if len(calls) == 0 {
			out.Text = strings.TrimSpace(response.Text())
			return finalize(out, tc, sawToolError), nil
		}
		if round == maxRounds-1 {
			log.Warn("adelai: se agotaron las rondas de herramientas", "rounds", maxRounds, "model", model)
			break
		}

		contents = append(contents, modelContent(response, calls))
		responseParts := make([]*genai.Part, 0, len(calls))
		for _, call := range calls {
			raw, marshalErr := json.Marshal(call.Args)
			if marshalErr != nil {
				raw = json.RawMessage(`{}`)
			}
			result, toolErr := executeTool(ctx, tc, call.Name, raw)
			if toolErr != nil {
				log.Warn("adelai: falló herramienta", "tool", call.Name, "error", toolErr)
				out.Herramientas = append(out.Herramientas, call.Name+":error")
				result = map[string]any{"error": toolErr.Error()}
				sawToolError = true
			} else {
				out.Herramientas = append(out.Herramientas, call.Name)
			}
			responseParts = append(responseParts, &genai.Part{
				FunctionResponse: &genai.FunctionResponse{
					ID:       call.ID,
					Name:     call.Name,
					Response: result,
				},
			})
		}
		contents = append(contents, &genai.Content{Role: genai.RoleUser, Parts: responseParts})
	}

	return finalize(out, tc, sawToolError), nil
}

func finalize(out ResponderOutput, tc *toolContext, sawToolError bool) ResponderOutput {
	if tc.forcedText != "" {
		out.Text = tc.forcedText
	}
	if strings.TrimSpace(out.Text) == "" {
		if sawToolError {
			out.Text = "Disculpá, tuve un problema al consultar la información. ¿Podés repetir la consulta?"
		} else {
			out.Text = "Disculpá, no pude generar una respuesta. ¿Podés repetir la consulta?"
		}
	}
	return out
}

func (r *GeminiResponder) generator(ctx context.Context) (modelGenerator, error) {
	if r.models != nil {
		return r.models, nil
	}
	if strings.TrimSpace(r.cfg.GeminiAPIKey) == "" {
		return nil, errors.New("adelai: falta GEMINI_API_KEY")
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  r.cfg.GeminiAPIKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return nil, fmt.Errorf("adelai: crear cliente Gemini: %w", err)
	}
	return client.Models, nil
}

func (r *GeminiResponder) generateConfig(forceText bool) *genai.GenerateContentConfig {
	temperature := float32(0.2)
	config := &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: systemPrompt}}},
		Temperature:       &temperature,
		MaxOutputTokens:   1024,
		Tools:             []*genai.Tool{{FunctionDeclarations: functionDeclarations()}},
	}
	if forceText {
		config.Tools = nil
		config.ToolConfig = &genai.ToolConfig{
			FunctionCallingConfig: &genai.FunctionCallingConfig{
				Mode: genai.FunctionCallingConfigModeNone,
			},
		}
	}
	return config
}

func functionDeclarations() []*genai.FunctionDeclaration {
	criteria := &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"operacion": {
				Type:        genai.TypeString,
				Enum:        []string{"Venta", "Alquiler", "Alquiler Temporario"},
				Description: "Operación buscada. Venta, Alquiler o Alquiler Temporario.",
			},
			"tipoInmueble": {
				Type:        genai.TypeString,
				Enum:        []string{"Casa", "Departamento", "Terreno", "Local Comercial", "Galpón", "Campo"},
				Description: "Tipo de inmueble buscado.",
			},
			"dormitoriosMin": {
				Type:        genai.TypeInteger,
				Description: "Cantidad mínima de dormitorios. Nunca negativo.",
			},
			"precioMax": {
				Type:        genai.TypeNumber,
				Description: "Precio máximo en la moneda indicada. Requiere moneda.",
			},
			"moneda": {
				Type:        genai.TypeString,
				Enum:        []string{"Pesos", "Dólares"},
				Description: "Moneda del precio. Siempre junto con precioMax.",
			},
			"zona": {
				Type:        genai.TypeString,
				Description: "Ciudad o barrio preferido. Indicá sólo la ciudad (o el barrio); no agregues la provincia.",
			},
			"clear": {
				Type:        genai.TypeArray,
				Items:       &genai.Schema{Type: genai.TypeString, Enum: []string{"operacion", "tipoInmueble", "dormitoriosMin", "precioMax", "moneda", "zona", "todos"}},
				Description: "Campos a limpiar cuando el usuario dice 'cualquier zona/tipo/presupuesto', 'sin límite' o 'mostrame todo'. Usá 'todos' para limpiar todo.",
			},
		},
	}
	return []*genai.FunctionDeclaration{
		{
			Name:        toolUpdateCriteria,
			Description: "Combina los criterios nuevos con los vigentes de la conversación. No guarda ni busca nada.",
			Parameters:  criteria,
		},
		{
			Name:        toolSearchProperties,
			Description: "Busca hasta 5 inmuebles disponibles con los criterios vigentes. No hace falta repetir criterios ya dichos.",
			Parameters:  criteria,
		},
		{
			Name:        toolSavePreferences,
			Description: "Pide confirmación para guardar los criterios como preferencia persistida, o la guarda si el usuario ya confirmó.",
			Parameters:  criteria,
		},
		{
			Name:        toolRequestHuman,
			Description: "Deriva la conversación a un agente humano cuando el usuario lo pide o hace falta intervención comercial.",
			Parameters: &genai.Schema{
				Type: genai.TypeObject,
				Properties: map[string]*genai.Schema{
					"motivo": {Type: genai.TypeString, Description: "Motivo opcional de la derivación."},
				},
			},
		},
	}
}

type historyContent struct {
	SenderType string `json:"remitenteTipo"`
	Content    string `json:"contenido"`
}

// buildContents conserva el orden del historial y agrega el texto entrante
// sólo si el historial (que el handler ya actualizó) no lo incluye.
func buildContents(text string, history json.RawMessage, maxHistory int) []*genai.Content {
	rawEntries := historyEntries(history)
	entries := make([]historyContent, 0, len(rawEntries))
	for _, entry := range rawEntries {
		if strings.TrimSpace(entry.Content) != "" {
			entries = append(entries, entry)
		}
	}
	if maxHistory > 0 && len(entries) > maxHistory {
		entries = entries[len(entries)-maxHistory:]
	}
	contents := make([]*genai.Content, 0, len(entries)+1)
	for _, entry := range entries {
		content := strings.TrimSpace(entry.Content)
		var role genai.Role = genai.RoleUser
		if entry.SenderType == "ia" {
			role = genai.RoleModel
		}
		contents = append(contents, genai.NewContentFromText(content, role))
	}
	incoming := strings.TrimSpace(text)
	if incoming != "" && !repeatsLastUserContent(contents, incoming) {
		contents = append(contents, genai.NewContentFromText(incoming, genai.RoleUser))
	}
	return contents
}

func historyEntries(history json.RawMessage) []historyContent {
	trimmed := strings.TrimSpace(string(history))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var entries []historyContent
	if err := json.Unmarshal(history, &entries); err != nil {
		return nil
	}
	return entries
}

func repeatsLastUserContent(contents []*genai.Content, text string) bool {
	if len(contents) == 0 {
		return false
	}
	last := contents[len(contents)-1]
	if last.Role != genai.RoleUser || len(last.Parts) == 0 {
		return false
	}
	return strings.TrimSpace(last.Parts[0].Text) == text
}

// modelContent reenvía el contenido del modelo (incluidas las firmas de
// pensamiento) para que las function responses queden pareadas con sus calls.
func modelContent(response *genai.GenerateContentResponse, calls []*genai.FunctionCall) *genai.Content {
	if len(response.Candidates) > 0 && response.Candidates[0].Content != nil {
		return response.Candidates[0].Content
	}
	parts := make([]*genai.Part, 0, len(calls))
	for _, call := range calls {
		parts = append(parts, &genai.Part{FunctionCall: call})
	}
	return &genai.Content{Role: genai.RoleModel, Parts: parts}
}
