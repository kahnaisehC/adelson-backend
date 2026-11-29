package adelai

import (
	"context"
	"io"
	"log/slog"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"adelson-backend/internal/config"
	"adelson-backend/internal/store"
)

// corpus corre contra Gemini real. Se salta por defecto: ninguna prueba del
// paquete debe depender de red ni de una clave configurada.
func TestGeminiCorpusReales(t *testing.T) {
	if testing.Short() {
		t.Skip("corpus de integración omitido en modo short")
	}
	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		t.Skip("GEMINI_API_KEY no configurada")
	}

	model := os.Getenv("AI_MODEL")
	if model == "" {
		model = "gemini-2.5-flash"
	}
	cfg := config.Config{
		AIProvider:   "gemini",
		GeminiAPIKey: apiKey,
		AIModel:      model,
		AITimeout:    30 * time.Second,
		AIMaxHistory: 4,
	}
	responder := &GeminiResponder{
		cfg:    cfg,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		finder: &fakeFinder{properties: []store.Property{toolFixtureProperty("p-1", "Centro", 2, 700)}},
		writer: &fakeWriter{},
	}

	cases := []struct {
		text string
		want Criteria
	}{
		{"Busco un departamento en alquiler en el centro con dos dormitorios, hasta 800 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Departamento", DormitoriosMin: intPtr(2), PrecioMax: floatPtr(800), Moneda: "Dólares", Zona: "Centro"}},
		{"Quiero comprar una casa de tres dormitorios con presupuesto de 250000 pesos", Criteria{Operacion: "Venta", TipoInmueble: "Casa", DormitoriosMin: intPtr(3), PrecioMax: floatPtr(250000), Moneda: "Pesos"}},
		{"Necesito alquiler temporario de una casa en Rafaela", Criteria{Operacion: "Alquiler Temporario", TipoInmueble: "Casa", Zona: "Rafaela"}},
		{"Estoy buscando un departamento para alquilar, no quiero pagar más de 600 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Departamento", PrecioMax: floatPtr(600), Moneda: "Dólares"}},
		{"Busco casa en venta en Palermo, hasta 300000 dólares", Criteria{Operacion: "Venta", TipoInmueble: "Casa", PrecioMax: floatPtr(300000), Moneda: "Dólares", Zona: "Palermo"}},
		{"Departamento de 2 dormitorios en alquiler, presupuesto 900 pesos", Criteria{Operacion: "Alquiler", TipoInmueble: "Departamento", DormitoriosMin: intPtr(2), PrecioMax: floatPtr(900), Moneda: "Pesos"}},
		{"¿Tenés locales comerciales en alquiler en el centro?", Criteria{Operacion: "Alquiler", TipoInmueble: "Local Comercial", Zona: "Centro"}},
		{"Quiero un galpón para comprar con 500000 pesos", Criteria{Operacion: "Venta", TipoInmueble: "Galpón", PrecioMax: floatPtr(500000), Moneda: "Pesos"}},
		{"Busco terreno en venta, hasta 100000 dólares", Criteria{Operacion: "Venta", TipoInmueble: "Terreno", PrecioMax: floatPtr(100000), Moneda: "Dólares"}},
		{"¿Hay campos en venta?", Criteria{Operacion: "Venta", TipoInmueble: "Campo"}},
		{"Alquiler de departamento en Recoleta con 1 dormitorio, máximo 500 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Departamento", DormitoriosMin: intPtr(1), PrecioMax: floatPtr(500), Moneda: "Dólares", Zona: "Recoleta"}},
		{"Busco alquiler temporario de departamento en el centro, hasta 1200 dólares", Criteria{Operacion: "Alquiler Temporario", TipoInmueble: "Departamento", PrecioMax: floatPtr(1200), Moneda: "Dólares", Zona: "Centro"}},
		{"Necesito casa para alquilar con 4 dormitorios, presupuesto 1500 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Casa", DormitoriosMin: intPtr(4), PrecioMax: floatPtr(1500), Moneda: "Dólares"}},
		{"Quiero comprar un departamento chico en el centro hasta 200000 pesos", Criteria{Operacion: "Venta", TipoInmueble: "Departamento", PrecioMax: floatPtr(200000), Moneda: "Pesos", Zona: "Centro"}},
		{"¿Qué inmuebles tenés en alquiler por menos de 700 dólares?", Criteria{Operacion: "Alquiler", PrecioMax: floatPtr(700), Moneda: "Dólares"}},
		{"Busco departamento en venta, zona Centro, 2 dormitorios", Criteria{Operacion: "Venta", TipoInmueble: "Departamento", DormitoriosMin: intPtr(2), Zona: "Centro"}},
		{"Quiero alquilar una casa con 3 dormitorios en Rafaela, hasta 1000 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Casa", DormitoriosMin: intPtr(3), PrecioMax: floatPtr(1000), Moneda: "Dólares", Zona: "Rafaela"}},
		{"Mostrame departamentos para alquiler temporario con 2 dormitorios", Criteria{Operacion: "Alquiler Temporario", TipoInmueble: "Departamento", DormitoriosMin: intPtr(2)}},
		{"Estoy interesado en un local comercial en venta, máximo 350000 pesos", Criteria{Operacion: "Venta", TipoInmueble: "Local Comercial", PrecioMax: floatPtr(350000), Moneda: "Pesos"}},
		{"Busco casa en alquiler en el centro, 2 dormitorios y hasta 950 dólares", Criteria{Operacion: "Alquiler", TipoInmueble: "Casa", DormitoriosMin: intPtr(2), PrecioMax: floatPtr(950), Moneda: "Dólares", Zona: "Centro"}},
	}

	aciertos := 0
	for i, tc := range cases {
		out, err := responder.Respond(context.Background(), ResponderInput{Text: tc.text, Channel: "Telegram"})
		if err != nil {
			t.Logf("caso %d: error: %v", i+1, err)
			continue
		}
		if criteriaMatchesCorpus(tc.want, out.Criteria) {
			aciertos++
			continue
		}
		t.Logf("caso %d (%q): esperado %+v, obtenido %+v", i+1, tc.text, tc.want, out.Criteria)
	}
	if aciertos < 16 { // >= 80% de 20 consultas.
		t.Fatalf("sólo %d/%d consultas extrajeron los criterios esperados", aciertos, len(cases))
	}
}

func criteriaMatchesCorpus(want, got Criteria) bool {
	if want.Operacion != "" && foldText(want.Operacion) != foldText(got.Operacion) {
		return false
	}
	if want.TipoInmueble != "" && foldText(want.TipoInmueble) != foldText(got.TipoInmueble) {
		return false
	}
	if want.Moneda != "" && foldText(want.Moneda) != foldText(got.Moneda) {
		return false
	}
	if want.Zona != "" && !strings.Contains(foldText(got.Zona), foldText(want.Zona)) && !strings.Contains(foldText(want.Zona), foldText(got.Zona)) {
		return false
	}
	if want.DormitoriosMin != nil && (got.DormitoriosMin == nil || *got.DormitoriosMin != *want.DormitoriosMin) {
		return false
	}
	if want.PrecioMax != nil {
		if got.PrecioMax == nil || math.Abs(*got.PrecioMax-*want.PrecioMax) > 0.02*math.Abs(*want.PrecioMax) {
			return false
		}
	}
	return true
}
