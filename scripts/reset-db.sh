#!/usr/bin/env bash

# Reconstruye la base de datos local de desarrollo desde cero:
#   1. elimina el contenedor y el volumen (si existen),
#   2. crea un contenedor PostgreSQL con database/setup.sql (solo en el primer arranque),
#   3. aplica las migraciones incrementales en orden,
#   4. carga database/seed.sql (idempotente).
#
# DESTRUCTIVO: se pierden todos los datos locales. No afecta Neon ni Render.

set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONTAINER_NAME="${DB_CONTAINER_NAME:-adelson-postgres}"
VOLUME_NAME="${DB_VOLUME_NAME:-adelson-postgres-data}"
DB_USER="${POSTGRES_USER:-user}"
DB_NAME="${POSTGRES_DB:-adelson}"

if ! command -v podman >/dev/null 2>&1; then
	echo "Error: install Podman before running this script." >&2
	exit 1
fi

echo "WARNING: this deletes all local data in ${CONTAINER_NAME} / ${VOLUME_NAME}."

if podman container exists "${CONTAINER_NAME}" >/dev/null 2>&1; then
	echo "Removing container ${CONTAINER_NAME}..."
	podman rm -f "${CONTAINER_NAME}" >/dev/null
fi

if podman volume exists "${VOLUME_NAME}" >/dev/null 2>&1; then
	echo "Removing volume ${VOLUME_NAME}..."
	podman volume rm "${VOLUME_NAME}" >/dev/null
fi

echo "Creating a fresh database..."
"${ROOT_DIR}/scripts/setup-db.sh"

# setup-db.sh ya espera al servidor final (por TCP), pero verificamos el esquema
# antes de seguir para no aplicar migraciones sobre una base a medio inicializar.
echo "Waiting for the schema..."
for _ in {1..30}; do
	if podman exec "${CONTAINER_NAME}" \
		psql -U "${DB_USER}" -d "${DB_NAME}" -Atc \
		"SELECT to_regclass('public.consultas')" 2>/dev/null | grep -q 'consultas'; then
		break
	fi
	sleep 1
done

if ! podman exec "${CONTAINER_NAME}" \
	psql -U "${DB_USER}" -d "${DB_NAME}" -Atc \
	"SELECT to_regclass('public.consultas')" 2>/dev/null | grep -q 'consultas'; then
	echo "Error: database schema was not created. Check 'podman logs ${CONTAINER_NAME}'." >&2
	exit 1
fi

echo "Applying migrations..."
for migration in "${ROOT_DIR}"/database/migrations/*.sql; do
	[[ -f "${migration}" ]] || continue
	echo "  -> $(basename "${migration}")"
	podman exec -i "${CONTAINER_NAME}" \
		psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 \
		< "${migration}"
done

echo "Seeding sample data..."
"${ROOT_DIR}/scripts/seed-db.sh"
