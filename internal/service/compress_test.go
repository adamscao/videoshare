package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
)

func TestImportCompression(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	cfg := &config.Config{
		FFmpeg: config.FFmpegConfig{Path: "ffmpeg", FFprobePath: "ffprobe", HLSTime: 10, HLSSegmentFilename: "segment_%03d.ts"},
		Storage: config.StorageConfig{
			VideosDir: dir, HLSDir: filepath.Join(dir, "hls"), OriginalsDir: filepath.Join(dir, "originals"), ImportDir: filepath.Join(dir, "import"),
		},
	}
	for _, d := range []string{cfg.Storage.HLSDir, cfg.Storage.OriginalsDir, cfg.Storage.ImportDir} {
		os.MkdirAll(d, 0755)
	}
	if err := database.InitDB(filepath.Join(dir, "test.db")); err != nil {
		t.Fatal(err)
	}
	// The same 150s of video, once far larger than it needs to be.
	generate := func(path string, video ...string) {
		args := append([]string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:r=8:d=150", "-f", "lavfi", "-i", "sine=d=150",
			"-c:a", "aac", "-b:a", "32k", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast"}, video...)
		if out, err := exec.Command("ffmpeg", append(args, path)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	generate(filepath.Join(cfg.Storage.ImportDir, "large.mp4"), "-crf", "5")
	generate(filepath.Join(cfg.Storage.ImportDir, "small.mp4"), "-crf", "30")
	// A restart left this one half done.
	generate(filepath.Join(cfg.Storage.OriginalsDir, "interrupted.mkv"), "-crf", "5")
	database.DB.Create(&models.ImportLog{Filename: "interrupted.mkv", Status: "processing"})
	os.MkdirAll(filepath.Join(cfg.Storage.HLSDir, ".importing"), 0755)
	os.WriteFile(filepath.Join(cfg.Storage.HLSDir, ".importing", "segment_999.ts"), []byte("x"), 0644)

	hls := NewHLSService(cfg)
	s := NewImportService(cfg, NewVideoService(cfg, hls))
	if err := s.beginScan(); err != nil {
		t.Fatal(err)
	}
	if err := s.StartScan(); err == nil {
		t.Error("a second scan was started")
	}
	result, err := s.scanAndImport()
	if err != nil || result.Imported != 3 {
		t.Fatalf("%v %+v", err, result)
	}
	if p := s.GetProgress(); p.Status != "completed" || p.Current != "" {
		t.Errorf("progress: %+v", p)
	}

	for name, compressed := range map[string]bool{"large.mp4": true, "small.mp4": false, "interrupted.mkv": true} {
		var v models.Video
		if err := database.DB.Where("original_filename = ?", name).First(&v).Error; err != nil {
			t.Fatal(name, err)
		}
		original, err := os.Stat(v.OriginalPath)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := v.FileSize < original.Size()/2; got != compressed {
			t.Errorf("%s: %d of %d bytes, compressed should be %v", name, v.FileSize, original.Size(), compressed)
		}
		info, err := hls.GetVideoInfo(v.HLSPath)
		if err != nil || info.Duration < 149 || info.Duration > 151 {
			t.Errorf("%s: %v %+v", name, err, info)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(v.HLSPath), "segment_999.ts")); err == nil {
			t.Errorf("%s: contains a segment of the interrupted import", name)
		}
	}
	if left, _ := os.ReadDir(cfg.Storage.HLSDir); len(left) != 3 {
		t.Errorf("%d directories in %s, want 3", len(left), cfg.Storage.HLSDir)
	}
}
