package models

import (
	"time"

	"gorm.io/datatypes"
)

type ImportStatus string

const (
	ImportStatusPending    ImportStatus = "pending"
	ImportStatusProcessing ImportStatus = "processing"
	ImportStatusCompleted  ImportStatus = "completed"
	ImportStatusFailed     ImportStatus = "failed"
)

type ImportJob struct {
	ID            string       `gorm:"primaryKey;type:uuid" json:"id"`
	Filename      string       `gorm:"type:text;not null" json:"filename"`
	Status        ImportStatus `gorm:"type:text;not null;default:pending" json:"status"`
	TotalRows     int          `gorm:"not null;default:0" json:"total_rows"`
	ProcessedRows int          `gorm:"not null;default:0" json:"processed_rows"`
	ErrorMessage  string       `gorm:"type:text" json:"error_message,omitempty"`
	CreatedAt     time.Time    `gorm:"not null;default:now()" json:"created_at"`
	UpdatedAt     time.Time    `gorm:"not null;default:now()" json:"updated_at"`
}

type StagingRow struct {
	ID        uint           `gorm:"primaryKey" json:"id"`
	ImportID  string         `gorm:"type:uuid;not null;index:idx_staging_import" json:"import_id"`
	RowIndex  int            `gorm:"not null" json:"row_index"`
	Data      datatypes.JSON `gorm:"type:jsonb;not null" json:"data"`
	CreatedAt time.Time      `gorm:"not null;default:now()" json:"created_at"`
}

type ImportedRecord struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	ImportID    string    `gorm:"type:uuid;index:idx_imported_import" json:"import_id"`
	Creator     string    `gorm:"type:text;not null" json:"creator"`
	ProductName string    `gorm:"type:text;not null" json:"product_name"`
	Brand       string    `gorm:"type:text;not null" json:"brand"`
	Detail      string    `gorm:"type:text" json:"detail"`
	SubDetail   string    `gorm:"type:text" json:"sub_detail"`
	Jenis       string    `gorm:"type:text" json:"jenis"`
	GMV         float64   `gorm:"type:numeric(20,2);not null;default:0" json:"gmv"`
	Shop        string    `gorm:"type:text" json:"shop"`
	Batch       string    `gorm:"type:text" json:"batch"`
	CreatedAt   time.Time `gorm:"not null;default:now()" json:"created_at"`
}

type SavedQuery struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"type:text;not null" json:"name"`
	SQL       string    `gorm:"type:text;not null" json:"sql"`
	CreatedAt time.Time `gorm:"not null;default:now()" json:"created_at"`
	UpdatedAt time.Time `gorm:"not null;default:now()" json:"updated_at"`
}


