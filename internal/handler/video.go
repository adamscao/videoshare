package handler

import (
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/middleware"
	"github.com/adamscao/videoshare/internal/models"
	"github.com/adamscao/videoshare/internal/service"
	"github.com/gin-gonic/gin"
)

type VideoHandler struct {
	config       *config.Config
	videoService *service.VideoService
}

func NewVideoHandler(cfg *config.Config, videoService *service.VideoService) *VideoHandler {
	return &VideoHandler{
		config:       cfg,
		videoService: videoService,
	}
}

// ShowVideoPage shows video watch page
func (h *VideoHandler) ShowVideoPage(c *gin.Context) {
	slug := c.Param("slug")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.HTML(http.StatusNotFound, "error.html", gin.H{
			"message": "Video not found",
		})
		return
	}

	// Check if password is required and verified
	if video.IsPasswordProtected && !h.isVideoUnlocked(c, video.Slug) {
		c.HTML(http.StatusOK, "password.html", gin.H{
			"slug": video.Slug,
		})
		return
	}

	status := video.Status
	if status == "" {
		status = "ready"
	}

	poster := ""
	if h.videoService.HasPoster(video.Slug) {
		poster = "/hls/" + video.Slug + "/" + service.PosterFilename
	}

	c.HTML(http.StatusOK, "watch.html", gin.H{
		"baseURL":       baseURL(c),
		"poster":        poster,
		"duration":      formatDuration(video.Duration),
		"video":         video,
		"slug":          video.Slug,
		"subtitleStyle": subtitleStyle(h.config.Subtitle),
		"cueMaxSize":    h.config.Subtitle.FontSize,
		"videoReady":    status == "ready",
		"videoFailed":   status == "failed",
		"canDownload":   status == "ready" && originalExists(video),
	})
}

// GetVideoStatus returns the transcoding status of a video.
func (h *VideoHandler) GetVideoStatus(c *gin.Context) {
	slug := c.Param("slug")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Video not found"})
		return
	}

	status := video.Status
	if status == "" {
		status = "ready"
	}

	c.JSON(http.StatusOK, gin.H{
		"status": status,
		"error":  video.TranscodeError,
	})
}

// GetVideoInfo returns video information
func (h *VideoHandler) GetVideoInfo(c *gin.Context) {
	slug := c.Param("slug")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Video not found"})
		return
	}

	// Check if password is required
	if video.IsPasswordProtected && !h.isVideoUnlocked(c, video.Slug) {
		c.JSON(http.StatusForbidden, gin.H{
			"error":              "Password required",
			"password_protected": true,
		})
		return
	}

	c.JSON(http.StatusOK, video)
}

// VerifyVideoPassword verifies video password
func (h *VideoHandler) VerifyVideoPassword(c *gin.Context) {
	slug := c.Param("slug")

	var req struct {
		Password string `json:"password" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Video not found"})
		return
	}

	if !h.videoService.VerifyPassword(video, req.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
		return
	}

	// Save to session - use individual key for each video
	session, _ := middleware.VideoSessionStore.Get(c.Request, middleware.VideoSessionName)
	session.Values["video_"+slug] = true
	if err := session.Save(c.Request, c.Writer); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save session"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true})
}

// ServeHLSPlaylist serves m3u8 playlist
func (h *VideoHandler) ServeHLSPlaylist(c *gin.Context) {
	slug := c.Param("slug")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	// Check access permission
	if video.IsPasswordProtected && !h.isVideoUnlocked(c, video.Slug) {
		c.Status(http.StatusForbidden)
		return
	}

	h.serveHLSFile(c, video.HLSPath)
}

// ServeHLSSegment serves HLS segment files
func (h *VideoHandler) ServeHLSSegment(c *gin.Context) {
	slug := c.Param("slug")
	segment := c.Param("segment")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	// Check access permission
	if video.IsPasswordProtected && !h.isVideoUnlocked(c, video.Slug) {
		c.Status(http.StatusForbidden)
		return
	}

	h.serveHLSFile(c, filepath.Join(filepath.Dir(video.HLSPath), filepath.Base(segment)))
}

// Set explicitly: Debian's MIME table maps .ts to Qt translation files.
var hlsContentTypes = map[string]string{
	".m3u8": "application/vnd.apple.mpegurl",
	".ts":   "video/mp2t",
	".jpg":  "image/jpeg",
}

func (h *VideoHandler) serveHLSFile(c *gin.Context, path string) {
	contentType, ok := hlsContentTypes[filepath.Ext(path)]
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	if _, err := os.Stat(path); err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Content-Type", contentType)
	// HLS output never changes; "private" keeps password-protected videos out of shared caches.
	c.Header("Cache-Control", "private, max-age=604800")
	c.File(path)
}

// subtitleStyle builds the CSS variables used by watch.css. The values come from
// config.yaml; html/template would otherwise reject anything like rgba(...).
func subtitleStyle(cfg config.SubtitleConfig) template.CSS {
	return template.CSS(fmt.Sprintf(":root {--cue-background: %s; --cue-chinese-color: %s; --cue-chinese-font: %s; --cue-original-color: %s; --cue-original-font: %s;}",
		cfg.Background, cfg.ChineseColor, cfg.ChineseFont, cfg.OriginalColor, cfg.OriginalFont))
}

// formatDuration formats seconds as m:ss or h:mm:ss, empty when unknown.
func formatDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

// DownloadVideo sends the original uploaded file as an attachment
func (h *VideoHandler) DownloadVideo(c *gin.Context) {
	slug := c.Param("slug")

	video, err := h.videoService.GetVideoBySlug(slug)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	// Check access permission
	if video.IsPasswordProtected && !h.isVideoUnlocked(c, video.Slug) {
		c.Status(http.StatusForbidden)
		return
	}

	if !originalExists(video) {
		c.Status(http.StatusNotFound)
		return
	}

	filename := video.OriginalFilename
	if filename == "" {
		filename = filepath.Base(video.OriginalPath)
	}
	// FormatMediaType handles quoting and RFC 2231 encoding of non-ASCII names
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
	if disposition == "" {
		disposition = "attachment"
	}
	c.Header("Content-Disposition", disposition)
	c.File(video.OriginalPath)
}

// originalExists reports whether the original file is still on disk
// (older videos may only have their HLS output left).
func originalExists(video *models.Video) bool {
	if video.OriginalPath == "" {
		return false
	}
	info, err := os.Stat(video.OriginalPath)
	return err == nil && info.Mode().IsRegular()
}

func (h *VideoHandler) isVideoUnlocked(c *gin.Context, slug string) bool {
	session, err := middleware.VideoSessionStore.Get(c.Request, middleware.VideoSessionName)
	if err != nil {
		return false
	}

	unlocked, ok := session.Values["video_"+slug].(bool)
	return ok && unlocked
}
