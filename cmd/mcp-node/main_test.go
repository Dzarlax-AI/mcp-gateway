package main

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"mcp-gateway/internal/node"
	"os"
	"path/filepath"
	"testing"
)

func TestKeygenThenSPKI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k.pem")
	if err := keygen([]string{"-out", p}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal("key file not 0600")
	}
	if err := spki([]string{"-key", p}); err != nil {
		t.Fatal(err)
	}
	if err := keygen([]string{"-out", p}); err == nil {
		t.Fatal("overwrite allowed")
	}
	if err := keygen(nil); err == nil {
		t.Fatal("missing -out accepted")
	}
}

func TestSPKIAcceptsGatewayKeyTypes(t *testing.T) {
	dir := t.TempDir()
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(edPriv)
	p := filepath.Join(dir, "ed.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := spki([]string{"-key", p}); err != nil {
		t.Fatalf("ed25519: %v", err)
	}
	h, err := node.LoadAnyKeySPKI(p)
	want, _ := node.SPKIHash(edPriv.Public())
	if err != nil || h != want {
		t.Fatal("ed25519 spki mismatch")
	}
	// The node's own TLS key loader still refuses it.
	if _, err := node.LoadKeyFile(p); err == nil {
		t.Fatal("node TLS key must stay P-256 only")
	}
	// P-384 is refused everywhere.
	k, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ = x509.MarshalPKCS8PrivateKey(k)
	p2 := filepath.Join(dir, "p384.pem")
	os.WriteFile(p2, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	if err := spki([]string{"-key", p2}); err == nil {
		t.Fatal("P-384 accepted")
	}
}

func TestProbeArgumentAndFileChecks(t *testing.T) {
	if err := probe(nil); err == nil {
		t.Fatal("missing -server-file accepted")
	}
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"command":"/bin/sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := probe([]string{"-server-file", p}); err == nil {
		t.Fatal("0644 server file accepted")
	}
}
