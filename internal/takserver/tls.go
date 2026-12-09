package takserver

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

// Verify selects how much of the server's certificate is checked.
type Verify string

const (
	// VerifyFull checks the chain against the trust store and the
	// hostname against the certificate. The standard, and the default.
	VerifyFull Verify = "full"

	// VerifyChain checks the chain but not the hostname. TAK servers are
	// routinely issued certificates whose CN is an internal name or an IP
	// that differs from the address clients dial, and this is the usual
	// fix. The certificate still has to be a *server* certificate issued
	// by the trusted CA: a client certificate from the same CA, which every
	// enrolled ATAK user holds, is rejected on key usage.
	VerifyChain Verify = "chain"

	// VerifyNone trusts anything. Anyone on the path can read and alter
	// the stream. Exists for bench work against a server whose CA you do
	// not have yet; the daemon warns on every start when it is set.
	VerifyNone Verify = "none"
)

// ParseVerify accepts the three Verify spellings, with "" meaning full.
func ParseVerify(s string) (Verify, error) {
	switch Verify(strings.ToLower(strings.TrimSpace(s))) {
	case "", VerifyFull:
		return VerifyFull, nil
	case VerifyChain:
		return VerifyChain, nil
	case VerifyNone:
		return VerifyNone, nil
	}
	return "", fmt.Errorf("takserver: verify must be full, chain or none, not %q", s)
}

// TLSConfig is the operator-facing description of a TLS identity and trust
// store, in the forms TAK deployments actually hand out.
type TLSConfig struct {
	// Client identity. Either a PKCS#12 bundle (what a TAK server issues
	// on enrollment) or a PEM certificate and key. Leave all empty for a
	// server input that does not require client authentication.
	P12File     string
	P12Password string
	CertFile    string
	KeyFile     string

	// Trust, in order of precedence when more than one is set:
	//   1. CAFile, a PEM bundle;
	//   2. TruststoreFile, a Java-style PKCS#12 trust store
	//      (TAK Server's truststore-root.p12);
	//   3. CA certificates embedded in P12File, if any;
	//   4. the system roots.
	// TruststorePassword defaults to P12Password.
	CAFile             string
	TruststoreFile     string
	TruststorePassword string

	Verify Verify
}

// TLSInfo reports what Build decided, so the startup log can say exactly
// which identity and trust store are in use.
type TLSInfo struct {
	Identity string // human-readable, "none" when no client certificate
	Trust    string // human-readable description of the trust source
	Verify   Verify
	Expires  time.Time // client certificate NotAfter, zero if no identity
	Warnings []string  // non-fatal observations worth a log line
}

// Build turns the operator description into a *tls.Config for addr.
//
// It reads files once, here, so a missing or mis-passworded bundle fails at
// startup with the file name in the error rather than on the first
// reconnect at three in the morning.
func (c TLSConfig) Build(addr string) (*tls.Config, TLSInfo, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, TLSInfo{}, fmt.Errorf("takserver: address %q: %w", addr, err)
	}

	verify, err := ParseVerify(string(c.Verify))
	if err != nil {
		return nil, TLSInfo{}, err
	}
	info := TLSInfo{Verify: verify, Identity: "none"}

	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
	}

	// --- identity ---
	var embeddedCAs []*x509.Certificate
	switch {
	case c.P12File != "" && (c.CertFile != "" || c.KeyFile != ""):
		return nil, info, errors.New("takserver: give either a .p12 or a PEM cert and key, not both")
	case c.P12File != "":
		data, err := os.ReadFile(c.P12File)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: client identity: %w", err)
		}
		key, leaf, cas, err := pkcs12.DecodeChain(data, c.P12Password)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: client identity %s: %w%s", c.P12File, err, p12Hint(err))
		}
		cert := tls.Certificate{PrivateKey: key, Leaf: leaf, Certificate: [][]byte{leaf.Raw}}
		for _, ca := range cas {
			cert.Certificate = append(cert.Certificate, ca.Raw)
		}
		cfg.Certificates = []tls.Certificate{cert}
		embeddedCAs = cas
		info.Identity = describeCert(leaf, c.P12File)
		info.Expires = leaf.NotAfter
	case c.CertFile != "" || c.KeyFile != "":
		if c.CertFile == "" || c.KeyFile == "" {
			return nil, info, errors.New("takserver: PEM identity needs both a certificate and a key file")
		}
		cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: client identity: %w", err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return nil, info, fmt.Errorf("takserver: client identity %s: %w", c.CertFile, err)
		}
		cert.Leaf = leaf
		cfg.Certificates = []tls.Certificate{cert}
		info.Identity = describeCert(leaf, c.CertFile)
		info.Expires = leaf.NotAfter
	}

	if !info.Expires.IsZero() {
		now := time.Now()
		switch {
		case now.After(info.Expires):
			info.Warnings = append(info.Warnings, fmt.Sprintf("client certificate expired %s; the server will refuse it", info.Expires.Format(time.RFC3339)))
		case info.Expires.Sub(now) < 14*24*time.Hour:
			info.Warnings = append(info.Warnings, fmt.Sprintf("client certificate expires %s; re-enrol before then", info.Expires.Format(time.RFC3339)))
		}
	}

	// --- trust ---
	var pool *x509.CertPool
	switch {
	case c.CAFile != "":
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: CA file: %w", err)
		}
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, info, fmt.Errorf("takserver: CA file %s contains no PEM certificates", c.CAFile)
		}
		info.Trust = "ca " + c.CAFile
	case c.TruststoreFile != "":
		data, err := os.ReadFile(c.TruststoreFile)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: truststore: %w", err)
		}
		pw := c.TruststorePassword
		if pw == "" {
			pw = c.P12Password
		}
		certs, err := pkcs12.DecodeTrustStore(data, pw)
		if err != nil {
			return nil, info, fmt.Errorf("takserver: truststore %s: %w%s", c.TruststoreFile, err, truststoreHint(err))
		}
		if len(certs) == 0 {
			return nil, info, fmt.Errorf("takserver: truststore %s holds no certificates", c.TruststoreFile)
		}
		pool = x509.NewCertPool()
		for _, crt := range certs {
			pool.AddCert(crt)
		}
		info.Trust = fmt.Sprintf("truststore %s (%d certs)", c.TruststoreFile, len(certs))
	case len(embeddedCAs) > 0:
		pool = x509.NewCertPool()
		for _, crt := range embeddedCAs {
			pool.AddCert(crt)
		}
		info.Trust = fmt.Sprintf("ca chain embedded in %s (%d certs)", c.P12File, len(embeddedCAs))
	default:
		// nil pool -> Go uses the system roots. On OpenWrt that is the
		// ca-bundle package, which may not be installed; a private TAK CA
		// is not in it either way.
		info.Trust = "system roots"
		if verify != VerifyNone {
			info.Warnings = append(info.Warnings, "no CA given; a TAK server's private CA is not in the system roots, so expect verification to fail unless the server has a public certificate")
		}
	}

	switch verify {
	case VerifyFull:
		cfg.RootCAs = pool
	case VerifyChain:
		// Go's verifier couples chain and hostname checks, so hostname-free
		// verification is spelled as "skip the built-in check, then verify
		// the chain ourselves". KeyUsages is the important line: without
		// serverAuth, any client certificate the same CA issued -- every
		// enrolled ATAK user has one -- would be accepted as the server.
		cfg.InsecureSkipVerify = true
		roots := pool
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server presented no certificate")
			}
			opts := x509.VerifyOptions{
				Roots:         roots,
				Intermediates: x509.NewCertPool(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			for _, ic := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(ic)
			}
			_, err := cs.PeerCertificates[0].Verify(opts)
			return err
		}
	case VerifyNone:
		cfg.InsecureSkipVerify = true
		info.Trust = "NONE (verify=none: the server is not authenticated)"
	}

	return cfg, info, nil
}

func describeCert(leaf *x509.Certificate, path string) string {
	cn := leaf.Subject.CommonName
	if cn == "" {
		cn = leaf.Subject.String()
	}
	return fmt.Sprintf("%s (CN=%s, expires %s)", path, cn, leaf.NotAfter.Format("2006-01-02"))
}

// p12Hint turns the library's terse decode errors into the two things that
// are almost always wrong.
func p12Hint(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "decryption password incorrect"), strings.Contains(msg, "MAC"):
		return " (wrong password? TAK's conventional default is atakatak)"
	case strings.Contains(msg, "private key missing"):
		return " (this bundle has no private key; is it the truststore rather than your client certificate?)"
	}
	return ""
}

func truststoreHint(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "decryption password incorrect"), strings.Contains(msg, "MAC"):
		return " (wrong password? TAK's conventional default is atakatak; set a separate truststore password if it differs from the .p12)"
	case strings.Contains(msg, "not marked as trusted"), strings.Contains(msg, "expected only certificate bags"),
		strings.Contains(msg, "authenticated safe"):
		return " (not a Java-style trust store; export it as PEM instead: openssl pkcs12 -in truststore.p12 -nokeys -out ca.pem, then use the CA file option)"
	}
	return ""
}
