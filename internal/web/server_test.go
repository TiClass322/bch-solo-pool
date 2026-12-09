package web

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/store"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

func TestComputePoissonOdds(t *testing.T) {
	// Verify the post benchmark: 120 TH/s against network diff ~506G => ~210d mean wait, ~13.3% 30d odds.
	odds := ComputePoissonOdds(120e12, 506e9)
	expectedDays := odds.ExpectedSeconds / 86400.0
	if math.Abs(expectedDays-209.7) > 1.5 {
		t.Fatalf("expected ~209.7 days mean wait, got %.2f", expectedDays)
	}
	if math.Abs(odds.Chance30dPct-13.3) > 0.3 {
		t.Fatalf("expected ~13.3%% 30d odds, got %.2f%%", odds.Chance30dPct)
	}

	zero := ComputePoissonOdds(0, 506e9)
	if zero.ExpectedSeconds != 0 || zero.Chance30dPct != 0 {
		t.Fatalf("expected zero odds for zero hashrate, got %+v", zero)
	}
}

func TestWebEndpointsAndSecurityHeaders(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	srv, err := NewServer(Config{
		Store:         st,
		Network:       bch.NetworkRegtest,
		PayoutAddress: "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59",
		Demo:          true,
		RuntimeStats: func() RuntimeInfo {
			return RuntimeInfo{Height: 501, NetworkDiff: 1000, ConnectedMiners: 2, BannedIPs: 1}
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	handler := srv.Handler()
	for _, path := range []string{"/", "/style.css", "/app.js", "/api/status", "/api/history?hours=24", "/api/blocks?limit=20"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, rec.Code)
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("GET %s missing Content-Security-Policy", path)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing nosniff header", path)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("GET %s missing DENY frame header", path)
		}
		if rec.Header().Get("Referrer-Policy") == "" {
			t.Fatalf("GET %s missing Referrer-Policy", path)
		}
		if path == "/api/status" && !strings.Contains(rec.Body.String(), `"stratum_port":"3333"`) {
			t.Fatalf("/api/status missing default stratum_port 3333: %s", rec.Body.String())
		}
	}

	srvCustom, err := NewServer(Config{
		Store:         st,
		Network:       bch.NetworkRegtest,
		PayoutAddress: "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59",
		StratumPort:   "4444",
	})
	if err != nil {
		t.Fatalf("NewServer custom port: %v", err)
	}
	reqCustom := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	recCustom := httptest.NewRecorder()
	srvCustom.Handler().ServeHTTP(recCustom, reqCustom)
	if !strings.Contains(recCustom.Body.String(), `"stratum_port":"4444"`) {
		t.Fatalf("expected custom stratum_port 4444 in /api/status, got %s", recCustom.Body.String())
	}
}

func TestWebSSEStreamsLiveUpdates(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	srv, err := NewServer(Config{
		Store:         st,
		Network:       bch.NetworkRegtest,
		PayoutAddress: "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59",
		Demo:          true,
		RuntimeStats: func() RuntimeInfo {
			return RuntimeInfo{Height: 501, NetworkDiff: 1000}
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	reader := bufio.NewReader(resp.Body)
	readEventData := func() StatusResponse {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE line: %v", err)
			}
			if strings.HasPrefix(line, "data: ") {
				var stResp StatusResponse
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &stResp); err != nil {
					t.Fatalf("decode SSE JSON: %v", err)
				}
				return stResp
			}
		}
	}

	first := readEventData()
	if first.TotalAccepted != 0 {
		t.Fatalf("expected initial 0 accepted shares, got %d", first.TotalAccepted)
	}

	_, _ = st.RecordShare(context.Background(), stratum.ShareEvent{
		Worker:     "rig-sse",
		ShareDiff:  42,
		WorkerDiff: 1,
		Status:     stratum.ShareAccepted,
		Timestamp:  time.Now().UTC(),
	})
	srv.BroadcastUpdate()

	second := readEventData()
	if second.TotalAccepted != 1 || second.BestShare != 42 {
		t.Fatalf("expected updated SSE event after BroadcastUpdate, got %+v", second)
	}
}

func TestWebXSSSafeJSONAndNoInnerHTML(t *testing.T) {
	appJS, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	jsText := string(appJS)
	for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML"} {
		if strings.Contains(jsText, forbidden) {
			t.Fatalf("app.js must never use %s", forbidden)
		}
	}

	indexHTML, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	htmlText := string(indexHTML)
	if strings.Contains(htmlText, "<style") || strings.Contains(htmlText, " style=") {
		t.Fatalf("index.html must not contain inline styles under strict CSP")
	}
	if strings.Contains(htmlText, "<script>") {
		t.Fatalf("index.html must not contain inline <script> blocks under strict CSP")
	}
	for _, required := range []string{`role="tablist"`, `id="btn-send"`, `id="btn-theme"`, `id="pm-sidebar"`, `id="panel-api"`} {
		if !strings.Contains(htmlText, required) {
			t.Fatalf("index.html missing expected Workbench marker %s", required)
		}
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	_, _ = st.RecordShare(context.Background(), stratum.ShareEvent{
		Worker:     `<script>alert("xss")</script>`,
		ShareDiff:  10,
		WorkerDiff: 1,
		Status:     stratum.ShareAccepted,
		Timestamp:  time.Now().UTC(),
	})

	srv, err := NewServer(Config{
		Store:         st,
		Network:       bch.NetworkRegtest,
		PayoutAddress: "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, "<script>") {
		t.Fatalf("JSON response did not escape HTML angle brackets: %s", body)
	}
}
