package accessauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jwksBody(kid string, key *rsa.PublicKey) []byte {
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(bigIntBytes(key.E))
	b, _ := json.Marshal(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256", "n": n, "e": e, "public_cert": "ignored extension"}}})
	return b
}
func bigIntBytes(v int) []byte {
	if v == 0 {
		return []byte{0}
	}
	out := []byte{}
	for v > 0 {
		out = append([]byte{byte(v)}, out...)
		v >>= 8
	}
	return out
}

type testClaims struct {
	jwt.RegisteredClaims
	Type  string `json:"type"`
	Email string `json:"email"`
}

func sign(t *testing.T, key *rsa.PrivateKey, kid, issuer string, audiences []string, issued, expires time.Time, typ string) string {
	t.Helper()
	c := testClaims{RegisteredClaims: jwt.RegisteredClaims{Issuer: issuer, Subject: "cf-subject", Audience: audiences, IssuedAt: jwt.NewNumericDate(issued), ExpiresAt: jwt.NewNumericDate(expires)}, Type: typ, Email: "alice@example.net"}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	token.Header["kid"] = kid
	s, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func signMap(t *testing.T, method jwt.SigningMethod, key any, kid string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(method, claims)
	if kid != "" {
		token.Header["kid"] = kid
	}
	value, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestVerifyAccessAssertion(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fetches atomic.Int32
	body := jwksBody("key-a", &key.PublicKey)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		fetches.Add(1)
		if r.URL.String() != "https://issuer.example.org/cdn-cgi/access/certs" {
			t.Errorf("unexpected JWKS URL: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	opts := Options{Issuer: "https://issuer.example.org", Audience: "mcp-audience", Users: map[string]string{"alice@example.net": "principal-a"}}
	v, err := NewForTesting(opts, "https://issuer.example.org/cdn-cgi/access/certs", client, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	valid := sign(t, key, "key-a", opts.Issuer, []string{"browser-aud", opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app")
	got, err := v.Verify(context.Background(), valid)
	if err != nil || got.Principal != "principal-a" || !got.ExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("valid multi-audience assertion rejected: %#v, %v", got, err)
	}
	cases := map[string]string{
		"wrong issuer":          sign(t, key, "key-a", "https://other.example.org", []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app"),
		"browser audience only": sign(t, key, "key-a", opts.Issuer, []string{"browser-aud"}, now.Add(-time.Minute), now.Add(time.Minute), "app"),
		"wrong type":            sign(t, key, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "browser"),
		"expired":               sign(t, key, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(-time.Minute), "app"),
		"future iat":            sign(t, key, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(time.Minute), now.Add(2*time.Minute), "app"),
		"unknown identity":      sign(t, key, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app"),
	}
	unknownClaims := jwt.MapClaims{"iss": opts.Issuer, "sub": "cf-subject", "aud": opts.Audience, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Minute).Unix(), "type": "app", "email": "alice@example.net"}
	withoutExp := jwt.MapClaims{}
	for k, v := range unknownClaims {
		if k != "exp" {
			withoutExp[k] = v
		}
	}
	withoutIat := jwt.MapClaims{}
	for k, v := range unknownClaims {
		if k != "iat" {
			withoutIat[k] = v
		}
	}
	withoutSub := jwt.MapClaims{}
	for k, v := range unknownClaims {
		if k != "sub" {
			withoutSub[k] = v
		}
	}
	withoutEmail := jwt.MapClaims{}
	for k, v := range unknownClaims {
		if k != "email" {
			withoutEmail[k] = v
		}
	}
	futureNbf := jwt.MapClaims{}
	for k, v := range unknownClaims {
		futureNbf[k] = v
	}
	futureNbf["nbf"] = now.Add(time.Minute).Unix()
	for name, claims := range map[string]jwt.MapClaims{"missing exp": withoutExp, "missing iat": withoutIat, "missing subject": withoutSub, "missing email": withoutEmail, "future nbf": futureNbf} {
		cases[name] = signMap(t, jwt.SigningMethodRS256, key, "key-a", claims)
	}
	cases["HS256"] = signMap(t, jwt.SigningMethodHS256, []byte("synthetic signing key"), "key-a", unknownClaims)
	cases["none"] = signMap(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "key-a", unknownClaims)
	unknownIdentityClaims := jwt.MapClaims{}
	for k, v := range unknownClaims {
		unknownIdentityClaims[k] = v
	}
	unknownIdentityClaims["email"] = "nobody@example.net"
	cases["unknown identity"] = signMap(t, jwt.SigningMethodRS256, key, "key-a", unknownIdentityClaims)
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(context.Background(), token); err == nil {
				t.Fatal("invalid assertion accepted")
			}
		})
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), sign(t, other, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app")); err == nil {
		t.Fatal("wrong signature accepted")
	}
	unknown := sign(t, key, "unknown-kid", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app")
	for i := 0; i < 4; i++ {
		if _, err := v.Verify(context.Background(), unknown); err == nil {
			t.Fatal("unknown kid accepted")
		}
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("unknown kid caused JWKS refetch storm: %d fetches", got)
	}
	rotated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	body = jwksBody("rotated-key", &rotated.PublicKey)
	now = now.Add(11 * time.Second)
	rotationToken := sign(t, rotated, "rotated-key", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(time.Minute), "app")
	if _, err := v.Verify(context.Background(), rotationToken); err != nil {
		t.Fatalf("key rotation did not refresh after cooldown: %v", err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("rotation JWKS fetch count = %d, want 2", got)
	}
}

func TestNewRejectsInvalidOptions(t *testing.T) {
	for _, opts := range []Options{
		{Issuer: "http://issuer.example.org", Audience: "aud", Users: map[string]string{"a@example.net": "p"}},
		{Issuer: "https://issuer.example.org/path", Audience: "aud", Users: map[string]string{"a@example.net": "p"}},
		{Issuer: "https://issuer.example.org", Audience: "", Users: map[string]string{"a@example.net": "p"}},
		{Issuer: "https://issuer.example.org", Audience: "aud", Users: map[string]string{}},
	} {
		if _, err := New(opts); err == nil {
			t.Fatalf("invalid options accepted: %#v", opts)
		}
	}
}

func TestJWKSUnavailableDoesNotExtendCache(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	unavailable := false
	body := jwksBody("key-a", &key.PublicKey)
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		status := 200
		if unavailable {
			status = 503
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	opts := Options{Issuer: "https://issuer.example.org", Audience: "admin-aud", Users: map[string]string{"alice@example.net": "admin"}}
	v, err := NewForTesting(opts, opts.Issuer+"/cdn-cgi/access/certs", client, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	token := sign(t, key, "key-a", opts.Issuer, []string{opts.Audience}, now.Add(-time.Minute), now.Add(3*time.Hour), "app")
	unavailable = true
	if _, err = v.Verify(context.Background(), token); err == nil {
		t.Fatal("unavailable initial JWKS accepted")
	}
	unavailable = false
	now = now.Add(11 * time.Second)
	if _, err = v.Verify(context.Background(), token); err != nil {
		t.Fatal("recovery failed", err)
	}
	unavailable = true
	now = now.Add(time.Minute)
	if _, err = v.Verify(context.Background(), token); err != nil {
		t.Fatal("valid cached key rejected", err)
	}
	now = now.Add(cacheTTL)
	for i := 0; i < 2; i++ {
		if _, err = v.Verify(context.Background(), token); err != nil {
			t.Fatal("key within grace rejected during outage", err)
		}
	}
	now = now.Add(keyGrace)
	for i := 0; i < 2; i++ {
		if _, err = v.Verify(context.Background(), token); err == nil {
			t.Fatal("key past grace accepted during outage")
		}
	}
	unavailable = false
	now = now.Add(11 * time.Second)
	if _, err = v.Verify(context.Background(), token); err != nil {
		t.Fatal("expired cache recovery failed", err)
	}
}

// fakeEnv is a verifier backed by a fake clock and a switchable JWKS endpoint.
type fakeEnv struct {
	v       *Verifier
	key     *rsa.PrivateKey
	opts    Options
	clock   atomic.Int64 // unix nanoseconds
	fetches atomic.Int32
	down    atomic.Bool
	block   chan struct{} // when non-nil, fetches wait for it or request cancellation
	entered chan struct{} // when non-nil, receives a signal as each fetch enters the transport
}

func (e *fakeEnv) now() time.Time { return time.Unix(0, e.clock.Load()).UTC() }
func (e *fakeEnv) advance(d time.Duration) {
	e.clock.Add(int64(d))
}

func newFakeEnv(t *testing.T, block chan struct{}) *fakeEnv {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	e := &fakeEnv{key: key, block: block}
	e.clock.Store(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixNano())
	body := jwksBody("key-a", &key.PublicKey)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		e.fetches.Add(1)
		if e.entered != nil {
			select {
			case e.entered <- struct{}{}:
			default:
			}
		}
		if e.block != nil {
			select {
			case <-e.block:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		if e.down.Load() {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	e.opts = Options{Issuer: "https://issuer.example.org", Audience: "aud", Users: map[string]string{"alice@example.net": "p"}}
	e.v, err = NewForTesting(e.opts, e.opts.Issuer+"/cdn-cgi/access/certs", client, e.now)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *fakeEnv) token(t *testing.T, kid string, iat, exp time.Duration) string {
	n := e.now()
	return sign(t, e.key, kid, e.opts.Issuer, []string{e.opts.Audience}, n.Add(iat), n.Add(exp), "app")
}

func TestCancelledFirstCallerDoesNotFailLaterRequests(t *testing.T) {
	block := make(chan struct{})
	e := newFakeEnv(t, block)
	tok := e.token(t, "key-a", -time.Minute, 2*time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := e.v.Verify(ctx, tok); errc <- err }()
	for e.fetches.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	// A second caller joins the in-flight refresh while the first is cancelled.
	second := make(chan error, 1)
	go func() { _, err := e.v.Verify(context.Background(), tok); second <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("cancelled caller should be denied")
	}
	close(block)
	if err := <-second; err != nil {
		t.Fatalf("later caller failed after first caller cancelled: %v", err)
	}
	if _, err := e.v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("subsequent request failed: %v", err)
	}
	if got := e.fetches.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}
}

func TestOutageWithinGraceKeepsKeyAndAfterGraceDenies(t *testing.T) {
	e := newFakeEnv(t, nil)
	tok := e.token(t, "key-a", -time.Minute, 5*time.Hour)
	if _, err := e.v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	e.down.Store(true)
	e.advance(cacheTTL + time.Second)
	// Repeated requests inside the cooldown must keep using the known key.
	for i := 0; i < 3; i++ {
		if _, err := e.v.Verify(context.Background(), tok); err != nil {
			t.Fatalf("known key in grace rejected (try %d): %v", i, err)
		}
	}
	e.advance(cacheTTL + keyGrace/2)
	if _, err := e.v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("known key in grace rejected after failed refresh: %v", err)
	}
	e.advance(keyGrace)
	if _, err := e.v.Verify(context.Background(), tok); err == nil {
		t.Fatal("key accepted after grace")
	}
}

func TestUnknownKidWithinCooldownDoesNotRefetch(t *testing.T) {
	e := newFakeEnv(t, nil)
	good := e.token(t, "key-a", -time.Minute, time.Hour)
	if _, err := e.v.Verify(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	unknown := e.token(t, "nope", -time.Minute, time.Hour)
	for i := 0; i < 3; i++ {
		if _, err := e.v.Verify(context.Background(), unknown); err == nil {
			t.Fatal("unknown kid accepted")
		}
	}
	if got := e.fetches.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}
	// Known key still works during cooldown.
	if _, err := e.v.Verify(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	e.advance(fetchCooldown + time.Second)
	if _, err := e.v.Verify(context.Background(), unknown); err == nil {
		t.Fatal("unknown kid accepted")
	}
	if got := e.fetches.Load(); got != 2 {
		t.Fatalf("fetches after cooldown = %d, want 2", got)
	}
}

func TestClockLeeway(t *testing.T) {
	e := newFakeEnv(t, nil)
	if _, err := e.v.Verify(context.Background(), e.token(t, "key-a", 20*time.Second, time.Hour)); err != nil {
		t.Fatalf("iat 20s in future rejected: %v", err)
	}
	if _, err := e.v.Verify(context.Background(), e.token(t, "key-a", 60*time.Second, time.Hour)); err == nil {
		t.Fatal("iat 60s in future accepted")
	}
	if _, err := e.v.Verify(context.Background(), e.token(t, "key-a", -time.Hour, -20*time.Second)); err != nil {
		t.Fatalf("exp 20s in past rejected: %v", err)
	}
	if _, err := e.v.Verify(context.Background(), e.token(t, "key-a", -time.Hour, -60*time.Second)); err == nil {
		t.Fatal("exp 60s in past accepted")
	}
}

func TestKeyInGraceDoesNotWaitOnHangingRefresh(t *testing.T) {
	block := make(chan struct{})
	e := newFakeEnv(t, nil)
	tok := e.token(t, "key-a", -time.Minute, 5*time.Hour)
	if _, err := e.v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 4)
	e.entered = entered
	e.block = block // later fetches hang until released
	defer close(block)
	e.advance(cacheTTL + fetchCooldown + time.Second)
	for i := 0; i < 3; i++ { // first call starts the hanging refresh, others see it in flight
		done := make(chan error, 1)
		go func() { _, err := e.v.Verify(context.Background(), tok); done <- err }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("known key in grace rejected: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("known key waited on hanging refresh")
		}
	}
	// The refresh starts in the background; wait for it to reach the transport
	// before counting, independently of the latency checks above.
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background refresh never started")
	}
	if got := e.fetches.Load(); got != 2 {
		t.Fatalf("fetches = %d, want 2", got)
	}
}
