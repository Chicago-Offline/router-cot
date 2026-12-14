// Command router-cot publishes a router's GNSS position to ATAK as CoT over
// serverless UDP multicast. No TAK server, no internet, no ATAK plugin.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/gnss/nmea"
	"github.com/Chicago-Offline/router-cot/internal/usbpower"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "usb-power-guard":
		signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		if err := usbpower.Guard(); err != nil {
			fmt.Fprintln(os.Stderr, "USB recovery guard:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case "devices":
		os.Exit(cmdDevices(os.Args[2:]))
	case "probe":
		os.Exit(cmdProbe(os.Args[2:]))
	case "serve":
		os.Exit(cmdServe(os.Args[2:]))
	case "gps-rpc":
		os.Exit(cmdGPSRPC(os.Args[2:]))
	case "status":
		os.Exit(cmdStatus(os.Args[2:]))
	case "uid":
		os.Exit(cmdUID(os.Args[2:]))
	case "interfaces":
		os.Exit(cmdInterfaces(os.Args[2:]))
	case "listen":
		os.Exit(cmdListen(os.Args[2:]))
	case "enroll":
		os.Exit(cmdEnroll(os.Args[2:]))
	case "version", "--version", "-version":
		fmt.Println("router-cot", version)
		os.Exit(0)
	case "-h", "--help", "help":
		usage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `router-cot - GNSS position to ATAK CoT

Subcommands:
  serve        publish CoT to ATAK until stopped
  devices      list USB serial devices and their USB identity
  probe        open a GNSS receiver and print decoded fixes
  listen       join the CoT group and print what arrives (diagnostic)
  status       print the local runtime status JSON
  interfaces   list interfaces eligible for multicast egress
  enroll       obtain a client certificate from a TAK server (tak:// link)
  uid          print this node's persistent CoT UID (-reset to mint a new one)
  version      print the build version

Run a subcommand with -h for its flags.

There is no default multicast interface. 'serve' requires -interface, because
an unpinned multicast send is routed by the unicast table and leaves by the
WAN.
`)
}

func cmdDevices(args []string) int {
	fs := flag.NewFlagSet("devices", flag.ExitOnError)
	_ = fs.Parse(args)

	devs, err := nmea.ListSerialDevices()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if len(devs) == 0 {
		fmt.Println("no USB serial devices found")
		return 1
	}
	for _, d := range devs {
		fmt.Printf("%-16s %-10s %-20s %-24s usb=%s serial=%q\n",
			d.Path, d.VIDPID(), nonEmpty(d.Manufacturer, "-"),
			nonEmpty(d.Product, "-"), d.USBPath, d.Serial)
	}
	return 0
}

func cmdProbe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	path := fs.String("device", "", "explicit device path, e.g. /dev/ttyACM0")
	vidpid := fs.String("usb-id", "", "select by USB id, e.g. 1546:01a7")
	serial := fs.String("usb-serial", "", "select by USB iSerial")
	count := fs.Int("count", 5, "stop after this many fixes (0 = run forever)")
	timeout := fs.Duration("timeout", 60*time.Second, "give up after this long")
	maxAge := fs.Duration("max-age", time.Minute, "fix age beyond which it is not publishable")
	_ = fs.Parse(args)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *timeout > 0 {
		var c context.CancelFunc
		ctx, c = context.WithTimeout(ctx, *timeout)
		defer c()
	}

	r := &nmea.Reader{
		Selector: nmea.Selector{Path: *path, VIDPID: *vidpid, Serial: *serial},
		OnEvent:  func(m string) { fmt.Fprintln(os.Stderr, "[nmea]", m) },
	}

	n := 0
	var cancelAfter context.CancelFunc
	ctx, cancelAfter = context.WithCancel(ctx)
	defer cancelAfter()

	err := r.Run(ctx, func(f gnss.Fix) {
		n++
		printFix(f, *maxAge)
		if *count > 0 && n >= *count {
			cancelAfter()
		}
	})
	if n == 0 {
		fmt.Fprintln(os.Stderr, "no fixes decoded;", r.BadLines, "unparseable lines")
		if err != nil {
			fmt.Fprintln(os.Stderr, "reader:", err)
		}
		return 1
	}
	return 0
}

func printFix(f gnss.Fix, maxAge time.Duration) {
	now := time.Now().UTC()
	fmt.Printf("time=%s valid=%v mode=%s quality=%d sats=%d/%d\n",
		fmtTime(f), f.Valid, f.Mode, f.Quality, f.SatsUsed, f.SatsInView)
	fmt.Printf("  pos      %s\n", fmtPos(f))
	fmt.Printf("  alt      msl=%s geoid=%s hae=%s\n",
		fmtF(f.MSL, f.MSLValid, "m"), fmtF(f.GeoidSep, f.GeoidSepValid, "m"), fmtF(f.HAE, f.HAEValid, "m"))
	fmt.Printf("  dop      pdop=%s hdop=%s vdop=%s\n",
		fmtF(f.PDOP, f.PDOPValid, ""), fmtF(f.HDOP, f.HDOPValid, ""), fmtF(f.VDOP, f.VDOPValid, ""))
	fmt.Printf("  motion   speed=%s course=%s\n",
		fmtF(f.SpeedMPS, f.SpeedValid, "m/s"), fmtF(f.CourseDeg, f.CourseValid, "deg"))
	fmt.Printf("  accuracy eph=%s epv=%s\n",
		fmtF(f.EPH, f.EPHValid, "m"), fmtF(f.EPV, f.EPVValid, "m"))
	fmt.Printf("  publishable=%v (host clock skew %s)\n",
		f.Publishable(now, maxAge), skew(f, now))
}

func fmtTime(f gnss.Fix) string {
	if !f.TimeValid {
		return "unknown"
	}
	return f.Time.Format(time.RFC3339)
}

func fmtPos(f gnss.Fix) string {
	if !f.Valid {
		return "no fix"
	}
	return fmt.Sprintf("%.7f, %.7f", f.Lat, f.Lon)
}

// fmtF never invents a value: an invalid quantity prints as "unknown", not 0.
func fmtF(v float64, ok bool, unit string) string {
	if !ok {
		return "unknown"
	}
	if unit == "" {
		return fmt.Sprintf("%.2f", v)
	}
	return fmt.Sprintf("%.2f%s", v, unit)
}

func skew(f gnss.Fix, now time.Time) string {
	if !f.TimeValid {
		return "n/a"
	}
	return now.Sub(f.Time).Round(time.Second).String()
}

func nonEmpty(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}
