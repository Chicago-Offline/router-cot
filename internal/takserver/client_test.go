package takserver

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// testServer is a minimal stand-in for a TAK server's streaming input: it
// accepts one connection at a time, hands every line it reads to lines,
// and can be told to drop the current connection.
type testServer struct {
	t     *testing.T
	ln    net.Listener
	lines chan string
	conns chan net.Conn

	mu   sync.Mutex
	cur  net.Conn
	accs int
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{t: t, ln: ln, lines: make(chan string, 64), conns: make(chan net.Conn, 8)}
	go s.accept()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *testServer) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.cur = c
		s.accs++
		s.mu.Unlock()
		s.conns <- c
		go func() {
			r := bufio.NewReader(c)
			for {
				line, err := r.ReadString('\n')
				if line != "" {
					s.lines <- line
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

func (s *testServer) addr() string { return s.ln.Addr().String() }

func (s *testServer) dropCurrent() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		s.cur.Close()
	}
}

func (s *testServer) accepted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accs
}

func (s *testServer) waitConn(t *testing.T) net.Conn {
	t.Helper()
	select {
	case c := <-s.conns:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("client never connected")
		return nil
	}
}

func (s *testServer) waitLine(t *testing.T) string {
	t.Helper()
	select {
	case l := <-s.lines:
		return l
	case <-time.After(5 * time.Second):
		t.Fatal("no line received")
		return ""
	}
}

func (s *testServer) expectSilence(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case l := <-s.lines:
		t.Fatalf("unexpected line %q", l)
	case <-time.After(d):
	}
}

func fastClient(t *testing.T, addr string) (*Client, context.CancelFunc) {
	t.Helper()
	c, err := New(Config{
		Addr:       addr,
		MinBackoff: 20 * time.Millisecond,
		MaxBackoff: 100 * time.Millisecond,
		Logf:       t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return c, cancel
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestNewRejectsBadAddress(t *testing.T) {
	for _, addr := range []string{"", "host", ":8089", "host:port:extra"} {
		if _, err := New(Config{Addr: addr}); err == nil {
			t.Errorf("New(%q) accepted", addr)
		}
	}
}

func TestOfferBeforeConnectIsFlushedOnConnect(t *testing.T) {
	srv := newTestServer(t)
	c, err := New(Config{Addr: srv.addr(), MinBackoff: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c.Offer([]byte("<event/>"), time.Time{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	if got := srv.waitLine(t); got != "<event/>\n" {
		t.Fatalf("got %q, want framed event", got)
	}
	st := c.Stats()
	if st.Sent != 1 || !st.Connected {
		t.Fatalf("stats %+v", st)
	}
}

func TestLatestOnlyWhileDisconnected(t *testing.T) {
	// No server yet: everything offered has nowhere to go.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	c, _ := fastClient(t, addr)
	waitFor(t, "a connect failure", func() bool { return c.Stats().Failures >= 1 })

	c.Offer([]byte("one"), time.Time{})
	c.Offer([]byte("two"), time.Time{})
	c.Offer([]byte("three"), time.Time{})

	st := c.Stats()
	if st.Superseded != 2 {
		t.Fatalf("superseded = %d, want 2", st.Superseded)
	}
	if !c.Pending() {
		t.Fatal("expected the latest event to be pending")
	}

	// Now bring the server up on that same port and only "three" should land.
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("could not rebind %s: %v", addr, err)
	}
	defer ln.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if line != "three\n" {
		t.Fatalf("got %q, want only the latest event", line)
	}
}

func TestExpiredEventIsDroppedNotSent(t *testing.T) {
	srv := newTestServer(t)
	c, _ := fastClient(t, srv.addr())
	srv.waitConn(t)

	c.Offer([]byte("stale"), time.Now().Add(-time.Second))
	srv.expectSilence(t, 100*time.Millisecond)
	if st := c.Stats(); st.Expired != 1 || st.Sent != 0 {
		t.Fatalf("stats %+v", st)
	}

	c.Offer([]byte("fresh"), time.Now().Add(time.Minute))
	if got := srv.waitLine(t); got != "fresh\n" {
		t.Fatalf("got %q", got)
	}
}

func TestReconnectAfterServerCloses(t *testing.T) {
	srv := newTestServer(t)
	c, _ := fastClient(t, srv.addr())
	srv.waitConn(t)

	c.Offer([]byte("a"), time.Time{})
	srv.waitLine(t)

	srv.dropCurrent()
	waitFor(t, "disconnect to be noticed", func() bool { return c.Stats().Disconnects == 1 })
	srv.waitConn(t)
	waitFor(t, "reconnect", func() bool { return c.Stats().Connected })

	c.Offer([]byte("b"), time.Time{})
	// The first connection died young, so "a" counts as unconfirmed and
	// is retransmitted ahead of "b". A duplicate event is idempotent on a
	// TAK server; a lost one is a gap, so this is the side to err on.
	var got []string
	for len(got) < 3 {
		l := srv.waitLine(t)
		got = append(got, l)
		if l == "b\n" {
			break
		}
	}
	if got[len(got)-1] != "b\n" || len(got) > 2 {
		t.Fatalf("after reconnect got %q, want at most a retransmitted a then b", got)
	}
	if srv.accepted() != 2 {
		t.Fatalf("accepted %d connections, want 2", srv.accepted())
	}
}

func TestInboundTrafficIsDrainedNotFatal(t *testing.T) {
	srv := newTestServer(t)
	c, _ := fastClient(t, srv.addr())
	conn := srv.waitConn(t)

	// A real TAK server streams other clients' CoT down the pipe,
	// starting with a protocol-negotiation event. Push well past any
	// socket buffer to prove nobody is holding it.
	junk := []byte(strings.Repeat("<event uid='someone-else'/>\n", 64))
	for i := 0; i < 2048; i++ {
		if _, err := conn.Write(junk); err != nil {
			t.Fatalf("server write %d: %v", i, err)
		}
	}

	c.Offer([]byte("still-here"), time.Time{})
	if got := srv.waitLine(t); got != "still-here\n" {
		t.Fatalf("got %q", got)
	}
	if st := c.Stats(); !st.Connected || st.Disconnects != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestRunReturnsOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	c, err := New(Config{Addr: addr, MinBackoff: time.Hour, MaxBackoff: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	waitFor(t, "first failure", func() bool { return c.Stats().Failures >= 1 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v on cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel while backing off")
	}
}

func TestFrameAddsExactlyOneNewline(t *testing.T) {
	if got := string(frame([]byte("x"))); got != "x\n" {
		t.Errorf("frame(x) = %q", got)
	}
	if got := string(frame([]byte("x\n"))); got != "x\n" {
		t.Errorf("frame(x\\n) = %q", got)
	}
}
