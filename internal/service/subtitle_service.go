package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/adamscao/videoshare/internal/config"
	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
)

// ErrSubtitleBusy is returned when a video already has a subtitle job queued or running.
var ErrSubtitleBusy = errors.New("该视频的字幕正在生成中")

// SubtitleService generates subtitles in four steps:
//
//	subtitle_audio.go      audio -> transcript with word timestamps
//	subtitle_cues.go       words -> readable lines (subtitle_punctuate.go helps for Chinese)
//	subtitle_translate.go  one Chinese line per original line
//	subtitle_vtt.go        WebVTT
//
// Lines are cut before translation and never regrouped afterwards, so original
// text, translation and timing cannot drift apart.
type SubtitleService struct {
	config *config.Config
	ai     *aiClient

	jobMu   sync.Mutex // one job at a time: ffmpeg + API calls
	stateMu sync.Mutex
	jobs    map[uint]string // SubtitleQueued or SubtitleProcessing
}

func NewSubtitleService(cfg *config.Config) *SubtitleService {
	return &SubtitleService{
		config: cfg,
		ai:     newAIClient(cfg.AI),
		jobs:   make(map[uint]string),
	}
}

// RecoverInterrupted continues the queue after a restart. The job that was
// running is marked as failed instead, in case it is what brought the service down.
func (s *SubtitleService) RecoverInterrupted() {
	database.DB.Model(&models.Video{}).
		Where("subtitle_status = ?", models.SubtitleProcessing).
		Updates(map[string]interface{}{
			"subtitle_status": models.SubtitleFailed,
			"subtitle_error":  "服务重启，任务中断，请重试",
		})

	var ids []uint
	database.DB.Model(&models.Video{}).Where("subtitle_status = ?", models.SubtitleQueued).
		Order("created_at DESC").Pluck("id", &ids)
	for _, id := range ids {
		if err := s.Start(id); err != nil && !errors.Is(err, ErrSubtitleBusy) {
			setSubtitleState(id, models.SubtitleFailed, err.Error())
		}
	}
}

// Start queues subtitle generation in the background. Progress is stored in
// the video's subtitle_status / subtitle_error columns.
func (s *SubtitleService) Start(videoID uint) error {
	if s.config.AI.APIKey == "" {
		return errors.New("未配置 ai.api_key")
	}

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.jobs[videoID] != "" {
		return ErrSubtitleBusy
	}
	s.jobs[videoID] = models.SubtitleQueued
	setSubtitleState(videoID, models.SubtitleQueued, "")

	go func() {
		s.jobMu.Lock()
		defer s.jobMu.Unlock()

		s.stateMu.Lock()
		if s.jobs[videoID] == "" { // cancelled while waiting
			s.stateMu.Unlock()
			return
		}
		s.jobs[videoID] = models.SubtitleProcessing
		setSubtitleState(videoID, models.SubtitleProcessing, "")
		s.stateMu.Unlock()

		err := s.generate(videoID)

		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		delete(s.jobs, videoID)
		if err != nil {
			log.Printf("subtitle: video %d failed: %v", videoID, err)
			setSubtitleState(videoID, models.SubtitleFailed, err.Error())
			return
		}
		setSubtitleState(videoID, "", "")
	}()
	return nil
}

// Cancel drops a waiting job. It returns false when the job is already running.
func (s *SubtitleService) Cancel(videoID uint) bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	switch s.jobs[videoID] {
	case models.SubtitleProcessing:
		return false
	case models.SubtitleQueued:
		delete(s.jobs, videoID)
		setSubtitleState(videoID, "", "")
	}
	return true
}

// CancelQueued drops all waiting jobs and returns how many there were.
func (s *SubtitleService) CancelQueued() int {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	cancelled := 0
	for id, state := range s.jobs {
		if state == models.SubtitleQueued {
			delete(s.jobs, id)
			setSubtitleState(id, "", "")
			cancelled++
		}
	}
	return cancelled
}

func setSubtitleState(videoID uint, status, message string) {
	database.DB.Model(&models.Video{}).Where("id = ?", videoID).Updates(map[string]interface{}{
		"subtitle_status": status,
		"subtitle_error":  message,
	})
}

func (s *SubtitleService) generate(videoID uint) error {
	var video models.Video
	if err := database.DB.First(&video, videoID).Error; err != nil {
		return err
	}

	transcript, err := s.loadOrTranscribe(&video)
	if err != nil {
		return err
	}

	chinese := transcript.isChinese()
	if chinese {
		s.ai.punctuate(transcript)
	}
	cues := buildCues(transcript)
	if len(cues) == 0 {
		return errors.New("没有识别到语音")
	}

	if !chinese {
		if err := s.ai.translateCues(cues, video.Title); err != nil {
			return fmt.Errorf("翻译失败: %w", err)
		}
	}

	return s.save(&video, []byte(renderVTT(cues)))
}

// loadOrTranscribe reuses the cached transcript when there is one, so that
// regenerating a subtitle only costs the translation.
func (s *SubtitleService) loadOrTranscribe(video *models.Video) (*Transcript, error) {
	cachePath := s.transcriptPath(video.Slug)
	if data, err := os.ReadFile(cachePath); err == nil {
		var cached Transcript
		if json.Unmarshal(data, &cached) == nil && len(cached.Segments) > 0 {
			return &cached, nil
		}
	}

	// Older videos may only have their HLS output left.
	source := video.OriginalPath
	if info, err := os.Stat(source); err != nil || !info.Mode().IsRegular() {
		source = video.HLSPath
	}

	transcript, err := s.transcribe(source)
	if err != nil {
		return nil, fmt.Errorf("语音识别失败: %w", err)
	}

	if data, err := json.Marshal(transcript); err == nil {
		if err := os.WriteFile(cachePath, data, 0644); err != nil {
			log.Printf("subtitle: cannot cache transcript: %v", err)
		}
	}
	return transcript, nil
}

// SaveUploaded stores a user-provided SRT or VTT file for a video.
func (s *SubtitleService) SaveUploaded(video *models.Video, content []byte) error {
	if err := s.save(video, []byte(normalizeSubtitle(content))); err != nil {
		return err
	}
	setSubtitleState(video.ID, "", "")
	return nil
}

func (s *SubtitleService) save(video *models.Video, vtt []byte) error {
	path := filepath.Join(s.config.Storage.SubtitlesDir, video.Slug+".vtt")
	if err := os.WriteFile(path, vtt, 0644); err != nil {
		return fmt.Errorf("failed to save subtitle: %w", err)
	}
	return database.DB.Model(video).Update("subtitle_path", path).Error
}

func (s *SubtitleService) transcriptPath(slug string) string {
	return filepath.Join(s.config.Storage.SubtitlesDir, slug+"_whisper.json")
}
