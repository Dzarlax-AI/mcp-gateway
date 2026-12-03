package main

import (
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
