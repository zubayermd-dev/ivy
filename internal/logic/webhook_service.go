package logic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/template"
	"time"

	"github.com/zubayermd-dev/ivy/internal/model"
	"github.com/zubayermd-dev/ivy/internal/repository"
	"github.com/zubayermd-dev/ivy/pkg/logger"
	"gorm.io/gorm"
)

type WebhookService struct {
	repo *repository.WebhookRepository
	db   *gorm.DB
}

func NewWebhookService(repo *repository.WebhookRepository, db *gorm.DB) *WebhookService {
	return &WebhookService{repo: repo, db: db}
}

func (s *WebhookService) Dispatch(sms *model.SMS) {
	webhooks, err := s.repo.FindByICCID(sms.ICCID)
	if err != nil {
		logger.Log.Errorf("Failed to fetch webhooks for ICCID %s: %v", sms.ICCID, err)
		return
	}

	for _, wh := range webhooks {
		go s.sendWebhook(wh, sms)
	}
}

func (s *WebhookService) sendWebhook(wh model.Webhook, sms *model.SMS) {
	// 1. Render Template
	content := sms.Content
	if wh.Template != "" {
		tmpl, err := template.New("msg").Parse(wh.Template)
		if err != nil {
			logger.Log.Warnf("Webhook %d template parse error: %v", wh.ID, err)
		} else {
			var buf bytes.Buffer
			if err := tmpl.Execute(&buf, sms); err != nil {
				logger.Log.Warnf("Webhook %d template execute error: %v", wh.ID, err)
			} else {
				content = buf.String()
			}
		}
	}

	// 2. Format Payload based on Platform
	var payload []byte
	var err error

	platform := wh.Platform
	if platform == "telegram" && strings.Contains(wh.URL, "slack.com") {
		platform = "slack"
	}
	switch platform {
	case "telegram":
		body := map[string]interface{}{
			"text":       content,
			"parse_mode": "Markdown",
		}
		if wh.ChannelID != "" {
			body["chat_id"] = wh.ChannelID
		}
		payload, err = json.Marshal(body)
	case "slack":
		payload, err = json.Marshal(map[string]interface{}{"text": content})
	default:
		body := map[string]interface{}{
			"text": content,
			"sms":  sms,
		}
		payload, err = json.Marshal(body)
	}

	if err != nil {
		logger.Log.Errorf("Failed to marshal webhook payload: %v", err)
		return
	}

	// 3. Send Request with retry (3 attempts, exponential backoff)
	client := &http.Client{Timeout: 10 * time.Second}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		req, rerr := http.NewRequestWithContext(ctx, "POST", wh.URL, bytes.NewBuffer(payload))
		if rerr == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if rerr != nil {
			cancel()
			lastErr = rerr
			logger.Log.Errorf("Failed to create request (attempt %d): %v", attempt, rerr)
			s.logAttempt(wh, sms, attempt, rerr.Error())
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
			}
			continue
		}
		resp, derr := client.Do(req)
		cancel()
		if derr != nil {
			lastErr = derr
			logger.Log.Errorf("Failed to send webhook to %s (attempt %d): %v", wh.URL, attempt, derr)
			s.logAttempt(wh, sms, attempt, derr.Error())
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
			}
			continue
		}

		body, _ := io.ReadAll(resp.Body)
		if err := resp.Body.Close(); err != nil {
			logger.Log.Warnf("Failed to close webhook response body: %v", err)
		}

		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			logger.Log.Errorf("Webhook %s returned status %d (attempt %d)", wh.URL, attempt, resp.StatusCode)
			s.logAttempt(wh, sms, attempt, fmt.Sprintf("%d: %s", resp.StatusCode, string(body)))
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
			}
			continue
		}

		logger.Log.Infof("Webhook sent to %s", wh.URL)
		break
	}

	if lastErr != nil {
		logger.Log.Errorf("Webhook %s failed after 3 attempts: %v", wh.URL, lastErr)
	}
}

func (s *WebhookService) logAttempt(wh model.Webhook, sms *model.SMS, attempt int, response string) {
	logEntry := &model.WebhookLog{
		WebhookID: wh.ID,
		SMSID:     sms.ID,
		Status:    attempt,
		Response:  response,
		Attempt:   attempt,
		CreatedAt: time.Now(),
	}
	if err := s.db.Create(logEntry).Error; err != nil {
		logger.Log.Warnf("Failed to log webhook attempt: %v", err)
	}
}
