// Package takserver streams CoT events to a TAK server over TCP or TLS.
//
// This is the one transport in router-cot that is *meant* to leave the local
// network: a TAK server is normally reached over the WAN uplink, and the
// connection is routed like any other outbound TCP session. It is never on
// by default and the daemon says so at startup when it is configured.
//
// Design constraints, in order:
//
//   - Bounded memory. The link may be down for hours. Only the most recent
//     event is held; an older one is superseded, never queued. A position is
//     worthless once a newer one exists, and a backlog replayed on reconnect
//     would arrive stale anyway.
//   - Never stall the local publisher. Offer never blocks; the network work
//     happens on Run's goroutine behind a write deadline.
//   - Drain the inbound side. A TAK server streams every other client's
//     traffic down this connection. If nobody reads it the server's send
//     buffer fills and it eventually drops us. Everything received is
//     discarded; there is no receive path.
//   - Reconnect forever, with backoff. A WAN outage is not a reason to stop.
package takserver

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Defaults for timing. All are overridable in Config.
const (
	DefaultDialTimeout  = 15 * time.Second
	DefaultWriteTimeout = 10 * time.Second
	DefaultMinBackoff   = 2 * time.Second
	DefaultMaxBackoff   = 2 * time.Minute

	// shortLived is how long a connection must survive before the next
	// failure is treated as a fresh outage rather than a continuation of
	// the previous one. A server that accepts the TCP handshake and then
	// closes (a rejected client certificate under TLS 1.3 looks exactly
	// like this) must still back off instead of spinning.
	shortLived = 10 * time.Second

	// logEvery throttles repeated connection failures to one line per this
	// many attempts after the first.
	logEvery = 10
)

// Config describes one TAK server destination.
type Config struct {
	// Addr is host:port.
	Addr string

	// TLS, when non-nil, wraps the connection. Nil means plain TCP, which
	// TAK Server accepts on its streaming TCP input (8087 by default).
	TLS *tls.Config

	DialTimeout  time.Duration
	WriteTimeout time.Duration
	MinBackoff   time.Duration
	MaxBackoff   time.Duration

	// Logf, when set, receives one line per state change: connected,
	// connection lost, and throttled connect failures.
	Logf func(format string, args ...any)
}

// Stats is a snapshot of what the client has done so far.
type Stats struct {
	Connected      bool
	ConnectedSince time.Time
	LastSent       time.Time
	LastError      string

	// Sent counts events written to the server.
	Sent int
	// Superseded counts events replaced by a newer one before they could
	// be written. Expected to be large during an outage; it is the memory
	// bound doing its job, not a fault.
	Superseded int
	// Expired counts events that went stale while waiting and were dropped
	// instead of being sent.
	Expired int
	// Failures counts dial, handshake and write errors.
	Failures int
	// Disconnects counts connections closed by the server.
	Disconnects int
}

// Client holds at most one pending event and a connection to the server.
type Client struct {
	cfg Config

	mu      sync.Mutex
	pending []byte
	expires time.Time
	stats   Stats

	// wake is a 1-slot edge trigger: Offer sets it, Run clears it. A full
	// channel means "there is something to look at", nothing more, so a
	// burst of offers coalesces into one wakeup.
	wake chan struct{}
}

// New validates cfg and returns a Client. Nothing is dialled until Run.
func New(cfg Config) (*Client, error) {
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("takserver: address %q: %w", cfg.Addr, err)
	}
	if host == "" {
		return nil, fmt.Errorf("takserver: address %q has no host", cfg.Addr)
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = DefaultWriteTimeout
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = DefaultMinBackoff
	}
	if cfg.MaxBackoff < cfg.MinBackoff {
		cfg.MaxBackoff = DefaultMaxBackoff
	}
	if cfg.MaxBackoff < cfg.MinBackoff {
		cfg.MaxBackoff = cfg.MinBackoff
	}
	return &Client{cfg: cfg, wake: make(chan struct{}, 1)}, nil
}

// Addr returns the configured server address.
func (c *Client) Addr() string { return c.cfg.Addr }

// Scheme reports "tls" or "tcp".
func (c *Client) Scheme() string {
	if c.cfg.TLS != nil {
		return "tls"
	}
	return "tcp"
}

// Offer hands the client an event to send. It never blocks and never
// queues: a previous unsent event is replaced. expires is the moment after
// which the event is not worth sending at all (normally the CoT stale
// time); a zero value means it never expires.
//
// The payload is copied, so the caller may reuse its buffer.
func (c *Client) Offer(payload []byte, expires time.Time) {
	c.mu.Lock()
	if c.pending != nil {
		c.stats.Superseded++
	}
	c.pending = frame(payload)
	c.expires = expires
	c.mu.Unlock()

	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// frame copies payload and makes sure it ends in a newline. TAK Server's
// streaming input parses concatenated XML documents and does not need a
// separator, but every client in the wild sends one and it costs a byte.
func frame(payload []byte) []byte {
	out := make([]byte, len(payload), len(payload)+1)
	copy(out, payload)
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}

// take removes and returns the pending event, or nil. An event past its
// expiry is dropped here rather than sent: the timestamps inside it are
// still true, but a TAK server receiving an already-stale event would only
// push a dead marker to every client.
func (c *Client) take(now time.Time) ([]byte, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, exp := c.pending, c.expires
	if p == nil {
		return nil, time.Time{}
	}
	c.pending, c.expires = nil, time.Time{}
	if !exp.IsZero() && now.After(exp) {
		c.stats.Expired++
		return nil, time.Time{}
	}
	return p, exp
}

// restore puts an event back after a failed write, unless something newer
// arrived in the meantime.
func (c *Client) restore(p []byte, exp time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending, c.expires = p, exp
	} else {
		c.stats.Superseded++
	}
}

// Stats returns a snapshot.
func (c *Client) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// Pending reports whether an event is waiting to be sent. For tests and
// status output.
func (c *Client) Pending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending != nil
}

// Run connects, forwards offered events, and reconnects after any failure
// until ctx is cancelled. It always returns nil on cancellation; there is
// no error a TAK server can produce that should stop the local publisher.
func (c *Client) Run(ctx context.Context) error {
	backoff := c.cfg.MinBackoff
	attempts := 0

	for {
		conn, err := c.dial(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			attempts++
			c.recordFailure(err)
			if attempts == 1 || attempts%logEvery == 0 {
				c.logf("tak server %s: connect failed (attempt %d, next in %s): %v", c.cfg.Addr, attempts, backoff, err)
			}
			if !sleep(ctx, backoff) {
				return nil
			}
			backoff = min(backoff*2, c.cfg.MaxBackoff)
			continue
		}

		since := time.Now()
		c.setConnected(true, since)
		if attempts > 0 {
			c.logf("tak server %s: connected (%s) after %d failed attempts", c.cfg.Addr, c.describe(conn), attempts)
		} else {
			c.logf("tak server %s: connected (%s)", c.cfg.Addr, c.describe(conn))
		}

		reason := c.serve(ctx, conn)
		conn.Close()
		c.setConnected(false, time.Time{})
		if ctx.Err() != nil {
			return nil
		}

		lived := time.Since(since)
		c.logf("tak server %s: connection lost after %s: %v%s", c.cfg.Addr, lived.Round(time.Second), reason, hint(reason, lived))

		// A connection that lived a while earned a fresh start; one that
		// died at once is the same outage continuing, so keep backing off.
		if lived >= shortLived {
			attempts, backoff = 0, c.cfg.MinBackoff
		} else {
			attempts++
			backoff = min(backoff*2, c.cfg.MaxBackoff)
		}
		if !sleep(ctx, backoff) {
			return nil
		}
	}
}

// serve runs one connection to completion and returns why it ended.
func (c *Client) serve(ctx context.Context, conn net.Conn) error {
	// Drain the inbound stream. The buffer is small on purpose: nothing is
	// kept, so there is no reason to hold 32 KiB for it.
	readErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, err := conn.Read(buf); err != nil {
				readErr <- err
				return
			}
		}
	}()

	// The most recent successful write, kept so it can be re-queued if the
	// connection turns out to have been dead on arrival.
	//
	// 🔴 Under TLS 1.3 the client's handshake completes before the server
	// has judged the client certificate. A rejected certificate therefore
	// shows up as a *read* error moments after a write that returned
	// success -- the test suite caught an event counted as sent that the
	// server never parsed. Writes on a connection that then dies young are
	// treated as unconfirmed and put back, so they are retried rather than
	// lost; if something newer has arrived meanwhile it wins as usual.
	var lastWritten []byte
	var lastExp time.Time
	started := time.Now()

	flush := func() error {
		p, exp := c.take(time.Now())
		if p == nil {
			return nil
		}
		if err := conn.SetWriteDeadline(time.Now().Add(c.cfg.WriteTimeout)); err != nil {
			c.restore(p, exp)
			return err
		}
		if _, err := conn.Write(p); err != nil {
			c.restore(p, exp)
			c.recordFailure(err)
			return fmt.Errorf("write: %w", err)
		}
		lastWritten, lastExp = p, exp
		c.mu.Lock()
		c.stats.Sent++
		c.stats.LastSent = time.Now()
		c.mu.Unlock()
		return nil
	}

	// Whatever arrived while we were disconnected goes first.
	if err := flush(); err != nil {
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			c.mu.Lock()
			c.stats.Disconnects++
			c.stats.LastError = err.Error()
			c.mu.Unlock()
			if lastWritten != nil && time.Since(started) < shortLived {
				c.restore(lastWritten, lastExp)
			}
			return fmt.Errorf("closed by server: %w", err)
		case <-c.wake:
			if err := flush(); err != nil {
				return err
			}
		}
	}
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	defer cancel()

	// Keepalives so a WAN link that goes away without a FIN is noticed in
	// minutes rather than at the next write, which in adaptive mode may be
	// a long way off.
	nd := &net.Dialer{KeepAlive: 30 * time.Second}
	if c.cfg.TLS == nil {
		return nd.DialContext(dctx, "tcp", c.cfg.Addr)
	}
	// The TLS handshake happens inside DialContext, so a server that
	// refuses our certificate during the handshake fails here, under the
	// same deadline. Under TLS 1.3 the rejection can instead arrive as the
	// first read error; see hint.
	td := &tls.Dialer{NetDialer: nd, Config: c.cfg.TLS}
	return td.DialContext(dctx, "tcp", c.cfg.Addr)
}

func (c *Client) describe(conn net.Conn) string {
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return "tcp"
	}
	cs := tc.ConnectionState()
	s := "tls " + tls.VersionName(cs.Version)
	if len(cs.PeerCertificates) > 0 {
		s += ", server cert " + cs.PeerCertificates[0].Subject.CommonName
	}
	return s
}

// hint adds a plain-language reading of the common TLS failure that does not
// present as a handshake error.
func hint(err error, lived time.Duration) string {
	if err == nil || lived >= shortLived {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "bad certificate"), strings.Contains(msg, "certificate required"),
		strings.Contains(msg, "unknown ca"), strings.Contains(msg, "certificate unknown"):
		return " (the server rejected our client certificate: wrong .p12, expired, or not issued by this server's CA)"
	case strings.Contains(msg, "EOF") && lived < 2*time.Second:
		return " (closed immediately: wrong port, or a TLS port dialled as plain TCP)"
	}
	return ""
}

func (c *Client) setConnected(on bool, since time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Connected = on
	c.stats.ConnectedSince = since
}

func (c *Client) recordFailure(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Failures++
	c.stats.LastError = err.Error()
}

func (c *Client) logf(format string, args ...any) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(format, args...)
	}
}

// sleep waits for d or until ctx is done, reporting whether it waited the
// full duration.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// String summarises Stats for a log line.
func (s Stats) String() string {
	state := "disconnected"
	if s.Connected {
		state = "connected"
	}
	out := fmt.Sprintf("%s sent=%d superseded=%d expired=%d failures=%d disconnects=%d",
		state, s.Sent, s.Superseded, s.Expired, s.Failures, s.Disconnects)
	if s.LastError != "" && !s.Connected {
		out += " last-error=" + strings.TrimSpace(s.LastError)
	}
	return out
}
