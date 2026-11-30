#!/usr/bin/env bash

set -euo pipefail

usage() {
	cat <<'EOF'
Uso: scripts/telegram-webhook.sh [set|delete|info]

Gestiona el webhook de AdelAI en Telegram Bot API. Sin argumentos ejecuta "info".

Variables de entorno requeridas:
  TELEGRAM_TOKEN           Token del bot (nunca se imprime).
  TELEGRAM_WEBHOOK_SECRET  Secreto enviado como secret_token y validado en la cabecera.
  WEBHOOK_URL              URL pública, normalmente .../api/v1/webhooks/telegram.

Ejemplo:
  TELEGRAM_TOKEN=... TELEGRAM_WEBHOOK_SECRET=... \
    WEBHOOK_URL=https://mi-host/api/v1/webhooks/telegram \
    scripts/telegram-webhook.sh set
EOF
}

subcommand="${1:-info}"
case "${subcommand}" in
	set | delete | info) ;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "Error: subcomando desconocido '${subcommand}'. Use set, delete o info." >&2
		usage >&2
		exit 1
		;;
esac

if [[ $# -gt 1 ]]; then
	echo "Error: demasiados argumentos. Use set, delete o info." >&2
	exit 1
fi

required=(TELEGRAM_TOKEN)
if [[ "${subcommand}" == "set" ]]; then
	required+=(TELEGRAM_WEBHOOK_SECRET WEBHOOK_URL)
fi
for name in "${required[@]}"; do
	if [[ -z "${!name:-}" ]]; then
		echo "Error: falta la variable de entorno ${name}." >&2
		echo "Consulte 'scripts/telegram-webhook.sh --help' para ver los valores esperados." >&2
		exit 1
	fi
done

api="https://api.telegram.org/bot${TELEGRAM_TOKEN}"

# Nunca imprime secretos: los reemplaza en cualquier salida antes de mostrarla.
redact() {
	local output="$1"
	output="${output//"${TELEGRAM_TOKEN}"/<redacted>}"
	if [[ -n "${TELEGRAM_WEBHOOK_SECRET:-}" ]]; then
		output="${output//"${TELEGRAM_WEBHOOK_SECRET}"/<redacted>}"
	fi
	printf '%s' "${output}"
}

request() {
	local endpoint="$1"
	shift
	local response
	if ! response="$(curl -fsS "${api}/${endpoint}" "$@" 2>&1)"; then
		printf 'Error: Telegram Bot API rechazó %s: %s\n' \
			"${endpoint}" "$(redact "${response}")" >&2
		exit 1
	fi
	redact "${response}"
	printf '\n'
}

case "${subcommand}" in
	set)
		echo "Registrando webhook en Telegram..." >&2
		request setWebhook -d "url=${WEBHOOK_URL}" -d "secret_token=${TELEGRAM_WEBHOOK_SECRET}"
		;;
	delete)
		echo "Eliminando webhook de Telegram..." >&2
		request deleteWebhook
		;;
	info)
		request getWebhookInfo
		;;
esac
