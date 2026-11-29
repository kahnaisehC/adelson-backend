-- AdelAI por Telegram: el canal también puede originar consultas en el CRM.
-- Ejecutar suelto (no dentro de una transacción más amplia): en PostgreSQL un
-- valor nuevo de un ENUM no es utilizable en la misma transacción que lo crea.
ALTER TYPE canal_origen_enum ADD VALUE IF NOT EXISTS 'Telegram';
