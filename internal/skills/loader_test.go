package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func put(t *testing.T, root, rel string, data string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func header(name, extra string) string {
	return "---\nname: " + name + "\ndescription: Synthetic skill.\n" + extra + "---\nBody\n"
}

func addSkill(t *testing.T, root, name string) { put(t, root, name+"/SKILL.md", header(name, "")) }

func open(t *testing.T, root string) *Snapshot {
	t.Helper()
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s.Current()
}

func names(s *Snapshot) (out []string) {
	for _, skill := range s.Skills {
		out = append(out, skill.Name)
	}
	return out
}

func problems(s *Snapshot) map[string]string {
	out := map[string]string{}
	for _, p := range s.Problems {
		out[p.Folder] = p.Reason
	}
	return out
}

func TestOpenInvalid(t *testing.T) {
	root := t.TempDir()
	put(t, root, "file", "x")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", "relative", filepath.Join(root, "missing"), filepath.Join(root, "file"), link, link + "/"} {
		s, err := Open(dir, nil)
		if s != nil || err == nil || err.Error() != "GATEWAY_SKILLS_DIR must be an absolute path to an existing directory" {
			t.Errorf("%q: %v", dir, err)
		}
	}
}

func TestLoad(t *testing.T) {
	root := t.TempDir()
	addSkill(t, root, "demo")
	files := map[string][2]string{
		"SKILL.md":            {header("demo", ""), "text/markdown"},
		"notes/deep/SKILL.md": {"nested", "text/markdown"},
		"notes/run.PY":        {"print(1)\n", "text/x-python"},
		"notes/plain":         {"plain", "text/plain"},
		"notes/blob.bin":      {"\xff\x00", "application/octet-stream"},
		"notes/picture.png":   {"png", "image/png"},
		"empty.json":          {"", "application/json"},
	}
	for rel, f := range files {
		put(t, root, "demo/"+rel, f[0])
	}
	if err := os.MkdirAll(filepath.Join(root, "demo", "emptydir"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, root, "README.md", "ignored")
	put(t, root, ".git/config", "ignored")
	put(t, root, ".github/SKILL.md", "ignored")
	s := open(t, root)
	if len(s.Problems) != 0 || !slices.Equal(names(s), []string{"demo"}) {
		t.Fatal(names(s), s.Problems)
	}
	skill := s.Skills[0]
	if skill.URI != "skill://gw/demo/SKILL.md" || skill.Description != "Synthetic skill." || !json.Valid(skill.Frontmatter) || len(skill.Files) != len(files) {
		t.Fatalf("%+v", skill)
	}
	if !slices.IsSortedFunc(skill.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) }) {
		t.Fatal("files not sorted")
	}
	for _, f := range skill.Files {
		want := files[f.Path]
		sum := sha256.Sum256([]byte(want[0]))
		if string(f.Data) != want[0] || f.Size != len(want[0]) || f.MIME != want[1] ||
			f.Digest != "sha256:"+hex.EncodeToString(sum[:]) || f.URI != FileURI("demo", f.Path) {
			t.Errorf("%s: %+v", f.Path, f)
		}
		if name, p, ok := ParseURI(f.URI); !ok || name != "demo" || p != f.Path {
			t.Errorf("ParseURI(%q)", f.URI)
		}
	}
}

func TestRejected(t *testing.T) {
	outside := t.TempDir()
	put(t, outside, "secret/SKILL.md", header("out-folder", ""))
	link := func(t *testing.T, target, p string) {
		t.Helper()
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, reason string
		build        func(t *testing.T, root, dir string)
	}{
		{"link-file", reasonSymlink, func(t *testing.T, _, dir string) { link(t, "SKILL.md", dir+"/alias.md") }},
		{"link-dir", reasonSymlink, func(t *testing.T, _, dir string) {
			put(t, dir, "a/b.txt", "b")
			link(t, "a", dir+"/c")
		}},
		{"link-out", reasonSymlink, func(t *testing.T, _, dir string) { link(t, outside+"/secret/SKILL.md", dir+"/x.md") }},
		{"link-entry", reasonSymlink, func(t *testing.T, root, dir string) {
			os.Remove(dir + "/SKILL.md")
			put(t, root, ".shared/SKILL.md", header("link-entry", ""))
			link(t, "../.shared/SKILL.md", dir+"/SKILL.md")
		}},
		{"fifo", reasonSpecial, func(t *testing.T, _, dir string) {
			if err := syscall.Mkfifo(dir+"/pipe", 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"fifo-entry", reasonSpecial, func(t *testing.T, _, dir string) {
			os.Remove(dir + "/SKILL.md")
			if err := syscall.Mkfifo(dir+"/SKILL.md", 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"ds-store", reasonPath, func(t *testing.T, _, dir string) { put(t, dir, ".DS_Store", "x") }},
		{"hidden-dir", reasonPath, func(t *testing.T, _, dir string) { put(t, dir, ".cache/a", "x") }},
		{"space", reasonPath, func(t *testing.T, _, dir string) { put(t, dir, "a b.txt", "x") }},
		{"unicode", reasonPath, func(t *testing.T, _, dir string) { put(t, dir, "é.txt", "x") }},
		{"too-deep", reasonPath, func(t *testing.T, _, dir string) {
			put(t, dir, strings.Repeat("d/", MaxPathSegments-1)+"f", "x")
		}},
		{"long-uri", reasonURI, func(t *testing.T, _, dir string) { put(t, dir, strings.Repeat("a", 240), "x") }},
		{"mismatch", reasonMismatch, func(t *testing.T, _, dir string) { put(t, dir, "SKILL.md", header("other", "")) }},
		{"no-entry", reasonNoEntry, func(t *testing.T, _, dir string) {
			os.Remove(dir + "/SKILL.md")
			put(t, dir, "a.txt", "x")
		}},
		{"lower-entry", reasonNoEntry, func(t *testing.T, _, dir string) {
			os.Remove(dir + "/SKILL.md")
			put(t, dir, "skill.md", header("lower-entry", ""))
		}},
		{"bad-header", reasonDelimiters, func(t *testing.T, _, dir string) { put(t, dir, "SKILL.md", "no header") }},
		{"many-dirs", reasonEntries, func(t *testing.T, _, dir string) {
			for i := 0; i < maxSkillEntries; i++ {
				if err := os.Mkdir(fmt.Sprintf("%s/d%03d", dir, i), 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"unreadable", reasonUnreadable, func(t *testing.T, _, dir string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads everything")
			}
			put(t, dir, "locked", "x")
			os.Chmod(dir+"/locked", 0)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			addSkill(t, root, c.name)
			addSkill(t, root, "good")
			c.build(t, root, filepath.Join(root, c.name))
			s := open(t, root)
			if got := problems(s); len(got) != 1 || got[c.name] != c.reason {
				t.Fatalf("problems %v", got)
			}
			if !slices.Equal(names(s), []string{"good"}) {
				t.Fatal(names(s))
			}
		})
	}
	t.Run("root entries", func(t *testing.T) {
		root := t.TempDir()
		addSkill(t, root, "good")
		link(t, outside+"/secret", root+"/out-folder")
		link(t, "good", root+"/in-folder")
		link(t, "good", root+"/.hidden-link")
		if err := syscall.Mkfifo(root+"/pipe", 0o644); err != nil {
			t.Fatal(err)
		}
		long := strings.Repeat("a", 65)
		for _, dir := range []string{"Upper", "a_b", "anthropic-skills", "é", "x\ny", long, "empty"} {
			if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s := open(t, root)
		want := map[string]string{
			"out-folder": reasonSymlink, "in-folder": reasonSymlink, "pipe": reasonSpecial,
			"Upper": reasonFolderName, "a_b": reasonFolderName, "anthropic-skills": reasonFolderName,
			`"\u00e9"`: reasonFolderName, `"x\ny"`: reasonFolderName, `"` + long[:63]: reasonFolderName,
			"empty": reasonNoEntry,
		}
		got := problems(s)
		if len(got) != len(want) || !slices.Equal(names(s), []string{"good"}) {
			t.Fatal(got, names(s))
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%q: %q, want %q (%v)", k, got[k], v, got)
			}
		}
		if !slices.IsSortedFunc(s.Problems, func(a, b Problem) int { return strings.Compare(a.Folder, b.Folder) }) {
			t.Error("problems not sorted")
		}
	})
}

func TestSkillLimits(t *testing.T) {
	big := strings.Repeat("a", MaxFileBytes)
	for _, c := range []struct {
		name, reason string
		build        func(dir string, over int)
	}{
		{"files", reasonFiles, func(dir string, over int) {
			for i := 1; i < MaxFiles+over; i++ {
				put(t, dir, fmt.Sprintf("f%03d", i), "x")
			}
		}},
		{"file-bytes", reasonFileBytes, func(dir string, over int) { put(t, dir, "f", big+strings.Repeat("a", over)) }},
		{"skill-bytes", reasonSkillBytes, func(dir string, over int) {
			count := MaxSkillBytes/MaxFileBytes - 1
			for i := range count {
				put(t, dir, fmt.Sprintf("f%03d", i), big)
			}
			put(t, dir, "last", big[:MaxFileBytes-len(header("skill-bytes", ""))+over])
		}},
	} {
		for over := range 2 {
			root := t.TempDir()
			addSkill(t, root, c.name)
			c.build(filepath.Join(root, c.name), over)
			s := open(t, root)
			if over == 0 && (len(s.Skills) != 1 || len(s.Problems) != 0) {
				t.Errorf("%s at limit: %v", c.name, s.Problems)
			}
			if over == 1 && (len(s.Skills) != 0 || problems(s)[c.name] != c.reason) {
				t.Errorf("%s over limit: %v", c.name, s.Problems)
			}
		}
	}
}

func TestCatalogCount(t *testing.T) {
	root := t.TempDir()
	for i := range MaxSkills {
		addSkill(t, root, fmt.Sprintf("s%03d", i))
	}
	if s := open(t, root); len(s.Skills) != MaxSkills || len(s.Problems) != 0 {
		t.Fatal(len(s.Skills), s.Problems)
	}
	addSkill(t, root, "s100")
	s := open(t, root)
	if len(s.Skills) != MaxSkills || len(s.Problems) != 1 || problems(s)["s100"] != reasonCatalogCount {
		t.Fatal(len(s.Skills), s.Problems)
	}
}

func TestCatalogListBytes(t *testing.T) {
	root := t.TempDir()
	pad := func(name string, n int) {
		put(t, root, name+"/SKILL.md", header(name, "x: "+strings.Repeat("a", n)+"\n"))
	}
	total := func() int {
		n := listEnvelope
		for _, skill := range open(t, root).Skills {
			n += listSize(&skill)
		}
		return n
	}
	for i := range 16 {
		pad(fmt.Sprintf("s%02d", i), 32000)
	}
	pad("t", 2000) // keeps the digit count of the listed size stable
	n := 2000 + MaxListBytes - total()
	if n < 1000 || n > 32000 {
		t.Fatal("padding", n)
	}
	pad("t", n)
	if got := total(); got != MaxListBytes {
		t.Fatal("not at limit", got)
	}
	addSkill(t, root, "u")
	if s := open(t, root); len(s.Skills) != 17 || len(s.Problems) != 1 || problems(s)["u"] != reasonCatalogList {
		t.Fatal(len(s.Skills), s.Problems)
	}
	// One byte over: "t" is left out and the later, smaller "u" still fits.
	pad("t", n+1)
	s := open(t, root)
	if _, ok := s.Get("u"); !ok || len(s.Problems) != 1 || problems(s)["t"] != reasonCatalogList {
		t.Fatal(len(s.Skills), s.Problems)
	}
}

func TestCatalogBytes(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat("a", MaxFileBytes)
	full := func(name string, spare int) {
		addSkill(t, root, name)
		for i := range MaxSkillBytes/MaxFileBytes - 1 {
			put(t, root, fmt.Sprintf("%s/f%02d", name, i), big)
		}
		put(t, root, name+"/last", big[:MaxFileBytes-len(header(name, ""))-spare])
	}
	count := MaxCatalogBytes / MaxSkillBytes
	for i := range count {
		full(fmt.Sprintf("s%02d", i), 0)
	}
	if s := open(t, root); len(s.Skills) != count || len(s.Problems) != 0 {
		t.Fatal(len(s.Skills), s.Problems)
	}
	addSkill(t, root, "z")
	s := open(t, root)
	if len(s.Skills) != count || problems(s)["z"] != reasonCatalogBytes {
		t.Fatal(len(s.Skills), s.Problems)
	}
}

func TestTooManyRootEntries(t *testing.T) {
	root := t.TempDir()
	addSkill(t, root, "good")
	for i := 1; i < maxRootEntries; i++ {
		put(t, root, fmt.Sprintf("f%04d", i), "")
	}
	if s := open(t, root); len(s.Skills) != 1 || len(s.Problems) != 0 {
		t.Fatal(names(s), s.Problems)
	}
	put(t, root, "one-more", "")
	s := open(t, root)
	if len(s.Skills) != 0 || len(s.Problems) != 1 || s.Problems[0] != (Problem{Reason: reasonRootEntries}) {
		t.Fatal(names(s), s.Problems)
	}
}

func TestRefresh(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	addSkill(t, root, "demo")
	put(t, root, "Bad/x", "secret-content")
	var logs []string
	s, err := Open(root, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	if err != nil {
		t.Fatal(err)
	}
	at := s.loaded
	s.now = func() time.Time { return at }
	first := s.Current()
	want := `skill "Bad" not published: ` + reasonFolderName
	if !slices.Equal(logs, []string{want}) {
		t.Fatal(logs)
	}
	put(t, root, "demo/a.txt", "new")
	at = at.Add(RefreshInterval - time.Nanosecond)
	if s.Current() != first {
		t.Fatal("refreshed early")
	}
	at = at.Add(time.Nanosecond)
	second := s.Current()
	demo, _ := second.Get("demo")
	f, ok := demo.File("a.txt")
	sum := sha256.Sum256([]byte("new"))
	if second == first || !ok || string(f.Data) != "new" || f.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatal("not refreshed")
	}
	if old, _ := first.Get("demo"); len(old.Files) != 1 || len(logs) != 1 {
		t.Fatal("old snapshot changed or unchanged problems logged again", logs)
	}
	if err := os.Rename(root, root+".moved"); err != nil {
		t.Fatal(err)
	}
	at = at.Add(RefreshInterval)
	gone := s.Current()
	if len(gone.Skills) != 0 || !slices.Equal(gone.Problems, []Problem{{Reason: reasonRoot}}) || len(logs) != 2 {
		t.Fatal(gone, logs)
	}
	// A root replaced by a link fails closed as well.
	if err := os.Symlink(root+".moved", root); err != nil {
		t.Fatal(err)
	}
	at = at.Add(RefreshInterval)
	if linked := s.Current(); len(linked.Skills) != 0 || len(logs) != 2 {
		t.Fatal(linked, logs)
	}
	os.Remove(root)
	if err := os.Rename(root+".moved", root); err != nil {
		t.Fatal(err)
	}
	at = at.Add(RefreshInterval)
	if back := s.Current(); len(back.Skills) != 1 || !slices.Equal(logs, []string{want, `skill "" not published: ` + reasonRoot, want}) {
		t.Fatal(back, logs)
	}
}

func TestConcurrentCurrent(t *testing.T) {
	root := t.TempDir()
	addSkill(t, root, "demo")
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := s.loaded.Add(RefreshInterval)
	s.now = func() time.Time { return at }
	got := make([]*Snapshot, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = s.Current()
		}()
	}
	wg.Wait()
	for _, snapshot := range got {
		if snapshot != got[0] || len(snapshot.Skills) != 1 {
			t.Fatal("reloaded more than once")
		}
	}
}

func TestParseURI(t *testing.T) {
	for _, uri := range []string{"skill://gw/demo/SKILL.md", "skill://gw/demo-2/a/b_c.TXT"} {
		if _, _, ok := ParseURI(uri); !ok {
			t.Errorf("rejected %q", uri)
		}
	}
	long := "skill://gw/demo/" + strings.Repeat("a", MaxURIBytes-len("skill://gw/demo/"))
	if _, _, ok := ParseURI(long); !ok {
		t.Error("rejected URI at limit")
	}
	for _, uri := range []string{
		"", "skill://gw/demo", "skill://gw/demo/", "skill://gw//a", "skill://gw/demo//a", "skill://gw/demo/a/",
		"skill://gw/demo/../a", "skill://gw/demo/a/..", "skill://gw/../demo/a", "skill://gw/demo/%2e%2e/a",
		"skill://gw/demo/./a", "skill://gw/demo/.hidden", "skill://gw/demo/a?x=1", "skill://gw/demo/a#f",
		"skill://other/demo/a", "file://gw/demo/a", "SKILL://gw/demo/a", "skill://gw/Demo/a",
		"skill://gw/anthropic-skills/a", "skill://gw/demo/a\\b", long + "a",
	} {
		if _, _, ok := ParseURI(uri); ok {
			t.Errorf("accepted %q", uri)
		}
	}
}

func TestOpenSameRefusesLinkToSameFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Lstat("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if f, reason := openSame(root, "SKILL.md", info); reason != "" {
		t.Fatal(reason)
	} else {
		f.Close()
	}
	// The inspected file moves and a link to it takes its name.
	if err := os.Rename(file, filepath.Join(dir, "source.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source.md", file); err != nil {
		t.Fatal(err)
	}
	if f, reason := openSame(root, "SKILL.md", info); reason == "" {
		f.Close()
		t.Fatal("link accepted")
	}
}
