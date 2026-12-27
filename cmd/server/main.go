package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/handler"
	"github.com/adamscao/videoshare/internal/middleware"
	"github.com/adamscao/videoshare/internal/service"
	"github.com/gin-gonic/gin"
)

func main() {
	// Command line flags
	configPath := flag.String("config", "config.yaml", "Path to config file")
	initAdmin := flag.Bool("init-admin", false, "Initialize admin user")
	flag.Parse()

	if os.Getenv(gin.EnvGinMode) == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	// Load configuration
	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// Initialize database
	if err := database.InitDB(cfg.Database.Path); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	// Create required directories
	if err := createRequiredDirectories(cfg); err != nil {
		log.Fatalf("Failed to create directories: %v", err)
	}

	// Initialize sessions
	middleware.InitSessions(cfg)

	// Initialize admin if requested
	if *initAdmin {
		initializeAdmin()
		return
	}

	// Initialize services
	hlsService := service.NewHLSService(cfg)
	videoService := service.NewVideoService(cfg, hlsService)
	importService := service.NewImportService(cfg, videoService)
	authService := service.NewAuthService()
	subtitleService := service.NewSubtitleService(cfg)

	// Initialize handlers
	authHandler := handler.NewAuthHandler(authService)
	uploadHandler := handler.NewUploadHandler(cfg, videoService, subtitleService)
	videoHandler := handler.NewVideoHandler(cfg, videoService)
	adminHandler := handler.NewAdminHandler(videoService, importService, subtitleService)

	subtitleService.RecoverInterrupted()
	go videoService.BackfillPosters()

	// Setup router
	r := setupRouter(cfg, authHandler, uploadHandler, videoHandler, adminHandler)

	// Start server
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	log.Printf("Starting server on %s", addr)
	if err := r.Run(addr); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}

func setupRouter(
	cfg *config.Config,
	authHandler *handler.AuthHandler,
	uploadHandler *handler.UploadHandler,
	videoHandler *handler.VideoHandler,
	adminHandler *handler.AdminHandler,
) *gin.Engine {
	r := gin.New()
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
		// one line per HLS segment would drown everything else
		Skip: func(c *gin.Context) bool {
			return strings.HasPrefix(c.Request.URL.Path, "/hls/") && c.Writer.Status() < 400
		},
	}), gin.Recovery())

	// Set custom template functions
	funcMap := template.FuncMap{
		"asset": assetURL,
		"divf": func(a interface{}, b interface{}) float64 {
			var af, bf float64
			switch v := a.(type) {
			case int:
				af = float64(v)
			case int64:
				af = float64(v)
			case float64:
				af = v
			case float32:
				af = float64(v)
			}
			switch v := b.(type) {
			case int:
				bf = float64(v)
			case int64:
				bf = float64(v)
			case float64:
				bf = v
			case float32:
				bf = float64(v)
			}
			if bf == 0 {
				return 0
			}
			return af / bf
		},
	}

	// Load all templates manually
	tmpl := template.Must(template.New("").Funcs(funcMap).ParseGlob("web/templates/*.html"))
	tmpl = template.Must(tmpl.ParseGlob("web/templates/admin/*.html"))
	r.SetHTMLTemplate(tmpl)

	// Serve static files
	r.Static("/static", "./web/static")

	// Public routes
	r.GET("/", func(c *gin.Context) {
		c.Redirect(302, "/upload")
	})

	// Upload instructions for AI agents and scripts
	r.GET("/llms.txt", handler.ServeLLMsTxt)

	// Upload routes
	r.GET("/upload", uploadHandler.ShowUploadPage)
	r.POST("/api/upload", uploadHandler.UploadVideo)

	// Video watch routes
	r.GET("/v/:slug", videoHandler.ShowVideoPage)
	r.GET("/api/video/:slug/info", videoHandler.GetVideoInfo)
	r.GET("/api/video/:slug/status", videoHandler.GetVideoStatus)
	r.GET("/api/video/:slug/download", videoHandler.DownloadVideo)
	r.POST("/api/video/:slug/verify", videoHandler.VerifyVideoPassword)

	// HLS streaming routes
	r.GET("/hls/:slug/playlist.m3u8", videoHandler.ServeHLSPlaylist)
	r.GET("/hls/:slug/:segment", videoHandler.ServeHLSSegment)

	// Subtitle file serving
	r.GET("/subtitles/:filename", func(c *gin.Context) {
		filename := c.Param("filename")
		if filepath.Ext(filename) != ".vtt" {
			c.Status(http.StatusNotFound)
			return
		}
		subtitlePath := filepath.Join(cfg.Storage.SubtitlesDir, filename)
		c.Header("Content-Type", "text/vtt; charset=utf-8")
		c.Header("Cache-Control", "no-cache")
		c.File(subtitlePath)
	})

	// Admin auth routes
	r.GET("/admin/login", authHandler.ShowLoginPage)
	r.POST("/api/admin/login", authHandler.Login)
	r.POST("/api/admin/logout", authHandler.Logout)

	// Admin protected routes
	admin := r.Group("/admin")
	admin.Use(middleware.AuthRequired())
	{
		admin.GET("/dashboard", adminHandler.ShowDashboard)
	}

	adminAPI := r.Group("/api/admin")
	adminAPI.Use(middleware.AuthRequired())
	{
		adminAPI.GET("/videos", adminHandler.GetVideos)
		adminAPI.GET("/videos/:id", adminHandler.GetVideo)
		adminAPI.PUT("/videos/:id", adminHandler.UpdateVideo)
		adminAPI.DELETE("/videos/:id", adminHandler.DeleteVideo)
		adminAPI.POST("/videos/batch", adminHandler.BatchVideos)
		adminAPI.POST("/subtitles/cancel", adminHandler.CancelSubtitles)
		adminAPI.POST("/import", adminHandler.ImportVideos)
		adminAPI.GET("/import/progress", adminHandler.GetImportProgress)
		adminAPI.GET("/settings", adminHandler.GetSettings)
		adminAPI.PUT("/settings", adminHandler.UpdateSettings)
		adminAPI.POST("/videos/:id/generate-subtitle", adminHandler.GenerateSubtitle)
		adminAPI.POST("/videos/:id/upload-subtitle", adminHandler.UploadSubtitle)
	}

	return r
}

// assetURL adds a content hash, so browsers fetch a changed file right away
// and can cache it otherwise.
func assetURL(path string) string {
	data, err := os.ReadFile(filepath.Join("web", path))
	if err != nil {
		return path
	}
	return fmt.Sprintf("%s?v=%x", path, sha256.Sum256(data))[:len(path)+3+12]
}

func initializeAdmin() {
	var username, password string

	fmt.Print("Enter admin username: ")
	fmt.Scanln(&username)

	fmt.Print("Enter admin password: ")
	fmt.Scanln(&password)

	if username == "" || password == "" {
		log.Fatal("Username and password cannot be empty")
	}

	authService := service.NewAuthService()
	if err := authService.CreateAdmin(username, password); err != nil {
		log.Fatalf("Failed to create admin: %v", err)
	}

	fmt.Println("Admin user created successfully!")
}

func createRequiredDirectories(cfg *config.Config) error {
	dirs := []string{
		cfg.Storage.VideosDir,
		cfg.Storage.OriginalsDir,
		cfg.Storage.HLSDir,
		cfg.Storage.ImportDir,
		cfg.Storage.SubtitlesDir,
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}

	return nil
}
