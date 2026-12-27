package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
)

func TestSubtitleQueue(t *testing.T) {
	dir := t.TempDir()
	if err := database.InitDB(filepath.Join(dir, "test.db")); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AI: config.AIConfig{APIKey: "x"}, Storage: config.StorageConfig{SubtitlesDir: dir}}
	s := NewSubtitleService(cfg)
	status := func(id uint) string {
		var v models.Video
		database.DB.First(&v, id)
		return v.SubtitleStatus
	}
	waitFor := func(id uint, want string) {
		t.Helper()
		for i := 0; i < 200 && status(id) != want; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if got := status(id); got != want {
			t.Fatalf("video %d: %q, want %q", id, got, want)
		}
	}
	for _, v := range []models.Video{
		{Slug: "a"}, {Slug: "b"},
		{Slug: "c", SubtitleStatus: models.SubtitleQueued},
		{Slug: "d", SubtitleStatus: models.SubtitleProcessing},
	} {
		database.DB.Create(&v)
	}

	s.jobMu.Lock() // stands for a job that is running
	if err := s.Start(1); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(1); err != ErrSubtitleBusy {
		t.Errorf("second start: %v", err)
	}
	s.Start(2)
	s.RecoverInterrupted()
	for id, want := range map[uint]string{1: "queued", 2: "queued", 3: "queued", 4: "failed"} {
		if got := status(id); got != want {
			t.Errorf("video %d: %q, want %q", id, got, want)
		}
	}
	if !s.Cancel(1) || status(1) != "" {
		t.Error("queued job not cancelled")
	}
	if n := s.CancelQueued(); n != 2 {
		t.Errorf("cancelled %d, want 2", n)
	}
	s.Start(2) // again, while its cancelled goroutine still waits
	s.jobMu.Unlock()
	waitFor(2, "failed") // it ran: there is no source file
	time.Sleep(50 * time.Millisecond)
	if status(1) != "" || status(3) != "" {
		t.Error("a cancelled job ran")
	}

	s.stateMu.Lock()
	s.jobs[1] = models.SubtitleProcessing
	s.stateMu.Unlock()
	if s.Cancel(1) {
		t.Error("running job was cancelled")
	}
}
