# --- этап 1: сборка ---
FROM golang:1.27-alpine AS build
WORKDIR /src
# сначала зависимости: этот слой кэшируется и не пересобирается при правках кода
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/optima ./cmd/optima

# --- этап 2: запуск ---
FROM alpine:3.21
# отдельный пользователь без прав: приложение не должно работать от root
RUN adduser -D -u 10001 app
USER app
COPY --from=build /out/optima /usr/local/bin/optima
EXPOSE 8080
ENTRYPOINT ["optima"]
