package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"adelson-backend/internal/adelai"
	"adelson-backend/internal/store"
)

// ChatProvider abstracts an inbound messaging channel (Telegram, WhatsApp, etc.)
type ChatProvider interface {
	Name() string
	Verify(body []byte, r *http.Request) bool
	Parse(body []byte) ([]InboundMessage, error)
	// Reply devuelve el message_id del proveedor para poder anclarlo al
	// mensaje "ia" persistido en el historial.
	Reply(to, text string) (string, error)
	// Typing es mejor esfuerzo: sus errores se ignoran.
	Typing(to string) error
}

// InboundMessage represents a single normalized message coming from a channel.
type InboundMessage struct {
	ExternalID  string
	MessageID   string
	Text        string
	DisplayName string
	At          time.Time
}

const aiFallbackText = "Lo siento, no pude responder en este momento. ¿Podés repetir la consulta?"

func (s *Server) handleChatWebhook(provider ChatProvider, w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "No se pudo leer el cuerpo del webhook.", nil)
		return
	}

	if !provider.Verify(body, r) {
		writeError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Firma del webhook inválida.", nil)
		return
	}

	msgs, err := provider.Parse(body)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "El cuerpo del webhook no es válido.", nil)
		return
	}

	ctx := r.Context()
	for _, msg := range msgs {
		if msg.ExternalID == "" || msg.MessageID == "" || msg.Text == "" {
			continue
		}

		email := fmt.Sprintf("%s+%s@adelson.local", provider.Name(), msg.ExternalID)
		dni := strings.ToUpper(provider.Name()) + "-" + msg.ExternalID
		if len(dni) > 20 {
			dni = dni[:20]
		}

		client, err := s.store.GetClientByEmail(ctx, email)
		if errors.Is(err, store.ErrNotFound) {
			firstName, lastName := splitDisplayName(msg.DisplayName)
			hash, _ := hashPassword("")
			client, err = s.store.CreateClient(ctx, store.ClientInput{
				FirstName:    firstName,
				LastName:     lastName,
				DNI:          dni,
				Email:        email,
				PasswordHash: hash,
			})
			if err != nil {
				s.log.Error("could not create chat client", "error", err.Error(), "channel", provider.Name(), "external_id", msg.ExternalID)
				continue
			}
		} else if err != nil {
			s.log.Error("could not find chat client", "error", err.Error(), "channel", provider.Name(), "external_id", msg.ExternalID)
			continue
		}

		session, err := s.store.GetOpenChatSession(ctx, client.ID)
		if err != nil {
			s.log.Error("could not find chat session", "error", err.Error(), "client_id", client.ID)
			continue
		}
		if session == nil {
			created, err := s.store.CreateChatSession(ctx, client.ID)
			if err != nil {
				s.log.Error("could not create chat session", "error", err.Error(), "client_id", client.ID)
				continue
			}
			session = &created
		}

		exists, err := s.store.MessageExists(ctx, session.ID, msg.MessageID)
		if err != nil {
			s.log.Error("could not check message dedupe", "error", err.Error(), "session_id", session.ID)
			continue
		}
		if exists {
			continue
		}

		fechaHora := msg.At.UTC().Format(time.RFC3339)
		if msg.At.IsZero() {
			fechaHora = time.Now().UTC().Format(time.RFC3339)
		}

		m := map[string]interface{}{
			"id":                randomID(),
			"remitenteTipo":     "cliente",
			"contenido":         msg.Text,
			"providerMessageId": msg.MessageID,
			"estadoEntrega":     "recibido",
			"fechaHora":         fechaHora,
			"metadata": map[string]interface{}{
				"channel":    provider.Name(),
				"externalId": msg.ExternalID,
			},
		}

		encoded, err := json.Marshal(m)
		if err != nil {
			s.log.Error("could not encode inbound message", "error", err.Error())
			continue
		}
		updated, err := s.store.AppendMessage(ctx, session.ID, encoded)
		if err != nil {
			s.log.Error("could not append inbound message", "error", err.Error(), "session_id", session.ID)
			continue
		}
		// AppendMessage devuelve el historial ya actualizado, incluido este turno.
		session = &updated
		if err := s.store.TouchClient(ctx, client.ID); err != nil {
			s.log.Debug("could not touch client", "error", err.Error(), "client_id", client.ID)
		}

		// El estado de la sesión se evalúa antes de invocar al responder: un
		// humano al mando (o una sesión cerrada) no debe disparar a la IA.
		switch session.Status {
		case "Esperando Humano", "Atendida por Humano":
			s.sendIAMessage(ctx, provider, session.ID, msg.ExternalID,
				"Un agente te está atendiendo, te respondemos en breve.",
				randomID(), chatMetadata(provider, msg))
			continue
		case "Cerrada":
			s.sendIAMessage(ctx, provider, session.ID, msg.ExternalID,
				"Esta conversación está cerrada. Escribinos de nuevo para empezar una nueva.",
				randomID(), chatMetadata(provider, msg))
			continue
		}

		if command := adelaiCommand(msg.Text); command != "" {
			s.handleAdelaiCommand(ctx, provider, session, client.ID, msg, command)
			continue
		}

		criteria, err := adelai.LatestCriteria(session.MessageHistory)
		if err != nil {
			s.log.Debug("could not read conversation criteria", "error", err.Error(), "session_id", session.ID)
		}
		var prefs []store.Preference
		if criteria == (adelai.Criteria{}) {
			prefs, err = s.store.ListPreferences(ctx, client.ID)
			if err != nil {
				s.log.Debug("could not list preferences for criteria", "error", err.Error(), "client_id", client.ID)
				prefs = nil
			}
			criteria = adelai.SeedCriteriaFromPreferences(prefs)
		}
		normalized, err := adelai.NormalizeCriteria(criteria)
		if err != nil {
			s.log.Debug("could not normalize conversation criteria", "error", err.Error(), "session_id", session.ID)
		} else {
			criteria = normalized
		}
		pending, err := adelai.PendingConfirmationFor(session.MessageHistory, time.Now())
		if err != nil {
			s.log.Debug("could not read pending confirmation", "error", err.Error(), "session_id", session.ID)
		}

		if err := provider.Typing(msg.ExternalID); err != nil {
			// sendChatAction es mejor esfuerzo; no interrumpe el turno.
			s.log.Debug("could not send typing action", "error", err.Error(), "channel", provider.Name())
		}

		responder := s.responder
		if responder == nil {
			responder = adelai.EchoResponder{}
		}
		timeout := s.config.AITimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		responderCtx, cancel := context.WithTimeout(ctx, timeout)
		out, err := responder.Respond(responderCtx, adelai.ResponderInput{
			Text:        msg.Text,
			History:     session.MessageHistory,
			Criteria:    criteria,
			Preferences: prefs,
			SessionID:   session.ID,
			ClientID:    client.ID,
			Channel:     provider.Name(),
			ExternalID:  msg.ExternalID,
			Pendiente:   pending,
		})
		cancel()
		if err != nil {
			s.log.Error("chat responder failed", "error", err.Error(), "session_id", session.ID, "channel", provider.Name())
			out = adelai.ResponderOutput{}
		}

		text := out.Text
		if err != nil || text == "" {
			text = aiFallbackText
		}

		outCriteria := out.Criteria
		if normalizedOut, err := adelai.NormalizeCriteria(outCriteria); err != nil {
			s.log.Debug("could not normalize responder criteria", "error", err.Error(), "session_id", session.ID)
		} else {
			outCriteria = normalizedOut
		}

		// La confirmación queda anclada al id interno del mensaje "ia" que la
		// propone; PendingConfirmationFor valida esa correspondencia en el próximo turno.
		internalID := randomID()
		if out.Pendiente != nil {
			out.Pendiente.MessageID = internalID
		}
		metadata := chatMetadata(provider, msg)
		metadata["modelo"] = out.Modelo
		metadata["tool"] = out.Herramientas
		metadata["criterios"] = outCriteria
		metadata["propiedadesRecomendadas"] = out.Recomendados
		metadata["pendienteConfirmacion"] = out.Pendiente
		s.sendIAMessage(ctx, provider, session.ID, msg.ExternalID, text, internalID, metadata)

		if out.DerivarHumano {
			if _, err := s.store.TransitionChat(ctx, session.ID, "Esperando Humano", ""); err != nil {
				s.log.Error("could not hand off chat to a human", "error", err.Error(), "session_id", session.ID)
			}
		}
	}

	// Después de verificar el secret, Telegram siempre recibe 200: nunca se
	// propaguen errores internos como status HTTP (evita reintentos del update).
	writeData(w, r, http.StatusOK, map[string]string{"status": "received"})
}

func chatMetadata(provider ChatProvider, msg InboundMessage) map[string]interface{} {
	return map[string]interface{}{
		"channel":    provider.Name(),
		"externalId": msg.ExternalID,
	}
}

// sendIAMessage envía el texto por el canal y sólo después persiste el mensaje
// "ia" con el message_id devuelto por el proveedor. internalID se genera antes
// para poder anclar una confirmación pendiente a este mismo mensaje.
func (s *Server) sendIAMessage(ctx context.Context, provider ChatProvider, sessionID, to, text, internalID string, metadata map[string]interface{}) {
	messageID := ""
	if provider != nil {
		id, err := provider.Reply(to, text)
		if err != nil {
			s.log.Error("failed to reply to inbound message", "error", err.Error(), "channel", provider.Name(), "external_id", to)
		} else {
			messageID = id
		}
	}

	estadoEntrega := "enviado"
	if messageID == "" {
		estadoEntrega = "error"
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	m := map[string]interface{}{
		"id":                internalID,
		"remitenteTipo":     "ia",
		"contenido":         text,
		"providerMessageId": messageID,
		"estadoEntrega":     estadoEntrega,
		"fechaHora":         time.Now().UTC().Format(time.RFC3339),
		"metadata":          metadata,
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		s.log.Error("could not encode ia message", "error", err.Error(), "session_id", sessionID)
		return
	}
	if _, err := s.store.AppendMessage(ctx, sessionID, encoded); err != nil {
		s.log.Error("could not append ia message", "error", err.Error(), "session_id", sessionID)
	}
}

func (s *Server) handleAdelaiCommand(ctx context.Context, provider ChatProvider, session *store.ChatSession, clientID string, msg InboundMessage, command string) {
	text := ""
	switch command {
	case "/start":
		text = "¡Hola! Soy AdelAI, el asistente inmobiliario de Adelson. Contame qué estás buscando (venta o alquiler, tipo de inmueble, dormitorios, presupuesto y zona) y te ayudo a encontrar propiedades."
	case "/ayuda":
		text = "Puedo buscar inmuebles según tus criterios, recordar lo que charlamos y recomendarte propiedades. Comandos: /start (bienvenida), /ayuda (esta ayuda), /humano (hablar con un agente), /cancelar (dejar de recibir notificaciones)."
	case "/humano":
		if _, err := s.store.TransitionChat(ctx, session.ID, "Esperando Humano", ""); err != nil {
			s.log.Error("could not hand off chat from command", "error", err.Error(), "session_id", session.ID)
		}
		text = "Te derivo con un agente humano. Te respondemos en breve."
	case "/cancelar":
		if err := s.store.SetNotificationConsent(ctx, clientID, false); err != nil {
			s.log.Error("could not revoke notification consent", "error", err.Error(), "client_id", clientID)
		}
		text = "Listo: desactivé las notificaciones. Si querés las reactivamos cuando quieras."
	}
	if text == "" {
		return
	}
	s.sendIAMessage(ctx, provider, session.ID, msg.ExternalID, text, randomID(), chatMetadata(provider, msg))
}

// adelaiCommand normaliza un comando del bot: recorta espacios, pasa a
// minúsculas y descarta el sufijo @NombreBot. Devuelve "" para texto normal.
func adelaiCommand(text string) string {
	command := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(command, "/") {
		if at := strings.IndexByte(command, '@'); at >= 0 {
			command = command[:at]
		}
	}
	switch command {
	case "/start", "/ayuda", "/humano", "/cancelar":
		return command
	default:
		return ""
	}
}

// splitDisplayName splits a full name so the last whitespace token is the last
// name and everything before it is the first name. The fallback is
// "Cliente", "Telegram", and a single token becomes token, "Telegram".
func splitDisplayName(name string) (string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "Cliente", "Telegram"
	}
	parts := strings.Fields(name)
	if len(parts) == 1 {
		return parts[0], "Telegram"
	}
	return strings.Join(parts[:len(parts)-1], " "), parts[len(parts)-1]
}
