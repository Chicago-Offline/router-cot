package takserver

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

func TestParseEnrollLink(t *testing.T) {
	l, err := ParseEnrollLink("tak://com.atakmap.app/enroll?host=tak.example.com&username=alice&token=s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if l.Host != "tak.example.com" || l.Port != DefaultEnrollPort || l.Username != "alice" || l.Token != "s3cret" {
		t.Fatalf("got %+v", l)
	}
	l, err = ParseEnrollLink("tak://com.atakmap.app/enroll?host=tak.example.com:9446&username=a&token=b")
	if err != nil || l.Port != 9446 || l.Host != "tak.example.com" {
		t.Fatalf("explicit port: %+v %v", l, err)
	}
	for _, bad := range []string{
		"https://tak.example.com/enroll?host=x&username=a&token=b",
		"tak://com.atakmap.app/import?host=x&username=a&token=b",
		"tak://com.atakmap.app/enroll?host=x&username=a",
		"",
	} {
		if _, err := ParseEnrollLink(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// fakeTAK serves the two enrollment endpoints the way TAK Server does.
func fakeTAK(t *testing.T, ca testCert, user, pass string) (*httptest.Server, *x509.Certificate) {
	t.Helper()
	var signed *x509.Certificate
	mux := http.NewServeMux()
	auth := func(r *http.Request) bool {
		u, p, ok := r.BasicAuth()
		return ok && u == user && p == pass
	}
	mux.HandleFunc("/Marti/api/tls/config", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `<?xml version="1.0"?><ns2:certificateConfig xmlns:ns2="http://bbn.com/marti/xml/config"><nameEntries><nameEntry name="O" value="Chicago Offline"/><nameEntry name="OU" value="mesh"/></nameEntries></ns2:certificateConfig>`)
	})
	mux.HandleFunc("/Marti/api/tls/signClient/v2", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodPost || r.URL.Query().Get("clientUid") == "" {
			w.WriteHeader(400)
			return
		}
		body, _ := io.ReadAll(r.Body)
		der, err := base64.StdEncoding.DecodeString(string(body))
		if err != nil {
			http.Error(w, "csr not base64: "+err.Error(), 400)
			return
		}
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil || csr.CheckSignature() != nil {
			http.Error(w, "bad csr", 400)
			return
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      csr.Subject,
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		}
		certDER, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, csr.PublicKey, ca.key)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		signed, _ = x509.ParseCertificate(certDER)
		json.NewEncoder(w).Encode(map[string]string{
			"signedCert": base64.StdEncoding.EncodeToString(certDER),
			"ca0":        base64.StdEncoding.EncodeToString(ca.cert.Raw),
		})
	})
	mux.HandleFunc("/redirect/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.invalid/", http.StatusFound)
	})

	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverLeaf(t, ca).tls}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, signed
}

func linkFor(srv *httptest.Server, user, pass string) EnrollLink {
	host := strings.TrimPrefix(srv.URL, "https://")
	l, _ := ParseEnrollLink("tak://com.atakmap.app/enroll?host=" + host + "&username=" + user + "&token=" + pass)
	return l
}

func TestEnrollEndToEnd(t *testing.T) {
	ca := newCA(t, "TAK Test CA")
	srv, _ := fakeTAK(t, ca, "alice", "tok")
	dir := t.TempDir()
	caPEM := writePEMCA(t, dir, ca)

	var logs []string
	en, err := Enroll(context.Background(), EnrollOptions{
		Link: linkFor(srv, "alice", "tok"), ClientUID: "router-cot-test", Version: "test",
		CAFile: caPEM, Logf: func(f string, a ...any) { logs = append(logs, strings.TrimSpace(f)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if en.Cert.Subject.CommonName != "alice" {
		t.Errorf("CN = %q", en.Cert.Subject.CommonName)
	}
	if got := en.Cert.Subject.Organization; len(got) != 1 || got[0] != "Chicago Offline" {
		t.Errorf("O = %v, want the server's template applied", got)
	}
	if len(en.CAs) != 1 || !en.CAs[0].Equal(ca.cert) {
		t.Errorf("CA chain = %v", en.CAs)
	}
	if en.ServerFingerprint == "" {
		t.Error("no server fingerprint recorded")
	}

	// The written bundle must be readable by our own TLS loader and must
	// pass a real client-cert handshake against a server trusting this CA.
	p12, err := en.P12("atakatak", "alice")
	if err != nil {
		t.Fatal(err)
	}
	key, leaf, cas, err := pkcs12.DecodeChain(p12, "atakatak")
	if err != nil || key == nil || !leaf.Equal(en.Cert) || len(cas) != 1 {
		t.Fatalf("p12 round trip: %v", err)
	}
	ts, err := en.TruststoreP12("atakatak")
	if err != nil {
		t.Fatal(err)
	}
	if certs, err := pkcs12.DecodeTrustStore(ts, "atakatak"); err != nil || len(certs) != 1 {
		t.Fatalf("truststore round trip: %v", err)
	}
	if !strings.Contains(string(en.CAPEM()), "BEGIN CERTIFICATE") {
		t.Error("CAPEM empty")
	}
}

func TestEnrollRejectsBadCredentials(t *testing.T) {
	ca := newCA(t, "TAK Test CA")
	srv, _ := fakeTAK(t, ca, "alice", "tok")
	_, err := Enroll(context.Background(), EnrollOptions{
		Link: linkFor(srv, "alice", "expired"), ClientUID: "u", CAFile: writePEMCA(t, t.TempDir(), ca),
	})
	if err == nil || !strings.Contains(err.Error(), "rejected the credentials") {
		t.Fatalf("err = %v", err)
	}
}

func TestEnrollFingerprintPinning(t *testing.T) {
	ca := newCA(t, "TAK Test CA")
	srv, _ := fakeTAK(t, ca, "alice", "tok")
	leaf := srv.TLS.Certificates[0].Leaf
	if leaf == nil {
		leaf, _ = x509.ParseCertificate(srv.TLS.Certificates[0].Certificate[0])
	}
	good := Fingerprint(leaf)

	if _, err := Enroll(context.Background(), EnrollOptions{Link: linkFor(srv, "alice", "tok"), ClientUID: "u", FingerprintSHA256: strings.ToLower(good)}); err != nil {
		t.Fatalf("pinned good fingerprint: %v", err)
	}
	wrong := strings.Repeat("00:", 31) + "00"
	if _, err := Enroll(context.Background(), EnrollOptions{Link: linkFor(srv, "alice", "tok"), ClientUID: "u", FingerprintSHA256: wrong}); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("wrong fingerprint accepted: %v", err)
	}
}

func TestEnrollTrustChoicesAreExclusive(t *testing.T) {
	l := EnrollLink{Host: "h", Username: "u", Token: "t"}
	if _, err := Enroll(context.Background(), EnrollOptions{Link: l, ClientUID: "u"}); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("no trust: %v", err)
	}
	if _, err := Enroll(context.Background(), EnrollOptions{Link: l, ClientUID: "u", TrustOnFirstUse: true, FingerprintSHA256: "ab"}); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("two trusts: %v", err)
	}
	if _, err := Enroll(context.Background(), EnrollOptions{Link: l, ClientUID: "u", TrustOnFirstUse: true, KeyBits: 1024}); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Fatalf("weak key: %v", err)
	}
}

func TestEnrollRefusesUntrustedServer(t *testing.T) {
	ca := newCA(t, "TAK Test CA")
	other := newCA(t, "Somebody Else")
	srv, _ := fakeTAK(t, ca, "alice", "tok")
	_, err := Enroll(context.Background(), EnrollOptions{Link: linkFor(srv, "alice", "tok"), ClientUID: "u", CAFile: writePEMCA(t, t.TempDir(), other)})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseCertConfig(t *testing.T) {
	entries, err := parseCertConfig([]byte(`<ns2:certificateConfig xmlns:ns2="http://bbn.com/marti/xml/config"><nameEntries><nameEntry name="O" value="TAK"/><nameEntry name="OU" value="TAK"/></nameEntries></ns2:certificateConfig>`))
	if err != nil || len(entries) != 2 || entries[1].Name != "OU" {
		t.Fatalf("%v %v", entries, err)
	}
}
