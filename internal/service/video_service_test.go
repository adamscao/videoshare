package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
)

func TestDeleteVideo(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Storage: config.StorageConfig{
		HLSDir: filepath.Join(dir, "hls"), SubtitlesDir: filepath.Join(dir, "subtitles"), OriginalsDir: filepath.Join(dir, "originals"),
	}}
	if err := database.InitDB(filepath.Join(dir, "test.db")); err != nil {
		t.Fatal(err)
	}
	write := func(path string) string {
		os.MkdirAll(filepath.Dir(path), 0755)
		if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	gone := func(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

	other := write(filepath.Join(cfg.Storage.HLSDir, "other", "playlist.m3u8"))
	s := NewVideoService(cfg, NewHLSService(cfg))

	t.Run("ready", func(t *testing.T) {
		files := []string{
			write(filepath.Join(cfg.Storage.HLSDir, "ok", "playlist.m3u8")),
			write(filepath.Join(cfg.Storage.OriginalsDir, "ok.mp4")),
			write(filepath.Join(cfg.Storage.SubtitlesDir, "ok.vtt")),
			write(filepath.Join(cfg.Storage.SubtitlesDir, "ok_whisper.json")),
		}
		v := models.Video{Slug: "ok", HLSPath: files[0], OriginalPath: files[1]}
		database.DB.Create(&v)
		if err := s.DeleteVideo(v.ID); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !gone(f) {
				t.Errorf("%s still exists", f)
			}
		}
	})

	t.Run("failed transcode has no hls_path", func(t *testing.T) {
		v := models.Video{Slug: "bad", Status: "failed", OriginalPath: filepath.Join(cfg.Storage.OriginalsDir, "missing.mp4")}
		database.DB.Create(&v)
		if err := s.DeleteVideo(v.ID); err != nil {
			t.Fatal(err)
		}
		if err := database.DB.First(&models.Video{}, v.ID).Error; err == nil {
			t.Error("record still exists")
		}
	})

	if gone(other) {
		t.Error("another video's files were deleted")
	}
}
