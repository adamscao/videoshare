package service

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
)

type ImportService struct {
	config       *config.Config
	videoService *VideoService
	scanning     bool
	scanMutex    sync.Mutex
	progress     *ImportProgress
}

type ImportResult struct {
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Messages []string `json:"messages"`
}

type ImportProgress struct {
	Total     int    `json:"total"`
	Processed int    `json:"processed"`
	Imported  int    `json:"imported"`
	Skipped   int    `json:"skipped"`
	Failed    int    `json:"failed"`
	Status    string `json:"status"`  // idle/scanning/completed
	Current   string `json:"current"` // file being imported and what is done to it
}

func NewImportService(cfg *config.Config, videoService *VideoService) *ImportService {
	// Create failed directory under data/videos/
	failedDir := filepath.Join(cfg.Storage.VideosDir, "failed")
	os.MkdirAll(failedDir, 0755)

	return &ImportService{
		config:       cfg,
		videoService: videoService,
		scanning:     false,
		progress: &ImportProgress{
			Status: "idle",
		},
	}
}

// StartScan runs scanAndImport in the background: compressing takes hours, far
// longer than a request may last. Progress is reported by GetProgress.
func (s *ImportService) StartScan() error {
	if err := s.beginScan(); err != nil {
		return err
	}
	go func() {
		result, err := s.scanAndImport()
		if err != nil {
			log.Printf("import: %v", err)
			return
		}
		for _, message := range result.Messages {
			log.Printf("import: %s", message)
		}
	}()
	return nil
}

func (s *ImportService) beginScan() error {
	// Check if already scanning
	s.scanMutex.Lock()
	if s.scanning {
		s.scanMutex.Unlock()
		return fmt.Errorf("扫描已在进行中，请等待当前扫描完成")
	}
	s.scanning = true
	s.progress = &ImportProgress{Status: "scanning"}
	s.scanMutex.Unlock()
	return nil
}

// scanAndImport imports the new videos in the import directory; beginScan must
// have succeeded.
func (s *ImportService) scanAndImport() (*ImportResult, error) {
	defer func() {
		s.scanMutex.Lock()
		s.scanning = false
		s.progress.Status = "completed"
		s.progress.Current = ""
		s.scanMutex.Unlock()
	}()

	// Step 1: Handle interrupted imports from last scan
	s.recoverInterruptedImports()

	result := &ImportResult{
		Messages: []string{},
	}

	// Step 2: Read import directory
	entries, err := os.ReadDir(s.config.Storage.ImportDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read import dir: %w", err)
	}

	// Scan all files (no extension filtering)
	var videoFiles []os.DirEntry
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		videoFiles = append(videoFiles, entry)
	}

	// Initialize progress
	s.scanMutex.Lock()
	s.progress = &ImportProgress{
		Total:     len(videoFiles),
		Processed: 0,
		Imported:  0,
		Skipped:   0,
		Failed:    0,
		Status:    "scanning",
	}
	s.scanMutex.Unlock()

	// Step 3: Process each video file
	for _, entry := range videoFiles {
		filename := entry.Name()

		// Check if already imported (by filename)
		var existing models.Video
		if err := database.DB.Where("original_filename = ?", filename).First(&existing).Error; err == nil {
			result.Messages = append(result.Messages, fmt.Sprintf("Skipped already imported: %s", filename))
			result.Skipped++
			s.updateProgress(0, 1, 0)
			continue
		}

		// Import the video
		importPath := filepath.Join(s.config.Storage.ImportDir, filename)
		if err := s.importVideo(importPath, filename, result); err != nil {
			result.Messages = append(result.Messages, fmt.Sprintf("Failed to import %s: %v", filename, err))
			result.Failed++
			s.updateProgress(0, 0, 1)
		} else {
			result.Messages = append(result.Messages, fmt.Sprintf("Successfully imported: %s", filename))
			result.Imported++
			s.updateProgress(1, 0, 0)
		}
	}

	return result, nil
}

// updateProgress updates the import progress
func (s *ImportService) updateProgress(imported, skipped, failed int) {
	s.scanMutex.Lock()
	defer s.scanMutex.Unlock()

	s.progress.Imported += imported
	s.progress.Skipped += skipped
	s.progress.Failed += failed
	s.progress.Processed++
}

// GetProgress returns current import progress
func (s *ImportService) GetProgress() *ImportProgress {
	s.scanMutex.Lock()
	defer s.scanMutex.Unlock()

	// Return a copy to avoid race conditions
	return &ImportProgress{
		Total:     s.progress.Total,
		Processed: s.progress.Processed,
		Imported:  s.progress.Imported,
		Skipped:   s.progress.Skipped,
		Failed:    s.progress.Failed,
		Status:    s.progress.Status,
		Current:   s.progress.Current,
	}
}

// recoverInterruptedImports handles files that were being processed when last scan was interrupted
func (s *ImportService) recoverInterruptedImports() {
	// Find all logs with "processing" status
	var processingLogs []models.ImportLog
	database.DB.Where("status = ?", "processing").Find(&processingLogs)

	for _, log := range processingLogs {
		// Check if file still exists in import dir
		importPath := filepath.Join(s.config.Storage.ImportDir, log.Filename)
		if _, err := os.Stat(importPath); err == nil {
			// File exists, mark as failed (was interrupted)
			log.Status = "failed"
			log.ErrorMessage = "Import was interrupted"
			log.Message = "Recovered from interrupted import"
			database.DB.Save(&log)

			// Move to failed directory under data/videos/
			failedPath := filepath.Join(s.config.Storage.VideosDir, "failed", log.Filename)
			os.Rename(importPath, failedPath)
		} else {
			// File doesn't exist, might have been partially processed
			// Check if video record exists
			originalPath := filepath.Join(s.config.Storage.OriginalsDir, log.Filename)
			var videos int64
			database.DB.Model(&models.Video{}).Where("original_path = ?", originalPath).Count(&videos)
			if log.VideoID != nil || videos > 0 {
				log.Status = "success"
				log.Message = "Recovered: video was successfully imported"
			} else if err := os.Rename(originalPath, importPath); err == nil {
				// Interrupted while converting: this scan starts it over
				log.Status = "failed"
				log.ErrorMessage = "Import was interrupted"
				log.Message = "Recovered: file is imported again"
			} else {
				log.Status = "failed"
				log.ErrorMessage = "File disappeared during import"
				log.Message = "Recovered: file is missing"
			}
			database.DB.Save(&log)
		}
	}
}

func (s *ImportService) importVideo(importPath, filename string, result *ImportResult) error {
	// Get file size
	fileInfo, err := os.Stat(importPath)
	if err != nil {
		return fmt.Errorf("failed to get file info: %w", err)
	}

	// Create import log with "processing" status
	importLog := &models.ImportLog{
		Filename:   filename,
		Status:     "processing",
		Message:    "Starting import",
		FileSize:   fileInfo.Size(),
		ImportTime: time.Now(),
	}
	database.DB.Create(importLog)

	// Destination path in originals directory
	destPath := filepath.Join(s.config.Storage.OriginalsDir, filename)

	// Move file to originals directory (not copy)
	if err := os.Rename(importPath, destPath); err != nil {
		// If rename fails (different filesystem), copy then delete
		if copyErr := copyFile(importPath, destPath); copyErr != nil {
			s.logImportFailure(importLog, importPath, fmt.Sprintf("failed to move file: %v", copyErr))
			return fmt.Errorf("failed to move file: %w", copyErr)
		}
		os.Remove(importPath) // Remove original after successful copy
	}

	// Generate title from filename (remove extension)
	title := strings.TrimSuffix(filename, filepath.Ext(filename))

	// Create video record
	video, err := s.videoService.CreateVideo(
		destPath,
		filename,
		title,
		"", // empty description
		"import",
		false, // not password protected
		"",
		func(stage string) {
			s.scanMutex.Lock()
			s.progress.Current = stage + "：" + filename
			s.scanMutex.Unlock()
		},
	)

	if err != nil {
		// Move file to failed directory on error
		os.Rename(destPath, importPath) // Move back to import dir first
		s.logImportFailure(importLog, importPath, fmt.Sprintf("failed to create video record: %v", err))
		return err
	}

	// Update log with success status
	importLog.Status = "success"
	importLog.Message = "Successfully imported"
	importLog.VideoID = &video.ID
	database.DB.Save(importLog)

	return nil
}

// logImportFailure logs a failed import and moves file to failed directory
func (s *ImportService) logImportFailure(importLog *models.ImportLog, importPath, errorMsg string) {
	importLog.Status = "failed"
	importLog.ErrorMessage = errorMsg
	importLog.Message = "Import failed"
	database.DB.Save(importLog)

	// Move to failed directory under data/videos/
	failedPath := filepath.Join(s.config.Storage.VideosDir, "failed", filepath.Base(importPath))
	os.Rename(importPath, failedPath)
}

func copyFile(src, dst string) error {
	sourceFile, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, sourceFile, 0644)
}
