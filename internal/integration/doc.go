// Package integration содержит сквозные тесты приложения с настоящими PostgreSQL и MinIO.
//
// Запуск (сервисы должны работать: docker compose up -d postgres minio):
//
//	go test -tags=integration -count=1 -v ./internal/integration/
//
// Без тега integration эти тесты не компилируются и не мешают обычному go test ./...
package integration
