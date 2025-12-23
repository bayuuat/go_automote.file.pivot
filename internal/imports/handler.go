package imports

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"mime/multipart"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/bayuuat/warna-emas/go-service/internal/models"
)

func RegisterRoutes(r *gin.Engine, db *gorm.DB) {
	svc := NewService(db)
	g := r.Group("/imports")
	{
		// List import jobs with pagination
		listHandler := func(c *gin.Context) {
			limit := clamp(parseInt(c.Query("limit"), 50), 1, 1000)
			offset := max(parseInt(c.Query("offset"), 0), 0)

			var total int64
			if err := db.Model(&models.ImportJob{}).Count(&total).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}

			var items []models.ImportJob
			if err := db.Order("created_at DESC").Limit(limit).Offset(offset).Find(&items).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}

			c.JSON(http.StatusOK, gin.H{
				"items": items,
				"total": total,
			})
		}
		// Support both /imports and /imports/
		g.GET("/", listHandler)
		g.GET("", listHandler)

		g.POST("/excel", func(c *gin.Context) {
			// Coba ambil banyak file via field 'files'
			var files []*multipart.FileHeader
			if form, err := c.MultipartForm(); err == nil && form != nil && len(form.File["files"]) > 0 {
				files = form.File["files"]
			} else {
				// fallback: single 'file'
				if fh, err := c.FormFile("file"); err == nil && fh != nil {
					files = []*multipart.FileHeader{fh}
				}
			}
			if len(files) == 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "unggah minimal satu file pada field 'files' atau 'file'"})
				return
			}

			var jobIDs []string
			for _, file := range files {
				ext := strings.ToLower(filepath.Ext(file.Filename))
				if ext != ".xlsx" && ext != ".xls" {
					c.JSON(http.StatusBadRequest, gin.H{"error": "format didukung: .xlsx atau .xls"})
					return
				}
				f, err := file.Open()
				if err != nil {
					c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
					return
				}
				tempPath, err := SaveMultipartToTemp(f, file.Filename)
				_ = f.Close()
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				jobID, err := svc.StartExcelImportFromPath(c, tempPath, file.Filename)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				jobIDs = append(jobIDs, jobID)
			}
			resp := gin.H{"status": "accepted"}
			if len(jobIDs) == 1 {
				resp["job_id"] = jobIDs[0]
			} else {
				resp["job_ids"] = jobIDs
			}
			c.JSON(http.StatusAccepted, resp)
		})

		g.GET("/:id", func(c *gin.Context) {
			var job models.ImportJob
			id := c.Param("id")
			if err := db.First(&job, "id = ?", id).Error; err != nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "job tidak ditemukan"})
				return
			}
			c.JSON(http.StatusOK, job)
		})

		// List staging rows for a specific import id
		g.GET("/:id/rows", func(c *gin.Context) {
			id := c.Param("id")
			limit := clamp(parseInt(c.Query("limit"), 50), 1, 1000)
			offset := max(parseInt(c.Query("offset"), 0), 0)

			// Ensure job exists
			var exists bool
			if err := db.Model(&models.ImportJob{}).Select("count(1) > 0").
				Where("id = ?", id).Scan(&exists).Error; err != nil || !exists {
				c.JSON(http.StatusNotFound, gin.H{"error": "job tidak ditemukan"})
				return
			}

			var total int64
			if err := db.Model(&models.StagingRow{}).Where("import_id = ?", id).Count(&total).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}

			var rows []models.StagingRow
			if err := db.Where("import_id = ?", id).
				Order("row_index ASC").
				Limit(limit).
				Offset(offset).
				Find(&rows).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}

			c.JSON(http.StatusOK, gin.H{
				"items": rows,
				"total": total,
			})
		})
	}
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


