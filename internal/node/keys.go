package node

import (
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
	"fmt"
	"math/big"
	"os"
	"time"
)

// SPKIHash returns the lowercase hex SHA-256 of the DER SubjectPublicKeyInfo.
func SPKIHash(pub any) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", errors.New("unsupported public key")
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// GenerateKeyFile creates an ECDSA P-256 key as PKCS8 PEM with mode 0600,
// refusing to overwrite an existing file, and returns its SPKI hash.
func GenerateKeyFile(path string) (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", errors.New("key generation failed")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", errors.New("key encoding failed")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", errors.New("cannot create key file (it must not already exist)")
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		f.Close()
		os.Remove(path)
		return "", errors.New("cannot write key file")
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", errors.New("cannot write key file")
	}
	return SPKIHash(&key.PublicKey)
}

// LoadKeyFile reads a private PKCS8 PEM ECDSA P-256 key after checking the
// file permissions.
func LoadKeyFile(path string) (*ecdsa.PrivateKey, error) {
	if err := CheckPrivateFile(path); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, errors.New("must be a PKCS8 PEM private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, errors.New("must be a PKCS8 PEM private key")
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, errors.New("must be an ECDSA P-256 key")
	}
	return ek, nil
}

// LoadAnyKeySPKI returns the SPKI hash of a private PKCS8 PEM key of any type
// the gateway may use (ECDSA P-256 or Ed25519). The node's own TLS key is
// restricted to P-256 by LoadKeyFile.
func LoadAnyKeySPKI(path string) (string, error) {
	if err := CheckPrivateFile(path); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("unreadable")
	}
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return "", errors.New("must be a PKCS8 PEM private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return "", errors.New("must be a PKCS8 PEM private key")
	}
	switch v := k.(type) {
	case *ecdsa.PrivateKey:
		if v.Curve != elliptic.P256() {
			return "", errors.New("must be an ECDSA P-256 or Ed25519 key")
		}
		return SPKIHash(&v.PublicKey)
	case ed25519.PrivateKey:
		return SPKIHash(v.Public())
	}
	return "", errors.New("must be an ECDSA P-256 or Ed25519 key")
}

// SelfSignedCert makes a ~1 year self-signed certificate for key.
func SelfSignedCert(key *ecdsa.PrivateKey, cn string, server bool) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, errors.New("serial generation failed")
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if server {
		tpl.DNSNames = []string{cn}
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, errors.New("certificate creation failed")
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// pinMatcher returns a function checking an SPKI hash against all pins without
// early exit (constant-time comparison per pin).
func pinMatcher(pins []string) func(cert *x509.Certificate) bool {
	raw := make([][]byte, 0, len(pins))
	for _, p := range pins {
		if b, err := hex.DecodeString(p); err == nil && len(b) == sha256.Size {
			raw = append(raw, b)
		}
	}
	return func(cert *x509.Certificate) bool {
		sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		ok := 0
		for _, b := range raw {
			ok |= subtle.ConstantTimeCompare(sum[:], b)
		}
		return ok == 1
	}
}

// ServerTLSConfig builds the node TLS config: TLS 1.3 only, client certificate
// required, no CA verification, client leaf SPKI pinned. VerifyConnection is
// used (not VerifyPeerCertificate) so the pin is checked on every handshake
// including resumed ones; session tickets are disabled as well.
func ServerTLSConfig(key *ecdsa.PrivateKey, hostname string, gatewayPins []string) (*tls.Config, error) {
	if len(gatewayPins) == 0 {
		return nil, errors.New("no gateway pins configured")
	}
	cert, err := SelfSignedCert(key, hostname, true)
	if err != nil {
		return nil, err
	}
	match := pinMatcher(gatewayPins)
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		NextProtos:             []string{"http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !match(cs.PeerCertificates[0]) {
				return errors.New("client key not pinned")
			}
			return nil
		},
	}, nil
}

// FormatPin renders the CLI output form of an SPKI hash.
func FormatPin(h string) string { return fmt.Sprintf("spki-sha256:%s", h) }
