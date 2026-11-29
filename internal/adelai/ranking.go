package adelai

import (
	"math"
	"sort"
	"strings"
	"time"

	"adelson-backend/internal/store"
)

type scoredProperty struct {
	property store.Property
	score    int
}

// RankProperties ordena las propiedades por score descendente y, en empate,
// por ID ascendente. No descarta propiedades: una recomendación previa sólo
// resta 50 puntos, de modo que con pocos resultados se devuelven todos.
// limit <= 0 devuelve todos los resultados ordenados.
func RankProperties(properties []store.Property, c Criteria, alreadyRecommended []string, limit int, now time.Time) []store.Property {
	recommended := make(map[string]struct{}, len(alreadyRecommended))
	for _, id := range alreadyRecommended {
		recommended[id] = struct{}{}
	}

	ranked := make([]scoredProperty, 0, len(properties))
	for _, property := range properties {
		points := score(property, c, now)
		if _, ok := recommended[property.ID]; ok {
			points -= 50
		}
		ranked = append(ranked, scoredProperty{property: property, score: points})
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return strings.Compare(ranked[i].property.ID, ranked[j].property.ID) < 0
	})

	if limit > 0 && limit < len(ranked) {
		ranked = ranked[:limit]
	}
	result := make([]store.Property, len(ranked))
	for i, item := range ranked {
		result[i] = item.property
	}
	return result
}

// score calcula el puntaje intrínseco de una propiedad. Es determinista y usa
// el tiempo recibido por parámetro. La penalización por re-recomendación se
// aplica en RankProperties porque depende del historial de la conversación.
func score(p store.Property, c Criteria, now time.Time) int {
	points := zoneScore(p, c.Zona)
	points += priceScore(p, c)
	points += bedroomScore(p, c.DormitoriosMin)
	points += areaScore(p.TotalArea)
	if recent(p.CreatedAt, now) {
		points += 5
	}
	return points
}

func zoneScore(p store.Property, zone string) int {
	if zone == "" {
		return 0
	}
	target := enumKey(zone)
	if target == "" {
		return 0
	}
	if p.Neighborhood != nil && enumKey(*p.Neighborhood) == target {
		return 40
	}
	if p.City != nil && enumKey(*p.City) == target {
		return 25
	}
	if p.Neighborhood != nil && partialMatch(enumKey(*p.Neighborhood), target) {
		return 10
	}
	if p.City != nil && partialMatch(enumKey(*p.City), target) {
		return 10
	}
	return 0
}

func partialMatch(field, target string) bool {
	return strings.Contains(field, target) || strings.Contains(target, field)
}

// priceScore compara precios sólo dentro de la misma moneda: nunca mezcla
// dólares con pesos. Sin PrecioMax no puntúa.
func priceScore(p store.Property, c Criteria) int {
	if c.PrecioMax == nil || *c.PrecioMax <= 0 {
		return 0
	}
	if c.Moneda != "" && foldText(p.Currency) != foldText(c.Moneda) {
		return 0
	}
	if p.Price <= 0 || p.Price > *c.PrecioMax {
		return 0
	}
	ratio := p.Price / *c.PrecioMax
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	return int(math.Round(30 * ratio))
}

func bedroomScore(p store.Property, minimum *int) int {
	if minimum == nil || p.Bedrooms == nil {
		return 0
	}
	extra := *p.Bedrooms - *minimum
	if extra < 0 {
		return 0
	}
	if extra > 2 {
		extra = 2
	}
	return 15 + 5*extra
}

func areaScore(totalArea *float64) int {
	if totalArea == nil {
		return 0
	}
	switch {
	case *totalArea >= 120:
		return 10
	case *totalArea >= 80:
		return 5
	default:
		return 0
	}
}

func recent(createdAt, now time.Time) bool {
	if createdAt.IsZero() || now.IsZero() {
		return false
	}
	return !createdAt.Before(now.Add(-30*24*time.Hour)) && !createdAt.After(now)
}
