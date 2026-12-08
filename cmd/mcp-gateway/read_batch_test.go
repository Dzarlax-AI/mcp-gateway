package main

import (
	"strings"
	"testing"
)

func TestReadBatchStartupOptions(t *testing.T) {
	for _, tc := range []struct {
		name, flag, mode string
		search, want     bool
		fail             bool
	}{
		{"unset", "", "", false, false, false}, {"off", "false", "", false, false, false}, {"invalid flag", "sometimes", "", true, false, true}, {"needs search", "true", "", false, false, true},
		{"default is classified", "true", "", true, true, false}, {"classified", "true", "classified", true, true, false},
		{"file removed", "true", "file", true, false, true}, {"registry removed", "true", "registry", true, false, true}, {"unknown", "true", "other", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATEWAY_READ_BATCH_ENABLED", tc.flag)
			t.Setenv("GATEWAY_READ_BATCH_POLICY_MODE", tc.mode)
			t.Setenv("GATEWAY_READ_BATCH_ALLOWLIST", "")
			batch, err := readBatchOptions(tc.search)
			if (err != nil) != tc.fail || (batch != nil) != tc.want {
				t.Fatalf("got enabled=%v err=%v", batch != nil, err)
			}
		})
	}
}

func TestReadBatchRemovedModeMessages(t *testing.T) {
	t.Setenv("GATEWAY_READ_BATCH_ENABLED", "true")
	for _, mode := range []string{"file", "registry"} {
		t.Setenv("GATEWAY_READ_BATCH_POLICY_MODE", mode)
		_, err := readBatchOptions(true)
		if err == nil || !strings.Contains(err.Error(), "removed") || !strings.Contains(err.Error(), "classified") {
			t.Fatalf("mode %s: %v", mode, err)
		}
	}
}

func TestReadBatchAllowlistNoLongerSupported(t *testing.T) {
	t.Setenv("GATEWAY_READ_BATCH_ENABLED", "true")
	t.Setenv("GATEWAY_READ_BATCH_POLICY_MODE", "classified")
	t.Setenv("GATEWAY_READ_BATCH_ALLOWLIST", "synthetic-secret-path.json")
	_, err := readBatchOptions(true)
	if err == nil || !strings.Contains(err.Error(), "GATEWAY_READ_BATCH_ALLOWLIST") || strings.Contains(err.Error(), "synthetic-secret-path") {
		t.Fatalf("allowlist: %v", err)
	}
}
