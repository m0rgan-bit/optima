#!/usr/bin/env bash
# Поднимает PostgreSQL и MinIO и запускает приложение с настройками из .env
set -euo pipefail
cd "$(dirname "$0")/.."
docker compose up -d
set -a; source .env; set +a
go run ./cmd/optima
