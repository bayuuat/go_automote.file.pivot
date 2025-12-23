# Go Service (Gin + GORM + Postgres)

Service starter menggunakan Gin untuk HTTP server, GORM untuk ORM, dan Postgres sebagai database.

## Struktur
```
go-service/
  cmd/server/main.go
  internal/
    config/config.go
    database/database.go
    health/handler.go
  docker-compose.yml
  env.example
  go.mod
```

## Persiapan
1) Duplikasi `env.example` menjadi `.env` dan sesuaikan nilai:
```bash
cp env.example .env
```

2) Jalankan Postgres (opsional via Docker Compose):
```bash
docker compose up -d
```

3) Tambah dependensi (jalankan di folder `go-service`):
```bash
go get github.com/gin-gonic/gin gorm.io/gorm gorm.io/driver/postgres github.com/joho/godotenv
go mod tidy
```

## Menjalankan
```bash
go run ./cmd/server
```

Endpoints:
- GET `/health` — cek server
- GET `/db/health` — cek koneksi database


