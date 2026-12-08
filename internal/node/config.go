// Package node implements the local MCP node: a Streamable HTTP front end for
// stdio MCP servers behind a pinned mutual-TLS listener.
package node

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

var (
	serverNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	envKeyRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pinRE        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// toolNameRE is the identifier rule the gateway importer applies to tools.
	toolNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
	hostRE     = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,62})$`)
)

// Duration is a JSON string duration such as "30s".
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("must be a duration string")
	}
	v, err := time.ParseDuration(s)
	if err != nil || v <= 0 {
		return errors.New("must be a positive duration")
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// ServerConfig describes one stdio MCP server.
type ServerConfig struct {
	Description    string            `json:"description"`
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	Env            map[string]string `json:"env"`
	EnvFile        string            `json:"env_file"`
	Tools          []string          `json:"tools"`
	CallTimeout    Duration          `json:"call_timeout"`
	MaxConcurrency int               `json:"max_concurrency"`
}

// Config is the node configuration document.
type Config struct {
	NodeName         string   `json:"node_name"`
	TailnetHostname  string   `json:"tailnet_hostname"`
	TSNetStateDir    string   `json:"tsnet_state_dir"`
	TSNetAuthKeyFile string   `json:"tsnet_auth_key_file"`
	AllowedPeerTags  []string `json:"allowed_peer_tags"`
	AllowedPeerNodes []string `json:"allowed_peer_node_ids"`
	TLSKeyFile       string   `json:"tls_key_file"`
	GatewaySPKI      []string `json:"gateway_spki_sha256"`
	TokenFile        string   `json:"token_file"`
	LogDir           string   `json:"log_dir"`
	IdleTimeout      Duration `json:"idle_timeout"`
	MaxProcesses     int      `json:"max_processes"`
	// StatusSocket is an optional read-only local status socket (empty = off).
	StatusSocket string                  `json:"status_socket"`
	Servers      map[string]ServerConfig `json:"servers"`
}

// Limits matching the gateway manifest importer.
const (
	MaxServers          = 64
	MaxToolsPerServer   = 256
	MaxDescriptionBytes = 1024
	// MaxManifestBytes is the gateway importer's response limit for /manifest.
	MaxManifestBytes = 256 << 10
)

// Defaults applied by Validate.
const (
	DefaultIdleTimeout  = 10 * time.Minute
	DefaultCallTimeout  = 30 * time.Second
	DefaultMaxProcesses = 8
	// DefaultMaxConcurrency is 1: release 1 supports only servers that are safe
	// to use through one shared upstream stdio session. Operators raise
	// max_concurrency per server only when that server handles concurrent
	// calls (and cancellation of one call without disturbing others) safely.
	DefaultMaxConcurrency = 1
	MinTokenBytes         = 32
	// maxSocketPath keeps a Unix socket path below the sun_path limit of
	// macOS (104) and Linux (108).
	maxSocketPath = 100
)

// CheckPrivateFile verifies path is a regular file (not a symlink) owned by
// the current user with no group/other permission bits.
func CheckPrivateFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return errors.New("not accessible")
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("must not be a symlink")
	}
	if !fi.Mode().IsRegular() {
		return errors.New("must be a regular file")
	}
	if fi.Mode().Perm()&0o177 != 0 {
		return errors.New("mode must be 0600 or stricter")
	}
	return checkOwner(fi)
}

// CheckPrivateDir verifies path is a directory (not a symlink) owned by the
// current user with mode 0700 or stricter.
func CheckPrivateDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return errors.New("not accessible")
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("must not be a symlink")
	}
	if !fi.IsDir() {
		return errors.New("must be a directory")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errors.New("mode must be 0700 or stricter")
	}
	return checkOwner(fi)
}

func checkOwner(fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return errors.New("must be owned by the current user")
	}
	return nil
}

// LoadConfig reads, strictly decodes and validates the config file. Errors name
// the failing field and never include values.
func LoadConfig(path string) (*Config, error) {
	if err := CheckPrivateFile(path); err != nil {
		return nil, fmt.Errorf("config file: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("config file: unreadable")
	}
	if err := rejectDuplicateKeys(raw); err != nil {
		return nil, errors.New("config file: duplicate key in JSON document")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		// json errors may quote field names but not values for unknown fields;
		// avoid echoing anything else.
		return nil, errors.New("config file: invalid JSON document or unknown field")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("config file: trailing data after the JSON document")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

var errDuplicateKey = errors.New("duplicate key")

// rejectDuplicateKeys walks the JSON token stream and fails on any repeated
// object key at the same level (encoding/json silently keeps the last).
func rejectDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				if seen[k] {
					return errDuplicateKey
				}
				seen[k] = true
				if err := walk(); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token() // closing delimiter
		return err
	}
	if err := walk(); err != nil {
		if err == errDuplicateKey {
			return err
		}
		return nil // syntax errors are reported by the main decoder
	}
	return nil
}

func absPath(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

// Validate checks all fields, applies defaults, and checks file permissions of
// referenced secret files.
func (c *Config) Validate() error {
	if !serverNameRE.MatchString(c.NodeName) {
		// Same rule as the gateway importer, which builds <node_name>.<server> IDs.
		return errors.New("node_name: must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
	}
	if !hostRE.MatchString(c.TailnetHostname) {
		return errors.New("tailnet_hostname: must be a single DNS label")
	}
	if !absPath(c.TSNetStateDir) {
		return errors.New("tsnet_state_dir: must be a clean absolute path")
	}
	if c.TSNetAuthKeyFile != "" && !absPath(c.TSNetAuthKeyFile) {
		return errors.New("tsnet_auth_key_file: must be a clean absolute path")
	}
	if len(c.AllowedPeerTags) == 0 {
		return errors.New("allowed_peer_tags: at least one tag required")
	}
	for _, t := range c.AllowedPeerTags {
		if !strings.HasPrefix(t, "tag:") || len(t) < 5 || len(t) > 128 {
			return errors.New("allowed_peer_tags: entries must look like tag:name")
		}
	}
	if len(c.AllowedPeerNodes) == 0 {
		return errors.New("allowed_peer_node_ids: at least one node id required")
	}
	for _, n := range c.AllowedPeerNodes {
		if n == "" || len(n) > 128 || strings.ContainsAny(n, " \t\r\n") {
			return errors.New("allowed_peer_node_ids: invalid entry")
		}
	}
	if !absPath(c.TLSKeyFile) {
		return errors.New("tls_key_file: must be a clean absolute path")
	}
	if len(c.GatewaySPKI) == 0 || len(c.GatewaySPKI) > 4 {
		return errors.New("gateway_spki_sha256: one to four pins required")
	}
	for _, p := range c.GatewaySPKI {
		if !pinRE.MatchString(p) {
			return errors.New("gateway_spki_sha256: entries must be 64 lowercase hex characters")
		}
	}
	if !absPath(c.TokenFile) {
		return errors.New("token_file: must be a clean absolute path")
	}
	if c.LogDir != "" && !absPath(c.LogDir) {
		return errors.New("log_dir: must be a clean absolute path")
	}
	if c.StatusSocket != "" {
		if !absPath(c.StatusSocket) {
			return errors.New("status_socket: must be a clean absolute path")
		}
		if len(c.StatusSocket) > maxSocketPath {
			return errors.New("status_socket: path too long for a Unix socket")
		}
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = Duration(DefaultIdleTimeout)
	}
	if c.MaxProcesses == 0 {
		c.MaxProcesses = DefaultMaxProcesses
	}
	if c.MaxProcesses < 1 || c.MaxProcesses > 64 {
		return errors.New("max_processes: must be between 1 and 64")
	}
	if len(c.Servers) == 0 || len(c.Servers) > MaxServers {
		return fmt.Errorf("servers: between 1 and %d servers required", MaxServers)
	}
	for name, s := range c.Servers {
		if !serverNameRE.MatchString(name) {
			return errors.New("servers: invalid server name")
		}
		if err := s.validate(true); err != nil {
			return fmt.Errorf("servers.%s.%w", name, err)
		}
		if s.CallTimeout == 0 {
			s.CallTimeout = Duration(DefaultCallTimeout)
		}
		if s.MaxConcurrency == 0 {
			s.MaxConcurrency = DefaultMaxConcurrency
		}
		c.Servers[name] = s
	}
	// The per-field limits can still add up to a manifest the gateway refuses.
	if b, err := json.Marshal(buildManifest(c)); err != nil || len(b)+1 > MaxManifestBytes {
		return fmt.Errorf("servers: manifest would exceed %d bytes; reduce servers, tools or descriptions", MaxManifestBytes)
	}
	// Secret-bearing files: permissions are checked here, content elsewhere.
	if err := CheckPrivateFile(c.TLSKeyFile); err != nil {
		return fmt.Errorf("tls_key_file: %w", err)
	}
	if err := CheckPrivateFile(c.TokenFile); err != nil {
		return fmt.Errorf("token_file: %w", err)
	}
	if c.TSNetAuthKeyFile != "" {
		if err := CheckPrivateFile(c.TSNetAuthKeyFile); err != nil {
			// The key file is optional after first registration.
			if _, statErr := os.Lstat(c.TSNetAuthKeyFile); statErr == nil {
				return fmt.Errorf("tsnet_auth_key_file: %w", err)
			}
		}
	}
	if err := CheckPrivateDir(c.TSNetStateDir); err != nil {
		return fmt.Errorf("tsnet_state_dir: %w", err)
	}
	if c.LogDir != "" {
		if err := CheckPrivateDir(c.LogDir); err != nil {
			return fmt.Errorf("log_dir: %w", err)
		}
	}
	if c.StatusSocket != "" {
		if err := CheckPrivateDir(filepath.Dir(c.StatusSocket)); err != nil {
			return fmt.Errorf("status_socket: parent directory: %w", err)
		}
	}
	for name, s := range c.Servers {
		if s.EnvFile != "" {
			if err := CheckPrivateFile(s.EnvFile); err != nil {
				return fmt.Errorf("servers.%s.env_file: %w", name, err)
			}
		}
	}
	return nil
}

// validate checks one server definition. requireTools is false only for probe
// candidates, which have no allowlist yet.
func (s *ServerConfig) validate(requireTools bool) error {
	if len(s.Description) > MaxDescriptionBytes {
		return fmt.Errorf("description: at most %d bytes", MaxDescriptionBytes)
	}
	if !absPath(s.Command) {
		return errors.New("command: must be a clean absolute path")
	}
	fi, err := os.Stat(s.Command) // follows symlinks: the target is what runs
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return errors.New("command: must be an existing executable file")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errors.New("command: must not be group or world writable")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || (int(st.Uid) != os.Getuid() && st.Uid != 0) {
		return errors.New("command: must be owned by the current user or root")
	}
	for _, a := range s.Args {
		if strings.ContainsRune(a, 0) {
			return errors.New("args: invalid character")
		}
	}
	for k, v := range s.Env {
		if !envKeyRE.MatchString(k) {
			return errors.New("env: invalid variable name")
		}
		if strings.ContainsAny(v, "\x00") {
			return errors.New("env: invalid value")
		}
	}
	if s.EnvFile != "" && !absPath(s.EnvFile) {
		return errors.New("env_file: must be a clean absolute path")
	}
	if s.Tools == nil && requireTools {
		return errors.New("tools: required (an empty list allows nothing)")
	}
	if len(s.Tools) > MaxToolsPerServer {
		return fmt.Errorf("tools: at most %d tools", MaxToolsPerServer)
	}
	seen := map[string]bool{}
	for _, t := range s.Tools {
		if !toolNameRE.MatchString(t) || seen[t] {
			return errors.New("tools: entries must be unique names matching ^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")
		}
		seen[t] = true
	}
	if s.MaxConcurrency < 0 || s.MaxConcurrency > 64 {
		return errors.New("max_concurrency: must be between 1 and 64")
	}
	return nil
}

// ReadToken reads the token file: single line, trailing newline trimmed.
func ReadToken(path string) ([]byte, error) {
	if err := CheckPrivateFile(path); err != nil {
		return nil, fmt.Errorf("token_file: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("token_file: unreadable")
	}
	raw = bytes.TrimRight(raw, "\r\n")
	if bytes.ContainsAny(raw, "\r\n") {
		return nil, errors.New("token_file: must be a single line")
	}
	if len(raw) < MinTokenBytes {
		return nil, fmt.Errorf("token_file: must be at least %d bytes", MinTokenBytes)
	}
	return raw, nil
}

const (
	maxEnvFileBytes = 1 << 20
	maxEnvLineBytes = 64 << 10
)

// ReadEnvFile parses KEY=VALUE lines (blank lines and # comments ignored).
// The file is limited to 1 MiB and lines to 64 KiB; NUL bytes are rejected.
// Errors report only a line number or a limit, never content.
func ReadEnvFile(path string) (map[string]string, error) {
	if err := CheckPrivateFile(path); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
	if err != nil {
		return nil, errors.New("unreadable")
	}
	if len(raw) > maxEnvFileBytes {
		return nil, errors.New("file too large")
	}
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 4096), maxEnvLineBytes)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsRune(line, 0) {
			return nil, fmt.Errorf("line %d: NUL byte not allowed", n)
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !envKeyRE.MatchString(k) {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", n)
		}
		out[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("line %d: line too long or unreadable", n+1)
	}
	return out, nil
}

// ChildEnv builds the child environment: explicit env, overridden by env_file.
// Nothing is inherited from the node process.
func (s ServerConfig) ChildEnv() ([]string, error) {
	m := map[string]string{}
	for k, v := range s.Env {
		m[k] = v
	}
	if s.EnvFile != "" {
		f, err := ReadEnvFile(s.EnvFile)
		if err != nil {
			return nil, fmt.Errorf("env_file: %w", err)
		}
		for k, v := range f {
			m[k] = v
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out, nil
}

// ConfigHash is SHA-256 over canonical JSON of command, args, sorted env keys
// (not values), env_file path and tools.
func (s ServerConfig) ConfigHash() string {
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := s.Args
	if args == nil {
		args = []string{}
	}
	tools := append([]string{}, s.Tools...)
	sort.Strings(tools)
	doc := struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		EnvKeys []string `json:"env_keys"`
		EnvFile string   `json:"env_file"`
		Tools   []string `json:"tools"`
	}{s.Command, args, keys, s.EnvFile, tools}
	b, _ := json.Marshal(doc)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
