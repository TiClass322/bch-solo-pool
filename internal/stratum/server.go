package stratum

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/TiClass322/bch-solo-pool/internal/rpc"
)

// ServerConfig configures the Stratum v1 TCP server.
type ServerConfig struct {
	ListenAddr      string
	InitialDiff     float64
	MinDiff         float64
	MaxDiff         float64
	ExtraNonce1Size int
	ExtraNonce2Size int
	JobManager      *JobManager
	NodeClient      rpc.NodeClient
	Guard           ConnGuard
	Sink            EventSink
	Logger          *slog.Logger
}

// Server accepts Stratum v1 TCP connections and coordinates mining sessions.
type Server struct {
	cfg      ServerConfig
	listener net.Listener
	en1Seq   atomic.Uint32

	mu       sync.Mutex
	sessions map[*session]struct{}
	wg       sync.WaitGroup
}

// NewServer validates configuration and constructs a Stratum v1 Server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.JobManager == nil {
		return nil, errors.New("JobManager is required")
	}
	if cfg.NodeClient == nil {
		return nil, errors.New("NodeClient is required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "0.0.0.0:3333"
	}
	if cfg.InitialDiff <= 0 {
		cfg.InitialDiff = 1.0
	}
	if cfg.MinDiff <= 0 {
		cfg.MinDiff = 1e-12
	}
	if cfg.MaxDiff <= 0 {
		cfg.MaxDiff = 1e12
	}
	if cfg.ExtraNonce1Size <= 0 {
		cfg.ExtraNonce1Size = 4
	}
	if cfg.ExtraNonce2Size <= 0 {
		cfg.ExtraNonce2Size = 4
	}
	if cfg.Guard == nil {
		cfg.Guard = AllowAllGuard{}
	}
	if cfg.Sink == nil {
		cfg.Sink = NopSink{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	s := &Server{
		cfg:      cfg,
		sessions: make(map[*session]struct{}),
	}
	cfg.JobManager.Subscribe(func(job *Job) {
		s.broadcastJob(job)
	})
	return s, nil
}

// Start binds the TCP listener and begins accepting Stratum connections until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen stratum %s: %w", s.cfg.ListenAddr, err)
	}

	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()

	s.cfg.Logger.Info("Stratum v1 server listening", "addr", ln.Addr().String())

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			s.cfg.Logger.Warn("stratum accept error", "err", err)
			continue
		}

		ip := extractRemoteIP(conn.RemoteAddr())
		if err := s.cfg.Guard.AllowConnect(ip); err != nil {
			s.cfg.Logger.Debug("connection rejected by guard", "ip", ip.String(), "err", err)
			_ = conn.Close()
			continue
		}

		en1 := s.nextExtraNonce1()
		sess := newSession(s, conn, ip, en1, s.cfg.InitialDiff)

		s.mu.Lock()
		s.sessions[sess] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func(sess *session, ip netip.Addr) {
			defer s.wg.Done()
			defer s.cfg.Guard.ReleaseConnect(ip)
			defer func() {
				s.mu.Lock()
				delete(s.sessions, sess)
				s.mu.Unlock()
			}()
			sess.run(ctx)
		}(sess, ip)
	}

	s.wg.Wait()
	return nil
}

// Addr returns the bound listener address (useful when listening on :0 in tests).
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// ConnectedCount returns the number of active Stratum TCP sessions.
func (s *Server) ConnectedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Server) broadcastJob(job *Job) {
	s.mu.Lock()
	list := make([]*session, 0, len(s.sessions))
	for sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.Unlock()

	for _, sess := range list {
		sess.pushJob(job, false)
	}
}

func (s *Server) nextExtraNonce1() []byte {
	v := s.en1Seq.Add(1)
	b := make([]byte, s.cfg.ExtraNonce1Size)
	if len(b) >= 4 {
		binary.BigEndian.PutUint32(b[len(b)-4:], v)
	} else {
		binary.BigEndian.PutUint16(b, uint16(v))
	}
	return b
}

func extractRemoteIP(addr net.Addr) netip.Addr {
	if tcp, ok := addr.(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(tcp.IP); ok {
			return ip.Unmap()
		}
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err == nil {
		if ip, err := netip.ParseAddr(host); err == nil {
			return ip.Unmap()
		}
	}
	return netip.AddrFrom4([4]byte{127, 0, 0, 1})
}
