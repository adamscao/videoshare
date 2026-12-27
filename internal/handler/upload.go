package handler

import (
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"path/filepath"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/middleware"
	"github.com/adamscao/videoshare/internal/models"
	"github.com/adamscao/videoshare/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type UploadHandler struct {
	config          *config.Config
	videoService    *service.VideoService
	subtitleService *service.SubtitleService
}

func NewUploadHandler(cfg *config.Config, videoService *service.VideoService, subtitleService *service.SubtitleService) *UploadHandler {
	return &UploadHandler{
		config:          cfg,
		videoService:    videoService,
		subtitleService: subtitleService,
	}
}

// ShowUploadPage shows upload page
func (h *UploadHandler) ShowUploadPage(c *gin.Context) {
	// Check upload permission
	if !h.checkUploadPermission(c) {
		c.HTML(http.StatusForbidden, "error.html", gin.H{
			"message": "Upload is restricted to administrators only",
		})
		return
	}

	// Tags in use are only suggested to the admin; visitors can still type their own
	tags := []string{}
	if isAdmin(c) {
		tags = h.videoService.AllTags()
	}
	c.HTML(http.StatusOK, "upload.html", gin.H{"tags": tags})
}

// UploadVideo handles video upload
func (h *UploadHandler) UploadVideo(c *gin.Context) {
	// Check upload permission
	if !h.checkUploadPermission(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Upload permission denied"})
		return
	}

	// Parse form data
	file, err := c.FormFile("video")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No video file provided"})
		return
	}

	// Check file size
	if file.Size > h.config.Upload.MaxSize {
		c.JSON(http.StatusBadRequest, gin.H{"error": "File too large"})
		return
	}

	title := c.PostForm("title")
	if title == "" {
		title = file.Filename
	}
	description := c.PostForm("description")
	// Tags over the limits are dropped: not worth failing a finished upload for
	tags, _ := models.ParseTags(c.PostFormArray("tags")...)

	// Get password protection settings
	passwordProtected := c.PostForm("password_protected") == "true"
	password := c.PostForm("password")

	// Determine upload type
	uploadType := "web"
	if isAdmin(c) {
		uploadType = "admin"
	}

	// Generate unique filename and save file
	ext := filepath.Ext(file.Filename)
	uniqueFilename := fmt.Sprintf("%s%s", uuid.New().String(), ext)
	savePath := filepath.Join(h.config.Storage.OriginalsDir, uniqueFilename)

	if err := c.SaveUploadedFile(file, savePath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save file"})
		return
	}

	// Save record and start transcoding in background
	video, err := h.videoService.CreateVideoAsync(
		savePath,
		file.Filename,
		title,
		description,
		tags,
		uploadType,
		passwordProtected,
		password,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("Failed to process video: %v", err)})
		return
	}

	// Handle subtitle file if provided
	subtitleFile, err := c.FormFile("subtitle")
	if err == nil && subtitleFile != nil {
		content, err := readFormFile(subtitleFile)
		if err == nil {
			err = h.subtitleService.SaveUploaded(video, content)
		}
		if err != nil {
			log.Printf("upload: subtitle for %s not saved: %v", video.Slug, err)
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"slug": video.Slug,
		"url":  baseURL(c) + "/v/" + video.Slug,
	})
}

func readFormFile(header *multipart.FileHeader) ([]byte, error) {
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// baseURL returns scheme://host of the request, honoring reverse proxy headers
func baseURL(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	return scheme + "://" + c.Request.Host
}

func isAdmin(c *gin.Context) bool {
	session, err := middleware.AdminSessionStore.Get(c.Request, middleware.AdminSessionName)
	return err == nil && session.Values["admin_id"] != nil
}

func (h *UploadHandler) checkUploadPermission(c *gin.Context) bool {
	// Check if admin is logged in
	if isAdmin(c) {
		return true
	}

	// Check system setting
	var setting models.Setting
	if err := database.DB.Where("key = ?", models.SettingUploadPermission).First(&setting).Error; err != nil {
		return true // Default to public if setting not found
	}

	return setting.Value == models.UploadPermissionPublic
}
