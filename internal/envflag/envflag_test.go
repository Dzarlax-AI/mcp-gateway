package envflag

import "testing"

func TestParse(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "true": true, "1": true, "false": false, "0": false, "TRUE": true} {
		if got, err := Parse(raw); err != nil || got != want {
			t.Fatalf("Parse(%q) = %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"yes", "on", " true", "2"} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("Parse(%q) accepted", raw)
		}
	}
	t.Setenv("ENVFLAG_TEST", "true")
	if got, err := Bool("ENVFLAG_TEST"); err != nil || !got {
		t.Fatal("Bool did not read the environment")
	}
}
