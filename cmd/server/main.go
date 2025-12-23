package main

import (
	"log"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	"gorm.io/gorm"

	"github.com/bayuuat/warna-emas/go-service/internal/config"
	"github.com/bayuuat/warna-emas/go-service/internal/database"
	"github.com/bayuuat/warna-emas/go-service/internal/imports"
	"github.com/bayuuat/warna-emas/go-service/internal/query"
	"github.com/bayuuat/warna-emas/go-service/internal/health"
)

func mustLoadEnv() {
	// Load .env if present; ignore error if file not found
	_ = godotenv.Load()
}

func main() {
	mustLoadEnv()
	cfg := config.Load()

	db, err := database.NewPostgres(cfg)
	if err != nil {
		log.Fatalf("failed to initialize database: %v", err)
	}
	setupAndRunServer(db, cfg)
}

func setupAndRunServer(db *gorm.DB, cfg config.Config) {
	r := gin.Default()
	health.RegisterRoutes(r, db)
	imports.RegisterRoutes(r, db)
	query.RegisterRoutes(r, db)

	port := cfg.ServerPort
	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		port = "8080"
	}

	if err := r.Run(":" + port); err != nil {
		log.Fatalf("server error: %v", err)
	}
}


