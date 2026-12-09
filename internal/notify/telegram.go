package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const defaultTelegramBaseURL = "https://api.telegram.org"

// TelegramConfig configures optional Telegram Bot API alerts.
type TelegramConfig struct {
	BotToken          string
	ChatID            string
	BaseURL           string
	BestShareDebounce time.Duration
	HTTPClient        *http.Client
	Clock             func() time.Time
	Logger            *slog.Logger
}

// Telegram sends solo block, best-share, and worker-offline alerts via Telegram Bot API.
type Telegram struct {
	token   string
	chatID  string
	baseURL string
	debounce time.Duration
	client  *http.Client
	now     func() time.Time
	logger  *slog.Logger

	mu           sync.Mutex
	lastBestSent time.Time
}

// NewTelegram creates a Telegram notifier. When BotToken or ChatID is empty, Enabled() is false.
func NewTelegram(cfg TelegramConfig) *Telegram {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultTelegramBaseURL
	}
	debounce := cfg.BestShareDebounce
	if debounce <= 0 {
		debounce = 5 * time.Minute
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	clk := cfg.Clock
	if clk == nil {
		clk = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Telegram{
		token:    strings.TrimSpace(cfg.BotToken),
		chatID:   strings.TrimSpace(cfg.ChatID),
		baseURL:  baseURL,
		debounce: debounce,
		client:   client,
		now:      clk,
		logger:   logger,
	}
}

// Enabled reports whether both BotToken and ChatID are configured.
func (t *Telegram) Enabled() bool {
	return t != nil && t.token != "" && t.chatID != ""
}

// NotifyBlockFound sends an immediate alert (never debounced) when a solo block is accepted.
func (t *Telegram) NotifyBlockFound(ctx context.Context, height int64, hash, worker string, rewardSatoshis int64) error {
	if !t.Enabled() {
		return nil
	}
	msg := fmt.Sprintf(
		"SOLO BCH BLOCK FOUND!\nHeight: %d\nReward: %.8f BCH\nWorker: %s\nHash: %s",
		height,
		float64(rewardSatoshis)/1e8,
		worker,
		hash,
	)
	return t.send(ctx, msg)
}

// NotifyBestShare sends a best-share record alert unless within the debounce cooldown.
func (t *Telegram) NotifyBestShare(ctx context.Context, worker string, shareDiff, netDiff float64) (bool, error) {
	if !t.Enabled() {
		return false, nil
	}
	now := t.now()
	t.mu.Lock()
	if !t.lastBestSent.IsZero() && now.Sub(t.lastBestSent) < t.debounce {
		t.mu.Unlock()
		return false, nil
	}
	prevSent := t.lastBestSent
	t.lastBestSent = now
	t.mu.Unlock()

	pct := 0.0
	if netDiff > 0 {
		pct = (shareDiff / netDiff) * 100
	}
	msg := fmt.Sprintf(
		"New Best Share Record\nWorker: %s\nShare Diff: %.4g\nNetwork Share: %.6f%%",
		worker,
		shareDiff,
		pct,
	)
	if err := t.send(ctx, msg); err != nil {
		t.mu.Lock()
		if t.lastBestSent.Equal(now) {
			t.lastBestSent = prevSent
		}
		t.mu.Unlock()
		return false, err
	}
	return true, nil
}

// NotifyWorkerOffline alerts when an active worker stops submitting shares.
func (t *Telegram) NotifyWorkerOffline(ctx context.Context, worker string, lastSeen time.Time) error {
	if !t.Enabled() {
		return nil
	}
	msg := fmt.Sprintf(
		"Worker Offline Alert\nWorker: %s\nLast seen: %s",
		worker,
		lastSeen.UTC().Format(time.RFC3339),
	)
	return t.send(ctx, msg)
}

func (t *Telegram) send(ctx context.Context, text string) error {
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", t.baseURL, t.token)
	payload, err := json.Marshal(map[string]any{
		"chat_id":                  t.chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	if err != nil {
		return fmt.Errorf("marshal telegram message: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build telegram request: %w", sanitizeURLError(err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("telegram transport error: %w", sanitizeURLError(err))
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram API HTTP status %d", resp.StatusCode)
	}
	return nil
}

// sanitizeURLError strips URL (which contains the bot token) from net/url errors.
func sanitizeURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
