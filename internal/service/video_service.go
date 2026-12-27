package service

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
	"github.com/adamscao/videoshare/internal/utils"
)

type VideoService struct {
	config     *config.Config
	hlsService *HLSService
}

func NewVideoService(cfg *config.Config, hlsService *HLSService) *VideoService {
	return &VideoService{
		config:     cfg,
		hlsService: hlsService,
	}
}

// CreateVideo creates a video record and converts to HLS synchronously.
// Used by the import service where blocking is acceptable, so unlike an upload
// the video is also compressed if that saves enough. onStage gets the progress.
func (s *VideoService) CreateVideo(originalPath, filename, title, description, uploadType string, setPassword bool, password string, onStage func(string)) (*models.Video, error) {
	slug, err := s.generateUniqueSlug()
	if err != nil {
		return nil, err
	}

	info, err := s.hlsService.GetVideoInfo(originalPath)
	if err != nil {
		return nil, fmt.Errorf("failed to get video info: %w", err)
	}

	hlsDir := filepath.Join(s.config.Storage.HLSDir, slug)
	// Imports run one at a time in a fixed directory, so that the next one
	// clears what a restart left behind.
	workDir := filepath.Join(s.config.Storage.HLSDir, ".importing")
	if err := os.RemoveAll(workDir); err != nil {
		return nil, fmt.Errorf("failed to clear work dir: %w", err)
	}
	defer os.RemoveAll(workDir)
	workPlaylist, compressed, err := s.hlsService.ConvertToHLSCompressed(originalPath, workDir, info, onStage)
	if err != nil {
		return nil, fmt.Errorf("failed to convert to HLS: %w", err)
	}
	fileSize := info.Size
	if compressed {
		if fileSize, err = dirSize(workDir); err != nil {
			return nil, fmt.Errorf("failed to measure HLS files: %w", err)
		}
	}
	if err := os.Rename(workDir, hlsDir); err != nil {
		return nil, fmt.Errorf("failed to move HLS files: %w", err)
	}
	hlsPlaylist := filepath.Join(hlsDir, filepath.Base(workPlaylist))

	s.createPoster(slug, info.Duration)

	video := &models.Video{
		Slug:                slug,
		Title:               title,
		Description:         description,
		OriginalFilename:    filename,
		OriginalPath:        originalPath,
		HLSPath:             hlsPlaylist,
		Duration:            int(info.Duration),
		FileSize:            fileSize,
		IsPasswordProtected: setPassword,
		UploadType:          uploadType,
		Status:              "ready",
	}

	if setPassword && password != "" {
		hash, err := utils.HashPassword(password)
		if err != nil {
			return nil, fmt.Errorf("failed to hash password: %w", err)
		}
		video.PasswordHash = hash
	}

	if err := database.DB.Create(video).Error; err != nil {
		os.RemoveAll(hlsDir)
		return nil, fmt.Errorf("failed to save video: %w", err)
	}

	return video, nil
}

// CreateVideoAsync saves a video record immediately with status=pending and
// starts HLS transcoding in the background. Returns the video with its slug
// so the caller can redirect the user right away.
func (s *VideoService) CreateVideoAsync(originalPath, filename, title, description string, tags models.Tags, uploadType string, setPassword bool, password string) (*models.Video, error) {
	slug, err := s.generateUniqueSlug()
	if err != nil {
		return nil, err
	}

	fileInfo, err := os.Stat(originalPath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}

	video := &models.Video{
		Slug:                slug,
		Title:               title,
		Description:         description,
		Tags:                tags,
		OriginalFilename:    filename,
		OriginalPath:        originalPath,
		FileSize:            fileInfo.Size(),
		IsPasswordProtected: setPassword,
		UploadType:          uploadType,
		Status:              "pending",
	}

	if setPassword && password != "" {
		hash, err := utils.HashPassword(password)
		if err != nil {
			return nil, fmt.Errorf("failed to hash password: %w", err)
		}
		video.PasswordHash = hash
	}

	if err := database.DB.Create(video).Error; err != nil {
		return nil, fmt.Errorf("failed to save video: %w", err)
	}

	go s.processVideoAsync(video.ID, originalPath, slug)

	return video, nil
}

// processVideoAsync does HLS conversion in the background and updates the video status.
func (s *VideoService) processVideoAsync(videoID uint, originalPath, slug string) {
	database.DB.Model(&models.Video{}).Where("id = ?", videoID).Update("status", "processing")

	info, err := s.hlsService.GetVideoInfo(originalPath)
	if err != nil {
		database.DB.Model(&models.Video{}).Where("id = ?", videoID).Updates(map[string]interface{}{
			"status":          "failed",
			"transcode_error": err.Error(),
		})
		return
	}

	hlsDir := filepath.Join(s.config.Storage.HLSDir, slug)
	hlsPlaylist, err := s.hlsService.ConvertToHLS(originalPath, hlsDir)
	if err != nil {
		os.RemoveAll(hlsDir)
		database.DB.Model(&models.Video{}).Where("id = ?", videoID).Updates(map[string]interface{}{
			"status":          "failed",
			"transcode_error": err.Error(),
		})
		return
	}

	s.createPoster(slug, info.Duration)

	database.DB.Model(&models.Video{}).Where("id = ?", videoID).Updates(map[string]interface{}{
		"status":   "ready",
		"hls_path": hlsPlaylist,
		"duration": int(info.Duration),
	})
}

// HasPoster reports whether a poster image exists for the video.
func (s *VideoService) HasPoster(slug string) bool {
	_, err := os.Stat(filepath.Join(s.config.Storage.HLSDir, slug, PosterFilename))
	return err == nil
}

// createPoster is best effort: a video without a poster still plays.
func (s *VideoService) createPoster(slug string, duration float64) {
	if err := s.hlsService.CreatePoster(filepath.Join(s.config.Storage.HLSDir, slug), duration); err != nil {
		log.Printf("poster: %s: %v", slug, err)
	}
}

// BackfillPosters creates posters for videos that predate them, one at a time.
func (s *VideoService) BackfillPosters() {
	var videos []models.Video
	database.DB.Where("status = ? OR status = ''", "ready").Find(&videos)
	created := 0
	for _, video := range videos {
		if !s.HasPoster(video.Slug) {
			s.createPoster(video.Slug, float64(video.Duration))
			created++
		}
	}
	if created > 0 {
		log.Printf("poster: backfill finished, %d videos processed", created)
	}
}

func (s *VideoService) generateUniqueSlug() (string, error) {
	slug, err := utils.GenerateSlug(10)
	if err != nil {
		return "", fmt.Errorf("failed to generate slug: %w", err)
	}
	var existing models.Video
	for {
		if database.DB.Where("slug = ?", slug).First(&existing).Error != nil {
			break
		}
		slug, _ = utils.GenerateSlug(10)
	}
	return slug, nil
}

// GetVideoBySlug retrieves video by slug
func (s *VideoService) GetVideoBySlug(slug string) (*models.Video, error) {
	var video models.Video
	if err := database.DB.Where("slug = ?", slug).First(&video).Error; err != nil {
		return nil, err
	}
	return &video, nil
}

// GetAllVideos retrieves all videos
func (s *VideoService) GetAllVideos() ([]models.Video, error) {
	var videos []models.Video
	if err := database.DB.Order("created_at DESC").Find(&videos).Error; err != nil {
		return nil, err
	}
	return videos, nil
}

// AllTags returns every tag in use, the most used first.
func (s *VideoService) AllTags() []string {
	var videos []models.Video
	database.DB.Select("tags").Find(&videos)
	names := []string{}
	for _, tag := range CountTags(videos) {
		names = append(names, tag.Name)
	}
	return names
}

type TagCount struct {
	Name  string
	Count int
}

// CountTags counts how many of the videos have each tag, the most used first.
func CountTags(videos []models.Video) []TagCount {
	counts := map[string]int{}
	for _, video := range videos {
		for _, tag := range video.Tags {
			counts[tag]++
		}
	}
	tags := make([]TagCount, 0, len(counts))
	for name, count := range counts {
		tags = append(tags, TagCount{name, count})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Name < tags[j].Name
	})
	return tags
}

// UpdateVideo updates video information; nil tags are left unchanged.
func (s *VideoService) UpdateVideo(id uint, title, description string, tags models.Tags, isPasswordProtected bool, password string) error {
	updates := map[string]interface{}{
		"title":                 title,
		"description":           description,
		"is_password_protected": isPasswordProtected,
	}

	if tags != nil {
		updates["tags"] = tags
	}

	// Update password if provided
	if password != "" {
		hash, err := utils.HashPassword(password)
		if err != nil {
			return fmt.Errorf("failed to hash password: %w", err)
		}
		updates["password_hash"] = hash
	} else if !isPasswordProtected {
		updates["password_hash"] = ""
	}

	return database.DB.Model(&models.Video{}).Where("id = ?", id).Updates(updates).Error
}

// DeleteVideo deletes video and its files
func (s *VideoService) DeleteVideo(id uint) error {
	var video models.Video
	if err := database.DB.First(&video, id).Error; err != nil {
		return err
	}

	// Built from the slug: hls_path is empty when transcoding failed or never finished.
	if video.Slug == "" {
		return fmt.Errorf("video %d has no slug", id)
	}
	if err := os.RemoveAll(filepath.Join(s.config.Storage.HLSDir, video.Slug)); err != nil {
		return fmt.Errorf("failed to delete HLS files: %w", err)
	}

	files := []string{
		filepath.Join(s.config.Storage.SubtitlesDir, video.Slug+".vtt"),
		filepath.Join(s.config.Storage.SubtitlesDir, video.Slug+"_whisper.json"),
	}
	if video.OriginalPath != "" {
		files = append(files, video.OriginalPath)
	}
	for _, file := range files {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to delete %s: %w", file, err)
		}
	}

	// Delete database record
	return database.DB.Delete(&video).Error
}

// VerifyPassword verifies video password
func (s *VideoService) VerifyPassword(video *models.Video, password string) bool {
	if !video.IsPasswordProtected {
		return true
	}
	return utils.CheckPassword(password, video.PasswordHash)
}
