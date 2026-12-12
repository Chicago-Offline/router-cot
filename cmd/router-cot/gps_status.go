package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

const gpsSocketPath = "/var/run/router-cot/gps.sock"
const gpsFreshness = 5 * time.Second

type gpsState struct {
	mu       sync.Mutex
	fix      gnss.Fix
	received time.Time
	static   bool
	setClock func(time.Time) error
}

type gpsResponse struct {
	Error       string   `json:"error,omitempty"`
	Source      string   `json:"source,omitempty"`
	State       string   `json:"state,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	Used        *int     `json:"satellites_used,omitempty"`
	InView      *int     `json:"satellites_in_view,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
	Time        string   `json:"gps_time,omitempty"`
	CanSetTime  bool     `json:"can_set_time"`
	Publishable bool     `json:"publishable"`
	ClockSet    bool     `json:"clock_set,omitempty"`
}

func (s *gpsState) update(f gnss.Fix) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fix, s.received = f, time.Now()
}

func (s *gpsState) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fix, s.received = gnss.Fix{}, time.Time{}
}

func (s *gpsState) response(now time.Time, maxAge time.Duration, set bool) gpsResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.static {
		r := gpsResponse{Source: "static", State: "inactive"}
		if set {
			r.Error = "GPS is inactive in fixed-position mode."
		}
		return r
	}
	r := gpsResponse{Source: "gnss", State: "waiting"}
	if s.received.IsZero() || now.Sub(s.received) < 0 || now.Sub(s.received) > gpsFreshness {
		if set {
			r.Error = "No recent GPS data; wait for a valid fix."
		}
		return r
	}
	f := s.fix
	r.State, r.Mode = "no-fix", f.Mode.String()
	if f.SatsUsedValid {
		r.Used = &f.SatsUsed
	}
	if f.SatsInViewValid {
		r.InView = &f.SatsInView
	}
	if f.TimeValid {
		r.Time = f.Time.UTC().Format(time.RFC3339Nano)
	}
	locked := f.Valid && f.TimeTrusted && f.Quality != gnss.QualityInvalid && f.Mode != gnss.ModeNoFix
	if locked {
		r.State, r.Latitude, r.Longitude = "locked", &f.Lat, &f.Lon
	}
	age := now.Sub(f.TimeReceivedAt)
	r.CanSetTime = locked && f.TimeValid && !f.TimeReceivedAt.IsZero() &&
		age >= 0 && age <= gpsFreshness && f.Time.Year() >= 2020
	r.Publishable = f.Publishable(now, maxAge)
	if set {
		if !r.CanSetTime {
			r.Error = "GPS time is not available from a recent valid fix."
		} else if err := s.setClock(f.Time.Add(age)); err != nil {
			r.Error = "Unable to set the system clock: " + err.Error()
		} else {
			r.ClockSet = true
		}
	}
	return r
}

func startGPSStatus(ctx context.Context, path string, state *gpsState, maxAge time.Duration) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("GPS socket path is not a socket: %s", path)
		}
		if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
			conn.Close()
			return nil, fmt.Errorf("GPS status socket is already in use: %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				var request struct {
					Method string `json:"method"`
				}
				if err := json.NewDecoder(io.LimitReader(c, 1024)).Decode(&request); err != nil {
					_ = json.NewEncoder(c).Encode(gpsResponse{Error: "Invalid request."})
					return
				}
				if request.Method != "status" && request.Method != "set_time" {
					_ = json.NewEncoder(c).Encode(gpsResponse{Error: "Unknown request."})
					return
				}
				_ = json.NewEncoder(c).Encode(state.response(time.Now(), maxAge, request.Method == "set_time"))
			}()
		}
	}()
	return l, nil
}

func cmdGPSRPC(args []string) int {
	if len(args) != 1 || (args[0] != "status" && args[0] != "set_time") {
		fmt.Println(`{"error":"Unknown GPS request."}`)
		return 1
	}
	c, err := net.DialTimeout("unix", gpsSocketPath, 2*time.Second)
	if err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(gpsResponse{Error: "GPS status unavailable; is router-cot running?"})
		return 0
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(c).Encode(map[string]string{"method": args[0]}); err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(gpsResponse{Error: "GPS request failed: " + err.Error()})
		return 0
	}
	var response gpsResponse
	if err := json.NewDecoder(c).Decode(&response); err != nil {
		response = gpsResponse{Error: "GPS response failed: " + err.Error()}
	}
	_ = json.NewEncoder(os.Stdout).Encode(response)
	return 0
}
