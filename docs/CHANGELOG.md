# Registro de cambios

## 2026-11-29 — AdelAI sobre Telegram con Gemini

- **Configuración nueva** (ninguna variable obligatoria): `AI_PROVIDER` (default
  `echo`), `GEMINI_API_KEY`, `AI_MODEL` (default `gemini-2.5-flash`),
  `AI_TIMEOUT_SECONDS` (default `10`) y `AI_MAX_HISTORY` (default `12`) en
  `.env.example` y `render.yaml`. Con `AI_PROVIDER=gemini` sin key,
  `config.Load()` no falla: el responder hará fallback a `echo` y logueará el
  aviso.
- **Esquema**: `database/migrations/003_telegram_canal.sql` agrega `'Telegram'`
  a `canal_origen_enum` (ejecutar suelto); `database/setup.sql` ya lo incluye
  para instalaciones nuevas. `database/seed.sql` queda intacto: su fila demo con
  `canal_origen = 'WhatsApp'` es histórica.
- **ADR-0002**: Gemini con function calling, criterios conversacionales en el
  `metadata` del último mensaje `ia`, siembra desde la preferencia más reciente,
  confirmación anclada por `messageId` con TTL de 2 minutos y ranking en Go con
  tie-break por ID.
- **Pipeline**: búsqueda de propiedades + guardado/actualización de preferencias
  + handoff humano (`buscar_propiedades`, `guardar_preferencias`,
  `actualizar_criterios`, `solicitar_humano`). La LLM nunca ejecuta SQL. El
  webhook valida el secret y siempre responde 200; los errores internos se
  loguean.
- **Script**: `scripts/telegram-webhook.sh` gestiona `set`/`delete`/`info` del
  webhook sin escribir secretos en el archivo.
- **Alcance**: el responder y la integración con la LLM se implementan en las
  unidades 2 y 3; esta entrada cubre configuración, esquema, documentación y el
  script de despliegue del webhook.

## 2026-11-15 — Cambio de requerimiento: Telegram reemplaza a WhatsApp como canal del chatbot

**Decisión:** ADR-0001 (`docs/adr/ADR-0001-telegram-como-canal-del-chatbot.md`).

**Motivo:** bloqueo de verificación (2FA) de la cuenta de Meta requerida por la
WhatsApp Business Cloud API, sumado a costes por conversación, plantillas
preaprobadas y ventana de 24 horas. Se adopta Telegram Bot API como canal oficial
de AdelAI, apoyado en la abstracción `ChatProvider` existente.

**Documentos actualizados:**

- `docs/project/project_idea.md`
- `docs/project/objetivos.txt`
- `docs/project/idea_del_proyecto.txt`
- `docs/api/api_documentation.md`
- `docs/database/DATABASE.md`
- `README.md`
- `AGENTS.md`

**Configuración afectada:**

- Nuevas: `TELEGRAM_TOKEN`, `TELEGRAM_WEBHOOK_SECRET`.
- Legada (sin uso en producción): `WHATSAPP_APP_SECRET`, `SERVICE_TOKEN`
  (como `hub.verify_token` del webhook de WhatsApp).

**Pendiente (fuera de este cambio):**

- Migración SQL para agregar `'Telegram'` a `canal_origen_enum`
  (`database/seed.sql` se mantiene sin cambios por decisión).
- Retiro definitivo del código de WhatsApp (`internal/httpapi/whatsapp.go`).
- Actualización de menciones de WhatsApp en el repositorio frontend.
