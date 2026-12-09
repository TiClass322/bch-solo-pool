package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

func TestMetricsExposition(t *testing.T) {
	m := New()
	m.SetBestShare(99.5)

	m.RecordShare(stratum.ShareEvent{
		Worker:    "rig-01",
		Status:    stratum.ShareAccepted,
		ShareDiff: 1234.5,
		IsBlock:   true,
	}, 1234.5)
	m.RecordShare(stratum.ShareEvent{Status: stratum.ShareStale}, 1234.5)
	m.ObserveGBTLatency(25 * time.Millisecond)
	m.UpdateGauges(120e12, 118e12, 115e12, 110e12, 3, 1, 880123, 5.06e11)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	expectedTokens := []string{
		`bchpool_shares_total{status="accepted"} 1`,
		`bchpool_shares_total{status="stale"} 1`,
		`bchpool_blocks_found_total 1`,
		`bchpool_best_share_diff 1234.5`,
		`bchpool_hashrate_hs{window="1m"}`,
		`bchpool_connected_miners 3`,
		`bchpool_banned_ips 1`,
		`bchpool_block_height 880123`,
		`bchpool_network_difficulty`,
		`bchpool_gbt_latency_seconds_count 1`,
	}
	for _, tok := range expectedTokens {
		if !strings.Contains(body, tok) {
			t.Fatalf("expected /metrics output to contain %q\nbody:\n%s", tok, body)
		}
	}
}
