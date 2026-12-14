package lifi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/gorilla/websocket"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

const (
	orderSubmitEvent = "user:vm-order-submit"
	initialWSBackoff = time.Second
	maxWSBackoff     = 30 * time.Second
)

type orderMessage struct {
	Event      string          `json:"event"`
	Data       json.RawMessage `json:"data"`
	matchedFor common.Address  // set only by the existing executor-filtered REST recovery
}

type orderFeed struct {
	url           string
	readTimeout   time.Duration
	writeTimeout  time.Duration
	apiKey        string
	connected     atomic.Bool // watchOnce writes; Prometheus scrapes read concurrently.
	recoveryReady atomic.Bool // connection recovery writes; Prometheus scrapes read concurrently.
}

type orderFeedConnectionHooks struct {
	beforeRead     func(context.Context) // Synchronous: establishes state before the first event.
	whileConnected func(context.Context) // Concurrent with reads and joined on disconnect.
}

func newOrderFeed(cfg OrderServerConfig, apiKey string) *orderFeed {
	return &orderFeed{url: cfg.WSURL, apiKey: apiKey, readTimeout: cfg.WSReadTimeout, writeTimeout: cfg.WSWriteTimeout}
}

func (f *orderFeed) run(
	ctx context.Context,
	hooks orderFeedConnectionHooks,
	handle func(context.Context, orderMessage),
) error {
	backoff := initialWSBackoff
	var reconnects observability.Retries
	for {
		ready, err := f.watchOnce(ctx, hooks, handle)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ready {
			backoff = initialWSBackoff
		}
		// Only a clean disconnect ends a streak: a feed that connects and then drops keeps failing.
		if ready && normalDisconnect(err) {
			reconnects.Ok(ctx)
			observability.Log(ctx).Info(
				"order feed disconnected; reconnecting", "error", err.Error(), "backoff", backoff.String())
		} else {
			reconnects.Fail(ctx, err, "order feed disconnected; reconnecting", "backoff", backoff.String())
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxWSBackoff {
			backoff = maxWSBackoff
		}
	}
}

// normalDisconnect reports whether a ready connection ended the way servers routinely end
// them: a benign close frame, or the bare EOF and TCP reset Cloudflare uses to drop idle sockets.
func normalDisconnect(err error) bool {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived,
			websocket.CloseAbnormalClosure, websocket.CloseServiceRestart, websocket.CloseTryAgainLater:
			return true
		}
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

func (f *orderFeed) watchOnce(
	ctx context.Context,
	hooks orderFeedConnectionHooks,
	handle func(context.Context, orderMessage),
) (ready bool, err error) {
	conn, err := f.dial(ctx)
	if err != nil {
		return false, err
	}
	// A newly established connection always starts unready. Quotes must remain gated until this
	// connection's REST recovery has converged, even if the previous connection was ready.
	f.recoveryReady.Store(false)
	f.connected.Store(true)
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer close(done)
	defer conn.Close()

	connectionCtx, cancelConnection := context.WithCancel(ctx)
	var work sync.WaitGroup
	defer func() {
		// Preserve whether this connection recovered before clearing its readiness.
		ready = f.recoveryReady.Load()
		f.connected.Store(false)
		cancelConnection()
		work.Wait()
		// Store after joining connection work so a late completion from the closing connection cannot
		// leave readiness set for the next scrape or reconnect.
		f.recoveryReady.Store(false)
	}()
	refreshReadDeadline := func() error { return conn.SetReadDeadline(time.Now().Add(f.readTimeout)) }
	if err := refreshReadDeadline(); err != nil {
		return false, errors.Errorf("set websocket read deadline: %w", err)
	}
	// Control handlers run in the reader goroutine. Application and control heartbeats both prove
	// liveness; all pong writes are bounded, so a peer that stops reading cannot pin this connection.
	conn.SetPongHandler(func(string) error { return refreshReadDeadline() })
	conn.SetPingHandler(func(data string) error {
		if err := refreshReadDeadline(); err != nil {
			return err
		}
		return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(f.writeTimeout))
	})
	if hooks.beforeRead != nil {
		hooks.beforeRead(connectionCtx)
	}
	if hooks.whileConnected != nil {
		work.Go(func() { hooks.whileConnected(connectionCtx) })
	}

	observability.Log(ctx).Info("order feed connected", "url", f.url)
	for {
		messageType, msg, err := conn.ReadMessage()
		if err != nil {
			return false, errors.Errorf("read websocket: %w", err)
		}
		if err := refreshReadDeadline(); err != nil {
			return false, errors.Errorf("refresh websocket read deadline: %w", err)
		}
		if messageType != websocket.TextMessage {
			continue
		}
		if pong, ok := pongFor(msg); ok {
			if err := conn.SetWriteDeadline(time.Now().Add(f.writeTimeout)); err != nil {
				return false, errors.Errorf("set websocket pong deadline: %w", err)
			}
			if err := conn.WriteMessage(websocket.TextMessage, pong); err != nil {
				return false, errors.Errorf("write websocket pong: %w", err)
			}
			continue
		}

		var envelope orderMessage
		if err := json.Unmarshal(msg, &envelope); err != nil {
			observability.Log(ctx).V(1).Info("order feed: non-json message ignored", "bytes", len(msg), "error", err.Error())
			continue
		}
		if envelope.Event != orderSubmitEvent {
			observability.Log(ctx).V(1).Info("order feed event ignored", "event", envelope.Event)
			continue
		}
		handle(connectionCtx, envelope)
	}
}

// dial opens one connection under a lifi.feed.connect span and injects the trace context into the
// handshake headers, so the connection itself is findable in the trace backend (spec §6.4).
func (f *orderFeed) dial(ctx context.Context) (conn *websocket.Conn, err error) {
	ctx, end := tracer.Start(ctx, "lifi.feed.connect")
	defer func() { end(err) }()

	headers := http.Header{}
	if f.apiKey != "" {
		headers.Set("x-api-key", f.apiKey)
	}
	observability.InjectTraceHeaders(ctx, headers)
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, f.url, headers)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return nil, errors.Errorf("dial websocket: %w (status %s)", err, resp.Status)
		}
		return nil, errors.Errorf("dial websocket: %w", err)
	}
	return conn, nil
}

// markRecoveryReady publishes readiness only for a still-current established connection. watchOnce
// serializes connection generations and clears the bit both before a reconnect and after joining the
// closing connection's work, so an old recovery goroutine cannot make a newer connection ready.
func (f *orderFeed) markRecoveryReady(connectionCtx context.Context) {
	if connectionCtx.Err() != nil || !f.connected.Load() {
		return
	}
	f.recoveryReady.Store(true)
}

func pongFor(msg []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(msg)
	if strings.EqualFold(string(trimmed), "ping") {
		return []byte("pong"), true
	}
	var envelope struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, false
	}
	if strings.EqualFold(envelope.Event, "ping") {
		return []byte(`{"event":"pong"}`), true
	}
	return nil, false
}
