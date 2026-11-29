# ADR-0002 — AdelAI con Gemini, criterios de conversación y ranking en Go

- **Estado:** Aceptado
- **Fecha:** 2026-11-29
- **Decisores:** arquitectura del backend y tutor empresarial (Adelson Servicios Inmobiliarios).
- **Relacionado:** ADR-0001 (Telegram como canal oficial del chatbot).

## Contexto

AdelAI responde por Telegram (`POST /api/v1/webhooks/telegram`) y necesita
entender criterios de búsqueda en lenguaje natural, proponer inmuebles, recordar
lo conversado dentro de una sesión y derivar a un humano cuando corresponda.
El esquema ya dispone de `preferencias_busquedas` (preferencia persistida del
cliente) y de `sesiones_chat.historial_mensajes` (JSONB con el historial), pero
no de un mecanismo para representar el estado *transitorio* de la conversación.

El webhook es síncrono en esta fase: la respuesta debe generarse dentro de la
misma solicitud, con latencia acotada. Todo el código de IA debe poder
sustituirse por un proveedor de eco para desarrollo y pruebas.

## Decisión

Usar **Gemini con function calling** a través de `google.golang.org/genai`
(dependencia que incorpora la unidad de implementación del responder), con modelo
configurable por `AI_MODEL` (por defecto `gemini-2.5-flash`) y proveedor
seleccionable por `AI_PROVIDER` (por defecto `echo`). Si `AI_PROVIDER=gemini`
pero falta `GEMINI_API_KEY`, `config.Load()` no falla: el responder aplica
fallback a `echo` y registra el aviso. `AI_TIMEOUT_SECONDS` (10 por defecto) y
`AI_MAX_HISTORY` (12 por defecto) limitan el trabajo por turno.

Las herramientas de fase 1 son:

| Tool | Función |
|---|---|
| `buscar_propiedades` | Busca inmuebles con los criterios vigentes en la conversación. |
| `guardar_preferencias` | Persiste criterios confirmados en `preferencias_busquedas`. |
| `actualizar_criterios` | Combina criterios nuevos con los vigentes sin sobrescribir la preferencia guardada. |
| `solicitar_humano` | Dispara el handoff a `Esperando Humano`. |

**La LLM nunca ejecuta SQL.** Solo emite el nombre de una tool declarada y sus
argumentos; Go valida el esquema y los scopes, y llama a los servicios de
dominio (autenticados como `Servicio`) que a su vez usan la capa `store`. No hay
SQL generado por el modelo ni nombres de método arbitrarios.

### Criterios conversacionales en `metadata`

Los criterios de la conversación se guardan en el `metadata` del **último
mensaje `ia`** de `sesiones_chat.historial_mensajes`, con los campos
`criterios`, `propiedadesRecomendadas` y `pendienteConfirmacion`.

Motivos para no agregar una columna dedicada:

- Es estado de diálogo, no dato maestro del cliente: caduca con la sesión y no
  debe consultarse ni reportarse como una preferencia del CRM.
- El historial ya es un agregado JSONB administrado por el servicio de chat; no
  hace falta una migración ni versionar un esquema relacional por cada campo
  inferido.
- Evita contendencia y duplicación: `preferencias_busquedas` sigue siendo la
  única fuente de verdad de lo que el cliente guardó efectivamente.

Al iniciar una sesión, los criterios se **siembran desde la preferencia guardada
más reciente**. Durante la charla, los criterios inferidos se combinan
(`merge`) con ese estado conversacional; **no sobrescriben** la fila de
`preferencias_busquedas`. Solo `guardar_preferencias`, tras la confirmación
explícita del cliente, escribe en la tabla.

### Confirmación en dos turnos

Si el asistente infiere criterios, propone un resumen y queda pendiente. La
confirmación del cliente se ancla al `messageId` del mensaje `ia` que propuso
los criterios y tiene un **TTL de 2 minutos**. Un "sí" tardío o referido a otro
mensaje no aplica cambios: se vuelve a preguntar. Esto evita ambigüedad sobre
qué versión de los criterios se está aceptando.

### Ranking en Go

**SQL filtra, Go ordena, Gemini redacta.** La consulta SQL reduce el conjunto a
inmuebles publicables y compatibles; Go aplica las reglas de puntaje y produce
un orden determinista; Gemini solo genera el texto de la respuesta. Así el modelo
no decide qué inmueble "es mejor" ni necesita ver toda la tabla, y el criterio
de ordenación queda auditable y testeable. El **tie-break por ID** (UUID) hace el
resultado estable y reproducible entre turnos y proveedores.

### Webhook síncrono y desacople

Generar la respuesta dentro del request encarece la latencia y aumenta el riesgo
de timeout de Telegram. Se mitiga con `sendChatAction(typing)`, el timeout corto
de `AI_TIMEOUT_SECONDS` y `AI_MAX_HISTORY`. Después de validar
`X-Telegram-Bot-Api-Secret-Token`, el webhook **siempre responde 200**; los
errores internos se loguean y, si corresponde, se informan al usuario por un
mensaje posterior. El pipeline depende de una abstracción `ChatResponder`, de
modo que la generación pueda moverse a una cola en el futuro sin cambiar la
ingesta ni la persistencia.

## Alternativas descartadas

| Alternativa | Motivo de descarte |
|---|---|
| Columna de criterios en `sesiones_chat` | Mezcla estado efímero con dato persistente y obliga a migrar el esquema. |
| Escribir cada inferencia en `preferencias_busquedas` | Sobrescribe la preferencia confirmada con hipótesis no validadas. |
| Que Gemini ejecute SQL o acepte nombres de métodos libres | Riesgo de inyección, pérdida de control de scopes y resultados no reproducibles. |
| Ranking realizado por el modelo | No determinista, costoso y difícil de auditar; el desempate depende del prompt. |
| Cola/worker asíncrono en esta fase | Más infraestructura y una respuesta inmediata sin contenido útil para el TFI. |
| Respuesta de texto libre sin function calling | No permite invocar tools de búsqueda/handoff de forma verificable. |

## Consecuencias

**Positivas**

- Flujo completo demostrable con un único webhook y una configuración mínima.
- La preferencia confirmada del cliente queda separada del estado conversacional.
- Orden de recomendaciones estable, auditable y fácil de testear en Go.
- `ChatResponder` permite migrar a procesamiento asíncrono sin reescribir el canal.

**Negativas**

- La latencia de Gemini queda dentro del request; la experiencia depende del timeout.
- El TTL de 2 minutos puede obligar a repetir la confirmación en charlas lentas.
- El `metadata` del historial crece con cada turno, por lo que se acota el historial enviado al modelo.

**Neutras**

- `GET /clientes/{clienteId}/recomendaciones` y
  `POST /interno/jobs/matching` permanecen `501 NOT_IMPLEMENTED`:
  las recomendaciones proactivas quedan fuera de esta fase.

## Referencias

- `internal/config/config.go` y `.env.example` / `render.yaml` (variables de IA).
- `docs/api/api_documentation.md` §9 y §10 (chat y herramientas controladas).
- `docs/adr/ADR-0001-telegram-como-canal-del-chatbot.md` (canal).
- `database/setup.sql` y `database/migrations/003_telegram_canal.sql` (enum del canal).
