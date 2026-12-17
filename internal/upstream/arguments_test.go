package upstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func validateRaw(t *testing.T, schema any, raw string) error {
	t.Helper()
	var args map[string]any
	d := json.NewDecoder(bytes.NewReader([]byte(raw)))
	d.UseNumber()
	if err := d.Decode(&args); err != nil {
		t.Fatal(err)
	}
	return Validate(schema, args)
}

func TestArgumentErrorNamesFieldAndRuleWithoutValues(t *testing.T) {
	search := map[string]any{"type": "object", "required": []string{"folder"}, "properties": map[string]any{
		"folder": map[string]any{"type": "string", "minLength": 1, "maxLength": 16},
		"since":  map[string]any{"type": "string"},
		"limit":  map[string]any{"type": "number", "minimum": 1, "maximum": 100},
		"unread": map[string]any{"type": "boolean"},
		"tags":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"meta":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
	}}
	cases := []struct{ raw, want, code string }{
		{`{"folder":"INBOX","since":null}`, "arguments do not match upstream schema: /since: type (expected string, got null)", "type:/since"},
		{`{"limit":10}`, "arguments do not match upstream schema: /: required (missing folder)", "required:/"},
		{`{"folder":"INBOX","unread":"true"}`, "arguments do not match upstream schema: /unread: type (expected boolean, got string)", "type:/unread"},
		{`{"folder":"INBOX","limit":0}`, "arguments do not match upstream schema: /limit: minimum", "minimum:/limit"},
		{`{"folder":"INBOX","tags":["a",7]}`, "arguments do not match upstream schema: /tags/1: type (expected string, got number)", "type:/tags/1"},
	}
	for _, c := range cases {
		err := validateRaw(t, search, c.raw)
		var ae *ArgumentError
		if !errors.As(err, &ae) {
			t.Fatalf("%s: got %v", c.raw, err)
		}
		if err.Error() != c.want || ae.Code() != c.code {
			t.Fatalf("%s:\n got %q code %q\nwant %q code %q", c.raw, err.Error(), ae.Code(), c.want, c.code)
		}
	}

	// Values and caller-chosen keys never appear, even when they violate the schema.
	secret := "synthetic-private-payload-value"
	err := validateRaw(t, search, `{"folder":"`+secret+`","meta":{"`+secret+`":5}}`)
	if err == nil {
		t.Fatal("violations accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("argument value or key leaked: %q", err)
	}
	if !strings.Contains(err.Error(), "/folder: maxLength") || !strings.Contains(err.Error(), "/meta/*: type") {
		t.Fatalf("missing issues: %q", err)
	}
}

func TestArgumentErrorIsBoundedAndDeterministic(t *testing.T) {
	props := map[string]any{}
	raw := map[string]any{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		props[name] = map[string]any{"type": "string"}
		raw[name] = 1
	}
	schema := map[string]any{"type": "object", "properties": props}
	first := ""
	for i := 0; i < 20; i++ {
		b, _ := json.Marshal(raw)
		err := validateRaw(t, schema, string(b))
		var ae *ArgumentError
		if !errors.As(err, &ae) || len(ae.Issues) != maxArgumentIssues {
			t.Fatalf("issues not bounded: %v", err)
		}
		if first == "" {
			first = err.Error()
		} else if err.Error() != first {
			t.Fatalf("nondeterministic: %q vs %q", err.Error(), first)
		}
	}
	if !strings.HasPrefix(first, "arguments do not match upstream schema: /a: type") {
		t.Fatalf("unsorted: %q", first)
	}
}
