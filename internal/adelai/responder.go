package adelai

import (
	"context"
	"encoding/json"

	"adelson-backend/internal/store"
)

// ResponderInput es el contexto mínimo que el canal entrega al generador de
// respuestas. El historial ya incluye el mensaje entrante del turno actual.
type ResponderInput struct {
	Text        string
	History     json.RawMessage
	Criteria    Criteria
	Preferences []store.Preference
	SessionID   string
	ClientID    string
	Channel     string
	ExternalID  string
	Pendiente   *PendingConfirmation
}

// ResponderOutput describe la respuesta generada y el estado conversacional
// que debe quedar anclado al mensaje "ia" persistido.
type ResponderOutput struct {
	Text          string
	Criteria      Criteria
	Herramientas  []string
	Recomendados  []string
	Modelo        string
	Pendiente     *PendingConfirmation
	DerivarHumano bool
}

// ChatResponder separa la ingesta del webhook de la generación de respuestas,
// de modo que el proveedor de IA pueda sustituirse (o moverse a una cola) sin
// cambiar la persistencia ni el canal.
type ChatResponder interface {
	Respond(ctx context.Context, in ResponderInput) (ResponderOutput, error)
}

// EchoResponder es el fallback por defecto: no llama a ningún modelo y
// devuelve el texto recibido sin alterar los criterios vigentes.
type EchoResponder struct{}

func (EchoResponder) Respond(_ context.Context, in ResponderInput) (ResponderOutput, error) {
	return ResponderOutput{Text: in.Text, Criteria: in.Criteria}, nil
}

var _ ChatResponder = EchoResponder{}
