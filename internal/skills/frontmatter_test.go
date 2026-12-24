package skills

import (
	"encoding/json"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func doc(extra string) string {
	return "---\nname: demo\ndescription: Synthetic demo.\n" + extra + "---\nBody\n"
}

func parsed(t *testing.T, extra string) (any, string) {
	t.Helper()
	_, _, header, reason := parseFrontmatter([]byte(doc(extra)))
	if reason != "" {
		return nil, reason
	}
	var fields map[string]any
	if err := json.Unmarshal(header, &fields); err != nil {
		t.Fatal(err)
	}
	return fields["x"], ""
}

func TestFrontmatterValues(t *testing.T) {
	for in, want := range map[string]any{
		"x:\n": nil, "x: ~\n": nil, "x: null\n": nil, "x: true\n": true, "x: false\n": false,
		"x: 0\n": 0.0, "x: -12\n": -12.0, "x: 9007199254740991\n": 9007199254740991.0, "x: 1.50\n": 1.5,
		"x: 2.1.0\n": "2.1.0", "x: v1\n": "v1", "x: 3 days\n": "3 days", "x: 1e\n": "1e",
		"x: a:b\n": "a:b", "x: a b # note\n": "a b", "x: <a&b>\n": "<a&b>", "x: é wow!\n": "é wow!",
		"x: \"!a & b\"\n": "!a & b", "x: R&D & more\n": "R&D & more", "x: 'it''s' # c\n": "it's", "x: \"a\\\"b\"\n": "a\"b", "x: ['a, b', \"]\", it's, -c]\n": []any{"a, b", "]", "it's", "-c"}, "\"x\": >- # c\n  a\n  b\n": "a b", "x: |\n  a\n  b\nz: 1\n": "a\nb\n", "x: |-\n  a\n  b\n": "a\nb", "x: >\n  a\n  b\nz: 1\n": "a b\n",
		"x: [a, 1, \"b:c\"]\n": []any{"a", 1.0, "b:c"}, "x: {k: v}\n": map[string]any{"k": "v"},
		"x:\n  - a\n  - b: 1\n": []any{"a", map[string]any{"b": 1.0}},
		"x: \"\\x41\\n\"\n":     "A\n",
	} {
		got, reason := parsed(t, in)
		if reason != "" || !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %#v %q, want %#v", in, got, reason, want)
		}
	}
}

func TestFrontmatterAmbiguousScalars(t *testing.T) {
	for _, s := range []string{
		"y", "Y", "n", "N", "yes", "Yes", "YES", "no", "No", "on", "On", "off", "OFF", "True", "TRUE",
		"False", "FALSE", "Null", "NULL", "nUll", ".inf", ".Inf", "-.inf", "+.INF", ".nan", ".NaN",
		"010", "00", "09", "-010", "0x1F", "-0x1f", "0X1F", "0o17", "0b101", "+0b1", "1_000", "-_1",
		"0_x1", "1e5", "1E+5", "1.5e-3", ".5e3", "+1", "+1.5", ".5", "-.5", "1.", "12:30", "1:30:00",
		"-1:30", "190:20:30.15", "2026-01-02", "2026-1-2", "2026-01-02T03:04:05Z",
		"2026-01-02 03:04:05", "=", "<<", ".", "-0", "-0.0", "9007199254740992", "-9007199254740992",
		"99999999999999999999", "1" + strings.Repeat("0", 400) + ".0",
	} {
		if v, reason := parsed(t, "x: "+s+"\n"); reason == "" {
			t.Errorf("unquoted %q accepted as %#v", s, v)
		} else if !strings.Contains(reason, "quote it") {
			t.Errorf("unquoted %q: %q", s, reason)
		}
		for _, q := range []string{`"`, `'`} {
			if v, reason := parsed(t, "x: "+q+s+q+"\n"); reason != "" || v != s {
				t.Errorf("quoted %q = %#v %q", s, v, reason)
			}
		}
	}
}

func TestFrontmatterRejected(t *testing.T) {
	deep := func(n int) string {
		return "x: " + strings.Repeat("[", n) + strings.Repeat("]", n) + "\n"
	}
	if _, reason := parsed(t, deep(maxHeaderDepth-1)); reason != "" {
		t.Fatalf("depth at limit: %s", reason)
	}
	for in, want := range map[string]string{
		deep(maxHeaderDepth):    reasonDepth,
		"x: 1\nx: 2\n":          reasonKey,
		"x: {a: 1, \"a\": 2}\n": reasonKey,
		"1: a\n":                reasonKey,
		"true: a\n":             reasonKey,
		"null: a\n":             reasonKey,
		"? [a]\n: b\n":          reasonKey,
		"__proto__: a\n":        reasonKey,
		"x: {__proto__: 1}\n":   reasonKey,
		"yes: a\n":              reasonQuote,
		"x: &a 1\n":             reasonFeature,
		"x: &a [1]\n":           reasonFeature,
		"x: &a 1\nz: *a\n":      reasonFeature,
		"x: !!str 1\n":          reasonFeature,
		"x: !custom a\n":        reasonFeature,
		"x: ! 12\n":             reasonFeature,
		"x: !\n":                reasonFeature,
		"x: [é, ! 1]\n":         reasonFeature,
		"! x: 1\n":              reasonFeature,
		"x: !!map {a: 1}\n":     reasonFeature,
		"<<: {a: 1}\n":          reasonFeature,
		"x: {<<: {a: 1}}\n":     reasonFeature,
		"x: [a:b]\n":            reasonQuote,
		"x: [a?b]\n":            reasonYAML,
		"x: [?a, b]\n":          reasonQuote,
		"x: [-, a]\n":           reasonQuote,
		"x:\n  - - \n  - q\n":   reasonQuote,
		"x: [-]\n":              reasonQuote,
		"x: {k: -}\n":           reasonQuote,
		"x: |\n  a\n":           reasonLastBlock,
		"x: >\n  a\n":           reasonLastBlock,
		"x: |+\n  a\n\n":        reasonLastBlock,
		"x: |#c\n  a\n":         reasonQuote,
		"x: \"a\"#b\n":          reasonQuote,
		"x: [a]#b\n":            reasonQuote,
		"x: [a#b]\n":            reasonQuote,
		"x: \"one\ntwo\"\n":     reasonLine,
		"x: \"one\n  two\"\n":   reasonLine,
		"x: 'one\n  two'\n":     reasonLine,
		"x: [a,\n  b]\n":        reasonLine,
		"x:\n  - \"a\n  b\"\n":  reasonLine,
		"x: \"a\n\tb\"\n":       reasonTab,
		"x: a &b\n":             reasonAmpersand,
		"x: \"&b\"\n":           reasonAmpersand,
		"x: a\tb\n":             reasonQuote,
		"x: \"a --- b\"\n":      reasonMarker,
		"\"a---b\": 1\n":        reasonMarker,
		"--- {a: 1}\n":          reasonMarker,
		"...\nz: 1\n":           reasonMarker,
		"x: 1\n...\nz: 1\n":     reasonMarker,
		"x: a\u0085b\n":         reasonCharacters,
		"x: a\u2028b\n":         reasonCharacters,
		"x: a\rb\n":             reasonCharacters,
		"x: a\x00b\n":           reasonCharacters,
		"x: \"unterminated\n":   reasonYAML,
		"x: [\n":                reasonYAML,
		"%TAG ! !x-\nz: 1\n":    reasonYAML,
		"x: \"\\uD800\"\n":      reasonYAML,
	} {
		if _, got := parsed(t, in); got != want {
			t.Errorf("%q: reason %q, want %q", in, got, want)
		}
	}
}

func TestFrontmatterFile(t *testing.T) {
	ok := "---\nname: demo\ndescription: d\n---"
	name, description, header, reason := parseFrontmatter([]byte(ok))
	if reason != "" || name != "demo" || description != "d" || string(header) != `{"description":"d","name":"demo"}` {
		t.Fatal(name, description, string(header), reason)
	}
	with := func(name, description string) string {
		return "---\nname: " + name + "\ndescription: " + description + "\n---\n"
	}
	if _, _, _, reason := parseFrontmatter([]byte(with("demo", strings.Repeat("é", 1024)))); reason != "" {
		t.Fatal(reason)
	}
	for in, want := range map[string]string{
		"":                                      reasonDelimiters,
		"name: demo\n":                          reasonDelimiters,
		"---\nname: demo\ndescription: d\n":     reasonDelimiters,
		"---\nname: demo\n--- \n":               reasonDelimiters,
		"---\r\nname: demo\r\n---\r\n":          reasonDelimiters,
		"\ufeff" + ok:                           reasonEncoding,
		ok + "\n\xff":                           reasonEncoding,
		"---\n---\n":                            reasonMapping,
		"---\n# only a comment\n---\n":          reasonMapping,
		"---\n{}\n---\n":                        reasonMapping,
		"---\n- a\n---\n":                       reasonMapping,
		"---\ntext\n---\n":                      reasonMapping,
		"---\ndescription: d\n---\n":            reasonName,
		with(`""`, "d"):                         reasonName,
		with("12", "d"):                         reasonName,
		"---\nname: demo\n---\n":                reasonDesc,
		with("demo", `"  \n "`):                 reasonDesc,
		with("demo", "[a]"):                     reasonDesc,
		with("demo", strings.Repeat("a", 1025)): reasonDesc,
		doc("x: " + strings.Repeat("a", MaxHeaderBytes) + "\n"): reasonHeaderSize,
	} {
		if _, _, _, got := parseFrontmatter([]byte(in)); got != want {
			t.Errorf("%.60q: reason %q, want %q", in, got, want)
		}
	}
	// The limit applies to the JSON rendering, without HTML escaping.
	fixed := len(`{"description":"Synthetic demo.","name":"demo","x":""}`)
	for extra, want := range map[int]string{0: "", 1: reasonHeaderSize} {
		in := doc("x: " + strings.Repeat("<", MaxHeaderBytes-fixed+extra) + "\n")
		if _, _, _, got := parseFrontmatter([]byte(in)); got != want {
			t.Errorf("header limit +%d: %q", extra, got)
		}
	}
}

func TestFrontmatterLongLineIsLinear(t *testing.T) {
	allocated := func(items int) uint64 {
		in := []byte(doc("x: [" + strings.Repeat("a,", items) + "a]\n"))
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, _, _, reason := parseFrontmatter(in); reason != "" {
			t.Fatal(reason)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	// Eight times the items must not cost anything near 64 times the memory.
	if small, large := allocated(1000), allocated(8000); large > 20*small {
		t.Fatalf("allocated %d bytes, then %d for 8 times the items", small, large)
	}
}
