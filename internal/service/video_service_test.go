package service

import (
	"os"
	"path/filepath"
	"strings"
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

func TestTags(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	s := NewVideoService(&config.Config{}, nil)
	tagsOf := func(slug string) string {
		v, err := s.GetVideoBySlug(slug)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(v.Tags, ",")
	}

	database.DB.Create(&models.Video{Slug: "a", Tags: models.Tags{"旅行", "家庭"}})
	b := models.Video{Slug: "b"}
	database.DB.Create(&b)
	database.DB.Exec("UPDATE videos SET tags = NULL WHERE slug = 'b'") // a video from before tags existed

	if got := tagsOf("a"); got != "旅行,家庭" {
		t.Errorf("a: %q", got)
	}
	if got := tagsOf("b"); got != "" {
		t.Errorf("b: %q", got)
	}
	for _, c := range []struct {
		tags models.Tags
		want string
	}{{models.Tags{"家庭"}, "家庭"}, {nil, "家庭"}, {models.Tags{}, ""}, {models.Tags{"家庭"}, "家庭"}} {
		if err := s.UpdateVideo(b.ID, "t", "", c.tags, false, ""); err != nil {
			t.Fatal(err)
		}
		if got := tagsOf("b"); got != c.want {
			t.Errorf("after update with %v: %q, want %q", c.tags, got, c.want)
		}
	}
	if got := strings.Join(s.AllTags(), ","); got != "家庭,旅行" {
		t.Errorf("AllTags: %q", got)
	}
}
