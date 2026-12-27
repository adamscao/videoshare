package handler

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/adamscao/videoshare/internal/database"
	"github.com/adamscao/videoshare/internal/models"
	"github.com/adamscao/videoshare/internal/service"
	"github.com/gin-gonic/gin"
)

type batchRequest struct {
	IDs       []uint   `json:"ids"`
	Action    string   `json:"action"` // add-tags, remove-tags, generate-subtitles, delete
	Tags      []string `json:"tags"`
	Overwrite bool     `json:"overwrite"` // generate-subtitles: also redo existing subtitles
}

type batchError struct {
	ID    uint   `json:"id"`
	Title string `json:"title"`
	Error string `json:"error"`
}

// errBatchSkip marks a video that needs nothing done.
var errBatchSkip = errors.New("skipped")

// BatchVideos applies one action to several videos. A video that fails does
// not stop the others; its reason is returned in "errors".
func (h *AdminHandler) BatchVideos(c *gin.Context) {
	var req batchRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	apply, err := h.batchAction(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	done, skipped := 0, 0
	failed := []batchError{}
	for _, id := range req.IDs {
		var video models.Video
		err := database.DB.First(&video, id).Error
		if err == nil {
			err = apply(&video)
		}
		switch {
		case err == nil:
			done++
		case errors.Is(err, errBatchSkip):
			skipped++
		default:
			failed = append(failed, batchError{ID: id, Title: video.Title, Error: err.Error()})
		}
	}
	c.JSON(http.StatusOK, gin.H{"done": done, "skipped": skipped, "errors": failed})
}

func (h *AdminHandler) batchAction(req batchRequest) (func(*models.Video) error, error) {
	switch req.Action {
	case "add-tags", "remove-tags":
		// Removing may name more tags than one video can have, so only adding is limited.
		if req.Action == "remove-tags" {
			if len(req.Tags) == 0 {
				return nil, errors.New("没有选择标签")
			}
			return func(video *models.Video) error {
				left := slices.DeleteFunc(slices.Clone(video.Tags), func(tag string) bool {
					return slices.ContainsFunc(req.Tags, func(t string) bool { return strings.EqualFold(t, tag) })
				})
				return saveTags(video, left)
			}, nil
		}
		tags, err := models.ParseTags(req.Tags...)
		if err != nil {
			return nil, err
		}
		if len(tags) == 0 {
			return nil, errors.New("没有填写标签")
		}
		return func(video *models.Video) error {
			merged, err := models.ParseTags(append(slices.Clone(video.Tags), tags...)...)
			if err != nil {
				return fmt.Errorf("%w，已有 %d 个，未改动", err, len(video.Tags))
			}
			return saveTags(video, merged)
		}, nil

	case "generate-subtitles":
		return func(video *models.Video) error {
			if video.SubtitlePath != "" && !req.Overwrite {
				return errBatchSkip
			}
			if video.Status != "ready" && video.Status != "" {
				return errors.New("视频还没有转码完成")
			}
			err := h.subtitleService.Start(video.ID)
			if errors.Is(err, service.ErrSubtitleBusy) {
				return errBatchSkip
			}
			return err
		}, nil

	case "delete":
		return func(video *models.Video) error { return h.deleteVideo(video.ID) }, nil
	}
	return nil, errors.New("Invalid action")
}

func saveTags(video *models.Video, tags models.Tags) error {
	if len(tags) == len(video.Tags) {
		return errBatchSkip // tags are only ever added or only removed, so same length means no change
	}
	return database.DB.Model(video).Update("tags", tags).Error
}

// deleteVideo refuses while a subtitle is being generated: the job would
// write its files again after the video is gone.
func (h *AdminHandler) deleteVideo(id uint) error {
	if !h.subtitleService.Cancel(id) {
		return service.ErrSubtitleBusy
	}
	return h.videoService.DeleteVideo(id)
}

// CancelSubtitles removes all waiting subtitle jobs; the running one finishes.
func (h *AdminHandler) CancelSubtitles(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"cancelled": h.subtitleService.CancelQueued()})
}
