package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTelegramAlertsAndDebounce(t *testing.T) {
	var (
		mu       sync.Mutex
		messages []string
		lastPath string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		lastPath = r.URL.Path
		messages = append(messages, body.ChatID+"|"+body.Text)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)
	tg := NewTelegram(TelegramConfig{
		BotToken:          "secret-bot-token",
		ChatID:            "123456",
		BaseURL:           srv.URL,
		BestShareDebounce: 5 * time.Minute,
		Clock:             func() time.Time { return now },
	})

	if !tg.Enabled() {
		t.Fatalf("expected Telegram notifier enabled")
	}

	// Best share sends on first call, suppressed during 5m cooldown, sends after cooldown.
	sent, err := tg.NotifyBestShare(context.Background(), "rig-01", 1000, 100000)
	if err != nil || !sent {
		t.Fatalf("expected first best share sent, got sent=%v err=%v", sent, err)
	}
	sent, err = tg.NotifyBestShare(context.Background(), "rig-01", 2000, 100000)
	if err != nil || sent {
		t.Fatalf("expected second best share debounced, got sent=%v err=%v", sent, err)
	}
	now = now.Add(6 * time.Minute)
	sent, err = tg.NotifyBestShare(context.Background(), "rig-01", 3000, 100000)
	if err != nil || !sent {
		t.Fatalf("expected third best share after cooldown sent, got sent=%v err=%v", sent, err)
	}

	// Block found is never debounced.
	if err := tg.NotifyBlockFound(context.Background(), 505, "0000abcd", "rig-01", 312500000); err != nil {
		t.Fatalf("NotifyBlockFound failed: %v", err)
	}
	if err := tg.NotifyWorkerOffline(context.Background(), "rig-01", now); err != nil {
		t.Fatalf("NotifyWorkerOffline failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if lastPath != "/botsecret-bot-token/sendMessage" {
		t.Fatalf("unexpected request path: %s", lastPath)
	}
	if len(messages) != 4 {
		t.Fatalf("expected 4 delivered messages, got %d", len(messages))
	}
	if !strings.Contains(messages[2], "3.12500000 BCH") {
		t.Fatalf("expected BCH reward in block alert, got %q", messages[2])
	}
}

func TestTelegramDisabledAndTokenRedaction(t *testing.T) {
	disabled := NewTelegram(TelegramConfig{})
	if disabled.Enabled() {
		t.Fatalf("expected disabled when token/chat empty")
	}
	if err := disabled.NotifyBlockFound(context.Background(), 1, "h", "w", 100); err != nil {
		t.Fatalf("expected nil error on disabled notifier, got %v", err)
	}

	const secretToken = "999999:SUPER_SECRET_TG_TOKEN"
	tg := NewTelegram(TelegramConfig{
		BotToken: secretToken,
		ChatID:   "42",
		BaseURL:  "http://127.0.0.1:1",
	})
	err := tg.NotifyBlockFound(context.Background(), 500, "abc", "rig-01", 312500000)
	if err == nil {
		t.Fatalf("expected transport error on unreachable port")
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("telegram error leaked bot token: %v", err)
	}
}

func TestTelegramFailedBestShareDoesNotConsumeDebounce(t *testing.T) {
	var (
		mu       sync.Mutex
		failNext = true
		sentCnt  int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		shouldFail := failNext
		if shouldFail {
			failNext = false
		} else {
			sentCnt++
		}
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	tg := NewTelegram(TelegramConfig{
		BotToken:          "tok",
		ChatID:            "123",
		BaseURL:           srv.URL,
		BestShareDebounce: 5 * time.Minute,
		Clock:             func() time.Time { return now },
	})

	if sent, err := tg.NotifyBestShare(context.Background(), "rig-01", 500, 10000); err == nil || sent {
		t.Fatalf("expected error and sent=false on 503 response, got sent=%v err=%v", sent, err)
	}
	// Immediate retry within debounce window must succeed because previous send failed.
	now = now.Add(2 * time.Second)
	if sent, err := tg.NotifyBestShare(context.Background(), "rig-01", 500, 10000); err != nil || !sent {
		t.Fatalf("expected immediate retry to succeed without consuming debounce, got sent=%v err=%v", sent, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sentCnt != 1 {
		t.Fatalf("expected 1 successful delivery, got %d", sentCnt)
	}
}
