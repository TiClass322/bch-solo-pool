package rpc

import (
	"context"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/go-zeromq/zmq4"
)

// ZMQWatcher subscribes to BCHN's zmqpubhashblock socket using pure-Go ZeroMQ
// and invokes onBlock whenever a new block hash is published.
type ZMQWatcher struct {
	endpoint string
	logger   *slog.Logger
}

// NewZMQWatcher constructs a ZMQWatcher for the given tcp:// endpoint.
func NewZMQWatcher(endpoint string, logger *slog.Logger) *ZMQWatcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &ZMQWatcher{
		endpoint: endpoint,
		logger:   logger,
	}
}

// Run blocks until ctx is cancelled, automatically reconnecting with bounded backoff.
func (w *ZMQWatcher) Run(ctx context.Context, onBlock func(hashDisplayHex string)) {
	backoff := time.Second
	const maxBackoff = 15 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		err := w.watchOnce(ctx, onBlock, func() {
			backoff = time.Second
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.logger.Warn("zmq hashblock stream disconnected, retrying", "endpoint", w.endpoint, "backoff", backoff, "err", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (w *ZMQWatcher) watchOnce(ctx context.Context, onBlock func(hashDisplayHex string), onConnected func()) error {
	sub := zmq4.NewSub(ctx)
	defer sub.Close()

	if err := sub.Dial(w.endpoint); err != nil {
		return err
	}
	if err := sub.SetOption(zmq4.OptionSubscribe, "hashblock"); err != nil {
		return err
	}
	if onConnected != nil {
		onConnected()
	}
	w.logger.Info("subscribed to BCHN ZMQ hashblock", "endpoint", w.endpoint)

	for {
		msg, err := sub.Recv()
		if err != nil {
			return err
		}
		if len(msg.Frames) < 2 {
			continue
		}
		if string(msg.Frames[0]) != "hashblock" || len(msg.Frames[1]) != 32 {
			continue
		}
		// BCHN zmqpubhashblock publishes the 32-byte block hash in big-endian display byte order.
		hashHex := hex.EncodeToString(msg.Frames[1])
		if onBlock != nil {
			onBlock(hashHex)
		}
	}
}
