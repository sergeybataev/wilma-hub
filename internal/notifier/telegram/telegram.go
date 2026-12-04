package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/notifier"
	"github.com/sergeybataev/wilma-hub/internal/store"
)

const maxTelegramChunk = 3900

// Adapter implements notifier.Notifier for the Telegram Bot API.
type Adapter struct {
	http    *http.Client
	apiBase string
	logger  *slog.Logger
}

// New creates a Telegram Bot API adapter.
func New(logger *slog.Logger) *Adapter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		http:    &http.Client{Timeout: 30 * time.Second},
		apiBase: "https://api.telegram.org",
		logger:  logger,
	}
}

func (a *Adapter) Kind() string { return "telegram" }

func (a *Adapter) SendUrgentAlert(ctx context.Context, target store.DeliveryTarget, alert notifier.UrgentAlertMessage) (notifier.ExternalMessageRef, error) {
	token, err := config.ResolveEnv(target.TokenEnv)
	if err != nil {
		return notifier.ExternalMessageRef{}, fmt.Errorf("telegram token (%s): %w", target.TokenEnv, err)
	}
	text := notifier.RenderUrgentAlertHTML(alert)
	var replyMarkup any
	if target.InteractivePolling && alert.ItemID != "" && alert.ItemKind != "" {
		replyMarkup = map[string]any{
			"inline_keyboard": [][]map[string]string{
				{{"text": "✅ Ack / Done", "callback_data": fmt.Sprintf("ack:%s:%s", alert.ItemKind, alert.ItemID)}},
			},
		}
	}
	msgID, err := a.sendHTML(ctx, token, target.DestinationID, text, replyMarkup)
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: msgID}, err
}

func (a *Adapter) SendDailyDigest(ctx context.Context, target store.DeliveryTarget, digest notifier.DailyDigestMessage) (notifier.ExternalMessageRef, error) {
	token, err := config.ResolveEnv(target.TokenEnv)
	if err != nil {
		return notifier.ExternalMessageRef{}, fmt.Errorf("telegram token (%s): %w", target.TokenEnv, err)
	}
	text := notifier.RenderDigestHTML(digest)
	chunks := notifier.ChunkText(text, maxTelegramChunk)
	var lastID string
	for _, ch := range chunks {
		id, err := a.sendHTML(ctx, token, target.DestinationID, ch, nil)
		if err != nil {
			return notifier.ExternalMessageRef{Channel: "telegram", MessageID: lastID}, err
		}
		lastID = id
	}
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: lastID}, nil
}

func (a *Adapter) SendMonthlyReport(ctx context.Context, target store.DeliveryTarget, report notifier.MonthlyReportMessage) (notifier.ExternalMessageRef, error) {
	token, err := config.ResolveEnv(target.TokenEnv)
	if err != nil {
		return notifier.ExternalMessageRef{}, fmt.Errorf("telegram token (%s): %w", target.TokenEnv, err)
	}
	header := fmt.Sprintf("<b>Monthly School Report — %s (%04d-%02d)</b>\n\n",
		html.EscapeString(report.StudentName), report.Year, int(report.Month))
	full := header + html.EscapeString(report.MarkdownBody)
	chunks := notifier.ChunkText(full, maxTelegramChunk)
	var lastID string
	for _, ch := range chunks {
		id, err := a.sendHTML(ctx, token, target.DestinationID, ch, nil)
		if err != nil {
			return notifier.ExternalMessageRef{Channel: "telegram", MessageID: lastID}, err
		}
		lastID = id
	}
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: lastID}, nil
}

func (a *Adapter) sendHTML(ctx context.Context, token, chatID, text string, replyMarkup any) (string, error) {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	body, err := a.callAPI(ctx, token, "sendMessage", payload)
	if err != nil {
		return "", err
	}
	var resp struct {
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(body, &resp)
	return strconv.FormatInt(resp.Result.MessageID, 10), nil
}

func (a *Adapter) callAPI(ctx context.Context, token, method string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", a.apiBase, token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("telegram %s HTTP %d: %s", method, resp.StatusCode, string(data))
	}
	var check struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(data, &check); err == nil && !check.OK {
		return nil, fmt.Errorf("telegram %s error: %s", method, check.Description)
	}
	return data, nil
}

// StartInteractive polls getUpdates ONLY for Telegram targets with InteractivePolling == true,
// deduplicating by bot token so shared tokens never collide.
func (a *Adapter) StartInteractive(ctx context.Context, targets []store.DeliveryTarget, handler notifier.CommandHandler) error {
	byToken := make(map[string][]store.DeliveryTarget)
	for _, t := range targets {
		if !t.Enabled || t.Kind != "telegram" || !t.InteractivePolling {
			continue
		}
		tok, err := config.ResolveEnv(t.TokenEnv)
		if err != nil || tok == "" {
			continue
		}
		byToken[tok] = append(byToken[tok], t)
	}
	for tok, tgts := range byToken {
		go a.pollToken(ctx, tok, tgts, handler)
	}
	return nil
}

func (a *Adapter) pollToken(ctx context.Context, token string, targets []store.DeliveryTarget, handler notifier.CommandHandler) {
	var offset int64
	pollClient := &http.Client{Timeout: 40 * time.Second}
	for {
		if ctx.Err() != nil {
			return
		}
		payload, _ := json.Marshal(map[string]any{"offset": offset, "timeout": 25})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/bot%s/getUpdates", a.apiBase, token), bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := pollClient.Do(req)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		var updates struct {
			OK     bool `json:"ok"`
			Result []struct {
				UpdateID int64 `json:"update_id"`
				Message  *struct {
					Text string `json:"text"`
					From struct {
						ID int64 `json:"id"`
					} `json:"from"`
					Chat struct {
						ID int64 `json:"id"`
					} `json:"chat"`
				} `json:"message"`
				CallbackQuery *struct {
					ID   string `json:"id"`
					Data string `json:"data"`
					From struct {
						ID int64 `json:"id"`
					} `json:"from"`
					Message *struct {
						MessageID int64 `json:"message_id"`
						Chat      struct {
							ID int64 `json:"id"`
						} `json:"chat"`
						Text string `json:"text"`
					} `json:"message"`
				} `json:"callback_query"`
			} `json:"result"`
		}
		if err := json.Unmarshal(data, &updates); err != nil || !updates.OK {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		for _, u := range updates.Result {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if u.Message != nil && strings.HasPrefix(strings.TrimSpace(u.Message.Text), "/") {
				chatStr := strconv.FormatInt(u.Message.Chat.ID, 10)
				userStr := strconv.FormatInt(u.Message.From.ID, 10)
				tgt, ok := matchAuthorizedTarget(targets, chatStr, userStr)
				if !ok {
					continue
				}
				fields := strings.Fields(strings.TrimSpace(u.Message.Text))
				cmd := strings.Split(strings.TrimPrefix(fields[0], "/"), "@")[0]
				args := strings.Join(fields[1:], " ")
				reply, err := handler.HandleCommand(ctx, tgt, userStr, cmd, args)
				if err != nil {
					reply = "Error: " + err.Error()
				}
				if reply != "" {
					for _, ch := range notifier.ChunkText(reply, maxTelegramChunk) {
						_, _ = a.sendHTML(ctx, token, chatStr, ch, nil)
					}
				}
			}
			if u.CallbackQuery != nil && u.CallbackQuery.Message != nil {
				chatStr := strconv.FormatInt(u.CallbackQuery.Message.Chat.ID, 10)
				userStr := strconv.FormatInt(u.CallbackQuery.From.ID, 10)
				tgt, ok := matchAuthorizedTarget(targets, chatStr, userStr)
				if !ok {
					continue
				}
				parts := strings.SplitN(u.CallbackQuery.Data, ":", 3)
				if len(parts) == 3 && parts[0] == "ack" {
					msg, err := handler.HandleAck(ctx, tgt, userStr, parts[1], parts[2])
					toast := msg
					if err != nil {
						toast = "Error: " + err.Error()
					}
					_, _ = a.callAPI(ctx, token, "answerCallbackQuery", map[string]any{
						"callback_query_id": u.CallbackQuery.ID,
						"text":              toast,
					})
					if err == nil {
						_, _ = a.callAPI(ctx, token, "editMessageReplyMarkup", map[string]any{
							"chat_id":      chatStr,
							"message_id":   u.CallbackQuery.Message.MessageID,
							"reply_markup": map[string]any{"inline_keyboard": [][]any{}},
						})
					}
				}
			}
		}
	}
}

func matchAuthorizedTarget(targets []store.DeliveryTarget, chatID, userID string) (store.DeliveryTarget, bool) {
	for _, t := range targets {
		if t.DestinationID != chatID {
			continue
		}
		if len(t.AuthorizedUserIDs) == 0 {
			return t, true
		}
		for _, allowed := range t.AuthorizedUserIDs {
			if allowed == userID {
				return t, true
			}
		}
	}
	return store.DeliveryTarget{}, false
}
