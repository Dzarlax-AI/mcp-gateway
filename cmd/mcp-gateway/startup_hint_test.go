package main

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-gateway/internal/store"
)

func TestStartupHintNamesNextStepWithoutPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-name.db")
	t.Setenv("GATEWAY_STORAGE", "sqlite")
	t.Setenv("GATEWAY_SQLITE_PATH", path)
	t.Setenv("GATEWAY_SECRET_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	check := func(name string, err, target error, want string) {
		t.Helper()
		err = startupHint(err)
		if !errors.Is(err, target) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-name") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	read := func() error {
		s, err := openRegistry()
		if err != nil {
			return err
		}
		defer s.Close()
		_, err = s.ReadSnapshot(context.Background())
		return err
	}
	check("missing", read(), store.ErrStore, "registry import --file config/bootstrap.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("startup created the database")
	}
	if err := store.Migrate(context.Background(), "sqlite", path); err != nil {
		t.Fatal(err)
	}
	check("empty", read(), store.ErrEmpty, "registry import")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	check("mode", read(), store.ErrStore, "mode 0600")
	if other := errors.New("other"); startupHint(other) != other {
		t.Fatal("unrelated error changed")
	}
}
