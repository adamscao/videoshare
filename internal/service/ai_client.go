package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/adamscao/videoshare/internal/config"
)

const aiMaxAttempts = 4

// aiClient talks to an OpenAI-compatible API (DeepInfra by default).
type aiClient struct {
	cfg        config.AIConfig
	http       *http.Client
	retryDelay time.Duration
}

func newAIClient(cfg config.AIConfig) *aiClient {
	return &aiClient{
		cfg:        cfg,
		http:       &http.Client{Timeout: 5 * time.Minute},
		retryDelay: 2 * time.Second,
	}
}

// post sends a request, retrying on network errors, 429 and 5xx.
func (c *aiClient) post(path, contentType string, body []byte, out interface{}) error {
	var lastErr error
	for attempt := 0; attempt < aiMaxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(c.retryDelay << (attempt - 1))
		}

		req, err := http.NewRequest(http.MethodPost, c.cfg.APIBase+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)

		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return json.Unmarshal(data, out)
		}

		lastErr = fmt.Errorf("API 返回 %d: %.300s", resp.StatusCode, data)
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return lastErr
		}
	}
	return lastErr
}

func (c *aiClient) transcribeFile(audioPath string) (*Transcript, error) {
	audio, err := os.ReadFile(audioPath)
	if err != nil {
		return nil, err
	}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", filepath.Base(audioPath))
	if err != nil {
		return nil, err
	}
	part.Write(audio)
	w.WriteField("model", c.cfg.WhisperModel)
	w.WriteField("response_format", "verbose_json")
	w.WriteField("timestamp_granularities[]", "segment")
	w.WriteField("timestamp_granularities[]", "word")
	if err := w.Close(); err != nil {
		return nil, err
	}

	var t Transcript
	if err := c.post("/audio/transcriptions", w.FormDataContentType(), body.Bytes(), &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// chatJSON asks the translation model for a JSON object and returns the raw reply.
func (c *aiClient) chatJSON(system, user string) (string, error) {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	body, err := json.Marshal(map[string]interface{}{
		"model":            c.cfg.TranslationModel,
		"messages":         []message{{"system", system}, {"user", user}},
		"response_format":  map[string]string{"type": "json_object"},
		"temperature":      0.2,
		"max_tokens":       8000,
		"reasoning_effort": "none",
	})
	if err != nil {
		return "", err
	}

	var resp struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
	}
	if err := c.post("/chat/completions", "application/json", body, &resp); err != nil {
		return "", err
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("API 没有返回内容")
	}
	return resp.Choices[0].Message.Content, nil
}
