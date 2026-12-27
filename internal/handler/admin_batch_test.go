package handler

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
	"github.com/adamscao/videoshare/internal/service"
	"github.com/gin-gonic/gin"
)

func TestBatchVideos(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	if err := database.InitDB(filepath.Join(dir, "test.db")); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Storage: config.StorageConfig{HLSDir: filepath.Join(dir, "hls"), SubtitlesDir: dir}}
	h := NewAdminHandler(service.NewVideoService(cfg, nil), nil, service.NewSubtitleService(cfg))
	r := gin.New()
	r.POST("/batch", h.BatchVideos)

	for _, v := range []models.Video{
		{Slug: "a"},
		{Slug: "b", Tags: models.Tags{"AI", "2", "3", "4", "5"}},
		{Slug: "c", Tags: models.Tags{"AI"}, SubtitlePath: "x"},
	} {
		database.DB.Create(&v)
	}
	run := func(body string, code, done, skipped, failed int) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/batch", strings.NewReader(body)))
		var got struct {
			Done, Skipped int
			Errors        []batchError
		}
		json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != code || got.Done != done || got.Skipped != skipped || len(got.Errors) != failed {
			t.Errorf("%s -> %d %s", body, w.Code, w.Body)
		}
	}
	tags := func(id uint) string {
		var v models.Video
		database.DB.First(&v, id)
		return strings.Join(v.Tags, ",")
	}

	run(`{"ids":[1,2,3],"action":"add-tags","tags":["ai","新"]}`, 200, 2, 0, 1)
	if tags(1) != "ai,新" || tags(2) != "AI,2,3,4,5" || tags(3) != "AI,新" {
		t.Errorf("after add: %q %q %q", tags(1), tags(2), tags(3))
	}
	run(`{"ids":[2],"action":"add-tags","tags":["ai"]}`, 200, 0, 1, 0)
	run(`{"ids":[1,2,3],"action":"remove-tags","tags":["新","2"]}`, 200, 3, 0, 0)
	if tags(1) != "ai" || tags(2) != "AI,3,4,5" || tags(3) != "AI" {
		t.Errorf("after remove: %q %q %q", tags(1), tags(2), tags(3))
	}
	run(`{"ids":[1,3],"action":"generate-subtitles"}`, 200, 0, 1, 1) // no API key; 3 has one already
	run(`{"ids":[1,99],"action":"delete"}`, 200, 1, 0, 1)
	run(`{"ids":[],"action":"delete"}`, 400, 0, 0, 0)
	run(`{"ids":[2],"action":"add-tags","tags":[]}`, 400, 0, 0, 0)
	run(`{"ids":[2],"action":"nope"}`, 400, 0, 0, 0)

	var left int64
	database.DB.Model(&models.Video{}).Count(&left)
	if left != 2 {
		t.Errorf("%d videos left, want 2", left)
	}
}
