package imports

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"bytes"
	"unicode"

	"github.com/google/uuid"
	"github.com/extrame/xls"
	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"

	"github.com/bayuuat/warna-emas/go-service/internal/models"
)

// HeaderIndex maps normalized header -> column index
type HeaderIndex map[string]int

type Service struct {
	db  *gorm.DB
	sem chan struct{}
}

func NewService(db *gorm.DB) *Service {
	// batas worker paralel default 3; bisa di-tune via env IMPORT_MAX_WORKERS
	workers := 3
	if v := os.Getenv("IMPORT_MAX_WORKERS"); strings.TrimSpace(v) != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			workers = n
		}
	}
	return &Service{
		db:  db,
		sem: make(chan struct{}, workers),
	}
}

func (s *Service) StartExcelImportFromPath(ctx context.Context, filePath string, filename string) (string, error) {
	jobID := uuid.NewString()
	job := models.ImportJob{
		ID:       jobID,
		Filename: filename,
		Status:   models.ImportStatusPending,
	}
	if err := s.db.WithContext(ctx).Create(&job).Error; err != nil {
		return "", err
	}

	go func() {
		// worker limiter
		s.sem <- struct{}{}
		defer func() { <-s.sem }()
		s.processFile(context.Background(), jobID, filePath)
	}()
	return jobID, nil
}

func (s *Service) processFile(ctx context.Context, jobID string, filePath string) {
	// mark processing
	_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
		Updates(map[string]interface{}{"status": models.ImportStatusProcessing, "updated_at": time.Now()}).Error

	// Ambil info job untuk akses filename
	var job models.ImportJob
	_ = s.db.WithContext(ctx).First(&job, "id = ?", jobID).Error
	origFilename := job.Filename
	fileType := detectFileType(origFilename)
	shopFromName, batchFromName := parseShopAndBatch(origFilename)

	// Jika ekstensi .xls, gunakan parser khusus
	if strings.EqualFold(strings.TrimSuffix(strings.ToLower(filepath.Ext(origFilename)), ""), "xls") || strings.HasSuffix(strings.ToLower(origFilename), ".xls") {
		s.processFileXLS(ctx, jobID, filePath, fileType, shopFromName, batchFromName)
		return
	}

	f, err := excelize.OpenFile(filePath, excelize.Options{Password: ""})
	if err != nil {
		s.failJob(ctx, jobID, fmt.Errorf("open excel: %w", err))
		return
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		s.failJob(ctx, jobID, fmt.Errorf("workbook tidak memiliki sheet"))
		return
	}
	sheet := sheets[0]

	// Gunakan iterator Rows() agar kompatibel lintas versi excelize dan tetap efisien memori
	rows, err := f.Rows(sheet)
	if err != nil {
		s.failJob(ctx, jobID, fmt.Errorf("buka rows iterator: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	// Baca header
	var headers []string
	var hidx HeaderIndex
	rowIdx := 0
	batchSize := 1000
	var batch []models.StagingRow
	recordBatchSize := 1000
	var recordBatch []models.ImportedRecord
	total := 0
	lastProgressUpdate := time.Now()

	for rows.Next() {
		rowIdx++
		cols, err := rows.Columns()
		if err != nil {
			s.failJob(ctx, jobID, fmt.Errorf("baca kolom: %w", err))
			return
		}
		if rowIdx == 1 {
			// Header
			headers = append(headers, cols...)
			hidx = buildHeaderIndex(headers)
			continue
		}

		// Map kolom -> nilai (string)
		record := make(map[string]interface{}, len(headers))
		for i := range headers {
			var val string
			if i < len(cols) {
				val = sanitizeText(cols[i])
			}
			record[headers[i]] = val
		}
		dataBytes, _ := json.Marshal(record)
		batch = append(batch, models.StagingRow{
			ImportID: jobID,
			RowIndex: rowIdx - 1,
			Data:     dataBytes,
		})
		// Mapping ke ImportedRecord
		recs := s.mapToImportedRecords(ctx, fileType, headers, hidx, cols, jobID, shopFromName, batchFromName)
		if len(recs) > 0 {
			recordBatch = append(recordBatch, recs...)
		}
		total++

		if len(batch) >= batchSize {
			if err := s.db.WithContext(ctx).CreateInBatches(batch, batchSize).Error; err != nil {
				s.failJob(ctx, jobID, fmt.Errorf("simpan batch: %w", err))
				return
			}
			batch = batch[:0]
		}
		if len(recordBatch) >= recordBatchSize {
			if err := s.db.WithContext(ctx).CreateInBatches(recordBatch, recordBatchSize).Error; err != nil {
				s.failJob(ctx, jobID, fmt.Errorf("simpan batch imported: %w", err))
				return
			}
			recordBatch = recordBatch[:0]
		}

		// Throttle progress updates
		if time.Since(lastProgressUpdate) > 1*time.Second {
			_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
				Updates(map[string]interface{}{"processed_rows": total, "updated_at": time.Now()}).Error
			lastProgressUpdate = time.Now()
		}
	}

	if len(batch) > 0 {
		if err := s.db.WithContext(ctx).CreateInBatches(batch, batchSize).Error; err != nil {
			s.failJob(ctx, jobID, fmt.Errorf("simpan batch akhir: %w", err))
			return
		}
	}
	if len(recordBatch) > 0 {
		if err := s.db.WithContext(ctx).CreateInBatches(recordBatch, recordBatchSize).Error; err != nil {
			s.failJob(ctx, jobID, fmt.Errorf("simpan batch imported akhir: %w", err))
			return
		}
	}

	// done
	_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
		Updates(map[string]interface{}{
			"status":         models.ImportStatusCompleted,
			"total_rows":     total,
			"processed_rows": total,
			"updated_at":     time.Now(),
		}).Error

	// optionally remove temp file
	_ = os.Remove(filePath)
}

func (s *Service) processFileXLS(ctx context.Context, jobID string, filePath string, fileType string, shopFromName string, batchFromName string) {
	f, err := xls.Open(filePath, "utf-8")
	if err != nil {
		s.failJob(ctx, jobID, fmt.Errorf("open xls: %w", err))
		return
	}
	if f.NumSheets() == 0 {
		s.failJob(ctx, jobID, fmt.Errorf("workbook .xls tidak memiliki sheet"))
		return
	}
	sheet := f.GetSheet(0)
	if sheet == nil {
		s.failJob(ctx, jobID, fmt.Errorf("gagal membaca sheet .xls"))
		return
	}

	// Deteksi baris header terbaik dalam 20 baris pertama
	headerRowIdx, headers := detectHeaderRowXLS(sheet, 20, fileType)
	hidx := buildHeaderIndex(headers)

	rowIdx := 0
	batchSize := 2000
	recordBatchSize := 2000
	var batch []models.StagingRow
	var recordBatch []models.ImportedRecord
	total := 0
	lastProgressUpdate := time.Now()

	maxRow := int(sheet.MaxRow)
	for i := headerRowIdx + 1; i <= maxRow; i++ {
		row := sheet.Row(i)
		// Ambil kolom pada baris ini
		lastCol := row.LastCol()
		cols := make([]string, 0, lastCol+1)
		for c := 0; c <= lastCol; c++ {
			cols = append(cols, sanitizeText(row.Col(c)))
		}
		rowIdx++

		// Simpan ke staging
		record := make(map[string]interface{}, len(headers))
		for j := range headers {
			var v string
			if j < len(cols) {
				v = cols[j]
			}
			record[headers[j]] = v
		}
		dataBytes, _ := json.Marshal(record)
		batch = append(batch, models.StagingRow{
			ImportID: jobID,
			RowIndex: rowIdx - 1,
			Data:     dataBytes,
		})

		// Mapping -> imported_records
		recs := s.mapToImportedRecords(ctx, fileType, headers, hidx, cols, jobID, shopFromName, batchFromName)
		if len(recs) > 0 {
			recordBatch = append(recordBatch, recs...)
		}

		total++

		if len(batch) >= batchSize {
			if err := s.db.WithContext(ctx).CreateInBatches(batch, batchSize).Error; err != nil {
				s.failJob(ctx, jobID, fmt.Errorf("simpan batch xls: %w", err))
				return
			}
			batch = batch[:0]
		}
		if len(recordBatch) >= recordBatchSize {
			if err := s.db.WithContext(ctx).CreateInBatches(recordBatch, recordBatchSize).Error; err != nil {
				s.failJob(ctx, jobID, fmt.Errorf("simpan batch imported xls: %w", err))
				return
			}
			recordBatch = recordBatch[:0]
		}

		// Update progres throttled
		if time.Since(lastProgressUpdate) > 2*time.Second {
			_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
				Updates(map[string]interface{}{"processed_rows": total, "updated_at": time.Now()}).Error
			lastProgressUpdate = time.Now()
		}
	}

	// Sisa batch
	if len(batch) > 0 {
		if err := s.db.WithContext(ctx).CreateInBatches(batch, batchSize).Error; err != nil {
			s.failJob(ctx, jobID, fmt.Errorf("simpan batch akhir xls: %w", err))
			return
		}
	}
	if len(recordBatch) > 0 {
		if err := s.db.WithContext(ctx).CreateInBatches(recordBatch, recordBatchSize).Error; err != nil {
			s.failJob(ctx, jobID, fmt.Errorf("simpan batch imported akhir xls: %w", err))
			return
		}
	}

	// done
	_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
		Updates(map[string]interface{}{
			"status":         models.ImportStatusCompleted,
			"total_rows":     total,
			"processed_rows": total,
			"updated_at":     time.Now(),
		}).Error

	_ = os.Remove(filePath)
}

func (s *Service) failJob(ctx context.Context, jobID string, cause error) {
	_ = s.db.WithContext(ctx).Model(&models.ImportJob{}).Where("id = ?", jobID).
		Updates(map[string]interface{}{
			"status":        models.ImportStatusFailed,
			"error_message": cause.Error(),
			"updated_at":    time.Now(),
		}).Error
}

// SaveMultipartToTemp saves uploaded file to a temp path and returns the absolute path.
func SaveMultipartToTemp(file io.Reader, originalName string) (string, error) {
	dir := os.TempDir()
	name := fmt.Sprintf("%d-%s", time.Now().UnixNano(), filepath.Base(originalName))
	path := filepath.Join(dir, name)
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer out.Close()
	if _, err := io.Copy(out, file); err != nil {
		return "", err
	}
	return path, nil
}

// ---------- Mapping Helpers ----------

func sanitizeText(s string) string {
	// Pastikan UTF-8 valid dan hilangkan karakter kontrol berbahaya (kecuali tab/newline)
	b := bytes.ToValidUTF8([]byte(s), []byte{})
	runes := make([]rune, 0, len(b))
	for _, r := range string(b) {
		if r == '\n' || r == '\r' || r == '\t' {
			runes = append(runes, r)
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		runes = append(runes, r)
	}
	return strings.TrimSpace(string(runes))
}

func (s *Service) mapToImportedRecords(ctx context.Context, fileType string, headers []string, hidx HeaderIndex, cols []string, importID string, shop string, batch string) []models.ImportedRecord {
	switch fileType {
	case "AFF":
		return s.mapAFF(headers, hidx, cols, importID, shop, batch)
	case "TAP":
		return s.mapTAP(headers, hidx, cols, importID, shop, batch)
	case "CR":
		return s.mapCR(ctx, headers, hidx, cols, importID, shop, batch)
	default:
		return nil
	}
}

func (s *Service) mapAFF(headers []string, hidx HeaderIndex, cols []string, importID, shop, batch string) []models.ImportedRecord {
	creator := getByCandidates(headers, hidx, cols, []string{"Nama pengguna kreator", "creator username", "creator"})
	product := getByCandidates(headers, hidx, cols, []string{"Produk", "product", "product name"})
	brand := getByCandidates(headers, hidx, cols, []string{"Brand"})
	detail := getByCandidates(headers, hidx, cols, []string{"Detail"})
	subdetail := getByCandidates(headers, hidx, cols, []string{"Detail 1", "Detail1"})
	jenis := getByCandidates(headers, hidx, cols, []string{"Jenis Konten", "jenis konten"})
	gmvStr := getByCandidates(headers, hidx, cols, []string{"Payment Amount", "payment amount"})
	gmv := toFloat64(gmvStr)
	if creator == "" && product == "" && brand == "" && gmv == 0 {
		return nil
	}
	return []models.ImportedRecord{{
		ImportID:    importID,
		Creator:     creator,
		ProductName: product,
		Brand:       brand,
		Detail:      detail,
		SubDetail:   subdetail,
		Jenis:       jenis,
		GMV:         gmv,
		Shop:        shop,
		Batch:       batch,
	}}
}

func (s *Service) mapTAP(headers []string, hidx HeaderIndex, cols []string, importID, shop, batch string) []models.ImportedRecord {
	creator := getByCandidates(headers, hidx, cols, []string{"Creator name", "creator name", "creator"})
	product := getByCandidates(headers, hidx, cols, []string{"Product name", "product name", "product"})
	shopName := getByCandidates(headers, hidx, cols, []string{"Shop name", "shop name"})

	gmvLive := toFloat64(getByCandidates(headers, hidx, cols, []string{"Affiliate LIVE GMV", "affiliate live gmv"}))
	gmvVideo := toFloat64(getByCandidates(headers, hidx, cols, []string{"Affiliate video GMV", "affiliate video gmv"}))
	gmvShow := toFloat64(getByCandidates(headers, hidx, cols, []string{"Revenue (Showcase", "revenue (showcase", "Revenue (Showcase)"}))

	brand := ""
	if strings.EqualFold(strings.TrimSpace(shopName), "Unilever Hair Beauty Studio") {
		brand = brandFromProduct(product)
	}
	detail := brand
	subdetail := brand

	var out []models.ImportedRecord
	if gmvLive > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:    importID,
			Creator:     creator,
			ProductName: product,
			Brand:       brand,
			Detail:      detail,
			SubDetail:   subdetail,
			Jenis:       "LS",
			GMV:         gmvLive,
			Shop:        shop,
			Batch:       batch,
		})
	}
	if gmvVideo > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:    importID,
			Creator:     creator,
			ProductName: product,
			Brand:       brand,
			Detail:      detail,
			SubDetail:   subdetail,
			Jenis:       "SV",
			GMV:         gmvVideo,
			Shop:        shop,
			Batch:       batch,
		})
	}
	if gmvShow > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:    importID,
			Creator:     creator,
			ProductName: product,
			Brand:       brand,
			Detail:      detail,
			SubDetail:   subdetail,
			Jenis:       "SL",
			GMV:         gmvShow,
			Shop:        shop,
			Batch:       batch,
		})
	}
	return out
}

func (s *Service) mapCR(ctx context.Context, headers []string, hidx HeaderIndex, cols []string, importID, shop, batch string) []models.ImportedRecord {
	creator := getByCandidates(headers, hidx, cols, []string{"Creator username", "creator username", "username", "creator"})

	gmvLive := toFloat64(getByCandidates(headers, hidx, cols, []string{"Affiliate LIVE GMV", "affiliate live gmv"}))
	gmvVideo := toFloat64(getByCandidates(headers, hidx, cols, []string{"Affiliate video GMV", "affiliate video gmv"}))
	gmvShow := toFloat64(getByCandidates(headers, hidx, cols, []string{"Revenue (Showcase", "revenue (showcase", "Revenue (Showcase)"}))

	brand, detail, subdetail := s.lookupAFFForCreator(ctx, creator)

	var out []models.ImportedRecord
	if gmvLive > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:  importID,
			Creator:   creator,
			Brand:     brand,
			Detail:    detail,
			SubDetail: subdetail,
			Jenis:     "LS",
			GMV:       gmvLive,
			Shop:      shop,
			Batch:     batch,
		})
	}
	if gmvVideo > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:  importID,
			Creator:   creator,
			Brand:     brand,
			Detail:    detail,
			SubDetail: subdetail,
			Jenis:     "SV",
			GMV:       gmvVideo,
			Shop:      shop,
			Batch:     batch,
		})
	}
	if gmvShow > 0 {
		out = append(out, models.ImportedRecord{
			ImportID:  importID,
			Creator:   creator,
			Brand:     brand,
			Detail:    detail,
			SubDetail: subdetail,
			Jenis:     "SL",
			GMV:       gmvShow,
			Shop:      shop,
			Batch:     batch,
		})
	}
	return out
}

func (s *Service) lookupAFFForCreator(ctx context.Context, creator string) (brand, detail, subdetail string) {
	if strings.TrimSpace(creator) == "" {
		return "", "", ""
	}
	var rec models.ImportedRecord
	// Cari data terbaru dengan creator yang sama (kasar/hampir AFF; asumsikan AFF sudah diimport lebih dulu)
	_ = s.db.WithContext(ctx).
		Where("LOWER(creator) = LOWER(?) AND brand <> ''", creator).
		Order("created_at DESC").
		First(&rec).Error
	return rec.Brand, rec.Detail, rec.SubDetail
}

func getByHeaders(headers []string, cols []string, candidates []string) string {
	norm := func(s string) string {
		return strings.ToLower(strings.TrimSpace(s))
	}
	for _, cand := range candidates {
		key := norm(cand)
		for i, h := range headers {
			if norm(h) == key {
				if i < len(cols) {
					return sanitizeText(cols[i])
				}
			}
		}
	}
	return ""
}

func buildHeaderIndex(headers []string) HeaderIndex {
	idx := HeaderIndex{}
	for i, h := range headers {
		key := normalizeHeader(h)
		if _, ok := idx[key]; !ok {
			idx[key] = i
		}
	}
	return idx
}

func normalizeHeader(s string) string {
	// lower, remove non-alnum, collapse spaces
	l := strings.ToLower(sanitizeText(s))
	re := regexp.MustCompile(`[^a-z0-9]+`)
	l = re.ReplaceAllString(l, " ")
	l = strings.TrimSpace(regexp.MustCompile(`\s+`).ReplaceAllString(l, " "))
	return l
}

func getByCandidates(headers []string, hidx HeaderIndex, cols []string, candidates []string) string {
	for _, cand := range candidates {
		key := normalizeHeader(cand)
		if pos, ok := hidx[key]; ok {
			if pos >= 0 && pos < len(cols) {
				return sanitizeText(cols[pos])
			}
		}
	}
	// fallback to legacy scan
	return getByHeaders(headers, cols, candidates)
}

func toFloat64(s string) float64 {
	if s == "" {
		return 0
	}
	txt := sanitizeText(s)
	// Keep only digits, separators and sign
	reKeep := regexp.MustCompile(`[^0-9\-,\.]`)
	txt = reKeep.ReplaceAllString(txt, "")
	if txt == "" {
		return 0
	}
	// Decide decimal separator
	lastDot := strings.LastIndex(txt, ".")
	lastComma := strings.LastIndex(txt, ",")
	decimalSep := ""
	thousandSep := ""
	if lastDot >= 0 && lastComma >= 0 {
		if lastDot > lastComma {
			decimalSep = "."
			thousandSep = ","
		} else {
			decimalSep = ","
			thousandSep = "."
		}
	} else if lastComma >= 0 {
		// Heuristic: if single comma and <=3 digits after -> decimal
		parts := strings.Split(txt, ",")
		if len(parts) == 2 && len(parts[1]) <= 3 {
			decimalSep = ","
		} else {
			thousandSep = ","
		}
	} else if lastDot >= 0 {
		parts := strings.Split(txt, ".")
		if len(parts) == 2 && len(parts[1]) <= 3 {
			decimalSep = "."
		} else {
			thousandSep = "."
		}
	}
	// Remove thousand separators
	if thousandSep != "" {
		txt = strings.ReplaceAll(txt, thousandSep, "")
	}
	// Replace decimal with dot
	if decimalSep != "" && decimalSep != "." {
		txt = strings.ReplaceAll(txt, decimalSep, ".")
	}
	// Normalize multiple dots (keep only the last)
	if strings.Count(txt, ".") > 1 {
		// Keep the last '.' as decimal, remove others
		last := strings.LastIndex(txt, ".")
		left := strings.ReplaceAll(txt[:last], ".", "")
		txt = left + txt[last:]
	}
	// Ensure leading zero for values like ".5"
	if strings.HasPrefix(txt, ".") {
		txt = "0" + txt
	}
	// Handle negative sign anywhere: keep first '-', remove others
	if strings.Count(txt, "-") > 1 {
		txt = "-" + strings.ReplaceAll(strings.ReplaceAll(txt, "-", ""), "--", "")
	}
	f, err := strconv.ParseFloat(txt, 64)
	if err != nil {
		return 0
	}
	// Guard unrealistic values to avoid numeric overflow if parsing still wrong
	const maxGMV = 1e12
	if f > maxGMV || f < -maxGMV {
		return 0
	}
	return f
}

func brandFromProduct(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "sunsilk"):
		return "Sunsilk"
	case strings.Contains(n, "dove"):
		return "Dove"
	case strings.Contains(n, "tresemme"):
		return "Tresemme"
	case strings.Contains(n, "clear"):
		return "Clear"
	default:
		return ""
	}
}

func detectFileType(filename string) string {
	u := strings.ToUpper(filename)
	if strings.HasPrefix(u, "AFF ") || strings.Contains(u, " AFF ") {
		return "AFF"
	}
	if strings.HasPrefix(u, "CR ") || strings.Contains(u, " CR ") {
		return "CR"
	}
	if strings.HasPrefix(u, "TAP ") || strings.Contains(u, " TAP ") {
		return "TAP"
	}
	return ""
}

var shopBatchRe = regexp.MustCompile(`(?i)^\s*(AFF|CR|TAP)\s+([^\d(]+?)\s+(\d{1,2}\s*-\s*\d{1,2}\s*[A-Za-z]+)`)

func parseShopAndBatch(filename string) (shop string, batch string) {
	base := strings.TrimSpace(strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename)))
	m := shopBatchRe.FindStringSubmatch(base)
	if len(m) == 4 {
		shop = strings.TrimSpace(m[2])
		batch = strings.TrimSpace(m[3])
		return shop, batch
	}
	parts := strings.Fields(base)
	if len(parts) >= 3 {
		return parts[1], strings.Join(parts[2:], " ")
	}
	return "", ""
}

// Detect header row in .xls by scoring candidate matches
func detectHeaderRowXLS(sheet *xls.WorkSheet, maxScan int, fileType string) (rowIdx int, headers []string) {
	maxRow := int(sheet.MaxRow)
	end := maxScan
	if maxRow < end {
		end = maxRow
	}
	bestScore := -1
	bestRow := 0
	var bestHeaders []string
	candidates := headerCandidatesForType(fileType)
	for i := 0; i <= end; i++ {
		row := sheet.Row(i)
		lastCol := row.LastCol()
		cols := make([]string, 0, lastCol+1)
		for c := 0; c <= lastCol; c++ {
			cols = append(cols, sanitizeText(row.Col(c)))
		}
		score := headerScore(cols, candidates)
		if score > bestScore {
			bestScore = score
			bestRow = i
			bestHeaders = cols
		}
		// early exit if many matches
		if score >= 4 {
			break
		}
	}
	return bestRow, bestHeaders
}

func headerCandidatesForType(fileType string) []string {
	base := []string{
		"creator username", "nama pengguna kreator", "creator name", "username", "creator",
		"product name", "produk", "brand", "detail", "detail 1", "jenis konten", "payment amount",
		"shop name",
		"affiliate live gmv", "affiliate video gmv", "revenue (showcase", "revenue (showcase)", "revenue showcase",
	}
	switch fileType {
	case "AFF":
		return []string{"nama pengguna kreator", "produk", "brand", "detail", "detail 1", "jenis konten", "payment amount"}
	case "TAP":
		return []string{"creator name", "product name", "shop name", "affiliate live gmv", "affiliate video gmv", "revenue (showcase"}
	case "CR":
		return []string{"creator username", "affiliate live gmv", "affiliate video gmv", "revenue (showcase"}
	default:
		return base
	}
}

func headerScore(cols []string, candidates []string) int {
	set := map[string]bool{}
	for _, v := range cols {
		set[normalizeHeader(v)] = true
	}
	score := 0
	for _, cand := range candidates {
		if set[normalizeHeader(cand)] {
			score++
		}
	}
	return score
}


