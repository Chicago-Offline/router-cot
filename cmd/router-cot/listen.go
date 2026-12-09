package main

import (
	"context"
	"encoding/xml"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/cot"
	"github.com/Chicago-Offline/router-cot/internal/transport"
)

// cmdListen joins the CoT multicast group and prints what arrives.
//
// This exists because "did the datagram leave the router" and "did anything
// receive it" are different questions, and on a bench with no ATAK handset the
// second one is otherwise unanswerable. It is a diagnostic, not a receive
// path: router-cot never acts on what it hears.
func cmdListen(args []string) int {
	fs := flag.NewFlagSet("listen", flag.ExitOnError)
	iface := fs.String("interface", "", "interface to join the group on (default: kernel's choice)")
	group := fs.String("group", transport.DefaultGroup, "multicast group to join")
	port := fs.Int("port", transport.DefaultPort, "UDP port")
	count := fs.Int("count", 0, "stop after this many datagrams (0 = run forever)")
	timeout := fs.Duration("timeout", 0, "give up after this long (0 = no limit)")
	raw := fs.Bool("raw", false, "print the datagram verbatim instead of a summary")
	_ = fs.Parse(args)

	ip := net.ParseIP(*group)
	if ip == nil || ip.To4() == nil || !ip.IsMulticast() {
		fmt.Fprintf(os.Stderr, "error: %q is not an IPv4 multicast group\n", *group)
		return 2
	}

	var ifi *net.Interface
	if *iface != "" {
		var err error
		ifi, err = net.InterfaceByName(*iface)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: interface %s: %v\n", *iface, err)
			return 1
		}
	}

	conn, err := net.ListenMulticastUDP("udp4", ifi, &net.UDPAddr{IP: ip.To4(), Port: *port})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: join %s:%d: %v\n", ip, *port, err)
		return 1
	}
	defer conn.Close()
	_ = conn.SetReadBuffer(1 << 20)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *timeout > 0 {
		var c context.CancelFunc
		ctx, c = context.WithTimeout(ctx, *timeout)
		defer c()
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	fmt.Fprintf(os.Stderr, "listening on %s:%d%s\n", ip, *port, ifaceSuffix(ifi))

	buf := make([]byte, 64*1024)
	n := 0
	for {
		got, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			fmt.Fprintln(os.Stderr, "read:", err)
			return 1
		}
		n++
		payload := buf[:got]
		if *raw {
			fmt.Printf("%s\n", payload)
		} else {
			fmt.Printf("%s  %-21s %4dB  %s\n",
				time.Now().UTC().Format("15:04:05"), src, got, describe(payload))
		}
		if *count > 0 && n >= *count {
			break
		}
	}

	fmt.Fprintf(os.Stderr, "received %d datagram(s)\n", n)
	if n == 0 {
		return 1
	}
	return 0
}

func ifaceSuffix(ifi *net.Interface) string {
	if ifi == nil {
		return ""
	}
	return " via " + ifi.Name
}

// describe summarises a datagram without pretending to understand it.
//
// 🔴 Port 6969 is not CoT-XML-only. ATAK's mesh SA default is a TAK protobuf
// datagram, and other tools share the group. Anything that is not parseable
// XML is reported as such rather than guessed at, so an operator can see at a
// glance that their handset is speaking protobuf and this build is not.
func describe(b []byte) string {
	trimmed := strings.TrimSpace(string(b))
	if !strings.HasPrefix(trimmed, "<") {
		return fmt.Sprintf("non-XML (first bytes %x) - likely TAK protobuf or other traffic", b[:min(8, len(b))])
	}

	var ev cot.Event
	if err := xml.Unmarshal([]byte(trimmed), &ev); err != nil {
		return "XML, but not a CoT event: " + err.Error()
	}

	parts := []string{
		"uid=" + ev.UID,
		"type=" + ev.Type,
	}
	if ev.Detail != nil && ev.Detail.Contact != nil && ev.Detail.Contact.Callsign != "" {
		parts = append(parts, "callsign="+ev.Detail.Contact.Callsign)
	}
	parts = append(parts, fmt.Sprintf("pos=%.6f,%.6f", float64(ev.Point.Lat), float64(ev.Point.Lon)))
	if float64(ev.Point.HAE) == cot.Unknown {
		parts = append(parts, "hae=unknown")
	} else {
		parts = append(parts, fmt.Sprintf("hae=%.1fm", float64(ev.Point.HAE)))
	}
	if float64(ev.Point.CE) == cot.Unknown {
		parts = append(parts, "ce=unknown")
	} else {
		parts = append(parts, fmt.Sprintf("ce=%.1fm", float64(ev.Point.CE)))
	}
	parts = append(parts, "stale="+ev.Stale)
	return strings.Join(parts, " ")
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
