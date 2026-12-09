package takserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

type testCert struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	tls  tls.Certificate
}

func newCA(t *testing.T, cn string) testCert {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return testCert{cert: cert, key: key, tls: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}}
}

type leafOpts struct {
	cn       string
	dns      []string
	ips      []net.IP
	eku      []x509.ExtKeyUsage
	notAfter time.Time
}

func issue(t *testing.T, ca testCert, o leafOpts) testCert {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	na := o.notAfter
	if na.IsZero() {
		na = time.Now().Add(365 * 24 * time.Hour)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: o.cn},
		NotBefore:    time.Now().Add(-2 * time.Hour),
		NotAfter:     na,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  o.eku,
		DNSNames:     o.dns,
		IPAddresses:  o.ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return testCert{cert: cert, key: key, tls: tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key, Leaf: cert}}
}

func serverLeaf(t *testing.T, ca testCert) testCert {
	return issue(t, ca, leafOpts{cn: "takserver", ips: []net.IP{net.IPv4(127, 0, 0, 1)}, eku: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
}

func clientLeaf(t *testing.T, ca testCert) testCert {
	return issue(t, ca, leafOpts{cn: "router-cot-test", eku: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
}

// writeP12 writes a client bundle the way a TAK server hands one out:
// key, leaf, and (optionally) the issuing CA, password protected.
func writeP12(t *testing.T, dir, name string, leaf testCert, cas []*x509.Certificate, pw string) string {
	t.Helper()
	data, err := pkcs12.Modern.Encode(leaf.key, leaf.cert, cas, pw)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeTruststore(t *testing.T, dir, name string, ca testCert, pw string) string {
	t.Helper()
	data, err := pkcs12.Modern.EncodeTrustStore([]*x509.Certificate{ca.cert}, pw)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writePEMCA(t *testing.T, dir string, ca testCert) string {
	t.Helper()
	p := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// tlsServer accepts TLS connections presenting serverCert and, when
// clientCA is non-nil, requires a client certificate from it. It records
// the first line read on each connection.
func tlsServer(t *testing.T, serverCert tls.Certificate, clientCA *x509.Certificate) (addr string, lines <-chan string) {
	t.Helper()
	cfg := &tls.Config{Certificates: []tls.Certificate{serverCert}, MinVersion: tls.VersionTLS12}
	if clientCA != nil {
		pool := x509.NewCertPool()
		pool.AddCert(clientCA)
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan string, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				n, err := c.Read(buf)
				if err == nil {
					ch <- string(buf[:n])
				}
				// Hold the connection open until the test ends.
				for {
					if _, err := c.Read(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), ch
}

func runTLSClient(t *testing.T, addr string, tc TLSConfig) (*Client, TLSInfo) {
	t.Helper()
	cfg, info, err := tc.Build(addr)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	c, err := New(Config{Addr: addr, TLS: cfg, MinBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return c, info
}

func expectDelivery(t *testing.T, c *Client, lines <-chan string) {
	t.Helper()
	c.Offer([]byte("<event/>"), time.Time{})
	select {
	case got := <-lines:
		if got != "<event/>\n" {
			t.Fatalf("server read %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("nothing delivered; stats %+v", c.Stats())
	}
}

func expectNoConnection(t *testing.T, c *Client, lines <-chan string, wantErr string) {
	t.Helper()
	c.Offer([]byte("<event/>"), time.Time{})
	waitFor(t, "a failure to be recorded", func() bool {
		st := c.Stats()
		return st.Failures > 0 || st.Disconnects > 0
	})
	select {
	case got := <-lines:
		t.Fatalf("server received %q despite expected failure", got)
	case <-time.After(150 * time.Millisecond):
	}
	if st := c.Stats(); wantErr != "" && !strings.Contains(st.LastError, wantErr) {
		t.Fatalf("last error %q does not mention %q", st.LastError, wantErr)
	}
}

func TestTLSFullVerifyWithP12AndTruststore(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	addr, lines := tlsServer(t, serverLeaf(t, ca).tls, ca.cert)

	p12 := writeP12(t, dir, "user.p12", clientLeaf(t, ca), nil, "atakatak")
	ts := writeTruststore(t, dir, "truststore-root.p12", ca, "atakatak")

	c, info := runTLSClient(t, addr, TLSConfig{P12File: p12, P12Password: "atakatak", TruststoreFile: ts})
	if info.Verify != VerifyFull || !strings.HasPrefix(info.Trust, "truststore ") || !strings.Contains(info.Identity, "CN=router-cot-test") {
		t.Fatalf("info %+v", info)
	}
	if len(info.Warnings) != 0 {
		t.Fatalf("unexpected warnings %v", info.Warnings)
	}
	expectDelivery(t, c, lines)
}

func TestTLSTrustFallsBackToChainEmbeddedInP12(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	addr, lines := tlsServer(t, serverLeaf(t, ca).tls, ca.cert)

	p12 := writeP12(t, dir, "user.p12", clientLeaf(t, ca), []*x509.Certificate{ca.cert}, "pw")
	c, info := runTLSClient(t, addr, TLSConfig{P12File: p12, P12Password: "pw"})
	if !strings.HasPrefix(info.Trust, "ca chain embedded") {
		t.Fatalf("trust = %q", info.Trust)
	}
	expectDelivery(t, c, lines)
}

func TestTLSPEMCAAndPEMIdentity(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	addr, lines := tlsServer(t, serverLeaf(t, ca).tls, ca.cert)

	cl := clientLeaf(t, ca)
	certPath := filepath.Join(dir, "client.crt")
	keyPath := filepath.Join(dir, "client.key")
	os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cl.cert.Raw}), 0o600)
	kder, _ := x509.MarshalECPrivateKey(cl.key)
	os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600)

	c, info := runTLSClient(t, addr, TLSConfig{CertFile: certPath, KeyFile: keyPath, CAFile: writePEMCA(t, dir, ca)})
	if !strings.HasPrefix(info.Trust, "ca ") {
		t.Fatalf("trust = %q", info.Trust)
	}
	expectDelivery(t, c, lines)
}

func TestTLSFullRejectsHostnameMismatchChainAccepts(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	// Certificate names a host we are not dialling: the TAK norm.
	srv := issue(t, ca, leafOpts{cn: "takserver.internal", dns: []string{"takserver.internal"}, eku: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	addr, lines := tlsServer(t, srv.tls, nil)
	caPEM := writePEMCA(t, dir, ca)

	full, _ := runTLSClient(t, addr, TLSConfig{CAFile: caPEM, Verify: VerifyFull})
	expectNoConnection(t, full, lines, "certificate")

	chain, _ := runTLSClient(t, addr, TLSConfig{CAFile: caPEM, Verify: VerifyChain})
	expectDelivery(t, chain, lines)
}

func TestTLSChainRejectsClientCertPosingAsServer(t *testing.T) {
	// Every enrolled ATAK user holds a certificate from the same CA. One
	// of them standing up a fake server must not pass chain verification.
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	impostor := clientLeaf(t, ca)
	addr, lines := tlsServer(t, impostor.tls, nil)

	c, _ := runTLSClient(t, addr, TLSConfig{CAFile: writePEMCA(t, dir, ca), Verify: VerifyChain})
	expectNoConnection(t, c, lines, "")
}

func TestTLSChainRejectsForeignCAButNoneAccepts(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	other := newCA(t, "Somebody Else")
	addr, lines := tlsServer(t, serverLeaf(t, other).tls, nil)
	caPEM := writePEMCA(t, dir, ca)

	chain, _ := runTLSClient(t, addr, TLSConfig{CAFile: caPEM, Verify: VerifyChain})
	expectNoConnection(t, chain, lines, "")

	none, info := runTLSClient(t, addr, TLSConfig{CAFile: caPEM, Verify: VerifyNone})
	if !strings.Contains(info.Trust, "NONE") {
		t.Fatalf("trust = %q", info.Trust)
	}
	expectDelivery(t, none, lines)
}

func TestTLSServerRejectsForeignClientCert(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	other := newCA(t, "Somebody Else")
	addr, lines := tlsServer(t, serverLeaf(t, ca).tls, ca.cert)

	p12 := writeP12(t, dir, "wrong.p12", clientLeaf(t, other), nil, "pw")
	c, _ := runTLSClient(t, addr, TLSConfig{P12File: p12, P12Password: "pw", CAFile: writePEMCA(t, dir, ca)})
	expectNoConnection(t, c, lines, "certificate")

	// TLS 1.3 lets the first write succeed before the server's rejection
	// arrives. The event must not be lost to that: it is re-queued and the
	// stats say the connection was dropped, not that delivery worked.
	waitFor(t, "the unconfirmed event to be re-queued", func() bool {
		st := c.Stats()
		return st.Disconnects >= 1 && (c.Pending() || !st.Connected)
	})
	if st := c.Stats(); st.Sent > 0 && !c.Pending() && st.Connected {
		t.Fatalf("event written and not re-queued: %+v", st)
	}
}

func TestBuildErrors(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")
	p12 := writeP12(t, dir, "user.p12", clientLeaf(t, ca), nil, "right")
	ts := writeTruststore(t, dir, "ts.p12", ca, "right")

	cases := []struct {
		name string
		cfg  TLSConfig
		want string
	}{
		{"wrong p12 password", TLSConfig{P12File: p12, P12Password: "wrong"}, "atakatak"},
		{"truststore as identity", TLSConfig{P12File: ts, P12Password: "right"}, "no private key"},
		{"identity as truststore", TLSConfig{TruststoreFile: p12, TruststorePassword: "right"}, "openssl pkcs12"},
		{"truststore password falls back to p12 password", TLSConfig{P12File: p12, P12Password: "right", TruststoreFile: ts}, ""},
		{"both identity forms", TLSConfig{P12File: p12, CertFile: "x"}, "not both"},
		{"half a PEM identity", TLSConfig{CertFile: "x"}, "both"},
		{"missing file", TLSConfig{P12File: filepath.Join(dir, "nope.p12")}, "nope.p12"},
		{"bad verify", TLSConfig{Verify: "sometimes"}, "verify must be"},
		{"empty CA file", TLSConfig{CAFile: writeFile(t, dir, "empty.pem", "")}, "no PEM certificates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tc.cfg.Build("127.0.0.1:8089")
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestBuildWarnsOnExpiringAndExpiredIdentity(t *testing.T) {
	dir := t.TempDir()
	ca := newCA(t, "TAK Test CA")

	soon := issue(t, ca, leafOpts{cn: "soon", eku: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, notAfter: time.Now().Add(3 * 24 * time.Hour)})
	_, info, err := TLSConfig{P12File: writeP12(t, dir, "soon.p12", soon, nil, "pw"), P12Password: "pw", Verify: VerifyNone}.Build("127.0.0.1:1")
	if err != nil || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "expires") {
		t.Fatalf("soon: err=%v warnings=%v", err, info.Warnings)
	}

	gone := issue(t, ca, leafOpts{cn: "gone", eku: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, notAfter: time.Now().Add(-time.Hour)})
	_, info, err = TLSConfig{P12File: writeP12(t, dir, "gone.p12", gone, nil, "pw"), P12Password: "pw", Verify: VerifyNone}.Build("127.0.0.1:1")
	if err != nil || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "expired") {
		t.Fatalf("gone: err=%v warnings=%v", err, info.Warnings)
	}
}

func TestBuildWarnsWhenOnlySystemRoots(t *testing.T) {
	_, info, err := TLSConfig{}.Build("takserver.example:8089")
	if err != nil {
		t.Fatal(err)
	}
	if info.Trust != "system roots" || len(info.Warnings) != 1 {
		t.Fatalf("info %+v", info)
	}
	_, info, _ = TLSConfig{Verify: VerifyNone}.Build("takserver.example:8089")
	if len(info.Warnings) != 0 {
		t.Fatalf("verify=none should not warn about roots: %v", info.Warnings)
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
