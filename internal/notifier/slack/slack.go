package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/notifier"
	"github.com/sergeybataev/wilma-hub/internal/store"
)

const maxSlackChunk = 2900

// Adapter implements notifier.Notifier for Slack Web API (chat.postMessage) and Incoming Webhooks.
type Adapter struct {
	http    *http.Client
	apiBase string
}

// New creates a Slack notifier adapter.
func New() *Adapter {
	return &Adapter{
		http:    &http.Client{Timeout: 30 * time.Second},
		apiBase: "https://slack.com/api",
	}
}

func (a *Adapter) Kind() string { return "slack" }

func (a *Adapter) SendUrgentAlert(ctx context.Context, target store.DeliveryTarget, alert notifier.UrgentAlertMessage) (notifier.ExternalMessageRef, error) {
	text := fmt.Sprintf("*[%s] %s*\n*%s*\n%s", alert.Urgency, alert.StudentName, alert.Title, alert.Summary)
	if alert.Deadline != "" {
		text += fmt.Sprintf("\n*Deadline:* %s", alert.Deadline)
	}
	if alert.SuggestedReplyFI != "" {
		text += fmt.Sprintf("\n*Draft reply (FI):* `%s`", alert.SuggestedReplyFI)
	}
	ts, err := a.post(ctx, target, text)
	return notifier.ExternalMessageRef{Channel: "slack", MessageID: ts}, err
}

func (a *Adapter) SendDailyDigest(ctx context.Context, target store.DeliveryTarget, digest notifier.DailyDigestMessage) (notifier.ExternalMessageRef, error) {
	// Strip HTML tags cleanly for Slack mrkdwn.
	plain := stripHTMLTags(notifier.RenderDigestHTML(digest))
	var lastTS string
	for _, ch := range notifier.ChunkText(plain, maxSlackChunk) {
		ts, err := a.post(ctx, target, ch)
		if err != nil {
			return notifier.ExternalMessageRef{Channel: "slack", MessageID: lastTS}, err
		}
		lastTS = ts
	}
	return notifier.ExternalMessageRef{Channel: "slack", MessageID: lastTS}, nil
}

func (a *Adapter) SendMonthlyReport(ctx context.Context, target store.DeliveryTarget, report notifier.MonthlyReportMessage) (notifier.ExternalMessageRef, error) {
	full := fmt.Sprintf("*Monthly School Report — %s (%04d-%02d)*\n\n%s",
		report.StudentName, report.Year, int(report.Month), report.MarkdownBody)
	var lastTS string
	for _, ch := range notifier.ChunkText(full, maxSlackChunk) {
		ts, err := a.post(ctx, target, ch)
		if err != nil {
			return notifier.ExternalMessageRef{Channel: "slack", MessageID: lastTS}, err
		}
		lastTS = ts
	}
	return notifier.ExternalMessageRef{Channel: "slack", MessageID: lastTS}, nil
}

func (a *Adapter) StartInteractive(_ context.Context, _ []store.DeliveryTarget, _ notifier.CommandHandler) error {
	// Slack interactive events are delivered via HTTP webhooks if enabled; no background poller needed.
	return nil
}

func (a *Adapter) post(ctx context.Context, target store.DeliveryTarget, text string) (string, error) {
	if strings.HasPrefix(target.DestinationID, "https://") {
		payload, _ := json.Marshal(map[string]string{"text": text})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.DestinationID, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := a.http.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return "", fmt.Errorf("slack webhook HTTP %d: %s", resp.StatusCode, string(b))
		}
		return "", nil
	}

	token, err := config.ResolveEnv(target.TokenEnv)
	if err != nil {
		return "", fmt.Errorf("slack token (%s): %w", target.TokenEnv, err)
	}
	payload, _ := json.Marshal(map[string]any{
		"channel": target.DestinationID,
		"text":    text,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.apiBase+"/chat.postMessage", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		TS    string `json:"ts"`
	}
	if err := json.Unmarshal(data, &res); err != nil || !res.OK {
		return "", fmt.Errorf("slack chat.postMessage error: %s (HTTP %d)", res.Error, resp.StatusCode)
	}
	return res.TS, nil
}

func stripHTMLTags(s string) string {
	r := strings.NewReplacer("<b>", "*", "</b>", "*", "<code>", "`", "</code>", "`", "&amp;", "&", "&lt;", "<", "&gt;", ">")
	return r.Replace(s)
}
