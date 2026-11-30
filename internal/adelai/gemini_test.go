package adelai

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"adelson-backend/internal/config"
	"google.golang.org/genai"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewResponderFallsBackToEcho(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
	}{
		{name: "provider distinto de gemini", cfg: config.Config{AIProvider: "echo", GeminiAPIKey: "key"}},
		{name: "sin api key", cfg: config.Config{AIProvider: "gemini"}},
		{name: "sin proveedor", cfg: config.Config{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responder := NewResponder(tc.cfg, nil, discardLogger())
			if _, ok := responder.(EchoResponder); !ok {
				t.Fatalf("expected EchoResponder, got %T", responder)
			}
		})
	}
}

func TestNewResponderBuildsGeminiResponder(t *testing.T) {
	cfg := config.Config{
		AIProvider:   "gemini",
		GeminiAPIKey: "key-de-prueba",
		AIModel:      "gemini-2.5-flash",
		AITimeout:    0,
		AIMaxHistory: 8,
	}
	responder := NewResponder(cfg, nil, discardLogger())
	geminiResponder, ok := responder.(*GeminiResponder)
	if !ok {
		t.Fatalf("expected *GeminiResponder, got %T", responder)
	}
	if geminiResponder.cfg.AIModel != cfg.AIModel || geminiResponder.cfg.AIMaxHistory != cfg.AIMaxHistory {
		t.Fatalf("config was not copied: %+v", geminiResponder.cfg)
	}
	if geminiResponder.finder != nil || geminiResponder.writer != nil {
		t.Fatal("nil store must not be wrapped as a usable repository")
	}
}

func TestBuildContentsRespectsMaxHistoryAndOrder(t *testing.T) {
	history := historyJSON(t,
		map[string]any{"remitenteTipo": "cliente", "contenido": "hola"},
		map[string]any{"remitenteTipo": "ia", "contenido": "¿Qué buscás?"},
		map[string]any{"remitenteTipo": "cliente", "contenido": "   "},
		map[string]any{"remitenteTipo": "agente", "contenido": "mensaje del agente"},
		map[string]any{"remitenteTipo": "cliente", "contenido": "último mensaje"},
	)

	contents := buildContents("consulta actual", history, 3)
	if len(contents) != 4 {
		t.Fatalf("unexpected number of contents: %d", len(contents))
	}
	wantTexts := []string{"¿Qué buscás?", "mensaje del agente", "último mensaje", "consulta actual"}
	wantRoles := []string{genai.RoleModel, genai.RoleUser, genai.RoleUser, genai.RoleUser}
	for i := range contents {
		if len(contents[i].Parts) != 1 || contents[i].Parts[0].Text != wantTexts[i] {
			t.Fatalf("content %d: got %#v, want %q", i, contents[i], wantTexts[i])
		}
		if contents[i].Role != wantRoles[i] {
			t.Fatalf("role %d: got %q, want %q", i, contents[i].Role, wantRoles[i])
		}
	}

	contents = buildContents("último mensaje", history, 4)
	if len(contents) != 4 || contents[3].Parts[0].Text != "último mensaje" {
		t.Fatalf("incoming text was duplicated: %#v", contents)
	}

	contents = buildContents("sólo texto", json.RawMessage(`[{"remitenteTipo":"cliente"`), 12)
	if len(contents) != 1 || contents[0].Parts[0].Text != "sólo texto" {
		t.Fatalf("unexpected contents for broken history: %#v", contents)
	}

	contents = buildContents("sólo texto", nil, 0)
	if len(contents) != 1 {
		t.Fatalf("maxHistory=0 should keep only the incoming text: %#v", contents)
	}
}

func TestFunctionCallsFromSDKFixture(t *testing.T) {
	fixture := json.RawMessage(`{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [
					{"functionCall": {"id": "call-1", "name": "actualizar_criterios", "args": {"operacion": "Alquiler", "dormitoriosMin": 2}}},
					{"text": "Listo, buscando."}
				]
			}
		}]
	}`)
	var response genai.GenerateContentResponse
	if err := json.Unmarshal(fixture, &response); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	calls := response.FunctionCalls()
	if len(calls) != 1 {
		t.Fatalf("unexpected function calls: %#v", calls)
	}
	if calls[0].Name != toolUpdateCriteria || calls[0].ID != "call-1" {
		t.Fatalf("unexpected call: %#v", calls[0])
	}
	args, err := json.Marshal(calls[0].Args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	var criteria Criteria
	if err := json.Unmarshal(args, &criteria); err != nil {
		t.Fatalf("decode args: %v", err)
	}
	if criteria.Operacion != "Alquiler" || criteria.DormitoriosMin == nil || *criteria.DormitoriosMin != 2 {
		t.Fatalf("unexpected args: %+v", criteria)
	}
	if response.Text() != "Listo, buscando." {
		t.Fatalf("unexpected text: %q", response.Text())
	}
}

type fakeModel struct {
	responses []*genai.GenerateContentResponse
	errAt     int
	calls     int
	configs   []*genai.GenerateContentConfig
	contents  [][]*genai.Content
}

func (f *fakeModel) GenerateContent(_ context.Context, _ string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	f.calls++
	f.configs = append(f.configs, cfg)
	f.contents = append(f.contents, contents)
	if f.errAt == f.calls {
		return nil, context.DeadlineExceeded
	}
	index := f.calls - 1
	if index >= len(f.responses) {
		index = len(f.responses) - 1
	}
	if index < 0 {
		return &genai.GenerateContentResponse{}, nil
	}
	return f.responses[index], nil
}

func functionCallResponse(name string, args map[string]any) *genai.GenerateContentResponse {
	return &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Content: &genai.Content{
				Role:  genai.RoleModel,
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: name, Args: args}}},
			},
		}},
	}
}

func textResponse(text string) *genai.GenerateContentResponse {
	return &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Content: &genai.Content{
				Role:  genai.RoleModel,
				Parts: []*genai.Part{{Text: text}},
			},
		}},
	}
}

func TestRespondStopsAfterMaxRoundsAndForcesText(t *testing.T) {
	model := &fakeModel{
		responses: []*genai.GenerateContentResponse{
			functionCallResponse(toolUpdateCriteria, map[string]any{"operacion": "Alquiler"}),
		},
	}
	responder := &GeminiResponder{
		cfg:    config.Config{AIModel: "test-model", AIMaxHistory: 4},
		log:    discardLogger(),
		models: model,
	}

	out, err := responder.Respond(context.Background(), ResponderInput{Text: "Busco alquiler"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if model.calls != maxRounds {
		t.Fatalf("expected %d rounds, got %d", maxRounds, model.calls)
	}
	if len(out.Herramientas) != maxRounds-1 {
		t.Fatalf("unexpected tools: %v", out.Herramientas)
	}
	if out.Criteria.Operacion != "Alquiler" || out.Modelo != "test-model" {
		t.Fatalf("unexpected output: %+v", out)
	}
	if strings.TrimSpace(out.Text) == "" {
		t.Fatal("expected a fallback text")
	}
	last := model.configs[len(model.configs)-1]
	if last.ToolConfig == nil || last.ToolConfig.FunctionCallingConfig == nil ||
		last.ToolConfig.FunctionCallingConfig.Mode != genai.FunctionCallingConfigModeNone {
		t.Fatalf("last round must disable function calling: %#v", last.ToolConfig)
	}
	if len(last.Tools) != 0 {
		t.Fatalf("last round must not offer tools: %#v", last.Tools)
	}
	first := model.configs[0]
	if len(first.Tools) == 0 || len(first.Tools[0].FunctionDeclarations) != 4 {
		t.Fatalf("unexpected tool declarations: %#v", first.Tools)
	}
	if len(model.contents[0]) != 1 || model.contents[0][0].Parts[0].Text != "Busco alquiler" {
		t.Fatalf("unexpected initial contents: %#v", model.contents[0])
	}
	if len(model.contents[1]) != 3 {
		t.Fatalf("function response round must include history, model call and tool result: %#v", model.contents[1])
	}
	if model.contents[1][2].Parts[0].FunctionResponse == nil {
		t.Fatalf("missing function response: %#v", model.contents[1][2])
	}
}

func TestRespondRegistersToolErrorWithoutFailing(t *testing.T) {
	model := &fakeModel{
		responses: []*genai.GenerateContentResponse{
			functionCallResponse("herramienta_inexistente", nil),
			textResponse("Disculpá, no pude completar eso."),
		},
	}
	responder := &GeminiResponder{
		cfg:    config.Config{AIModel: "test-model"},
		log:    discardLogger(),
		models: model,
	}
	out, err := responder.Respond(context.Background(), ResponderInput{Text: "Hola"})
	if err != nil {
		t.Fatalf("tool errors must not reach the handler: %v", err)
	}
	if len(out.Herramientas) != 1 || out.Herramientas[0] != "herramienta_inexistente:error" {
		t.Fatalf("unexpected tools: %v", out.Herramientas)
	}
	if out.Text != "Disculpá, no pude completar eso." {
		t.Fatalf("unexpected text: %q", out.Text)
	}
	responsePart := model.contents[1][2].Parts[0].FunctionResponse
	if responsePart == nil || responsePart.Response["error"] == nil {
		t.Fatalf("the model must receive the tool error: %#v", responsePart)
	}
}

func TestRespondReturnsModelError(t *testing.T) {
	responder := &GeminiResponder{
		cfg:    config.Config{AIModel: "test-model"},
		log:    discardLogger(),
		models: &fakeModel{errAt: 1},
	}
	if _, err := responder.Respond(context.Background(), ResponderInput{Text: "Hola"}); err == nil {
		t.Fatal("expected the upstream error")
	}
}
