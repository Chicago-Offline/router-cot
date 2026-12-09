package takserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

// DefaultEnrollPort is TAK Server's certificate-enrollment HTTPS connector.
const DefaultEnrollPort = 8446

// EnrollLink is the content of a tak://com.atakmap.app/enroll?... onboarding
// link, the thing a TAK Server "quick connect" QR code carries. The token
// is a short-lived one-time password for username.
type EnrollLink struct {
	Host     string
	Port     int
	Username string
	Token    string
}

// ParseEnrollLink accepts the tak:// link form. Anything else is refused:
// a link is credentials, and guessing at a malformed one is how they end
// up sent to the wrong host.
func ParseEnrollLink(s string) (EnrollLink, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return EnrollLink{}, fmt.Errorf("enroll: %w", err)
	}
	if u.Scheme != "tak" || u.Host != "com.atakmap.app" || strings.Trim(u.Path, "/") != "enroll" {
		return EnrollLink{}, errors.New("enroll: not a tak://com.atakmap.app/enroll link")
	}
	q := u.Query()
	l := EnrollLink{Host: q.Get("host"), Username: q.Get("username"), Token: q.Get("token"), Port: DefaultEnrollPort}
	if l.Host == "" || l.Username == "" || l.Token == "" {
		return EnrollLink{}, errors.New("enroll: link needs host, username and token")
	}
	if h, p, err := net.SplitHostPort(l.Host); err == nil {
		l.Host = h
		if l.Port, err = strconv.Atoi(p); err != nil {
			return EnrollLink{}, fmt.Errorf("enroll: port %q: %w", p, err)
		}
	}
	return l, nil
}

// EnrollOptions controls one enrollment.
type EnrollOptions struct {
	Link EnrollLink

	// ClientUID identifies this installation to the server; use the node's
	// CoT UID. Version is reported alongside it.
	ClientUID string
	Version   string

	// Server trust for the enrollment connection. Exactly one is needed.
	// The enrollment port is normally fronted by the server's private CA,
	// which the client does not have yet -- that is what enrollment is
	// for -- so the realistic choices are a pinned fingerprint confirmed
	// out of band, or trust-on-first-use with the fingerprint printed.
	CAFile            string
	FingerprintSHA256 string // hex, colons optional
	TrustOnFirstUse   bool

	// Key size for the generated RSA key. Zero means 2048. RSA rather
	// than EC because the official TAK Server has historically only
	// signed RSA requests and ATAK itself uses RSA 2048.
	KeyBits int

	Timeout time.Duration
	Logf    func(format string, args ...any)
}

// Enrollment is the result: a key the server never saw, the certificate
// it signed, and the CA chain it returned.
type Enrollment struct {
	Key  *rsa.PrivateKey
	Cert *x509.Certificate
	CAs  []*x509.Certificate

	// ServerFingerprint is the SHA-256 of the enrollment server's leaf
	// certificate, for the operator's records.
	ServerFingerprint string
}

// Enroll performs TAK Server certificate enrollment: fetch the subject
// template, generate a key and CSR, have it signed, return the identity.
// Credentials are only ever sent on a connection whose server certificate
// passed the configured check.
func Enroll(ctx context.Context, o EnrollOptions) (*Enrollment, error) {
	if o.Link.Host == "" || o.Link.Username == "" || o.Link.Token == "" {
		return nil, errors.New("enroll: host, username and token are required")
	}
	if o.Link.Port == 0 {
		o.Link.Port = DefaultEnrollPort
	}
	if o.KeyBits == 0 {
		o.KeyBits = 2048
	}
	if o.KeyBits < 2048 {
		return nil, errors.New("enroll: RSA key must be at least 2048 bits")
	}
	if o.Timeout == 0 {
		o.Timeout = 60 * time.Second
	}
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}

	tlsCfg, err := enrollTLS(o)
	if err != nil {
		return nil, err
	}
	var fingerprint string
	tlsCfg.VerifyConnection = chain(tlsCfg.VerifyConnection, func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) > 0 {
			fingerprint = Fingerprint(cs.PeerCertificates[0])
		}
		return nil
	})

	client := &http.Client{
		Timeout: o.Timeout,
		Transport: &http.Transport{
			TLSClientConfig:   tlsCfg,
			ForceAttemptHTTP2: false,
			Proxy:             nil, // credentials never go through a proxy
		},
		// A redirect would carry the Basic auth header somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("enroll: server redirected; refusing to follow with credentials")
		},
	}
	base := fmt.Sprintf("https://%s", net.JoinHostPort(o.Link.Host, strconv.Itoa(o.Link.Port)))

	// 1. Subject template. Older servers may not serve it; CN alone is
	// then what we have, which is also what the server keys on.
	subject := pkix.Name{CommonName: o.Link.Username}
	body, status, err := call(ctx, client, o.Link, http.MethodGet, base+"/Marti/api/tls/config", "", nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, fmt.Errorf("enroll: server rejected the credentials (HTTP %d); the token may have expired", status)
	case status == http.StatusOK:
		if entries, err := parseCertConfig(body); err == nil {
			for _, e := range entries {
				switch strings.ToUpper(e.Name) {
				case "O":
					subject.Organization = append(subject.Organization, e.Value)
				case "OU":
					subject.OrganizationalUnit = append(subject.OrganizationalUnit, e.Value)
				case "C":
					subject.Country = append(subject.Country, e.Value)
				case "ST":
					subject.Province = append(subject.Province, e.Value)
				case "L":
					subject.Locality = append(subject.Locality, e.Value)
				}
			}
		} else {
			logf("enroll: subject template unreadable (%v); using CN only", err)
		}
	default:
		logf("enroll: no subject template (HTTP %d); using CN only", status)
	}
	logf("enroll: server %s verified (sha256 %s)", o.Link.Host, fingerprint)

	// 2. Key and CSR. The key is generated here and never leaves.
	logf("enroll: generating RSA-%d key", o.KeyBits)
	key, err := rsa.GenerateKey(rand.Reader, o.KeyBits)
	if err != nil {
		return nil, fmt.Errorf("enroll: key: %w", err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: subject}, key)
	if err != nil {
		return nil, fmt.Errorf("enroll: csr: %w", err)
	}

	// 3. Sign. TAK Server takes the CSR as base64 DER, no PEM armour.
	q := url.Values{"clientUid": {o.ClientUID}, "version": {o.Version}}
	body, status, err = call(ctx, client, o.Link, http.MethodPost, base+"/Marti/api/tls/signClient/v2?"+q.Encode(),
		"application/pkcs10", []byte(base64.StdEncoding.EncodeToString(csrDER)))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("enroll: signClient returned HTTP %d: %s", status, strings.TrimSpace(trunc(string(body), 200)))
	}
	var resp map[string]string
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("enroll: signClient response is not JSON: %w", err)
	}
	certDER, err := base64.StdEncoding.DecodeString(resp["signedCert"])
	if err != nil || len(certDER) == 0 {
		return nil, errors.New("enroll: response has no signedCert")
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("enroll: signed certificate: %w", err)
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, errors.New("enroll: the returned certificate is not for our key")
	}
	var cas []*x509.Certificate
	for i := 0; ; i++ {
		b, ok := resp["ca"+strconv.Itoa(i)]
		if !ok {
			break
		}
		der, err := base64.StdEncoding.DecodeString(b)
		if err != nil {
			return nil, fmt.Errorf("enroll: ca%d: %w", i, err)
		}
		ca, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("enroll: ca%d: %w", i, err)
		}
		cas = append(cas, ca)
	}
	if len(cas) == 0 {
		logf("enroll: WARNING server returned no CA chain; the streaming connection will need a CA file")
	}
	logf("enroll: issued CN=%s, expires %s, %d CA certs", cert.Subject.CommonName, cert.NotAfter.Format("2006-01-02"), len(cas))

	return &Enrollment{Key: key, Cert: cert, CAs: cas, ServerFingerprint: fingerprint}, nil
}

// P12 encodes the identity as a password-protected PKCS#12 bundle in the
// shape a TAK server would have issued: key, certificate, CA chain.
func (e *Enrollment) P12(password, friendlyName string) ([]byte, error) {
	return pkcs12.Modern.Encode(e.Key, e.Cert, e.CAs, password)
}

// TruststoreP12 encodes the returned CA chain as a Java-style trust store.
func (e *Enrollment) TruststoreP12(password string) ([]byte, error) {
	if len(e.CAs) == 0 {
		return nil, errors.New("enroll: no CA certificates to write")
	}
	return pkcs12.Modern.EncodeTrustStore(e.CAs, password)
}

// CAPEM returns the returned CA chain as PEM.
func (e *Enrollment) CAPEM() []byte {
	var out []byte
	for _, c := range e.CAs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return out
}

// Fingerprint returns the SHA-256 of a certificate as colon-separated hex.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, 32)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

func normalizeFingerprint(s string) string {
	return strings.ToUpper(strings.NewReplacer(":", "", " ", "", "sha256", "", "SHA256", "").Replace(s))
}

// enrollTLS builds the server-trust side of the enrollment connection.
func enrollTLS(o EnrollOptions) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: o.Link.Host}
	set := 0
	if o.CAFile != "" {
		set++
	}
	if o.FingerprintSHA256 != "" {
		set++
	}
	if o.TrustOnFirstUse {
		set++
	}
	if set != 1 {
		return nil, errors.New("enroll: choose exactly one of a CA file, a pinned sha256 fingerprint, or trust-on-first-use")
	}
	switch {
	case o.CAFile != "":
		pemData, err := os.ReadFile(o.CAFile)
		if err != nil {
			return nil, fmt.Errorf("enroll: CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("enroll: CA file %s contains no PEM certificates", o.CAFile)
		}
		cfg.RootCAs = pool
	case o.FingerprintSHA256 != "":
		want := normalizeFingerprint(o.FingerprintSHA256)
		if len(want) != 64 {
			return nil, errors.New("enroll: fingerprint must be a sha256 hex digest (64 hex digits)")
		}
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server presented no certificate")
			}
			got := normalizeFingerprint(Fingerprint(cs.PeerCertificates[0]))
			if got != want {
				return fmt.Errorf("server certificate fingerprint %s does not match the pinned value", Fingerprint(cs.PeerCertificates[0]))
			}
			return nil
		}
	case o.TrustOnFirstUse:
		cfg.InsecureSkipVerify = true
	}
	return cfg, nil
}

func chain(fns ...func(tls.ConnectionState) error) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		for _, f := range fns {
			if f == nil {
				continue
			}
			if err := f(cs); err != nil {
				return err
			}
		}
		return nil
	}
}

func call(ctx context.Context, c *http.Client, l EnrollLink, method, u, contentType string, body []byte) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, 0, fmt.Errorf("enroll: %w", err)
	}
	req.SetBasicAuth(l.Username, l.Token)
	req.Header.Set("Accept", "*/*")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("enroll: %s %s: %w", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("enroll: reading %s: %w", req.URL.Path, err)
	}
	return out, resp.StatusCode, nil
}

type nameEntry struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

// parseCertConfig reads TAK Server's certificateConfig document:
//
//	<ns2:certificateConfig xmlns:ns2="http://bbn.com/marti/xml/config">
//	  <nameEntries><nameEntry name="O" value="TAK"/>...</nameEntries>
//	</ns2:certificateConfig>
func parseCertConfig(b []byte) ([]nameEntry, error) {
	var doc struct {
		Entries []nameEntry `xml:"nameEntries>nameEntry"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return doc.Entries, nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
