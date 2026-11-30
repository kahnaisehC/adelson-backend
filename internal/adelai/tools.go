package adelai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"adelson-backend/internal/store"
)

// Las herramientas de fase 1. La LLM sólo elige un nombre y un objeto de
// argumentos: toda la validación y el acceso a datos ocurre acá, en Go.
const (
	toolUpdateCriteria   = "actualizar_criterios"
	toolSearchProperties = "buscar_propiedades"
	toolSavePreferences  = "guardar_preferencias"
	toolRequestHuman     = "solicitar_humano"
)

// Interfaces angostas: *store.Store las satisface, pero los tests usan fakes y
// no necesitan una base de datos.
type propertyFinder interface {
	ListProperties(ctx context.Context, f store.PropertyFilter) ([]store.Property, int, error)
}

type preferenceWriter interface {
	CreatePreference(ctx context.Context, clientID string, input store.PreferenceInput) (store.Preference, error)
}

var (
	_ propertyFinder   = (*store.Store)(nil)
	_ preferenceWriter = (*store.Store)(nil)
)

// toolContext agrupa el estado del turno que las tools pueden leer o modificar.
type toolContext struct {
	input              ResponderInput
	output             *ResponderOutput
	finder             propertyFinder
	writer             preferenceWriter
	alreadyRecommended []string
	now                time.Time
	forcedText         string
}

func newToolContext(in ResponderInput, out *ResponderOutput, finder propertyFinder, writer preferenceWriter) *toolContext {
	recommended, _ := LatestRecommended(in.History)
	return &toolContext{
		input:              in,
		output:             out,
		finder:             finder,
		writer:             writer,
		alreadyRecommended: recommended,
		now:                time.Now().UTC(),
	}
}

// executeTool devuelve la respuesta que se le entrega al modelo. Un error
// significa "fallo de herramienta": el loop lo registra como <tool>:error y
// continúa, nunca se lo devuelve al handler HTTP.
func executeTool(ctx context.Context, tc *toolContext, name string, args json.RawMessage) (map[string]any, error) {
	switch name {
	case toolUpdateCriteria:
		return updateCriteriaTool(tc, args)
	case toolSearchProperties:
		return searchPropertiesTool(ctx, tc, args)
	case toolSavePreferences:
		return savePreferencesTool(ctx, tc, args)
	case toolRequestHuman:
		return requestHumanTool(tc)
	default:
		return nil, fmt.Errorf("herramienta desconocida: %s", name)
	}
}

func decodeCriteriaArgs(raw json.RawMessage) (Criteria, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return Criteria{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var criteria Criteria
	if err := decoder.Decode(&criteria); err != nil {
		return Criteria{}, fmt.Errorf("argumentos de herramienta inválidos: %w", err)
	}
	if criteria.DormitoriosMin != nil && *criteria.DormitoriosMin < 0 {
		return Criteria{}, errors.New("dormitoriosMin no puede ser negativo")
	}
	if criteria.PrecioMax != nil && *criteria.PrecioMax <= 0 {
		return Criteria{}, errors.New("precioMax debe ser mayor que cero")
	}
	return criteria, nil
}

func criteriaFromArgs(raw json.RawMessage, base Criteria) (Criteria, error) {
	patch, err := decodeCriteriaArgs(raw)
	if err != nil {
		return Criteria{}, err
	}
	return NormalizeCriteria(MergeCriteria(base, patch))
}

// actualizar_criterios sólo cambia el estado conversacional: nunca escribe en
// preferencias_busquedas ni consulta el catálogo.
func updateCriteriaTool(tc *toolContext, args json.RawMessage) (map[string]any, error) {
	criteria, err := criteriaFromArgs(args, tc.output.Criteria)
	if err != nil {
		return nil, err
	}
	tc.output.Criteria = criteria
	return map[string]any{"output": criteria}, nil
}

// buscar_propiedades filtra en SQL con criterios ya normalizados y deja que
// RankProperties ordene en Go. Sólo se entregan al modelo los datos que
// devolvió el repositorio.
func searchPropertiesTool(ctx context.Context, tc *toolContext, args json.RawMessage) (map[string]any, error) {
	criteria, err := criteriaFromArgs(args, tc.output.Criteria)
	if err != nil {
		return nil, err
	}
	if criteria.PrecioMax != nil && strings.TrimSpace(criteria.Moneda) == "" {
		return nil, errors.New("precioMax requiere moneda")
	}
	if tc.finder == nil {
		return nil, errors.New("catálogo de inmuebles no disponible")
	}

	baseFilter := store.PropertyFilter{
		Operation:      criteria.Operacion,
		PropertyType:   criteria.TipoInmueble,
		Status:         "Disponible",
		Currency:       criteria.Moneda,
		MaxPrice:       criteria.PrecioMax,
		MinBedrooms:    criteria.DormitoriosMin,
		IncludeDeleted: false,
		Page:           1,
		PageSize:       20,
	}
	var properties []store.Property
	for _, zonaCandidata := range SearchZones(criteria.Zona) {
		filter := baseFilter
		filter.Location = zonaCandidata
		properties, _, err = tc.finder.ListProperties(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("buscar propiedades: %w", err)
		}
		if len(properties) > 0 {
			break
		}
	}
	sinResultados := len(properties) == 0
	// Los criterios inferidos para la búsqueda también pasan a ser estado de
	// la conversación, pero nunca se persisten como preferencia.
	tc.output.Criteria = criteria
	ranked := RankProperties(properties, criteria, tc.alreadyRecommended, 5, tc.now)

	ids := make([]string, 0, len(ranked))
	summaries := make([]map[string]any, 0, len(ranked))
	for _, property := range ranked {
		ids = append(ids, property.ID)
		summary := map[string]any{
			"id":          property.ID,
			"titulo":      property.Title,
			"precio":      property.Price,
			"moneda":      property.Currency,
			"dormitorios": property.Bedrooms,
			"url":         propertyPath(property.ID),
		}
		if property.Neighborhood != nil {
			summary["barrio"] = *property.Neighborhood
		}
		if property.City != nil {
			summary["ciudad"] = *property.City
		}
		summaries = append(summaries, summary)
	}
	tc.output.Recomendados = ids
	return map[string]any{"output": summaries, "ids": ids, "sinResultados": sinResultados}, nil
}

// propertyPath usa una ruta relativa: la base pública del frontend depende del
// despliegue y este paquete no debe inventar un dominio.
func propertyPath(id string) string {
	if id == "" {
		return ""
	}
	return "/inmuebles/" + id
}

// guardar_preferencias es la única tool que escribe. Requiere una confirmación
// vigente del tool anterior; si no la hay, propone los criterios y espera.
func savePreferencesTool(ctx context.Context, tc *toolContext, args json.RawMessage) (map[string]any, error) {
	if !confirmationMatches(tc.input.Pendiente, tc.now) {
		raw := pendingArgs(tc, args)
		criteria, err := criteriaFromArgs(raw, tc.output.Criteria)
		if err != nil {
			return nil, err
		}
		if !criteriaHasValue(criteria) {
			return nil, errors.New("no hay criterios para guardar")
		}
		tc.output.Pendiente = &PendingConfirmation{
			Tool:      toolSavePreferences,
			Args:      raw,
			MessageID: "", // El handler HTTP lo ancla al mensaje ia persistido.
			ExpiresAt: tc.now.Add(ConfirmationTTL),
		}
		tc.forcedText = "¿Guardar: " + describeCriteria(criteria) + "? Respondé sí para confirmar o no para cancelar."
		return map[string]any{"output": "Pendiente de confirmación."}, nil
	}

	criteria, err := criteriaFromArgs(tc.input.Pendiente.Args, tc.output.Criteria)
	if err != nil {
		return nil, err
	}
	if !criteriaHasValue(criteria) {
		return nil, errors.New("no hay criterios para guardar")
	}
	if strings.TrimSpace(tc.input.ClientID) == "" {
		return nil, errors.New("falta el cliente para guardar preferencias")
	}
	if tc.writer == nil {
		return nil, errors.New("almacén de preferencias no disponible")
	}
	if _, err := tc.writer.CreatePreference(ctx, tc.input.ClientID, preferenceInputFrom(criteria)); err != nil {
		return nil, fmt.Errorf("guardar preferencias: %w", err)
	}
	tc.output.Pendiente = nil
	tc.output.Criteria = criteria
	tc.forcedText = "Listo, guardé tus preferencias: " + describeCriteria(criteria) + "."
	return map[string]any{"output": "Preferencias guardadas."}, nil
}

func requestHumanTool(tc *toolContext) (map[string]any, error) {
	tc.output.DerivarHumano = true
	tc.forcedText = "Te paso con un agente de Adelson para que te ayude mejor. Enseguida te atienden."
	return map[string]any{"output": "Derivación a humano solicitada."}, nil
}

func confirmationMatches(pending *PendingConfirmation, now time.Time) bool {
	if pending == nil || pending.Tool != toolSavePreferences {
		return false
	}
	if pending.ExpiresAt.IsZero() || !now.Before(pending.ExpiresAt) {
		return false
	}
	return len(pending.Args) > 0 && json.Valid(pending.Args)
}

func pendingArgs(tc *toolContext, args json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(args))
	if trimmed != "" && trimmed != "null" && json.Valid(args) {
		return append(json.RawMessage(nil), args...)
	}
	// Una confirmación vencida o de otra tool se vuelve a preguntar con los
	// mismos criterios que se habían propuesto, no con un estado vacío.
	if tc.input.Pendiente != nil && tc.input.Pendiente.Tool == toolSavePreferences &&
		json.Valid(tc.input.Pendiente.Args) {
		return append(json.RawMessage(nil), tc.input.Pendiente.Args...)
	}
	fallback, err := json.Marshal(tc.output.Criteria)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return fallback
}

func preferenceInputFrom(c Criteria) store.PreferenceInput {
	input := store.PreferenceInput{}
	if c.PrecioMax != nil {
		value := *c.PrecioMax
		input.MaxPrice = &value
	}
	if c.Moneda != "" {
		value := c.Moneda
		input.Currency = &value
	}
	if c.Operacion != "" {
		value := c.Operacion
		input.Operation = &value
	}
	if c.TipoInmueble != "" {
		value := c.TipoInmueble
		input.PropertyType = &value
	}
	if c.DormitoriosMin != nil {
		value := *c.DormitoriosMin
		input.MinBedrooms = &value
	}
	if c.Zona != "" {
		value := c.Zona
		input.PreferredArea = &value
	}
	return input
}

func criteriaHasValue(c Criteria) bool {
	return c.Operacion != "" || c.TipoInmueble != "" || c.DormitoriosMin != nil ||
		c.PrecioMax != nil || c.Moneda != "" || c.Zona != ""
}

func describeCriteria(c Criteria) string {
	parts := make([]string, 0, 6)
	if c.Operacion != "" {
		parts = append(parts, c.Operacion)
	}
	if c.TipoInmueble != "" {
		parts = append(parts, c.TipoInmueble)
	}
	if c.DormitoriosMin != nil {
		parts = append(parts, fmt.Sprintf("%d+ dormitorios", *c.DormitoriosMin))
	}
	if c.PrecioMax != nil {
		parts = append(parts, fmt.Sprintf("hasta %s %s", currencyLabel(c.Moneda), formatAmount(*c.PrecioMax)))
	}
	if c.Zona != "" {
		parts = append(parts, "zona "+c.Zona)
	}
	if len(parts) == 0 {
		return "los criterios indicados"
	}
	return strings.Join(parts, ", ")
}

func currencyLabel(moneda string) string {
	switch foldText(moneda) {
	case "dolares":
		return "USD"
	case "pesos":
		return "Pesos"
	default:
		return moneda
	}
}

func formatAmount(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
