package upstream

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"sync"
	"time"

	"mcp-gateway/internal/config"
)

// ClientKeyFileEnv names the operator-controlled file holding the gateway-wide
// upstream TLS client key (PKCS8 PEM, ECDSA P-256 or Ed25519). Empty disables mTLS.
const ClientKeyFileEnv = "GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE"

// ErrClientKey reports an unusable client key file. It never includes file content.
var ErrClientKey = errors.New(ClientKeyFileEnv + " must name a private (0600) PKCS8 PEM ECDSA P-256 or Ed25519 key file")

// ErrClientAuthUnavailable is returned before dialing when a server requires a
// client certificate and the deployment configured no client key.
var ErrClientAuthUnavailable = errors.New("upstream requires a TLS client certificate but " + ClientKeyFileEnv + " is not configured")

type clientIdentity struct {
	mu   sync.Mutex
	key  crypto.Signer
	cert *tls.Certificate
	leaf *x509.Certificate
	spki string
}

var clientID *clientIdentity

// ConfigureClientKeyFile loads the gateway client key. An empty path disables the
// feature. Any problem rejects startup without echoing the path content or bytes.
func ConfigureClientKeyFile(path string) error {
	if path == "" {
		clientID = nil
		return nil
	}
	// Lstat first so a symlink or special file is refused; then open without
	// following links and confirm it is the same file, closing a swap race.
	linfo, err := os.Lstat(path)
	if err != nil || !linfo.Mode().IsRegular() || linfo.Mode().Perm()&0o177 != 0 || !ownedByUs(linfo) {
		return ErrClientKey
	}
	f, err := openNoFollow(path)
	if err != nil {
		return ErrClientKey
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(linfo, info) || !info.Mode().IsRegular() || info.Mode().Perm()&0o177 != 0 || !ownedByUs(info) || info.Size() > 16<<10 {
		return ErrClientKey
	}
	raw, err := io.ReadAll(io.LimitReader(f, 16<<10+1))
	if err != nil || len(raw) > 16<<10 {
		return ErrClientKey
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" || len(bytesTrim(rest)) != 0 {
		return ErrClientKey
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return ErrClientKey
	}
	var signer crypto.Signer
	switch k := parsed.(type) {
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() {
			return ErrClientKey
		}
		signer = k
	case ed25519.PrivateKey:
		signer = k
	default:
		return ErrClientKey
	}
	id := &clientIdentity{key: signer}
	if _, err := id.current(); err != nil {
		return ErrClientKey
	}
	clientID = id
	return nil
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// current returns a self-signed certificate for the key, regenerating it when it
// is close to expiry so a long-lived process keeps working.
func (c *clientIdentity) current() (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.cert != nil && c.leaf.NotAfter.After(now.Add(24*time.Hour)) {
		return c.cert, nil
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "mcp-gateway"},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, c.key.Public(), c.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	c.cert = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: c.key, Leaf: leaf}
	c.leaf = leaf
	c.spki = hex.EncodeToString(sum[:])
	return c.cert, nil
}

// ClientSPKI returns the SPKI SHA-256 (lowercase hex) of the configured client key.
func ClientSPKI() (string, bool) {
	id := clientID
	if id == nil {
		return "", false
	}
	if _, err := id.current(); err != nil {
		return "", false
	}
	id.mu.Lock()
	defer id.mu.Unlock()
	return id.spki, true
}

// SPKIHash returns the lowercase hex SHA-256 of a certificate's public key info.
func SPKIHash(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// serverTLSConfig builds the per-server TLS configuration, or nil when the
// defaults apply. With a pin, CA verification is replaced (never combined) by an
// exact leaf SPKI comparison and a mismatch always fails.
func serverTLSConfig(s config.Server, host string) (*tls.Config, error) {
	if s.TLSServerSPKISHA256 == "" && !s.TLSClientAuth && testRootCAs == nil {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: testRootCAs}
	if s.TLSClientAuth {
		id := clientID
		if id == nil {
			return nil, ErrClientAuthUnavailable
		}
		if _, err := id.current(); err != nil {
			return nil, ErrClientAuthUnavailable
		}
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return id.current() }
	}
	if s.TLSServerSPKISHA256 != "" {
		if !config.ValidSPKIPin(s.TLSServerSPKISHA256) {
			return nil, ErrUpstream
		}
		want := []byte(s.TLSServerSPKISHA256)
		cfg.MinVersion = tls.VersionTLS13
		cfg.ServerName = host
		cfg.RootCAs = nil
		cfg.ClientSessionCache = nil // no resumption: every connection is fully verified
		// Node mode deliberately checks neither certificate name nor expiry: the peer
		// is self-signed and regenerated per start, so trust is the SPKI pin alone.
		// SNI is still sent. VerifyConnection also runs on resumed sessions.
		cfg.InsecureSkipVerify = true // replaced by VerifyConnection below; there is no CA fallback
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return ErrUpstream
			}
			got := []byte(SPKIHash(cs.PeerCertificates[0]))
			if subtle.ConstantTimeCompare(got, want) != 1 {
				return ErrUpstream
			}
			return nil
		}
	}
	return cfg, nil
}
