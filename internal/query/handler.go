package query

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/bayuuat/warna-emas/go-service/internal/models"
)

var (
	selectOnlyRe = regexp.MustCompile(`(?is)^\s*select\b`)
	semicolonRe  = regexp.MustCompile(`;`)
)

type sqlRequest struct {
	SQL    string `json:"sql"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

func RegisterRoutes(r *gin.Engine, db *gorm.DB) {
	r.POST("/query/sql", func(c *gin.Context) {
		var req sqlRequest
		if err := c.BindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "payload tidak valid"})
			return
		}
		sqlText := strings.TrimSpace(req.SQL)
		if sqlText == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "sql kosong"})
			return
		}
		if !selectOnlyRe.MatchString(sqlText) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "hanya query SELECT yang diizinkan"})
			return
		}
		if semicolonRe.MatchString(sqlText) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tanda ; tidak diizinkan"})
			return
		}

		limit := clamp(req.Limit, 1, 1000)
		if limit > 100 {
			limit = 100 // hard cap sesuai kebutuhan UI
		}
		offset := max(req.Offset, 0)

		finalSQL := "SELECT * FROM (" + sqlText + ") AS q LIMIT $1 OFFSET $2"
		rows, err := db.Raw(finalSQL, limit, offset).Rows()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		defer rows.Close()

		cols, err := rows.Columns()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		results := make([]map[string]interface{}, 0, limit)
		for rows.Next() {
			dest := make([]interface{}, len(cols))
			destPtrs := make([]interface{}, len(cols))
			for i := range dest {
				destPtrs[i] = &dest[i]
			}
			if err := rows.Scan(destPtrs...); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			row := make(map[string]interface{}, len(cols))
			for i, col := range cols {
				val := dest[i]
				switch v := val.(type) {
				case []byte:
					// try decode json, else use string
					var any interface{}
					if json.Unmarshal(v, &any) == nil {
						row[col] = any
					} else {
						row[col] = string(v)
					}
				case sql.NullString:
					if v.Valid {
						row[col] = v.String
					} else {
						row[col] = nil
					}
				default:
					row[col] = v
				}
			}
			results = append(results, row)
		}
		if err := rows.Err(); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"columns": cols,
			"items":   results,
			"limit":   limit,
			"offset":  offset,
		})
	})

	queries := r.Group("/queries")
	{
		// Create
		queries.POST("", func(c *gin.Context) {
			var payload struct {
				Name string `json:"name"`
				SQL  string `json:"sql"`
			}
			if err := c.BindJSON(&payload); err != nil || strings.TrimSpace(payload.Name) == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "payload tidak valid"})
				return
			}
			sqlText := strings.TrimSpace(payload.SQL)
			if !selectOnlyRe.MatchString(sqlText) || semicolonRe.MatchString(sqlText) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "hanya SELECT tanpa ; yang diizinkan"})
				return
			}
			item := models.SavedQuery{Name: payload.Name, SQL: sqlText}
			if err := db.Create(&item).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusCreated, item)
		})

		// List
		queries.GET("", func(c *gin.Context) {
			limit := clamp(parseInt(c.Query("limit"), 50), 1, 500)
			offset := max(parseInt(c.Query("offset"), 0), 0)
			var total int64
			if err := db.Model(&models.SavedQuery{}).Count(&total).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			var items []models.SavedQuery
			if err := db.Order("updated_at DESC").Limit(limit).Offset(offset).Find(&items).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
		})

		// Get one
		queries.GET("/:id", func(c *gin.Context) {
			var item models.SavedQuery
			if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "query tidak ditemukan"})
				return
			}
			c.JSON(http.StatusOK, item)
		})

		// Update
		queries.PUT("/:id", func(c *gin.Context) {
			var payload struct {
				Name string `json:"name"`
				SQL  string `json:"sql"`
			}
			if err := c.BindJSON(&payload); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "payload tidak valid"})
				return
			}
			sqlText := strings.TrimSpace(payload.SQL)
			if sqlText != "" {
				if !selectOnlyRe.MatchString(sqlText) || semicolonRe.MatchString(sqlText) {
					c.JSON(http.StatusBadRequest, gin.H{"error": "hanya SELECT tanpa ; yang diizinkan"})
					return
				}
			}
			updates := map[string]interface{}{}
			if strings.TrimSpace(payload.Name) != "" {
				updates["name"] = strings.TrimSpace(payload.Name)
			}
			if sqlText != "" {
				updates["sql"] = sqlText
			}
			if len(updates) == 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "tidak ada perubahan"})
				return
			}
			if err := db.Model(&models.SavedQuery{}).Where("id = ?", c.Param("id")).Updates(updates).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			var item models.SavedQuery
			_ = db.First(&item, "id = ?", c.Param("id")).Error
			c.JSON(http.StatusOK, item)
		})

		// Delete
		queries.DELETE("/:id", func(c *gin.Context) {
			if err := db.Delete(&models.SavedQuery{}, "id = ?", c.Param("id")).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})

		// Run saved query
		queries.POST("/:id/run", func(c *gin.Context) {
			var req struct {
				Limit  int `json:"limit"`
				Offset int `json:"offset"`
			}
			_ = c.BindJSON(&req)
			limit := clamp(req.Limit, 1, 100)
			offset := max(req.Offset, 0)
			var item models.SavedQuery
			if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "query tidak ditemukan"})
				return
			}
			sqlText := strings.TrimSpace(item.SQL)
			if !selectOnlyRe.MatchString(sqlText) || semicolonRe.MatchString(sqlText) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "hanya SELECT tanpa ; yang diizinkan"})
				return
			}
			finalSQL := "SELECT * FROM (" + sqlText + ") AS q LIMIT $1 OFFSET $2"
			rows, err := db.Raw(finalSQL, limit, offset).Rows()
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			defer rows.Close()
			cols, err := rows.Columns()
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			results := make([]map[string]interface{}, 0, limit)
			for rows.Next() {
				dest := make([]interface{}, len(cols))
				destPtrs := make([]interface{}, len(cols))
				for i := range dest {
					destPtrs[i] = &dest[i]
				}
				if err := rows.Scan(destPtrs...); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				row := make(map[string]interface{}, len(cols))
				for i, col := range cols {
					val := dest[i]
					switch v := val.(type) {
					case []byte:
						var any interface{}
						if json.Unmarshal(v, &any) == nil {
							row[col] = any
						} else {
							row[col] = string(v)
						}
					case sql.NullString:
						if v.Valid {
							row[col] = v.String
						} else {
							row[col] = nil
						}
					default:
						row[col] = v
					}
				}
				results = append(results, row)
			}
			if err := rows.Err(); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"columns": cols, "items": results, "limit": limit, "offset": offset})
		})
	}
}

func clamp(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func parseInt(s string, def int) int {
	if s == "" {
		return def
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}


