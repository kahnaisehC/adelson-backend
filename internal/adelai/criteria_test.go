package adelai

import (
	"encoding/json"
	"testing"
	"time"

	"adelson-backend/internal/store"
)

func intPtr(value int) *int           { return &value }
func floatPtr(value float64) *float64 { return &value }
func strPtr(value string) *string     { return &value }

func historyJSON(t *testing.T, messages ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	return raw
}

func message(id, senderType string, metadata any) map[string]any {
	result := map[string]any{"id": id, "remitenteTipo": senderType}
	if metadata != nil {
		result["metadata"] = metadata
	}
	return result
}

func TestLatestCriteriaIgnoresMessagesAfterIA(t *testing.T) {
	history := historyJSON(t,
		message("m1", "cliente", nil),
		message("m2", "ia", map[string]any{
			"modelo": "adelai",
			"criterios": map[string]any{
				"operacion":      "Venta",
				"tipoInmueble":   "Casa",
				"dormitoriosMin": 2,
				"precioMax":      95000,
				"moneda":         "Pesos",
				"zona":           "Palermo",
			},
		}),
		message("m3", "agente", map[string]any{
			"criterios": map[string]any{"operacion": "Alquiler"},
		}),
		message("m4", "cliente", nil),
	)

	got, err := LatestCriteria(history)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Operacion != "Venta" || got.TipoInmueble != "Casa" || got.Moneda != "Pesos" || got.Zona != "Palermo" {
		t.Fatalf("unexpected criteria: %+v", got)
	}
	if got.DormitoriosMin == nil || *got.DormitoriosMin != 2 {
		t.Fatalf("unexpected dormitoriosMin: %v", got.DormitoriosMin)
	}
	if got.PrecioMax == nil || *got.PrecioMax != 95000 {
		t.Fatalf("unexpected precioMax: %v", got.PrecioMax)
	}
}

func TestLatestCriteriaTruncatedOrInvalidHistory(t *testing.T) {
	cases := []struct {
		name    string
		history json.RawMessage
	}{
		{name: "empty", history: nil},
		{name: "null", history: json.RawMessage(`null`)},
		{name: "empty array", history: json.RawMessage(`[]`)},
		{name: "object", history: json.RawMessage(`{"remitenteTipo":"ia"}`)},
		{name: "truncated", history: json.RawMessage(`[{"id":"a","remitenteTipo":"ia","metadata":{"criterios":{"operacion":"Venta"}}`)},
		{name: "only agent", history: historyJSON(t, message("a", "agente", map[string]any{"criterios": map[string]any{"operacion": "Venta"}}))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LatestCriteria(tc.history)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !got.IsEmpty() {
				t.Fatalf("expected zero criteria, got %+v", got)
			}
		})
	}
}

func TestLatestRecommended(t *testing.T) {
	history := historyJSON(t,
		message("m1", "ia", map[string]any{"propiedadesRecomendadas": []string{"p-1", "p-2"}}),
		message("m2", "agente", map[string]any{"propiedadesRecomendadas": []string{"p-3"}}),
		message("m3", "cliente", nil),
	)

	got, err := LatestRecommended(history)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0] != "p-1" || got[1] != "p-2" {
		t.Fatalf("unexpected recommendations: %v", got)
	}

	got, err = LatestRecommended(json.RawMessage(`[{"id":"a","remitenteTipo":"ia","metadata":{"propiedadesRecomendadas":["p-1"`))
	if err != nil {
		t.Fatalf("unexpected error for truncated history: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for truncated history, got %v", got)
	}
}

func TestPendingConfirmationFor(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	pendingMetadata := func(expiresAt time.Time, messageID string) map[string]any {
		args, err := json.Marshal(map[string]any{"operacion": "Venta"})
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		return map[string]any{"pendienteConfirmacion": map[string]any{
			"tool":      "guardar_preferencias",
			"args":      json.RawMessage(args),
			"messageId": messageID,
			"expiresAt": expiresAt,
		}}
	}

	cases := []struct {
		name    string
		build   func(*testing.T) json.RawMessage
		wantNil bool
	}{
		{
			name: "valid",
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ia-1", "ia", pendingMetadata(now.Add(time.Minute), "ia-1")),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "expired",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ia-1", "ia", pendingMetadata(now.Add(-time.Second), "ia-1")),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "expires exactly now",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ia-1", "ia", pendingMetadata(now, "ia-1")),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "previous message is not ia",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ag-1", "agente", pendingMetadata(now.Add(time.Minute), "ag-1")),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "message id mismatch",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ia-1", "ia", pendingMetadata(now.Add(time.Minute), "ia-otro")),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "last message is not client",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("cli-1", "cliente", nil),
					message("ia-1", "ia", pendingMetadata(now.Add(time.Minute), "ia-1")),
				)
			},
		},
		{
			name:    "ia without pending confirmation",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t,
					message("ia-1", "ia", map[string]any{"modelo": "adelai"}),
					message("cli-1", "cliente", nil),
				)
			},
		},
		{
			name:    "single client message",
			wantNil: true,
			build: func(t *testing.T) json.RawMessage {
				return historyJSON(t, message("cli-1", "cliente", nil))
			},
		},
		{
			name:    "invalid history",
			wantNil: true,
			build: func(*testing.T) json.RawMessage {
				return json.RawMessage(`[{"remitenteTipo":"cliente"`)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PendingConfirmationFor(tc.build(t), now)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if got != nil {
					t.Fatalf("expected nil pending confirmation, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected a pending confirmation")
			}
			if got.Tool != "guardar_preferencias" || got.MessageID != "ia-1" {
				t.Fatalf("unexpected pending confirmation: %+v", got)
			}
			if !got.ExpiresAt.Equal(now.Add(time.Minute)) {
				t.Fatalf("unexpected expiresAt: %v", got.ExpiresAt)
			}
			var args map[string]any
			if err := json.Unmarshal(got.Args, &args); err != nil {
				t.Fatalf("invalid args: %v", err)
			}
			if args["operacion"] != "Venta" {
				t.Fatalf("unexpected args: %v", args)
			}
		})
	}
}

func TestSeedCriteriaFromPreferencesUsesNewestPreference(t *testing.T) {
	prefs := []store.Preference{
		{
			ID:            "newest",
			MinPrice:      floatPtr(1000), // Criteria no tiene mínimo: se ignora.
			MaxPrice:      floatPtr(250000),
			Currency:      strPtr("Pesos"),
			Operation:     strPtr("Venta"),
			PropertyType:  strPtr("Casa"),
			MinBedrooms:   intPtr(3),
			PreferredArea: strPtr("Palermo"),
		},
		{
			ID:            "oldest",
			MaxPrice:      floatPtr(90000),
			Currency:      strPtr("Dólares"),
			Operation:     strPtr("Alquiler"),
			PropertyType:  strPtr("Departamento"),
			MinBedrooms:   intPtr(1),
			PreferredArea: strPtr("Recoleta"),
		},
	}

	got := SeedCriteriaFromPreferences(prefs)
	if got.Operacion != "Venta" || got.TipoInmueble != "Casa" || got.Moneda != "Pesos" || got.Zona != "Palermo" {
		t.Fatalf("unexpected seeded criteria: %+v", got)
	}
	if got.PrecioMax == nil || *got.PrecioMax != 250000 {
		t.Fatalf("unexpected precioMax: %v", got.PrecioMax)
	}
	if got.DormitoriosMin == nil || *got.DormitoriosMin != 3 {
		t.Fatalf("unexpected dormitoriosMin: %v", got.DormitoriosMin)
	}
	if got := SeedCriteriaFromPreferences(nil); !got.IsEmpty() {
		t.Fatalf("expected zero criteria for no preferences, got %+v", got)
	}

	seed := SeedCriteriaFromPreferences([]store.Preference{{MinPrice: floatPtr(1)}})
	if seed.PrecioMax != nil || seed.DormitoriosMin != nil {
		t.Fatalf("unexpected criteria for nil preference values: %+v", seed)
	}
}

func TestMergeCriteriaOverridesWithoutSharingPointers(t *testing.T) {
	base := Criteria{
		Operacion:      "Venta",
		TipoInmueble:   "Casa",
		DormitoriosMin: intPtr(2),
		PrecioMax:      floatPtr(100000),
		Moneda:         "Pesos",
		Zona:           "Palermo",
	}
	patch := Criteria{
		Operacion:      "Alquiler",
		DormitoriosMin: intPtr(3),
		Moneda:         "Dólares",
	}

	got := MergeCriteria(base, patch)
	if got.Operacion != "Alquiler" || got.Moneda != "Dólares" {
		t.Fatalf("patch did not override strings: %+v", got)
	}
	if got.TipoInmueble != "Casa" || got.Zona != "Palermo" {
		t.Fatalf("base strings were lost: %+v", got)
	}
	if got.DormitoriosMin == nil || *got.DormitoriosMin != 3 {
		t.Fatalf("patch did not override dormitoriosMin: %v", got.DormitoriosMin)
	}
	if got.PrecioMax == nil || *got.PrecioMax != 100000 {
		t.Fatalf("base precioMax was lost: %v", got.PrecioMax)
	}

	if got.DormitoriosMin == patch.DormitoriosMin || got.DormitoriosMin == base.DormitoriosMin {
		t.Fatal("dormitoriosMin pointer is shared")
	}
	if got.PrecioMax == base.PrecioMax {
		t.Fatal("precioMax pointer is shared")
	}
	*got.DormitoriosMin = 9
	*got.PrecioMax = 1
	if *patch.DormitoriosMin != 3 || *base.PrecioMax != 100000 {
		t.Fatal("mutating the merge result changed an input")
	}
}

func TestNormalizeCriteria(t *testing.T) {
	frontend := Criteria{
		Operacion:      "alquiler-temporario",
		TipoInmueble:   "galpon",
		Moneda:         "dolares",
		DormitoriosMin: intPtr(2),
		Zona:           "Palermo",
	}
	got, err := NormalizeCriteria(frontend)
	if err != nil {
		t.Fatalf("unexpected error for frontend slugs: %v", err)
	}
	if got.Operacion != "Alquiler Temporario" || got.TipoInmueble != "Galpón" || got.Moneda != "Dólares" {
		t.Fatalf("unexpected canonical values: %+v", got)
	}
	if got.Zona != "Palermo" || got.DormitoriosMin == nil || *got.DormitoriosMin != 2 {
		t.Fatalf("other fields were lost: %+v", got)
	}

	canonical := Criteria{Operacion: "VENTA", TipoInmueble: "LOCAL COMERCIAL", Moneda: "DÓLARES"}
	got, err = NormalizeCriteria(canonical)
	if err != nil {
		t.Fatalf("unexpected error for canonical values: %v", err)
	}
	if got.Operacion != "Venta" || got.TipoInmueble != "Local Comercial" || got.Moneda != "Dólares" {
		t.Fatalf("unexpected canonical values: %+v", got)
	}

	withoutTildes := Criteria{Operacion: "TEMPORARIO", TipoInmueble: "Galpón", Moneda: "PESOS"}
	got, err = NormalizeCriteria(withoutTildes)
	if err != nil {
		t.Fatalf("unexpected error for accent-free values: %v", err)
	}
	if got.Operacion != "Alquiler Temporario" || got.TipoInmueble != "Galpón" || got.Moneda != "Pesos" {
		t.Fatalf("unexpected canonical values: %+v", got)
	}

	for _, invalid := range []Criteria{
		{Operacion: "comprar"},
		{TipoInmueble: "depa"},
		{Moneda: "euros"},
	} {
		got, err := NormalizeCriteria(invalid)
		if err == nil {
			t.Fatalf("expected error for %+v", invalid)
		}
		if !got.IsEmpty() {
			t.Fatalf("expected zero criteria on error, got %+v", got)
		}
	}

	if got, err := NormalizeCriteria(Criteria{}); err != nil || !got.IsEmpty() {
		t.Fatalf("empty criteria should be valid: %+v, %v", got, err)
	}
}

func TestMergeCriteriaWithClear(t *testing.T) {
	base := Criteria{
		Operacion:      "Venta",
		TipoInmueble:   "Casa",
		DormitoriosMin: intPtr(2),
		PrecioMax:      floatPtr(100000),
		Moneda:         "Pesos",
		Zona:           "Palermo",
	}

	clearedZona := MergeCriteria(base, Criteria{Clear: []string{"zona"}})
	if clearedZona.Zona != "" {
		t.Fatalf("expected zona cleared, got %q", clearedZona.Zona)
	}
	if clearedZona.Operacion != "Venta" || clearedZona.TipoInmueble != "Casa" {
		t.Fatalf("unexpected fields cleared: %+v", clearedZona)
	}
	if clearedZona.Clear != nil {
		t.Fatalf("Clear should not propagate, got %v", clearedZona.Clear)
	}

	clearedAll := MergeCriteria(base, Criteria{Clear: []string{"todos"}})
	if !clearedAll.IsEmpty() {
		t.Fatalf("expected empty criteria, got %+v", clearedAll)
	}
	if clearedAll.Clear != nil {
		t.Fatalf("Clear should not propagate after reset, got %v", clearedAll.Clear)
	}

	invalidClear := MergeCriteria(base, Criteria{Clear: []string{"foo", "ZONA", "  TipoInmueble  "}})
	if invalidClear.Zona != "" || invalidClear.TipoInmueble != "" {
		t.Fatalf("expected zona and tipoInmueble cleared, got %+v", invalidClear)
	}
	if invalidClear.Operacion != "Venta" {
		t.Fatalf("operacion should survive invalid clear: %+v", invalidClear)
	}
}

func TestSearchZones(t *testing.T) {
	cases := []struct {
		name string
		zona string
		want []string
	}{
		{name: "empty", zona: "", want: []string{""}},
		{
			name: "city and province",
			zona: "Resistencia Chaco",
			want: []string{"Resistencia Chaco", "Resistencia", "Chaco", ""},
		},
		{name: "single token", zona: "Centro", want: []string{"Centro", ""}},
		{name: "short tokens ignored", zona: "la de el", want: []string{"la de el", ""}},
		{
			name: "dedupe and separators",
			zona: "Resistencia, Chaco;Resistencia",
			want: []string{"Resistencia, Chaco;Resistencia", "Resistencia", "Chaco", ""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SearchZones(tc.zona)
			if len(got) != len(tc.want) {
				t.Fatalf("SearchZones(%q) = %v, want %v", tc.zona, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("SearchZones(%q)[%d] = %q, want %q", tc.zona, i, got[i], tc.want[i])
				}
			}
		})
	}
}
