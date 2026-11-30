package adelai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"adelson-backend/internal/store"
)

type fakeFinder struct {
	filter        store.PropertyFilter
	filters       []store.PropertyFilter
	properties    []store.Property
	matchLocation string
	err           error
	calls         int
}

func (f *fakeFinder) ListProperties(_ context.Context, filter store.PropertyFilter) ([]store.Property, int, error) {
	f.calls++
	f.filter = filter
	f.filters = append(f.filters, filter)
	if f.err != nil {
		return nil, 0, f.err
	}
	if f.matchLocation != "" && filter.Location != f.matchLocation {
		return nil, 0, nil
	}
	return f.properties, len(f.properties), nil
}

type fakeWriter struct {
	clientID string
	input    store.PreferenceInput
	err      error
	calls    int
}

func (f *fakeWriter) CreatePreference(_ context.Context, clientID string, input store.PreferenceInput) (store.Preference, error) {
	f.calls++
	f.clientID = clientID
	f.input = input
	if f.err != nil {
		return store.Preference{}, f.err
	}
	return store.Preference{ID: "pref-1", ClientID: clientID}, nil
}

func toolFixtureProperty(id, barrio string, bedrooms int, price float64) store.Property {
	return store.Property{
		ID:           id,
		Title:        "Propiedad " + id,
		Price:        price,
		Currency:     "Dólares",
		Bedrooms:     intPtr(bedrooms),
		Neighborhood: strPtr(barrio),
		City:         strPtr("Rafaela"),
		Status:       "Disponible",
	}
}

func TestUpdateCriteriaToolMergesAndNormalizes(t *testing.T) {
	out := &ResponderOutput{Criteria: Criteria{Operacion: "Venta", Zona: "Palermo"}}
	tc := newToolContext(ResponderInput{}, out, nil, nil)

	args := json.RawMessage(`{"operacion":"alquiler","tipoInmueble":"departamento","dormitoriosMin":2,"precioMax":800,"moneda":"usd"}`)
	if _, err := executeTool(context.Background(), tc, toolUpdateCriteria, args); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Criteria.Operacion != "Alquiler" || out.Criteria.TipoInmueble != "Departamento" || out.Criteria.Moneda != "Dólares" {
		t.Fatalf("criteria were not normalized: %+v", out.Criteria)
	}
	if out.Criteria.Zona != "Palermo" {
		t.Fatalf("base criteria were lost: %+v", out.Criteria)
	}
	if out.Criteria.DormitoriosMin == nil || *out.Criteria.DormitoriosMin != 2 {
		t.Fatalf("unexpected dormitoriosMin: %v", out.Criteria.DormitoriosMin)
	}
	if out.Criteria.PrecioMax == nil || *out.Criteria.PrecioMax != 800 {
		t.Fatalf("unexpected precioMax: %v", out.Criteria.PrecioMax)
	}
}

func TestUpdateCriteriaToolRejectsInvalidValues(t *testing.T) {
	tc := newToolContext(ResponderInput{}, &ResponderOutput{}, nil, nil)
	for _, args := range []json.RawMessage{
		json.RawMessage(`{"operacion":"comprar"}`),
		json.RawMessage(`{"dormitoriosMin":-1}`),
		json.RawMessage(`{"precioMax":-5}`),
		json.RawMessage(`{"campoInventado":1}`),
	} {
		if _, err := executeTool(context.Background(), tc, toolUpdateCriteria, args); err == nil {
			t.Fatalf("expected error for %s", args)
		}
	}
}

func TestSearchPropertiesToolRequiresCurrencyAndUsesFilterAndRanking(t *testing.T) {
	finder := &fakeFinder{}
	out := &ResponderOutput{}
	tc := newToolContext(ResponderInput{}, out, finder, nil)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	tc.now = now

	_, err := executeTool(context.Background(), tc, toolSearchProperties, json.RawMessage(`{"precioMax":800}`))
	if err == nil || !strings.Contains(err.Error(), "precioMax requiere moneda") {
		t.Fatalf("expected currency error, got %v", err)
	}
	if finder.calls != 0 {
		t.Fatal("search must not hit the repository without a currency")
	}

	finder.properties = []store.Property{
		toolFixtureProperty("p-7", "Centro", 1, 700),
		toolFixtureProperty("p-6", "Centro", 2, 600),
		toolFixtureProperty("p-5", "Centro", 2, 500),
		toolFixtureProperty("p-4", "Centro", 2, 400),
		toolFixtureProperty("p-3", "Centro", 2, 300),
		toolFixtureProperty("p-2", "Centro", 2, 200),
		toolFixtureProperty("p-1", "Centro", 2, 100),
	}
	args := json.RawMessage(`{"operacion":"alquiler","tipoInmueble":"departamento","dormitoriosMin":2,"precioMax":800,"moneda":"usd","zona":"Centro"}`)
	result, err := executeTool(context.Background(), tc, toolSearchProperties, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if finder.calls != 1 {
		t.Fatalf("expected one repository call, got %d", finder.calls)
	}
	filter := finder.filter
	if filter.Status != "Disponible" || filter.IncludeDeleted {
		t.Fatalf("unexpected visibility filter: %+v", filter)
	}
	if filter.PageSize != 20 {
		t.Fatalf("unexpected pageSize: %d", filter.PageSize)
	}
	if filter.Operation != "Alquiler" || filter.PropertyType != "Departamento" || filter.Location != "Centro" || filter.City != "" {
		t.Fatalf("unexpected criteria filter: %+v", filter)
	}
	if filter.Currency != "Dólares" || filter.MaxPrice == nil || *filter.MaxPrice != 800 {
		t.Fatalf("unexpected price filter: %+v", filter)
	}
	if filter.MinBedrooms == nil || *filter.MinBedrooms != 2 {
		t.Fatalf("unexpected bedrooms filter: %+v", filter)
	}

	if len(out.Recomendados) != 5 {
		t.Fatalf("expected 5 recommendations, got %v", out.Recomendados)
	}
	want := RankProperties(finder.properties, out.Criteria, nil, 5, now)
	for i := range want {
		if out.Recomendados[i] != want[i].ID {
			t.Fatalf("ranking mismatch at %d: got %s, want %s", i, out.Recomendados[i], want[i].ID)
		}
	}
	if result["sinResultados"] != false {
		t.Fatalf("expected sinResultados=false, got %v", result["sinResultados"])
	}

	summaries, ok := result["output"].([]map[string]any)
	if !ok || len(summaries) != 5 {
		t.Fatalf("unexpected tool result: %#v", result["output"])
	}
	first := summaries[0]
	if first["id"] != out.Recomendados[0] || first["url"] != "/inmuebles/"+out.Recomendados[0] {
		t.Fatalf("unexpected summary: %#v", first)
	}
	for _, key := range []string{"titulo", "precio", "moneda", "barrio", "ciudad", "dormitorios"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("summary is missing %s: %#v", key, first)
		}
	}
}

func TestSavePreferencesToolWaitsForConfirmationThenWrites(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	writer := &fakeWriter{}
	args := json.RawMessage(`{"tipoInmueble":"departamento","dormitoriosMin":2,"precioMax":800,"moneda":"usd","zona":"Centro"}`)
	in := ResponderInput{Text: "Quiero guardar esta búsqueda", ClientID: "cliente-1", Criteria: Criteria{Operacion: "Alquiler"}}

	out := &ResponderOutput{Criteria: in.Criteria}
	tc := newToolContext(in, out, nil, writer)
	tc.now = now
	if _, err := executeTool(context.Background(), tc, toolSavePreferences, args); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if writer.calls != 0 {
		t.Fatal("must not persist before confirmation")
	}
	if out.Pendiente == nil {
		t.Fatal("expected a pending confirmation")
	}
	if out.Pendiente.Tool != toolSavePreferences || out.Pendiente.MessageID != "" {
		t.Fatalf("unexpected pending confirmation: %+v", out.Pendiente)
	}
	if string(out.Pendiente.Args) != string(args) {
		t.Fatalf("pending args were changed: %s", out.Pendiente.Args)
	}
	if !out.Pendiente.ExpiresAt.Equal(now.Add(ConfirmationTTL)) {
		t.Fatalf("unexpected TTL: %v", out.Pendiente.ExpiresAt)
	}
	for _, want := range []string{"Alquiler", "Departamento", "2+ dormitorios", "USD 800", "zona Centro"} {
		if !strings.Contains(tc.forcedText, want) {
			t.Fatalf("confirmation text %q is missing %q", tc.forcedText, want)
		}
	}

	confirmed := in
	confirmed.Pendiente = out.Pendiente
	out2 := &ResponderOutput{Criteria: in.Criteria}
	tc2 := newToolContext(confirmed, out2, nil, writer)
	tc2.now = now.Add(time.Minute)
	if _, err := executeTool(context.Background(), tc2, toolSavePreferences, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if writer.calls != 1 || writer.clientID != "cliente-1" {
		t.Fatalf("preference was not written once: %+v", writer)
	}
	input := writer.input
	if input.Operation == nil || *input.Operation != "Alquiler" ||
		input.PropertyType == nil || *input.PropertyType != "Departamento" ||
		input.Currency == nil || *input.Currency != "Dólares" ||
		input.PreferredArea == nil || *input.PreferredArea != "Centro" ||
		input.MinBedrooms == nil || *input.MinBedrooms != 2 ||
		input.MaxPrice == nil || *input.MaxPrice != 800 {
		t.Fatalf("unexpected preference input: %+v", input)
	}
	if out2.Pendiente != nil {
		t.Fatalf("confirmation should be consumed: %+v", out2.Pendiente)
	}
	if !strings.Contains(tc2.forcedText, "guardé") {
		t.Fatalf("unexpected confirmation text: %q", tc2.forcedText)
	}
}

func TestSavePreferencesToolIgnoresExpiredConfirmation(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	writer := &fakeWriter{}
	in := ResponderInput{
		ClientID: "cliente-1",
		Pendiente: &PendingConfirmation{
			Tool:      toolSavePreferences,
			Args:      json.RawMessage(`{"operacion":"Venta"}`),
			ExpiresAt: now.Add(-time.Second),
		},
	}
	out := &ResponderOutput{}
	tc := newToolContext(in, out, nil, writer)
	tc.now = now
	if _, err := executeTool(context.Background(), tc, toolSavePreferences, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if writer.calls != 0 {
		t.Fatal("expired confirmation must not write")
	}
	if out.Pendiente == nil || out.Pendiente == in.Pendiente {
		t.Fatalf("expected a fresh pending confirmation: %+v", out.Pendiente)
	}
}

func TestRequestHumanToolSetsFlag(t *testing.T) {
	out := &ResponderOutput{}
	tc := newToolContext(ResponderInput{}, out, nil, nil)
	if _, err := executeTool(context.Background(), tc, toolRequestHuman, json.RawMessage(`{"motivo":"quiere hablar con alguien"}`)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !out.DerivarHumano {
		t.Fatal("DerivarHumano was not set")
	}
	if tc.forcedText == "" {
		t.Fatal("expected a handoff message")
	}
}

func TestSearchPropertiesToolFallbackOnZone(t *testing.T) {
	finder := &fakeFinder{
		matchLocation: "Resistencia",
		properties: []store.Property{
			toolFixtureProperty("p-1", "Centro", 2, 500),
		},
	}
	out := &ResponderOutput{}
	tc := newToolContext(ResponderInput{}, out, finder, nil)
	tc.now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	args := json.RawMessage(`{"operacion":"alquiler","tipoInmueble":"departamento","dormitoriosMin":2,"precioMax":800,"moneda":"usd","zona":"Resistencia Chaco"}`)
	result, err := executeTool(context.Background(), tc, toolSearchProperties, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if finder.calls < 2 {
		t.Fatalf("expected fallback calls, got %d", finder.calls)
	}
	if finder.filters[0].Location != "Resistencia Chaco" {
		t.Fatalf("first call should use full zone, got %q", finder.filters[0].Location)
	}
	if finder.filters[1].Location != "Resistencia" {
		t.Fatalf("second call should use token, got %q", finder.filters[1].Location)
	}
	if finder.filter.City != "" {
		t.Fatalf("filter should use Location, not City: %+v", finder.filter)
	}
	if result["sinResultados"] != false {
		t.Fatalf("expected sinResultados=false, got %v", result["sinResultados"])
	}
	if len(result["ids"].([]string)) != 1 {
		t.Fatalf("expected one result, got %v", result["ids"])
	}
}

func TestSearchPropertiesToolReportsNoResults(t *testing.T) {
	finder := &fakeFinder{}
	out := &ResponderOutput{}
	tc := newToolContext(ResponderInput{}, out, finder, nil)
	tc.now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	args := json.RawMessage(`{"operacion":"alquiler","tipoInmueble":"departamento","dormitoriosMin":2,"precioMax":800,"moneda":"usd","zona":"Resistencia Chaco"}`)
	result, err := executeTool(context.Background(), tc, toolSearchProperties, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result["sinResultados"] != true {
		t.Fatalf("expected sinResultados=true, got %v", result["sinResultados"])
	}
	if len(result["ids"].([]string)) != 0 {
		t.Fatalf("expected no results, got %v", result["ids"])
	}
}
