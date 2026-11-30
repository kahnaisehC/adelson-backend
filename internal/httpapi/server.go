package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"adelson-backend/internal/adelai"
	"adelson-backend/internal/config"
	"adelson-backend/internal/geocoding"
	"adelson-backend/internal/storage"
	"adelson-backend/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

type Server struct {
	config         config.Config
	store          *store.Store
	log            *slog.Logger
	r2             *storage.R2
	limiter        *attemptLimiter
	accountLimiter *attemptLimiter
	geocoder       addressGeocoder
	responder      adelai.ChatResponder
}

type contextKey string

const requestIDKey contextKey = "requestID"

type claims struct {
	Role      string `json:"role"`
	TokenType string `json:"tokenType"`
	jwt.RegisteredClaims
}

func New(cfg config.Config, db *store.Store, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if db == nil {
		db = &store.Store{}
	}
	r2, err := storage.NewR2(cfg)
	if err != nil {
		logger.Error("configure r2", "error", err)
	}
	responder := adelai.NewResponder(cfg, db, logger)
	s := &Server{
		config:         cfg,
		store:          db,
		log:            logger,
		r2:             r2,
		limiter:        newAttemptLimiter(5, 15*time.Minute),
		accountLimiter: newAttemptLimiter(10, 15*time.Minute),
		geocoder:       geocoding.New(cfg.GeocoderContact, cfg.GeocoderTimeout),
		responder:      responder,
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.HandleFunc("POST /api/v1/auth/refresh", s.refresh)
	mux.HandleFunc("POST /api/v1/auth/logout", s.logout)
	mux.HandleFunc("GET /api/v1/auth/me", s.me)
	mux.HandleFunc("GET /api/v1/usuarios", s.users)
	mux.HandleFunc("POST /api/v1/usuarios", s.users)
	mux.HandleFunc("GET /api/v1/usuarios/agentes", s.agents)
	mux.HandleFunc("GET /api/v1/usuarios/{usuarioId}", s.user)
	mux.HandleFunc("PATCH /api/v1/usuarios/{usuarioId}", s.user)
	mux.HandleFunc("DELETE /api/v1/usuarios/{usuarioId}", s.notImplemented)

	mux.HandleFunc("GET /api/v1/inmuebles", s.properties)
	mux.HandleFunc("POST /api/v1/inmuebles", s.properties)
	mux.HandleFunc("GET /api/v1/inmuebles/{inmuebleId}", s.property)
	mux.HandleFunc("PATCH /api/v1/inmuebles/{inmuebleId}", s.property)
	mux.HandleFunc("DELETE /api/v1/inmuebles/{inmuebleId}", s.property)
	mux.HandleFunc("POST /api/v1/inmuebles/{inmuebleId}/restaurar", s.restoreProperty)
	mux.HandleFunc("GET /api/v1/inmuebles/{inmuebleId}/imagenes", s.images)
	mux.HandleFunc("POST /api/v1/inmuebles/{inmuebleId}/imagenes", s.images)
	mux.HandleFunc("PATCH /api/v1/inmuebles/{inmuebleId}/imagenes/{imagenId}", s.image)
	mux.HandleFunc("DELETE /api/v1/inmuebles/{inmuebleId}/imagenes/{imagenId}", s.image)
	mux.HandleFunc("POST /api/v1/inmuebles/{inmuebleId}/consultas", s.publicInquiry)
	mux.HandleFunc("POST /api/v1/contacto", s.publicContact)

	mux.HandleFunc("GET /api/v1/clientes", s.clients)
	mux.HandleFunc("POST /api/v1/clientes", s.clients)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}", s.client)
	mux.HandleFunc("PATCH /api/v1/clientes/{clienteId}", s.client)
	mux.HandleFunc("DELETE /api/v1/clientes/{clienteId}", s.client)
	mux.HandleFunc("PATCH /api/v1/clientes/{clienteId}/consentimiento", s.consent)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}/telefonos", s.phones)
	mux.HandleFunc("POST /api/v1/clientes/{clienteId}/telefonos", s.phones)
	mux.HandleFunc("DELETE /api/v1/clientes/{clienteId}/telefonos/{telefonoId}", s.phone)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}/preferencias", s.preferences)
	mux.HandleFunc("POST /api/v1/clientes/{clienteId}/preferencias", s.preferences)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}/preferencias/{preferenciaId}", s.notImplemented)
	mux.HandleFunc("PATCH /api/v1/clientes/{clienteId}/preferencias/{preferenciaId}", s.notImplemented)
	mux.HandleFunc("DELETE /api/v1/clientes/{clienteId}/preferencias/{preferenciaId}", s.notImplemented)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}/recomendaciones", s.notImplemented)
	mux.HandleFunc("GET /api/v1/clientes/{clienteId}/contratos", s.notImplemented)
	mux.HandleFunc("POST /api/v1/clientes/{clienteId}/contratos", s.notImplemented)

	mux.HandleFunc("GET /api/v1/consultas", s.inquiries)
	mux.HandleFunc("POST /api/v1/consultas", s.inquiries)
	mux.HandleFunc("GET /api/v1/consultas/{consultaId}", s.inquiry)
	mux.HandleFunc("PATCH /api/v1/consultas/{consultaId}", s.updateInquiry)
	mux.HandleFunc("GET /api/v1/dashboard", s.dashboard)
	mux.HandleFunc("POST /api/v1/uploads/presign", s.presignUpload)
	mux.HandleFunc("POST /api/v1/ubicacion/geocodificar", s.geocode)

	mux.HandleFunc("GET /api/v1/sesiones-chat", s.sessions)
	mux.HandleFunc("POST /api/v1/sesiones-chat", s.sessions)
	mux.HandleFunc("GET /api/v1/sesiones-chat/{sesionId}", s.session)
	mux.HandleFunc("POST /api/v1/sesiones-chat/{sesionId}/mensajes", s.message)
	mux.HandleFunc("POST /api/v1/sesiones-chat/{sesionId}/handoff", s.handoff)
	mux.HandleFunc("POST /api/v1/sesiones-chat/{sesionId}/tomar-control", s.takeControl)
	mux.HandleFunc("POST /api/v1/sesiones-chat/{sesionId}/reanudar-ia", s.resumeAI)
	mux.HandleFunc("POST /api/v1/sesiones-chat/{sesionId}/cerrar", s.closeSession)

	mux.HandleFunc("GET /api/v1/webhooks/whatsapp", s.whatsappVerify)
	mux.HandleFunc("POST /api/v1/webhooks/whatsapp", s.whatsappWebhook)
	mux.HandleFunc("POST /api/v1/webhooks/telegram", s.telegramWebhook)
	mux.HandleFunc("POST /api/v1/interno/jobs/matching", s.notImplemented)
	mux.HandleFunc("GET /api/v1/auditoria", s.notImplemented)
	mux.HandleFunc("GET /api/v1/seguimientos", s.notImplemented)

	return requestIDMiddleware(recoveryMiddleware(loggingMiddleware(mux, logger)))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeData(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "La base de datos no está disponible.", nil)
		return
	}
	writeData(w, r, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) users(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if _, ok := s.require(w, r, "Administrador"); !ok {
			return
		}
		var input userRequest
		if !decodeJSON(w, r, &input) {
			return
		}
		if err := input.validate(); err != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "No se pudo proteger la contraseña.", nil)
			return
		}
		user, err := s.store.CreateUser(r.Context(), store.UserInput{FirstName: input.FirstName, LastName: input.LastName, DNI: input.DNI, Email: input.Email, Hash: string(hash), Role: input.Role})
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusCreated, user)
		return
	}
	if _, ok := s.require(w, r, "Administrador"); !ok {
		return
	}
	page, pageSize := pageParams(r)
	users, total, err := s.store.ListUsers(r.Context(), page, pageSize)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writePaginated(w, r, users, page, pageSize, total)
}

func (s *Server) user(w http.ResponseWriter, r *http.Request) {
	current, ok := s.require(w, r, "Administrador", "Agente")
	if !ok {
		return
	}
	id := r.PathValue("usuarioId")
	if current.Role != "Administrador" && current.Subject != id {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "No puede acceder a este usuario.", nil)
		return
	}
	switch r.Method {
	case http.MethodGet:
		user, err := s.store.GetUser(r.Context(), id)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, user)
	case http.MethodPatch:
		target, err := s.store.GetUser(r.Context(), id)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		var fields map[string]interface{}
		if !decodeJSON(w, r, &fields) {
			return
		}
		password := ""
		if raw, exists := fields["contrasena"]; exists {
			value, ok := raw.(string)
			if !ok || len(strings.TrimSpace(value)) < 8 {
				writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "contrasena debe tener al menos 8 caracteres.", nil)
				return
			}
			password = value
			delete(fields, "contrasena")
		}
		if current.Role != "Administrador" {
			for _, field := range []string{"rol", "estadoOperativo", "correoElectronico"} {
				delete(fields, field)
			}
		} else {
			if raw, exists := fields["rol"]; exists {
				role, ok := raw.(string)
				if !ok || (role != "Agente" && role != "Administrador") {
					writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "rol debe ser Agente o Administrador.", nil)
					return
				}
			}
			if raw, exists := fields["estadoOperativo"]; exists {
				status, ok := raw.(string)
				if !ok || (status != "Activo" && status != "Inactivo" && status != "Suspendido") {
					writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "estadoOperativo no es válido.", nil)
					return
				}
			}
			nextRole, _ := fields["rol"].(string)
			nextStatus, _ := fields["estadoOperativo"].(string)
			losingAdmin := target.Role == "Administrador" && ((nextRole != "" && nextRole != "Administrador") || (nextStatus != "" && nextStatus != "Activo"))
			if losingAdmin {
				admins, err := s.store.CountActiveAdmins(r.Context())
				if err != nil {
					s.databaseError(w, r, err)
					return
				}
				if admins <= 1 {
					writeError(w, r, http.StatusConflict, "LAST_ADMIN", "No se puede desactivar al último administrador activo.", nil)
					return
				}
			}
		}
		if id == current.Subject {
			if raw, exists := fields["estadoOperativo"]; exists && raw != "Activo" {
				writeError(w, r, http.StatusConflict, "SELF_DEACTIVATION", "No puede desactivar su propia cuenta.", nil)
				return
			}
		}
		user, err := s.store.UpdateUser(r.Context(), id, fields)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		if password != "" {
			hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "No se pudo proteger la contraseña.", nil)
				return
			}
			if err := s.store.UpdatePassword(r.Context(), id, string(hash)); err != nil {
				s.databaseError(w, r, err)
				return
			}
			_ = s.store.RevokeUserSessions(r.Context(), id)
		}
		if _, changedRole := fields["rol"]; changedRole {
			_ = s.store.RevokeUserSessions(r.Context(), id)
		}
		if _, changedStatus := fields["estadoOperativo"]; changedStatus {
			_ = s.store.RevokeUserSessions(r.Context(), id)
		}
		writeData(w, r, http.StatusOK, user)
	}
}

func (s *Server) properties(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		current, ok := s.require(w, r, "Agente", "Administrador")
		if !ok {
			return
		}
		var input propertyRequest
		if !decodeJSON(w, r, &input) {
			return
		}
		if err := input.validate(); err != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		if current.Role == "Agente" {
			input.AgentID = current.Subject
		} else if input.AgentID == "" {
			input.AgentID = current.Subject
		}
		property, err := s.store.CreateProperty(r.Context(), input.toStore())
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusCreated, property)
		return
	}

	filter, err := propertyFilter(r)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	current, authenticated := s.requireActive(w, r)
	if !authenticated {
		filter.Status = "Disponible"
		filter.IncludeDeleted = false
	} else if current.Role == "Agente" {
		filter.AgentID = current.Subject
		filter.IncludeDeleted = false
	}
	properties, total, err := s.store.ListProperties(r.Context(), filter)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writePaginated(w, r, properties, filter.Page, filter.PageSize, total)
}

func (s *Server) property(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("inmuebleId")
	if !validID(id) {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "El inmueble no existe.", nil)
		return
	}
	switch r.Method {
	case http.MethodGet:
		_, authenticated := s.requireActive(w, r)
		property, err := s.store.GetProperty(r.Context(), id, authenticated)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, property)
	case http.MethodPatch:
		current, ok := s.require(w, r, "Agente", "Administrador")
		if !ok {
			return
		}
		if !s.mayManageProperty(w, r, current, id) {
			return
		}
		var fields map[string]interface{}
		if !decodeJSON(w, r, &fields) {
			return
		}
		if current.Role == "Agente" {
			delete(fields, "agenteId")
		}
		property, err := s.store.UpdateProperty(r.Context(), id, fields)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, property)
	case http.MethodDelete:
		current, ok := s.require(w, r, "Agente", "Administrador")
		if !ok {
			return
		}
		if !s.mayManageProperty(w, r, current, id) {
			return
		}
		if err := s.store.DeleteProperty(r.Context(), id); err != nil {
			s.databaseError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) images(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("inmuebleId")
	if r.Method == http.MethodGet {
		images, err := s.store.ListImages(r.Context(), id)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, images)
		return
	}
	current, ok := s.require(w, r, "Agente", "Administrador")
	if !ok || !s.mayManageProperty(w, r, current, id) {
		return
	}
	var input struct {
		URL        string `json:"urlArchivo"`
		StorageKey string `json:"storageKey"`
		Order      int    `json:"ordenVisualizacion"`
		Cover      bool   `json:"esPortada"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if input.URL == "" && input.StorageKey == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "urlArchivo o storageKey es obligatorio.", nil)
		return
	}
	if input.URL != "" && !strings.HasPrefix(input.URL, "https://") {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "urlArchivo debe ser una URL https.", nil)
		return
	}
	var key *string
	if input.StorageKey != "" {
		if !s.r2.Enabled() {
			writeError(w, r, http.StatusServiceUnavailable, "R2_UNAVAILABLE", "La configuración de imágenes no está disponible.", nil)
			return
		}
		if !strings.HasPrefix(input.StorageKey, "inmuebles/"+id+"/") {
			writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "storageKey no corresponde al inmueble.", nil)
			return
		}
		input.URL = s.r2.PublicURL(input.StorageKey)
		key = &input.StorageKey
	}
	image, err := s.store.AddImage(r.Context(), id, store.Image{FileURL: input.URL, StorageKey: key, DisplayOrder: input.Order, IsCover: input.Cover})
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusCreated, image)
}

func (s *Server) clients(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
			return
		}
		var input clientRequest
		if !decodeJSON(w, r, &input) {
			return
		}
		if err := input.validate(); err != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
			return
		}
		hash, err := hashPassword(input.Password)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "No se pudo proteger la contraseña.", nil)
			return
		}
		client, err := s.store.CreateClient(r.Context(), store.ClientInput{FirstName: input.FirstName, LastName: input.LastName, DNI: input.DNI, Email: input.Email, PasswordHash: hash, ConsentNotifications: input.ConsentNotifications, PrimaryClientType: input.PrimaryClientType})
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		for _, phone := range input.Phones {
			if _, err := s.store.CreatePhone(r.Context(), client.ID, phone.Number, phone.Primary); err != nil {
				s.databaseError(w, r, err)
				return
			}
		}
		writeData(w, r, http.StatusCreated, client)
		return
	}
	if _, ok := s.require(w, r, "Agente", "Administrador"); !ok {
		return
	}
	page, pageSize := pageParams(r)
	clients, total, err := s.store.ListClients(r.Context(), page, pageSize)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writePaginated(w, r, clients, page, pageSize, total)
}

func (s *Server) client(w http.ResponseWriter, r *http.Request) {
	current, ok := s.require(w, r, "Agente", "Administrador", "Servicio")
	if !ok {
		return
	}
	id := r.PathValue("clienteId")
	switch r.Method {
	case http.MethodGet:
		client, err := s.store.GetClient(r.Context(), id)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, client)
	case http.MethodPatch:
		var fields map[string]interface{}
		if !decodeJSON(w, r, &fields) {
			return
		}
		client, err := s.store.UpdateClient(r.Context(), id, fields)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, client)
	case http.MethodDelete:
		if current.Role != "Administrador" {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "Solo un administrador puede eliminar clientes.", nil)
			return
		}
		_, err := s.store.UpdateClient(r.Context(), id, map[string]interface{}{"estadoLead": "Inactivo"})
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		if _, err := s.store.DB.ExecContext(r.Context(), `UPDATE personas SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP WHERE id = $1`, id); err != nil {
			s.databaseError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) consent(w http.ResponseWriter, r *http.Request) {
	_, ok := s.require(w, r, "Agente", "Administrador", "Servicio")
	if !ok {
		return
	}
	id := r.PathValue("clienteId")
	var input struct {
		Consent *bool `json:"consentimientoNotificaciones"`
	}
	if !decodeJSON(w, r, &input) || input.Consent == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "consentimientoNotificaciones es obligatorio.", nil)
		return
	}
	client, err := s.store.UpdateClient(r.Context(), id, map[string]interface{}{"consentimientoNotificaciones": *input.Consent})
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusOK, client)
}

func (s *Server) phones(w http.ResponseWriter, r *http.Request) {
	_, ok := s.require(w, r, "Agente", "Administrador", "Servicio")
	if !ok {
		return
	}
	clientID := r.PathValue("clienteId")
	if r.Method == http.MethodGet {
		phones, err := s.store.ListPhones(r.Context(), clientID)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, phones)
		return
	}
	var input struct {
		Number  string `json:"numero"`
		Primary bool   `json:"esPrincipal"`
	}
	if !decodeJSON(w, r, &input) || input.Number == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "numero es obligatorio.", nil)
		return
	}
	phone, err := s.store.CreatePhone(r.Context(), clientID, input.Number, input.Primary)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusCreated, phone)
}

func (s *Server) phone(w http.ResponseWriter, r *http.Request) {
	_, ok := s.require(w, r, "Agente", "Administrador", "Servicio")
	if !ok {
		return
	}
	clientID := r.PathValue("clienteId")
	if err := s.store.DeletePhone(r.Context(), clientID, r.PathValue("telefonoId")); err != nil {
		s.databaseError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) preferences(w http.ResponseWriter, r *http.Request) {
	_, ok := s.require(w, r, "Agente", "Administrador", "Servicio")
	if !ok {
		return
	}
	clientID := r.PathValue("clienteId")
	if r.Method == http.MethodGet {
		preferences, err := s.store.ListPreferences(r.Context(), clientID)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusOK, preferences)
		return
	}
	var input preferenceRequest
	if !decodeJSON(w, r, &input) {
		return
	}
	if err := input.validate(); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	preference, err := s.store.CreatePreference(r.Context(), clientID, input.toStore())
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusCreated, preference)
}

func (s *Server) inquiries(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
			return
		}
		var input struct {
			ClientID   string  `json:"clienteId"`
			PropertyID string  `json:"inmuebleId"`
			Channel    string  `json:"canalOrigen"`
			Notes      *string `json:"notasInternas"`
		}
		if !decodeJSON(w, r, &input) || !validID(input.ClientID) || !validID(input.PropertyID) || input.Channel == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "clienteId, inmuebleId y canalOrigen son obligatorios.", nil)
			return
		}
		inquiry, err := s.store.CreateInquiry(r.Context(), input.ClientID, &input.PropertyID, input.Channel, input.Notes)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		writeData(w, r, http.StatusCreated, inquiry)
		return
	}
	current, ok := s.require(w, r, "Agente", "Administrador")
	if !ok {
		return
	}
	page, pageSize := pageParams(r)
	filter := store.InquiryFilter{
		Status: r.URL.Query().Get("estado"), Channel: r.URL.Query().Get("canal"),
		AgentID: r.URL.Query().Get("agenteId"), Query: r.URL.Query().Get("q"),
		Page: page, PageSize: pageSize,
	}
	restrict := ""
	if current.Role == "Agente" {
		restrict = current.Subject
	}
	inquiries, total, err := s.store.ListInquiryDetails(r.Context(), filter, restrict)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writePaginated(w, r, inquiries, page, pageSize, total)
}

type publicInquiryRequest struct {
	FirstName  string  `json:"nombre"`
	LastName   string  `json:"apellido"`
	DNI        string  `json:"dni"`
	Email      string  `json:"correoElectronico"`
	Phone      string  `json:"numeroTelefono"`
	Message    string  `json:"mensaje"`
	PropertyID *string `json:"inmuebleId"`
}

func (s *Server) publicInquiry(w http.ResponseWriter, r *http.Request) {
	var input publicInquiryRequest
	if !decodeJSON(w, r, &input) {
		return
	}
	propertyID := r.PathValue("inmuebleId")
	input.PropertyID = &propertyID
	s.createPublicInquiry(w, r, input)
}

func (s *Server) publicContact(w http.ResponseWriter, r *http.Request) {
	var input publicInquiryRequest
	if !decodeJSON(w, r, &input) {
		return
	}
	s.createPublicInquiry(w, r, input)
}

func (s *Server) createPublicInquiry(w http.ResponseWriter, r *http.Request, input publicInquiryRequest) {
	if input.FirstName == "" || input.LastName == "" || input.Email == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "nombre, apellido y correoElectronico son obligatorios.", nil)
		return
	}

	if input.PropertyID != nil && *input.PropertyID != "" {
		if !validID(*input.PropertyID) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "El inmueble no existe.", nil)
			return
		}
		property, err := s.store.GetProperty(r.Context(), *input.PropertyID, false)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "El inmueble no existe.", nil)
			return
		}
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		if property.Status == "Oculto" {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "El inmueble no existe.", nil)
			return
		}
	} else {
		input.PropertyID = nil
	}

	dni := strings.TrimSpace(input.DNI)
	if dni == "" {
		dni = generatedDNI()
	}

	client, err := s.store.GetClientByEmail(r.Context(), input.Email)
	if errors.Is(err, store.ErrNotFound) {
		hash, hashErr := hashPassword("")
		if hashErr != nil {
			writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "No se pudo registrar el cliente.", nil)
			return
		}
		client, err = s.store.CreateClient(r.Context(), store.ClientInput{FirstName: input.FirstName, LastName: input.LastName, DNI: dni, Email: input.Email, PasswordHash: hash})
	}
	if err != nil {
		s.databaseError(w, r, err)
		return
	}

	if input.Phone != "" {
		phones, err := s.store.ListPhones(r.Context(), client.ID)
		if err != nil {
			s.databaseError(w, r, err)
			return
		}
		exists := false
		for _, phone := range phones {
			if phone.Number == input.Phone {
				exists = true
				break
			}
		}
		if !exists {
			if _, err := s.store.CreatePhone(r.Context(), client.ID, input.Phone, true); err != nil {
				s.databaseError(w, r, err)
				return
			}
		}
	}

	var notes *string
	if input.Message != "" {
		notes = &input.Message
	}
	inquiry, err := s.store.CreateInquiry(r.Context(), client.ID, input.PropertyID, "Portal Web", notes)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusCreated, inquiry)
}

func (s *Server) updateInquiry(w http.ResponseWriter, r *http.Request) {
	current, ok := s.require(w, r, "Agente", "Administrador")
	if !ok {
		return
	}
	id := r.PathValue("consultaId")
	existing, err := s.store.GetInquiryDetail(r.Context(), id)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	if current.Role == "Agente" && (existing.AssignedAgent == nil || *existing.AssignedAgent != current.Subject) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "La consulta no está asignada a su cartera.", nil)
		return
	}
	var input struct {
		Status  *string `json:"estadoSeguimiento"`
		Notes   *string `json:"notasInternas"`
		AgentID *string `json:"agenteAsignadoId"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if err := validateInquiryStatus(input.Status); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error(), nil)
		return
	}
	var agentID *string
	if input.AgentID != nil {
		if current.Role != "Administrador" {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "Solo un administrador puede reasignar consultas.", nil)
			return
		}
		if *input.AgentID != "" {
			agent, err := s.store.GetUser(r.Context(), *input.AgentID)
			if err != nil || agent.Operational != "Activo" || (agent.Role != "Agente" && agent.Role != "Administrador") {
				writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "agenteAsignadoId no es válido.", nil)
				return
			}
		}
		agentID = input.AgentID
	}
	inquiry, err := s.store.AssignInquiry(r.Context(), id, agentID, input.Status, normalizeText(input.Notes))
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusOK, inquiry)
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeError(w, r, http.StatusNotImplemented, "NOT_IMPLEMENTED", "La lista paginada de sesiones aún no está implementada.", nil)
		return
	}
	if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
		return
	}
	var input struct {
		ClientID string `json:"clienteId"`
	}
	if !decodeJSON(w, r, &input) || !validID(input.ClientID) {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "clienteId es obligatorio.", nil)
		return
	}
	session, err := s.store.CreateChatSession(r.Context(), input.ClientID)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusCreated, session)
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
		return
	}
	session, err := s.store.GetChatSession(r.Context(), r.PathValue("sesionId"))
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusOK, session)
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
		return
	}
	var message map[string]interface{}
	if !decodeJSON(w, r, &message) {
		return
	}
	if _, ok := message["contenido"].(string); !ok {
		writeError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "contenido es obligatorio.", nil)
		return
	}
	if _, ok := message["fechaHora"]; !ok {
		message["fechaHora"] = time.Now().UTC().Format(time.RFC3339)
	}
	if _, ok := message["id"]; !ok {
		message["id"] = randomID()
	}
	encoded, _ := json.Marshal(message)
	session, err := s.store.AppendMessage(r.Context(), r.PathValue("sesionId"), encoded)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusOK, session)
}

func (s *Server) handoff(w http.ResponseWriter, r *http.Request) {
	s.transition(w, r, "Esperando Humano", "")
}
func (s *Server) resumeAI(w http.ResponseWriter, r *http.Request) {
	s.transition(w, r, "Atendida por IA", "")
}
func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	s.transition(w, r, "Cerrada", "")
}
func (s *Server) takeControl(w http.ResponseWriter, r *http.Request) {
	current, ok := s.require(w, r, "Agente", "Administrador")
	if !ok {
		return
	}
	s.transitionWithAgent(w, r, "Atendida por Humano", current.Subject)
}
func (s *Server) transition(w http.ResponseWriter, r *http.Request, status, agent string) {
	if _, ok := s.require(w, r, "Agente", "Administrador", "Servicio"); !ok {
		return
	}
	s.transitionWithAgent(w, r, status, agent)
}
func (s *Server) transitionWithAgent(w http.ResponseWriter, r *http.Request, status, agent string) {
	session, err := s.store.TransitionChat(r.Context(), r.PathValue("sesionId"), status, agent)
	if err != nil {
		s.databaseError(w, r, err)
		return
	}
	writeData(w, r, http.StatusOK, session)
}

func (s *Server) whatsappVerify(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("hub.verify_token") != s.config.ServiceToken {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(r.URL.Query().Get("hub.challenge")))
}

func (s *Server) notImplemented(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusNotImplemented, "NOT_IMPLEMENTED", "Este endpoint requiere tablas o componentes que todavía no están implementados.", nil)
}

func (s *Server) requireIfWrite(w http.ResponseWriter, r *http.Request, roles ...string) (claims, bool) {
	if r.Method == http.MethodGet {
		return claims{}, true
	}
	return s.require(w, r, roles...)
}

func (s *Server) databaseError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "El recurso no existe.", nil)
		return
	}
	if strings.Contains(err.Error(), "database is not configured") {
		writeError(w, r, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "La base de datos no está disponible.", nil)
		return
	}
	s.log.Error("database operation failed", "error", err, "request_id", requestID(r))
	writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "No se pudo completar la operación.", nil)
}

type userRequest struct {
	FirstName string `json:"nombre"`
	LastName  string `json:"apellido"`
	DNI       string `json:"dni"`
	Email     string `json:"correoElectronico"`
	Password  string `json:"contrasena"`
	Role      string `json:"rol"`
}

func (u userRequest) validate() error {
	if u.FirstName == "" || u.LastName == "" || u.DNI == "" || u.Email == "" || u.Password == "" {
		return errors.New("nombre, apellido, dni, correoElectronico y contrasena son obligatorios")
	}
	if u.Role != "Agente" && u.Role != "Administrador" {
		return errors.New("rol debe ser Agente o Administrador")
	}
	return nil
}

type propertyRequest struct {
	AgentID         string                 `json:"agenteId"`
	Title           string                 `json:"titulo"`
	Description     *string                `json:"descripcion"`
	Operation       string                 `json:"tipoOperacion"`
	PropertyType    string                 `json:"tipoInmueble"`
	Status          string                 `json:"estado"`
	Price           float64                `json:"precio"`
	Currency        string                 `json:"moneda"`
	Expenses        *float64               `json:"montoExpensas"`
	Rooms           *int                   `json:"cantAmbientes"`
	Bedrooms        *int                   `json:"cantHabitaciones"`
	Bathrooms       *int                   `json:"cantBanos"`
	Garages         *int                   `json:"cantCocheras"`
	TotalArea       *float64               `json:"superficieTotal"`
	CoveredArea     *float64               `json:"superficieCubierta"`
	Street          *string                `json:"calle"`
	Number          *string                `json:"numero"`
	Neighborhood    *string                `json:"barrio"`
	City            *string                `json:"ciudad"`
	Latitude        *float64               `json:"latitud"`
	Longitude       *float64               `json:"longitud"`
	Characteristics map[string]interface{} `json:"caracteristicas"`
}

func (p propertyRequest) validate() error {
	if p.Title == "" || p.Operation == "" || p.PropertyType == "" || p.Currency == "" || p.Price <= 0 {
		return errors.New("titulo, tipoOperacion, tipoInmueble, precio y moneda son obligatorios y válidos")
	}
	return nil
}
func (p propertyRequest) toStore() store.PropertyInput {
	if p.Characteristics == nil {
		p.Characteristics = map[string]interface{}{}
	}
	if p.Status == "" {
		p.Status = "Disponible"
	}
	return store.PropertyInput{AgentID: p.AgentID, Title: p.Title, Description: p.Description, Operation: p.Operation, PropertyType: p.PropertyType, Status: p.Status, Price: p.Price, Currency: p.Currency, Expenses: p.Expenses, Rooms: p.Rooms, Bedrooms: p.Bedrooms, Bathrooms: p.Bathrooms, Garages: p.Garages, TotalArea: p.TotalArea, CoveredArea: p.CoveredArea, Street: p.Street, Number: p.Number, Neighborhood: p.Neighborhood, City: p.City, Latitude: p.Latitude, Longitude: p.Longitude, Characteristics: p.Characteristics}
}

type clientRequest struct {
	FirstName string `json:"nombre"`
	LastName  string `json:"apellido"`
	DNI       string `json:"dni"`
	Email     string `json:"correoElectronico"`
	Password  string `json:"contrasena"`
	Phones    []struct {
		Number  string `json:"numero"`
		Primary bool   `json:"esPrincipal"`
	} `json:"telefonos"`
	ConsentNotifications bool    `json:"consentimientoNotificaciones"`
	PrimaryClientType    *string `json:"tipoClientePrincipal"`
}

func (c clientRequest) validate() error {
	if c.FirstName == "" || c.LastName == "" || c.DNI == "" || c.Email == "" {
		return errors.New("nombre, apellido, dni y correoElectronico son obligatorios")
	}
	return nil
}

type preferenceRequest struct {
	MinPrice      *float64 `json:"rangoPrecioMin"`
	MaxPrice      *float64 `json:"rangoPrecioMax"`
	Currency      *string  `json:"moneda"`
	Operation     *string  `json:"tipoOperacion"`
	PropertyType  *string  `json:"tipoInmueble"`
	MinBedrooms   *int     `json:"cantidadDormitoriosMin"`
	PreferredArea *string  `json:"zonaPreferida"`
}

func (p preferenceRequest) validate() error {
	if p.MinPrice != nil && p.MaxPrice != nil && *p.MinPrice > *p.MaxPrice {
		return errors.New("rangoPrecioMin no puede superar rangoPrecioMax")
	}
	if (p.MinPrice != nil || p.MaxPrice != nil) && p.Currency == nil {
		return errors.New("moneda es obligatoria cuando se informa un rango de precio")
	}
	if p.MinBedrooms != nil && *p.MinBedrooms < 0 {
		return errors.New("cantidadDormitoriosMin no puede ser negativa")
	}
	if p.MinPrice == nil && p.MaxPrice == nil && p.Currency == nil && p.Operation == nil && p.PropertyType == nil && p.MinBedrooms == nil && p.PreferredArea == nil {
		return errors.New("debe informar al menos un criterio")
	}
	return nil
}
func (p preferenceRequest) toStore() store.PreferenceInput {
	return store.PreferenceInput{MinPrice: p.MinPrice, MaxPrice: p.MaxPrice, Currency: p.Currency, Operation: p.Operation, PropertyType: p.PropertyType, MinBedrooms: p.MinBedrooms, PreferredArea: p.PreferredArea}
}

var (
	propertyOperations  = []string{"Venta", "Alquiler", "Alquiler Temporario"}
	propertyTypes       = []string{"Casa", "Departamento", "Terreno", "Local Comercial", "Galpón", "Campo"}
	propertyStatuses    = []string{"Disponible", "Reservado", "Vendido", "Alquilado", "Oculto"}
	propertyCurrencies  = []string{"Pesos", "Dólares"}
	propertyEnumAliases = map[string]string{
		// Slugs usados por el sitio público (src/data/propiedades.js).
		"venta":               "Venta",
		"alquiler":            "Alquiler",
		"temporario":          "Alquiler Temporario",
		"alquiler-temporario": "Alquiler Temporario",
		"alquiler_temporario": "Alquiler Temporario",
		"casa":                "Casa",
		"departamento":        "Departamento",
		"terreno":             "Terreno",
		"local":               "Local Comercial",
		"local-comercial":     "Local Comercial",
		"galpon":              "Galpón",
		"campo":               "Campo",
		"dolares":             "Dólares",
		"usd":                 "Dólares",
		"peso":                "Pesos",
		"ars":                 "Pesos",
	}
)

// normalizeFilterEnum accepts canonical enum labels from the API contract plus
// the short slugs used by the public site. Unknown values are rejected here so
// PostgreSQL never sees an invalid enum literal (which used to return a 500).
func normalizeFilterEnum(param, value string, allowed []string) (string, error) {
	if value == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(value)
	if canonical, ok := propertyEnumAliases[strings.ToLower(trimmed)]; ok {
		return canonical, nil
	}
	for _, candidate := range allowed {
		if strings.EqualFold(candidate, trimmed) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s inválido: %s", param, value)
}

func propertyFilter(r *http.Request) (store.PropertyFilter, error) {
	q := r.URL.Query()
	operation, err := normalizeFilterEnum("tipoOperacion", q.Get("tipoOperacion"), propertyOperations)
	if err != nil {
		return store.PropertyFilter{}, err
	}
	propertyType, err := normalizeFilterEnum("tipoInmueble", q.Get("tipoInmueble"), propertyTypes)
	if err != nil {
		return store.PropertyFilter{}, err
	}
	status, err := normalizeFilterEnum("estado", q.Get("estado"), propertyStatuses)
	if err != nil {
		return store.PropertyFilter{}, err
	}
	currency, err := normalizeFilterEnum("moneda", q.Get("moneda"), propertyCurrencies)
	if err != nil {
		return store.PropertyFilter{}, err
	}
	f := store.PropertyFilter{Operation: operation, PropertyType: propertyType, Status: status, Currency: currency, City: q.Get("ciudad"), Neighborhood: q.Get("barrio"), Query: q.Get("q"), AgentID: q.Get("agenteId")}
	f.Page, f.PageSize = pageParams(r)
	f.IncludeDeleted = q.Get("incluirEliminados") == "true"
	f.MinPrice, err = optionalFloat(q.Get("precioMin"))
	if err != nil {
		return f, err
	}
	f.MaxPrice, err = optionalFloat(q.Get("precioMax"))
	if err != nil {
		return f, err
	}
	f.MinBedrooms, err = optionalInt(q.Get("cantHabitacionesMin"))
	if err != nil {
		return f, err
	}
	f.MinBathrooms, err = optionalInt(q.Get("cantBanosMin"))
	if err != nil {
		return f, err
	}
	f.MinTotalArea, err = optionalFloat(q.Get("superficieTotalMin"))
	if err != nil {
		return f, err
	}
	f.MaxTotalArea, err = optionalFloat(q.Get("superficieTotalMax"))
	return f, err
}
func pageParams(r *http.Request) (int, int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	return page, size
}
func optionalFloat(value string) (*float64, error) {
	if value == "" {
		return nil, nil
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return nil, fmt.Errorf("valor numérico inválido: %s", value)
	}
	return &parsed, nil
}
func optionalInt(value string) (*int, error) {
	if value == "" {
		return nil, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return nil, fmt.Errorf("valor entero inválido: %s", value)
	}
	return &parsed, nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target interface{}) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "El cuerpo JSON no es válido.", nil)
		return false
	}
	return true
}
func hashPassword(password string) (string, error) {
	if password == "" {
		password = randomID() + randomID()
	}
	result, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(result), err
}
func validID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if char != '-' {
				return false
			}
			continue
		}
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}
func randomID() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))[:32]
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex.EncodeToString(bytes[0:4]), hex.EncodeToString(bytes[4:6]), hex.EncodeToString(bytes[6:8]), hex.EncodeToString(bytes[8:10]), hex.EncodeToString(bytes[10:16]))
}

func generatedDNI() string {
	bytes := make([]byte, 8)
	if _, err := rand.Read(bytes); err != nil {
		return "WEB-" + hex.EncodeToString([]byte(time.Now().String()))[:16]
	}
	return "WEB-" + hex.EncodeToString(bytes)
}

func writeData(w http.ResponseWriter, r *http.Request, status int, data interface{}) {
	writeJSON(w, status, map[string]interface{}{"data": data, "meta": map[string]string{"requestId": requestID(r)}})
}
func writePaginated(w http.ResponseWriter, r *http.Request, data interface{}, page, pageSize, total int) {
	pages := 0
	if total > 0 {
		pages = (total + pageSize - 1) / pageSize
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"data": data, "meta": map[string]interface{}{"page": page, "pageSize": pageSize, "total": total, "totalPages": pages, "requestId": requestID(r)}})
}
func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details interface{}) {
	writeJSON(w, status, map[string]interface{}{"error": map[string]interface{}{"code": code, "message": message, "details": details, "requestId": requestID(r)}})
}
func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func requestID(r *http.Request) string {
	if id, ok := r.Context().Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validID(id) {
			id = randomID()
		}
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Ocurrió un error interno.", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
func loggingMiddleware(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		logger.Info("http request", "method", r.Method, "path", r.URL.Path, "duration", time.Since(started), "request_id", requestID(r))
	})
}
