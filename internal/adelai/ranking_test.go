package adelai

import (
	"testing"
	"time"

	"adelson-backend/internal/store"
)

func fixedNow() time.Time {
	return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
}

func testProperty(id string, price float64, currency string) store.Property {
	return store.Property{
		ID:        id,
		Price:     price,
		Currency:  currency,
		CreatedAt: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestRankPropertiesNeighborhoodBeatsCheaperFarProperty(t *testing.T) {
	now := fixedNow()
	criteria := Criteria{Zona: "Palermo", Moneda: "Pesos", PrecioMax: floatPtr(100000)}

	near := testProperty("prop-near", 90000, "Pesos")
	near.Neighborhood = strPtr("Palermo")
	near.City = strPtr("Buenos Aires")
	far := testProperty("prop-far", 1000, "Pesos")
	far.Neighborhood = strPtr("Lomas del Mirador")
	far.City = strPtr("La Plata")

	got := RankProperties([]store.Property{far, near}, criteria, nil, 10, now)
	if len(got) != 2 || got[0].ID != "prop-near" {
		t.Fatalf("expected matching neighborhood first, got %v", ids(got))
	}
}

func TestRankPropertiesTieBreakByID(t *testing.T) {
	now := fixedNow()
	properties := []store.Property{
		testProperty("b", 100, "Pesos"),
		testProperty("a", 100, "Pesos"),
	}

	got := RankProperties(properties, Criteria{}, nil, 0, now)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("expected ascending ID tie-break, got %v", ids(got))
	}

	limited := RankProperties(properties, Criteria{}, nil, 1, now)
	if len(limited) != 1 || limited[0].ID != "a" {
		t.Fatalf("expected only the first property, got %v", ids(limited))
	}
}

func TestRankPropertiesPenaltyDoesNotDiscard(t *testing.T) {
	now := fixedNow()
	fresh := testProperty("a", 100, "Pesos")
	repeated := testProperty("b", 100, "Pesos")

	got := RankProperties([]store.Property{repeated, fresh}, Criteria{}, []string{"b"}, 2, now)
	if len(got) != 2 {
		t.Fatalf("expected both properties, got %v", ids(got))
	}
	if got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("expected penalized property last, got %v", ids(got))
	}

	// Con un solo resultado penalizado, éste se devuelve igual.
	got = RankProperties([]store.Property{repeated}, Criteria{}, []string{"b"}, 5, now)
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("penalized property was discarded: %v", ids(got))
	}
}

func TestRankPropertiesDifferentCurrencyDoesNotScorePrice(t *testing.T) {
	now := fixedNow()
	criteria := Criteria{Moneda: "Dólares", PrecioMax: floatPtr(100000)}

	matching := testProperty("prop-usd", 90000, "Dólares")
	other := testProperty("prop-ars", 100000, "Pesos") // si se comparara, sumaría 30 puntos

	got := RankProperties([]store.Property{other, matching}, criteria, nil, 10, now)
	if len(got) != 2 || got[0].ID != "prop-usd" {
		t.Fatalf("expected matching currency first, got %v", ids(got))
	}

	if points := score(other, criteria, now); points != 0 {
		t.Fatalf("expected no price score for a different currency, got %d", points)
	}
	if points := score(matching, criteria, now); points <= 0 {
		t.Fatalf("expected price score for matching currency, got %d", points)
	}
}

func TestScoreComponents(t *testing.T) {
	now := fixedNow()
	criteria := Criteria{
		DormitoriosMin: intPtr(2),
		PrecioMax:      floatPtr(100000),
		Moneda:         "Pesos",
		Zona:           "Palermo",
	}

	property := testProperty("p", 100000, "Pesos")
	property.Neighborhood = strPtr("Palermo")
	property.Bedrooms = intPtr(4) // 15 + 5 * 2 (tope)
	property.TotalArea = floatPtr(130)
	property.CreatedAt = now.Add(-24 * time.Hour)
	if got := score(property, criteria, now); got != 40+30+25+10+5 {
		t.Fatalf("unexpected score: got %d, want %d", got, 40+30+25+10+5)
	}

	property.CreatedAt = now.Add(-31 * 24 * time.Hour)
	if got := score(property, criteria, now); got != 40+30+25+10 {
		t.Fatalf("unexpected score for an old property: got %d, want %d", got, 40+30+25+10)
	}

	withCity := testProperty("c", 0, "")
	withCity.City = strPtr("Palermo")
	if got := score(withCity, Criteria{Zona: "palermo"}, now); got != 25 {
		t.Fatalf("expected 25 points for city match, got %d", got)
	}

	partial := testProperty("z", 0, "")
	partial.Neighborhood = strPtr("Palermo Nuevo")
	if got := score(partial, Criteria{Zona: "PALERMO"}, now); got != 10 {
		t.Fatalf("expected 10 points for partial zone match, got %d", got)
	}
}

func ids(properties []store.Property) []string {
	result := make([]string, len(properties))
	for i, property := range properties {
		result[i] = property.ID
	}
	return result
}
