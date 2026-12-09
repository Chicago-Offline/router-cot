package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/identity"
	"github.com/Chicago-Offline/router-cot/internal/takserver"
)

// cmdEnroll performs TAK Server certificate enrollment from a tak:// link
// (or host/username/token) and writes the resulting .p12 where the service
// expects it. It prints the UCI lines to set; it does not set them (D9).
func cmdEnroll(args []string) int {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	link := fs.String("url", "", "tak://com.atakmap.app/enroll?host=...&username=...&token=... onboarding link")
	host := fs.String("host", "", "TAK server host (alternative to -url)")
	port := fs.Int("port", 0, "enrollment HTTPS port (default 8446, or the port in the link)")
	username := fs.String("username", "", "enrollment username (alternative to -url)")
	token := fs.String("token", "", "enrollment token / password (alternative to -url; or env ROUTER_COT_ENROLL_TOKEN)")
	caFile := fs.String("ca", "", "PEM CA to verify the enrollment server with")
	fingerprint := fs.String("fingerprint", "", "pin the enrollment server's certificate by sha256 (hex, colons optional)")
	tofu := fs.Bool("trust-on-first-use", false, "accept whatever certificate the enrollment server presents and print its fingerprint")
	outDir := fs.String("out-dir", filepath.Dir(identity.DefaultPath), "directory for the .p12 and ca.pem")
	password := fs.String("password", "atakatak", "password for the written .p12 files")
	uidFile := fs.String("uid-file", identity.DefaultPath, "node UID, reported to the server as clientUid")
	streamPort := fs.Int("stream-port", 8089, "the server's TLS streaming port, for the printed configuration")
	force := fs.Bool("force", false, "overwrite existing files")
	_ = fs.Parse(args)

	var l takserver.EnrollLink
	var err error
	if *link != "" {
		if l, err = takserver.ParseEnrollLink(*link); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
	} else {
		l = takserver.EnrollLink{Host: *host, Username: *username, Token: firstNonEmpty(*token, os.Getenv("ROUTER_COT_ENROLL_TOKEN"))}
	}
	if *port != 0 {
		l.Port = *port
	}
	if l.Host == "" || l.Username == "" || l.Token == "" {
		fmt.Fprintln(os.Stderr, "error: need -url, or -host, -username and -token")
		return 2
	}

	uid, err := identity.Load(*uidFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}

	p12Path := filepath.Join(*outDir, l.Username+".p12")
	caPath := filepath.Join(*outDir, "ca.pem")
	if !*force {
		for _, p := range []string{p12Path, caPath} {
			if _, err := os.Stat(p); err == nil {
				fmt.Fprintf(os.Stderr, "error: %s exists; pass -force to overwrite\n", p)
				return 1
			}
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	en, err := takserver.Enroll(ctx, takserver.EnrollOptions{
		Link:              l,
		ClientUID:         uid,
		Version:           "router-cot " + version,
		CAFile:            *caFile,
		FingerprintSHA256: *fingerprint,
		TrustOnFirstUse:   *tofu,
		Timeout:           90 * time.Second,
		Logf:              func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	p12, err := en.P12(*password, l.Username)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if err := os.WriteFile(p12Path, p12, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	wroteCA := false
	if len(en.CAs) > 0 {
		if err := os.WriteFile(caPath, en.CAPEM(), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		wroteCA = true
	}

	if *tofu {
		fmt.Fprintf(os.Stderr, "\nNOTE: the enrollment server was trusted on first use. Its certificate was\n      sha256 %s\n      If that is not the fingerprint the server operator expects, discard %s.\n", en.ServerFingerprint, p12Path)
	}

	fmt.Printf("\nwrote %s (CN=%s, expires %s)\n", p12Path, en.Cert.Subject.CommonName, en.Cert.NotAfter.Format("2006-01-02"))
	if wroteCA {
		fmt.Printf("wrote %s (%d certs)\n", caPath, len(en.CAs))
	}
	fmt.Printf("\nTo stream to this server, set in /etc/config/router-cot (or the LuCI TAK server tab):\n\n")
	lines := []string{
		"uci set router-cot.main.tak_server='" + l.Host + ":" + strconv.Itoa(*streamPort) + "'",
		"uci set router-cot.main.tak_protocol='tls'",
		"uci set router-cot.main.tak_p12='" + p12Path + "'",
		"uci set router-cot.main.tak_p12_password='" + *password + "'",
	}
	if wroteCA {
		lines = append(lines, "uci set router-cot.main.tak_ca='"+caPath+"'")
	}
	lines = append(lines,
		"uci set router-cot.main.tak_verify='full'   # use 'chain' if the server cert does not name "+l.Host,
		"uci commit router-cot && /etc/init.d/router-cot restart")
	fmt.Println("  " + strings.Join(lines, "\n  "))
	return 0
}
