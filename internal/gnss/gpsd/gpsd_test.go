package gpsd

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

func TestDecoderTrustAndFixLoss(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	d := decoder{event: func(string) {}}
	read := func(s string, at time.Time) *gnss.Fix {
		t.Helper()
		f, err := d.decode([]byte(s), at)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	read(`{"class":"SKY","device":"/dev/gps","uSat":7,"nSat":11,"hdop":1.3}`, now)
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		f := read(fmt.Sprintf(`{"class":"TPV","device":"/dev/gps","mode":3,"time":%q,"lat":41.2,"lon":-87.3,"altHAE":150,"altMSL":180,"eph":4,"epv":6,"speed":0,"track":10}`, at.Format(time.RFC3339)), at)
		if f == nil || f.TimeTrusted != (i == 2) || f.Publishable(at, time.Minute) != (i == 2) {
			t.Fatalf("fix %d: %+v", i, f)
		}
		if i == 2 && (!f.HAEValid || f.HAE != 150 || !f.MSLValid || f.MSL != 180 ||
			!f.EPHValid || f.EPH != 4 || !f.EPVValid || !f.SatsUsedValid || f.SatsUsed != 7 ||
			!f.SatsInViewValid || f.SatsInView != 11 || !f.HDOPValid || f.Quality != gnss.QualityUnknown) {
			t.Fatalf("fields: %+v", f)
		}
	}
	duplicate := read(`{"class":"TPV","device":"/dev/gps","mode":3,"time":"2026-12-12T12:00:02Z","lat":41.2,"lon":-87.3}`, now.Add(4*time.Second))
	if !duplicate.TimeReceivedAt.Equal(now.Add(2 * time.Second)) {
		t.Fatalf("duplicate refreshed time: %+v", duplicate)
	}
	if f := read(`{"class":"TPV","device":"/dev/gps","mode":1}`, now.Add(5*time.Second)); f == nil || f.Valid {
		t.Fatalf("fix loss: %+v", f)
	}
	f := read(`{"class":"TPV","device":"/dev/gps","mode":3,"time":"2026-12-12T12:00:06Z","lat":41.2,"lon":-87.3}`, now.Add(6*time.Second))
	if f.TimeTrusted || f.TimeValid {
		t.Fatalf("time trusted immediately after fix loss: %+v", f)
	}
}

func TestDecoderMissingAndMultipleDevices(t *testing.T) {
	now := time.Now()
	d := decoder{event: func(string) {}}
	for _, s := range []string{
		`{"class":"TPV","device":"a","mode":3,"time":"2026-12-12T12:00:00Z","lat":1}`,
		`{"class":"TPV","device":"a","mode":3,"lat":1,"lon":2}`,
		`{"class":"TPV","device":"b","mode":3,"time":"2026-12-12T12:00:00Z","lat":1,"lon":2}`,
	} {
		f, err := d.decode([]byte(s), now)
		if err != nil || f != nil {
			t.Fatalf("%s: fix=%+v err=%v", s, f, err)
		}
	}
	f, err := d.decode([]byte(`{"class":"TPV","device":"a","mode":3,"time":"bad","lat":1,"lon":2}`), now)
	if err == nil || f == nil || f.Valid {
		t.Fatalf("bad time: fix=%+v err=%v", f, err)
	}
	if _, err := d.decode([]byte(`{"class":"TPV","mode":2}`), now); err == nil {
		t.Fatal("missing device accepted")
	}
	f, err = d.decode([]byte(`{"class":"DEVICE","path":"a","activated":0}`), now)
	if err != nil || f == nil || f.Valid {
		t.Fatalf("device deactivation: fix=%+v err=%v", f, err)
	}
}

func TestDecoderDoesNotTrustRepeatedOrStaleTimestamp(t *testing.T) {
	now := time.Now()
	d := decoder{event: func(string) {}}
	message := `{"class":"TPV","device":"a","mode":3,"time":"2026-12-12T12:00:00Z","lat":1,"lon":2}`
	for i := 0; i < 3; i++ {
		f, err := d.decode([]byte(message), now.Add(time.Duration(i)*time.Second))
		if err != nil || f == nil || f.TimeTrusted {
			t.Fatalf("repeated timestamp %d: %+v, %v", i, f, err)
		}

	}
	f, err := d.decode([]byte(message), now.Add(6*time.Second))
	if err == nil || f == nil || f.Valid {
		t.Fatalf("stopped timestamp: %+v, %v", f, err)
	}
}

func TestSkyCountsDistinctSatellites(t *testing.T) {
	now := time.Now()
	d := decoder{event: func(string) {}}
	_, err := d.decode([]byte(`{"class":"SKY","device":"a","satellites":[{"PRN":1,"used":true},{"PRN":1,"used":false},{"PRN":2,"used":false}]}`), now)
	if err != nil || !d.sky.SatsUsedValid || d.sky.SatsUsed != 1 || !d.sky.SatsInViewValid || d.sky.SatsInView != 2 {
		t.Fatalf("sky: %+v, %v", d.sky, err)
	}
	_, err = d.decode([]byte(`{"class":"SKY","device":"a","satellites":[{"PRN":1}]}`), now)
	if err != nil || d.sky.SatsUsedValid || !d.sky.SatsInViewValid || d.sky.SatsInView != 1 {
		t.Fatalf("missing used flag: %+v, %v", d.sky, err)
	}
	_, err = d.decode([]byte(`{"class":"SKY","device":"a","satellites":[{"used":true}]}`), now)
	if err != nil || d.sky.SatsUsedValid || d.sky.SatsInViewValid {
		t.Fatalf("missing PRN: %+v, %v", d.sky, err)
	}
}

func TestReaderReconnectAndWatch(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fixes := make(chan gnss.Fix, 20)
	done := make(chan error, 1)
	go func() {
		done <- (&Reader{Address: listener.Addr().String(), Device: "/dev/gps"}).Run(ctx, func(f gnss.Fix) { fixes <- f })
	}()
	for connection := 0; connection < 2; connection++ {
		c, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		watch, err := bufio.NewReader(c).ReadString('\n')
		if err != nil || !strings.Contains(watch, `"device":"/dev/gps"`) || !strings.HasPrefix(watch, "?WATCH=") {
			t.Fatalf("watch %q: %v", watch, err)
		}
		for i := 0; i < 3; i++ {
			tm := time.Now().UTC().Truncate(time.Second).Add(time.Duration(i) * time.Second)
			fmt.Fprintf(c, "{\"class\":\"TPV\",\"device\":\"/dev/gps\",\"mode\":3,\"time\":%q,\"lat\":1,\"lon\":2}\n", tm.Format(time.RFC3339))
		}
		for i := 0; i < 3; i++ {
			select {
			case f := <-fixes:
				if f.TimeTrusted != (i == 2) {
					t.Fatalf("connection %d fix %d: %+v", connection, i, f)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for fix")
			}
		}
		c.Close()
		select {
		case f := <-fixes:
			if f.Valid {
				t.Fatalf("disconnect did not clear fix: %+v", f)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for disconnect")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not stop")
	}
}
