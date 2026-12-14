package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/takserver"
)

const defaultRuntimeStatusPath = "/var/run/router-cot/status.json"

type statusPosition struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type takServerStatus struct {
	Address   string     `json:"address"`
	Connected bool       `json:"connected"`
	Sent      int        `json:"sent"`
	Failures  int        `json:"failures"`
	LastError string     `json:"last_error,omitempty"`
	LastSent  *time.Time `json:"last_sent,omitempty"`
}

type runtimeStatusDocument struct {
	SchemaVersion              int              `json:"schema_version"`
	State                      string           `json:"state"`
	GeneratedAt                time.Time        `json:"generated_at"`
	Version                    string           `json:"version"`
	UID                        string           `json:"uid"`
	Callsign                   string           `json:"callsign"`
	UptimeSeconds              float64          `json:"uptime_seconds"`
	Provider                   string           `json:"provider"`
	GPSConnected               *bool            `json:"gps_connected,omitempty"`
	FixMode                    string           `json:"fix_mode,omitempty"`
	FixAgeSeconds              *float64         `json:"fix_age_seconds,omitempty"`
	FixPublishable             *bool            `json:"fix_publishable,omitempty"`
	SatellitesUsed             *int             `json:"satellites_used,omitempty"`
	SatellitesInView           *int             `json:"satellites_in_view,omitempty"`
	Position                   *statusPosition  `json:"position,omitempty"`
	DryRun                     bool             `json:"dry_run"`
	LastSuccessfulTransmission *time.Time       `json:"last_successful_transmission,omitempty"`
	Destinations               []string         `json:"destinations"`
	EventsPublished            int              `json:"events_published"`
	EventsSkipped              int              `json:"events_skipped"`
	EventsFailed               int              `json:"events_failed"`
	PacketsSent                int              `json:"packets_sent"`
	PacketsFailed              int              `json:"packets_failed"`
	Error                      string           `json:"error,omitempty"`
	TAKServer                  *takServerStatus `json:"tak_server,omitempty"`
}

type runtimeStatus struct {
	mu sync.Mutex

	startedAt    time.Time
	version      string
	uid          string
	callsign     string
	provider     string
	destinations []string
	dryRun       bool

	fix           gnss.Fix
	fixReceivedAt time.Time
	fixSeen       bool

	eventsPublished int
	eventsSkipped   int
	eventsFailed    int
	packetsSent     int
	packetsFailed   int
	lastSent        time.Time
	lastError       string
	stopped         bool
}

func newRuntimeStatus(version, uid, callsign, provider string, destinations []string, dryRun bool, startedAt time.Time) *runtimeStatus {
	return &runtimeStatus{
		version:      version,
		uid:          uid,
		callsign:     callsign,
		provider:     provider,
		destinations: append([]string(nil), destinations...),
		dryRun:       dryRun,
		startedAt:    startedAt,
	}
}

func (s *runtimeStatus) observeFix(f gnss.Fix, receivedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fix, s.fixReceivedAt, s.fixSeen = f, receivedAt, true
}

func (s *runtimeStatus) packetCounts(sent, failed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.packetsSent += sent
	s.packetsFailed += failed
}

func (s *runtimeStatus) skipped() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventsSkipped++
}

func (s *runtimeStatus) eventFailed(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventsFailed++
	s.lastError = message
}

func (s *runtimeStatus) sendAccepted(at time.Time, transmitted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventsPublished++
	if transmitted {
		s.lastSent = at
	}
	s.lastError = ""
}

func (s *runtimeStatus) setError(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = message
}

func (s *runtimeStatus) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
}

func (s *runtimeStatus) snapshot(now time.Time, maxFixAge time.Duration, tak *takserver.Client) runtimeStatusDocument {
	s.mu.Lock()
	doc := runtimeStatusDocument{
		SchemaVersion:   1,
		State:           "running",
		GeneratedAt:     now.UTC(),
		Version:         s.version,
		UID:             s.uid,
		Callsign:        s.callsign,
		UptimeSeconds:   now.Sub(s.startedAt).Seconds(),
		Provider:        s.provider,
		Destinations:    append([]string(nil), s.destinations...),
		DryRun:          s.dryRun,
		EventsPublished: s.eventsPublished,
		EventsSkipped:   s.eventsSkipped,
		EventsFailed:    s.eventsFailed,
		PacketsSent:     s.packetsSent,
		PacketsFailed:   s.packetsFailed,
		Error:           s.lastError,
	}
	fix, receivedAt, fixSeen := s.fix, s.fixReceivedAt, s.fixSeen
	lastSent, stopped := s.lastSent, s.stopped
	s.mu.Unlock()

	if doc.UptimeSeconds < 0 {
		doc.UptimeSeconds = 0
	}
	if !lastSent.IsZero() {
		t := lastSent.UTC()
		doc.LastSuccessfulTransmission = &t
	}
	if fixSeen {
		doc.FixMode = fix.Mode.String()
		if fix.TimeValid {
			age := now.Sub(fix.Time).Seconds()
			doc.FixAgeSeconds = &age
		}
		publishable := fix.Publishable(now, maxFixAge)
		doc.FixPublishable = &publishable
		if fix.SatsUsedValid {
			n := fix.SatsUsed
			doc.SatellitesUsed = &n
		}
		if fix.SatsInViewValid {
			n := fix.SatsInView
			doc.SatellitesInView = &n
		}
		if fix.Valid {
			doc.Position = &statusPosition{Latitude: fix.Lat, Longitude: fix.Lon}
		}
	}
	if doc.Provider != "static" {
		connected := fixSeen && !receivedAt.IsZero() && now.Sub(receivedAt) >= 0 && now.Sub(receivedAt) <= gpsFreshness
		doc.GPSConnected = &connected
		if !connected && doc.Error == "" {
			doc.State = "waiting_for_gps"
		} else if connected && fixSeen && !fix.Publishable(now, maxFixAge) && doc.Error == "" {
			doc.State = "waiting_for_fix"
		}
	}
	if doc.Error != "" {
		doc.State = "degraded"
	}
	if stopped {
		doc.State = "stopped"
	}
	if tak != nil {
		stats := tak.Stats()
		var takLastSent *time.Time
		if !stats.LastSent.IsZero() {
			t := stats.LastSent.UTC()
			takLastSent = &t
			if doc.LastSuccessfulTransmission == nil || t.After(*doc.LastSuccessfulTransmission) {
				doc.LastSuccessfulTransmission = &t
			}
		}
		doc.TAKServer = &takServerStatus{
			Address:   tak.Addr(),
			Connected: stats.Connected,
			Sent:      stats.Sent,
			Failures:  stats.Failures,
			LastError: stats.LastError,
			LastSent:  takLastSent,
		}
		doc.PacketsSent += stats.Sent
		doc.PacketsFailed += stats.Failures
		if !stats.Connected && stats.LastError != "" && doc.Error == "" && !stopped {
			doc.State = "degraded"
		}
	}
	return doc
}

type runtimeStatusWriter struct {
	path     string
	snapshot func() runtimeStatusDocument
	logf     func(string, ...any)
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	lastLog  time.Time
}

func startRuntimeStatusWriter(path string, snapshot func() runtimeStatusDocument, logf func(string, ...any)) (*runtimeStatusWriter, error) {
	w := &runtimeStatusWriter{
		path:     path,
		snapshot: snapshot,
		logf:     logf,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	if err := w.write(); err != nil {
		return nil, err
	}
	go w.run()
	return w, nil
}

func (w *runtimeStatusWriter) run() {
	defer close(w.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := w.write(); err != nil {
				w.logWriteError(err)
			}
		case <-w.stop:
			return
		}
	}
}

func (w *runtimeStatusWriter) close() error {
	w.once.Do(func() {
		close(w.stop)
		<-w.done
	})
	return w.write()
}

func (w *runtimeStatusWriter) write() error {
	if w.path == "" {
		return fmt.Errorf("status file path is empty")
	}
	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create status directory: %w", err)
	}
	data, err := json.MarshalIndent(w.snapshot(), "", "  ")
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".status-*")
	if err != nil {
		return fmt.Errorf("create status temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("set status file permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write status file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync status file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close status file: %w", err)
	}
	if err := os.Rename(tmpName, w.path); err != nil {
		return fmt.Errorf("replace status file: %w", err)
	}
	return nil
}

func (w *runtimeStatusWriter) logWriteError(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if !w.lastLog.IsZero() && now.Sub(w.lastLog) < time.Minute {
		return
	}
	w.lastLog = now
	w.logf("status file: %v", err)
}

func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	path := fs.String("file", defaultRuntimeStatusPath, "runtime status JSON file")
	_ = fs.Parse(args)

	data, err := os.ReadFile(*path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "status unavailable: %v\n", err)
		return 1
	}
	var status runtimeStatusDocument
	if err := json.Unmarshal(data, &status); err != nil {
		fmt.Fprintf(os.Stderr, "invalid status file: %v\n", err)
		return 1
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, data, "", "  "); err != nil {
		fmt.Fprintf(os.Stderr, "invalid status JSON: %v\n", err)
		return 1
	}
	fmt.Print(formatted.String())
	return 0
}
