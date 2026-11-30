// Package adelai contiene la lógica pura del asistente AdelAI: lectura del
// historial conversacional, normalización de criterios y ranking determinista.
// No depende de HTTP ni de Gemini, por lo que puede probarse sin DB ni red.
package adelai

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"adelson-backend/internal/store"
)

// Criteria representa los criterios de búsqueda acumulados en la conversación.
type Criteria struct {
	Operacion      string   `json:"operacion,omitempty"`
	TipoInmueble   string   `json:"tipoInmueble,omitempty"`
	DormitoriosMin *int     `json:"dormitoriosMin,omitempty"`
	PrecioMax      *float64 `json:"precioMax,omitempty"`
	Moneda         string   `json:"moneda,omitempty"`
	Zona           string   `json:"zona,omitempty"`
	// Clear es una instrucción transitoria para limpiar campos; no debe
	// persistirse en metadata.criterios.
	Clear []string `json:"clear,omitempty"`
}

// PendingConfirmation es una pregunta en espera de un "sí"/"no" del cliente.
// MessageID ancla la confirmación al mensaje "ia" que la originó.
type PendingConfirmation struct {
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args"`
	MessageID string          `json:"messageId"` // id del mensaje ia que originó la pregunta
	ExpiresAt time.Time       `json:"expiresAt"`
}

// ConfirmationTTL es la vigencia de una confirmación en dos turnos.
const ConfirmationTTL = 2 * time.Minute

// historyMessage es la proyección mínima de un elemento de
// sesiones_chat.historial_mensajes que necesita AdelAI.
type historyMessage struct {
	ID         string          `json:"id"`
	SenderType string          `json:"remitenteTipo"`
	Metadata   json.RawMessage `json:"metadata"`
}

type messageMetadata struct {
	Criterios    json.RawMessage `json:"criterios"`
	Recomendadas json.RawMessage `json:"propiedadesRecomendadas"`
	Pendiente    json.RawMessage `json:"pendienteConfirmacion"`
}

// LatestCriteria devuelve los criterios guardados en el metadata del último
// mensaje "ia" del historial. Se recorre desde el final: un mensaje posterior
// de un agente o del cliente no debe ocultar los criterios de AdelAI.
// Un historial inválido, vacío o sin criterios devuelve Criteria{} sin error.
func LatestCriteria(history json.RawMessage) (Criteria, error) {
	messages, err := parseHistory(history)
	if err != nil {
		return Criteria{}, nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].SenderType != "ia" {
			continue
		}
		raw := metadataOf(messages[i]).Criterios
		if isJSONNull(raw) {
			return Criteria{}, nil
		}
		var criteria Criteria
		if err := json.Unmarshal(raw, &criteria); err != nil {
			return Criteria{}, fmt.Errorf("adelai: decodificar criterios del historial: %w", err)
		}
		return criteria, nil
	}
	return Criteria{}, nil
}

// LatestRecommended devuelve los IDs recomendados en el metadata del último
// mensaje "ia". Un historial inválido, vacío o sin recomendaciones devuelve nil
// sin error.
func LatestRecommended(history json.RawMessage) ([]string, error) {
	messages, err := parseHistory(history)
	if err != nil {
		return nil, nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].SenderType != "ia" {
			continue
		}
		raw := metadataOf(messages[i]).Recomendadas
		if isJSONNull(raw) {
			return nil, nil
		}
		var ids []string
		if err := json.Unmarshal(raw, &ids); err != nil {
			return nil, fmt.Errorf("adelai: decodificar recomendaciones del historial: %w", err)
		}
		return ids, nil
	}
	return nil, nil
}

// PendingConfirmationFor devuelve la confirmación pendiente sólo cuando el
// último mensaje es del cliente y el inmediatamente anterior es un "ia" con un
// metadata.pendienteConfirmacion válido, no expirado y anclado a ese mensaje.
// Un "sí" suelto, sin esa pregunta inmediata, no dispara ninguna acción.
func PendingConfirmationFor(history json.RawMessage, now time.Time) (*PendingConfirmation, error) {
	messages, err := parseHistory(history)
	if err != nil || len(messages) < 2 {
		return nil, nil
	}
	last := messages[len(messages)-1]
	if last.SenderType != "cliente" {
		return nil, nil
	}
	previous := messages[len(messages)-2]
	if previous.SenderType != "ia" {
		return nil, nil
	}
	raw := metadataOf(previous).Pendiente
	if isJSONNull(raw) {
		return nil, nil
	}
	var pending PendingConfirmation
	if err := json.Unmarshal(raw, &pending); err != nil {
		return nil, nil
	}
	if pending.Tool == "" || pending.ExpiresAt.IsZero() {
		return nil, nil
	}
	if !now.Before(pending.ExpiresAt) {
		return nil, nil
	}
	if pending.MessageID == "" || pending.MessageID != previous.ID {
		return nil, nil
	}
	return &pending, nil
}

// SeedCriteriaFromPreferences toma la preferencia más reciente (ListPreferences
// ordena por created_at DESC). MinPrice se ignora: Criteria no tiene mínimo.
func SeedCriteriaFromPreferences(prefs []store.Preference) Criteria {
	if len(prefs) == 0 {
		return Criteria{}
	}
	preference := prefs[0]
	criteria := Criteria{}
	if preference.MaxPrice != nil {
		value := *preference.MaxPrice
		criteria.PrecioMax = &value
	}
	if preference.Currency != nil {
		criteria.Moneda = *preference.Currency
	}
	if preference.Operation != nil {
		criteria.Operacion = *preference.Operation
	}
	if preference.PropertyType != nil {
		criteria.TipoInmueble = *preference.PropertyType
	}
	if preference.MinBedrooms != nil {
		value := *preference.MinBedrooms
		criteria.DormitoriosMin = &value
	}
	if preference.PreferredArea != nil {
		criteria.Zona = *preference.PreferredArea
	}
	return criteria
}

// MergeCriteria sobrescribe los campos no cero de patch sobre base. Antes del
// overlay procesa patch.Clear para permitir limpiar criterios individualmente
// o todos juntos. Los punteros se copian por valor para que los resultados no
// compartan memoria con los argumentos.
func MergeCriteria(base, patch Criteria) Criteria {
	merged := cloneCriteria(base)
	for _, field := range patch.Clear {
		switch enumKey(field) {
		case "operacion":
			merged.Operacion = ""
		case "tipoinmueble":
			merged.TipoInmueble = ""
		case "dormitoriosmin":
			merged.DormitoriosMin = nil
		case "preciomax":
			merged.PrecioMax = nil
		case "moneda":
			merged.Moneda = ""
		case "zona":
			merged.Zona = ""
		case "todos", "todo", "all", "reset", "criterios":
			return Criteria{}
		}
	}
	if patch.Operacion != "" {
		merged.Operacion = patch.Operacion
	}
	if patch.TipoInmueble != "" {
		merged.TipoInmueble = patch.TipoInmueble
	}
	if patch.Moneda != "" {
		merged.Moneda = patch.Moneda
	}
	if patch.Zona != "" {
		merged.Zona = patch.Zona
	}
	if patch.DormitoriosMin != nil {
		value := *patch.DormitoriosMin
		merged.DormitoriosMin = &value
	}
	if patch.PrecioMax != nil {
		value := *patch.PrecioMax
		merged.PrecioMax = &value
	}
	merged.Clear = nil
	return merged
}

func cloneCriteria(c Criteria) Criteria {
	clone := c
	if c.DormitoriosMin != nil {
		value := *c.DormitoriosMin
		clone.DormitoriosMin = &value
	}
	if c.PrecioMax != nil {
		value := *c.PrecioMax
		clone.PrecioMax = &value
	}
	if len(c.Clear) > 0 {
		clone.Clear = append([]string(nil), c.Clear...)
	}
	return clone
}

// IsEmpty indica si todos los campos de criterios están en su valor cero.
// Criteria contiene un slice, por lo que no se puede comparar con ==.
func (c Criteria) IsEmpty() bool {
	return c.Operacion == "" && c.TipoInmueble == "" && c.DormitoriosMin == nil &&
		c.PrecioMax == nil && c.Moneda == "" && c.Zona == "" && len(c.Clear) == 0
}

// Estos alias son una copia de los slugs aceptados por el sitio público en
// internal/httpapi/server.go. No se importa httpapi para evitar el ciclo
// httpapi -> adelai; cuando ambos paquetes los necesiten, extraer la tabla a
// un paquete neutral.
var (
	operacionLookup = buildEnumLookup(
		[]string{"Venta", "Alquiler", "Alquiler Temporario"},
		map[string]string{
			"venta":               "Venta",
			"alquiler":            "Alquiler",
			"temporario":          "Alquiler Temporario",
			"alquiler-temporario": "Alquiler Temporario",
			"alquiler_temporario": "Alquiler Temporario",
		},
	)
	tipoInmuebleLookup = buildEnumLookup(
		[]string{"Casa", "Departamento", "Terreno", "Local Comercial", "Galpón", "Campo"},
		map[string]string{
			"casa":            "Casa",
			"departamento":    "Departamento",
			"terreno":         "Terreno",
			"local":           "Local Comercial",
			"local-comercial": "Local Comercial",
			"local_comercial": "Local Comercial",
			"galpon":          "Galpón",
			"campo":           "Campo",
		},
	)
	monedaLookup = buildEnumLookup(
		[]string{"Pesos", "Dólares"},
		map[string]string{
			"dolares": "Dólares",
			"usd":     "Dólares",
			"pesos":   "Pesos",
			"peso":    "Pesos",
			"ars":     "Pesos",
		},
	)
)

// NormalizeCriteria convierte los enums de Criteria a los literales canónicos
// de database/setup.sql. Acepta slugs del frontend y valores canónicos con o
// sin tilde, en cualquier casing. Un valor desconocido devuelve error y no
// produce un literal inválido para PostgreSQL.
func NormalizeCriteria(c Criteria) (Criteria, error) {
	normalized := cloneCriteria(c)
	var err error
	if c.Operacion != "" {
		normalized.Operacion, err = normalizeEnum("operacion", c.Operacion, operacionLookup)
		if err != nil {
			return Criteria{}, err
		}
	}
	if c.TipoInmueble != "" {
		normalized.TipoInmueble, err = normalizeEnum("tipoInmueble", c.TipoInmueble, tipoInmuebleLookup)
		if err != nil {
			return Criteria{}, err
		}
	}
	if c.Moneda != "" {
		normalized.Moneda, err = normalizeEnum("moneda", c.Moneda, monedaLookup)
		if err != nil {
			return Criteria{}, err
		}
	}
	normalized.Clear = nil
	return normalized, nil
}

// SearchZones devuelve las variantes de búsqueda para una zona libre
// ("Resistencia Chaco" → "Resistencia Chaco", "Resistencia", "Chaco", "").
// La primera es la zona tal cual; luego los tokens de longitud >= 3
// separados por coma, espacio, tab o punto y coma; por último la cadena vacía
// (sin zona). Ignora tokens repetidos y no incluye dos veces la cadena vacía.
func SearchZones(zona string) []string {
	trimmed := strings.TrimSpace(zona)
	seen := map[string]struct{}{}
	result := []string{}
	if trimmed != "" {
		result = append(result, trimmed)
		seen[enumKey(trimmed)] = struct{}{}
	}
	tokens := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == ';'
	})
	for _, token := range tokens {
		if len([]rune(token)) < 3 {
			continue
		}
		key := enumKey(token)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, token)
	}
	result = append(result, "")
	return result
}

func normalizeEnum(field, value string, lookup map[string]string) (string, error) {
	canonical, ok := lookup[enumKey(value)]
	if !ok {
		return "", fmt.Errorf("adelai: %s inválido: %q", field, value)
	}
	return canonical, nil
}

func buildEnumLookup(canonical []string, aliases map[string]string) map[string]string {
	lookup := make(map[string]string, len(canonical)+len(aliases))
	for _, value := range canonical {
		lookup[enumKey(value)] = value
	}
	for alias, value := range aliases {
		lookup[enumKey(alias)] = value
	}
	return lookup
}

// enumKey ignora casing, tildes, guiones y guiones bajos para comparar enums.
func enumKey(value string) string {
	folded := foldText(value)
	folded = strings.ReplaceAll(folded, "-", " ")
	folded = strings.ReplaceAll(folded, "_", " ")
	return strings.Join(strings.Fields(folded), " ")
}

// foldText compara texto en español sin distinguir casing ni tildes.
func foldText(value string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã':
			return 'a'
		case 'é', 'è', 'ë', 'ê':
			return 'e'
		case 'í', 'ì', 'ï', 'î':
			return 'i'
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			return 'o'
		case 'ú', 'ù', 'ü', 'û':
			return 'u'
		case 'ñ':
			return 'n'
		default:
			return r
		}
	}, strings.ToLower(strings.TrimSpace(value)))
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || strings.TrimSpace(string(raw)) == "null"
}

func parseHistory(history json.RawMessage) ([]historyMessage, error) {
	if isJSONNull(history) {
		return nil, nil
	}
	var messages []historyMessage
	if err := json.Unmarshal(history, &messages); err != nil {
		return nil, err
	}
	return messages, nil
}

func metadataOf(message historyMessage) messageMetadata {
	var metadata messageMetadata
	if isJSONNull(message.Metadata) {
		return metadata
	}
	if err := json.Unmarshal(message.Metadata, &metadata); err != nil {
		return messageMetadata{}
	}
	return metadata
}
