package stratum

import (
	"net/netip"
	"time"
)

// ShareStatus classifies the outcome of a mining.submit request.
type ShareStatus string

const (
	ShareAccepted  ShareStatus = "accepted"
	ShareRejected  ShareStatus = "rejected"
	ShareStale     ShareStatus = "stale"
	ShareDuplicate ShareStatus = "duplicate"
)

// ShareEvent carries telemetry for every processed share or discovered block.
type ShareEvent struct {
	Worker         string
	RemoteAddr     string
	JobID          string
	ShareDiff      float64
	WorkerDiff     float64
	NetworkDiff    float64
	Status         ShareStatus
	RejectReason   string
	IsBlock        bool
	BlockHash      string
	BlockHeight    int64
	RewardSatoshis int64
	Timestamp      time.Time
}

// EventSink receives pool events for logging, persistence, UI streaming, and alerts.
type EventSink interface {
	OnShare(ev ShareEvent)
	OnWorkerConnect(worker, remoteAddr string)
	OnWorkerDisconnect(worker, remoteAddr string)
	OnNewTemplate(height int64, prevHash string, networkDiff float64)
}

// NopSink is a no-op EventSink used when telemetry consumers are not attached.
type NopSink struct{}

func (NopSink) OnShare(ShareEvent)                        {}
func (NopSink) OnWorkerConnect(string, string)            {}
func (NopSink) OnWorkerDisconnect(string, string)         {}
func (NopSink) OnNewTemplate(int64, string, float64)      {}

// ConnGuard abstracts anti-flood connection and submit rate limiting.
type ConnGuard interface {
	AllowConnect(ip netip.Addr) error
	ReleaseConnect(ip netip.Addr)
	AllowSubmit(ip netip.Addr) bool
	RecordInvalid(ip netip.Addr) (banned bool)
}

// AllowAllGuard permits all connections and submits (used in tests or when guard is disabled).
type AllowAllGuard struct{}

func (AllowAllGuard) AllowConnect(netip.Addr) error { return nil }
func (AllowAllGuard) ReleaseConnect(netip.Addr)     {}
func (AllowAllGuard) AllowSubmit(netip.Addr) bool   { return true }
func (AllowAllGuard) RecordInvalid(netip.Addr) bool { return false }
