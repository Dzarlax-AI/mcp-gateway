package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"mcp-gateway/internal/config"
)

const (
	maxRootEntries  = 1000
	maxSkillEntries = 4 * MaxFiles
	// listEnvelope is reserved in MaxListBytes for the response around the entries.
	listEnvelope   = 1 << 10
	maxFolderBytes = 64
)

const (
	reasonRoot         = "skills directory is not readable"
	reasonRootEntries  = "skills directory has too many entries"
	reasonSymlink      = "symbolic links are not allowed"
	reasonSpecial      = "only regular files and directories are allowed"
	reasonUnreadable   = "a file or directory cannot be read or changed while loading"
	reasonFolderName   = "folder name is not a valid skill name"
	reasonPath         = "contains a hidden or unsupported file name"
	reasonURI          = "a file address is too long"
	reasonEntries      = "too many directory entries"
	reasonFiles        = "too many files"
	reasonFileBytes    = "a file is too large"
	reasonSkillBytes   = "skill is too large"
	reasonNoEntry      = "SKILL.md is missing"
	reasonMismatch     = "frontmatter name does not match the folder name"
	reasonCatalogCount = "catalog skill limit reached"
	reasonCatalogList  = "catalog listing size limit reached"
	reasonCatalogBytes = "catalog size limit reached"
)

var mimeTypes = map[string]string{
	".md": "text/markdown", ".txt": "text/plain", ".json": "application/json",
	".yaml": "application/yaml", ".yml": "application/yaml", ".py": "text/x-python",
	".sh": "application/x-sh", ".js": "text/javascript", ".html": "text/html",
	".css": "text/css", ".csv": "text/csv", ".svg": "image/svg+xml", ".png": "image/png",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".pdf": "application/pdf",
}

// Store serves snapshots of one skills directory.
type Store struct {
	dir  string
	logf func(format string, args ...any)
	now  func() time.Time

	mu       sync.Mutex
	loaded   time.Time
	snapshot *Snapshot
}

var _ Source = (*Store)(nil)

// Open loads dir, which must be an absolute path to a real directory.
func Open(dir string, logf func(format string, args ...any)) (*Store, error) {
	invalid := errors.New("GATEWAY_SKILLS_DIR must be an absolute path to an existing directory")
	if !filepath.IsAbs(dir) {
		return nil, invalid
	}
	dir = filepath.Clean(dir)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, invalid
	}
	s := &Store{dir: dir, logf: logf, now: time.Now}
	s.reload(s.now())
	return s, nil
}

// Current returns the latest snapshot, rereading the directory when it is stale.
func (s *Store) Current() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.now(); now.Sub(s.loaded) >= RefreshInterval {
		s.reload(now)
	}
	return s.snapshot
}

func (s *Store) reload(now time.Time) {
	next := load(s.dir)
	changed := s.snapshot == nil || !slices.Equal(s.snapshot.Problems, next.Problems)
	s.snapshot, s.loaded = next, now
	if changed && s.logf != nil {
		for _, p := range next.Problems {
			s.logf("skill %q not published: %s", p.Folder, p.Reason)
		}
	}
}

func load(dir string) *Snapshot {
	unreadable := &Snapshot{Problems: []Problem{{Reason: reasonRoot}}}
	before, err := os.Lstat(dir)
	if err != nil || !before.IsDir() {
		return unreadable
	}
	// OpenRoot follows a symlink, so confirm that it opened what Lstat saw.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return unreadable
	}
	defer root.Close()
	if after, err := root.Stat("."); err != nil || !os.SameFile(before, after) {
		return unreadable
	}
	names, over, reason := readDir(root, ".", before, maxRootEntries)
	if reason != "" {
		return unreadable
	}
	// Directory order is arbitrary, so a partial scan would publish a random subset.
	if over {
		return &Snapshot{Problems: []Problem{{Reason: reasonRootEntries}}}
	}
	snapshot := &Snapshot{}
	listBytes, catalogBytes := listEnvelope, 0
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}
		reject := func(reason string) {
			snapshot.Problems = append(snapshot.Problems, Problem{Folder: displayName(name), Reason: reason})
		}
		info, err := root.Lstat(name)
		switch {
		case err != nil:
			reject(reasonUnreadable)
			continue
		case info.Mode().IsRegular():
			continue
		case info.Mode()&fs.ModeSymlink != 0:
			reject(reasonSymlink)
			continue
		case !info.IsDir():
			reject(reasonSpecial)
			continue
		case !config.ValidSkillName(name):
			reject(reasonFolderName)
			continue
		case len(snapshot.Skills) >= MaxSkills:
			reject(reasonCatalogCount)
			continue
		}
		skill, size, reason := loadSkill(root, name, info)
		if reason != "" {
			reject(reason)
			continue
		}
		entry := listSize(skill)
		switch {
		case listBytes+entry > MaxListBytes:
			reject(reasonCatalogList)
		case catalogBytes+size > MaxCatalogBytes:
			reject(reasonCatalogBytes)
		default:
			listBytes, catalogBytes = listBytes+entry, catalogBytes+size
			snapshot.Skills = append(snapshot.Skills, *skill)
		}
	}
	slices.SortFunc(snapshot.Problems, func(a, b Problem) int { return strings.Compare(a.Folder, b.Folder) })
	return snapshot
}

// listSize is the size of one skill in the listing, including its separator.
func listSize(s *Skill) int {
	type resource struct {
		URI    string `json:"uri"`
		Digest string `json:"digest"`
		Size   int    `json:"size"`
	}
	entry := struct {
		URI         string          `json:"uri"`
		Frontmatter json.RawMessage `json:"frontmatter"`
		Resources   []resource      `json:"resources"`
	}{URI: s.URI, Frontmatter: s.Frontmatter}
	for _, f := range s.Files {
		entry.Resources = append(entry.Resources, resource{f.URI, f.Digest, f.Size})
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return MaxListBytes + 1
	}
	return len(b) + 1
}

func loadSkill(root *os.Root, name string, info fs.FileInfo) (*Skill, int, string) {
	w := walker{root: root, name: name}
	if reason := w.walk("", info); reason != "" {
		return nil, 0, reason
	}
	slices.SortFunc(w.files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	skill := &Skill{Name: name, URI: FileURI(name, EntryFile), Files: w.files}
	// The listed names are compared, so a case-insensitive disk cannot pass skill.md.
	entry, ok := skill.File(EntryFile)
	if !ok {
		return nil, 0, reasonNoEntry
	}
	declared, description, header, reason := parseFrontmatter(entry.Data)
	if reason != "" {
		return nil, 0, reason
	}
	if declared != name {
		return nil, 0, reasonMismatch
	}
	skill.Description, skill.Frontmatter = description, header
	return skill, w.bytes, ""
}

type walker struct {
	root    *os.Root
	name    string
	files   []File
	entries int
	bytes   int
}

// walk reads the directory rel of the skill; info is its Lstat result.
func (w *walker) walk(rel string, info fs.FileInfo) string {
	dir := path.Join(w.name, rel)
	names, over, reason := readDir(w.root, dir, info, maxSkillEntries-w.entries)
	if reason != "" {
		return reason
	}
	if over {
		return reasonEntries
	}
	w.entries += len(names)
	for _, name := range names {
		child := path.Join(rel, name)
		if !ValidPath(child) {
			return reasonPath
		}
		full := path.Join(w.name, child)
		info, err := w.root.Lstat(full)
		switch {
		case err != nil:
			return reasonUnreadable
		case info.Mode()&fs.ModeSymlink != 0:
			return reasonSymlink
		case info.IsDir():
			if reason := w.walk(child, info); reason != "" {
				return reason
			}
		case !info.Mode().IsRegular():
			return reasonSpecial
		default:
			if reason := w.file(child, full, info); reason != "" {
				return reason
			}
		}
	}
	// A directory swapped for a link while its files were opened is refused.
	if after, err := w.root.Lstat(dir); err != nil || !os.SameFile(info, after) {
		return reasonUnreadable
	}
	return ""
}

func (w *walker) file(rel, full string, info fs.FileInfo) string {
	uri := FileURI(w.name, rel)
	switch {
	case len(uri) > MaxURIBytes:
		return reasonURI
	case len(w.files) >= MaxFiles:
		return reasonFiles
	case info.Size() > MaxFileBytes:
		return reasonFileBytes
	}
	f, reason := openSame(w.root, full, info)
	if reason != "" {
		return reason
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return reasonUnreadable
	}
	if len(data) > MaxFileBytes {
		return reasonFileBytes
	}
	if w.bytes += len(data); w.bytes > MaxSkillBytes {
		return reasonSkillBytes
	}
	sum := sha256.Sum256(data)
	w.files = append(w.files, File{
		Path: rel, URI: uri, Digest: "sha256:" + hex.EncodeToString(sum[:]),
		Size: len(data), MIME: mimeType(rel, data), Data: slices.Clip(data),
	})
	return ""
}

// openSame opens exactly the file or directory that Lstat described, without
// following a link or blocking on a FIFO that replaced it.
func openSame(root *os.Root, name string, info fs.FileInfo) (*os.File, string) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, reasonUnreadable
	}
	after, err := f.Stat()
	// os.Root resolves links inside the root even with O_NOFOLLOW, so look at the
	// name again: a link to the same file is refused too.
	if now, e := root.Lstat(name); e != nil || !os.SameFile(info, now) {
		f.Close()
		return nil, reasonUnreadable
	}
	if err != nil || after.Mode().Type() != info.Mode().Type() || !os.SameFile(info, after) {
		f.Close()
		return nil, reasonUnreadable
	}
	return f, ""
}

// readDir returns the sorted entry names, or over when there are more than limit.
func readDir(root *os.Root, name string, info fs.FileInfo, limit int) (names []string, over bool, reason string) {
	f, reason := openSame(root, name, info)
	if reason != "" {
		return nil, false, reason
	}
	defer f.Close()
	for len(names) <= limit {
		batch, err := f.ReadDir(limit + 1 - len(names))
		for _, e := range batch {
			names = append(names, e.Name())
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, reasonUnreadable
		}
	}
	if len(names) > limit {
		return nil, true, ""
	}
	slices.Sort(names)
	return names, false, ""
}

func mimeType(name string, data []byte) string {
	if t, ok := mimeTypes[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	if utf8.Valid(data) {
		return "text/plain"
	}
	return "application/octet-stream"
}

// displayName keeps a folder name printable and short.
func displayName(name string) string {
	plain := len(name) <= maxFolderBytes
	for i := 0; plain && i < len(name); i++ {
		plain = name[i] >= 0x20 && name[i] < 0x7f
	}
	if plain {
		return name
	}
	q := strconv.QuoteToASCII(name)
	return q[:min(len(q), maxFolderBytes)]
}
