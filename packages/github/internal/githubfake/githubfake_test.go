package githubfake_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/github/internal/githubfake"
)

const (
	appID = "4242"
	base  = "1111111111111111111111111111111111111111"
	head  = "2222222222222222222222222222222222222222"
)

// clock is a test's stand-in for the fake's clock, read by the fake's handlers while the test moves
// it.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fixture struct {
	s     *githubfake.Server
	c     *http.Client
	clock *clock
}

// newFixture starts a fake holding one installation on acme, which reaches every repository of
// acme: two private ones, widgets and gadgets. A third, other/public, is public and of another
// owner. A compare of base and head and a completed job 7 of acme/widgets are in place.
func newFixture(t *testing.T) fixture {
	t.Helper()
	s := githubfake.Start(t, githubfake.WithAppID(appID))
	clk := &clock{now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	s.Now(clk.Now)
	s.SetRepository("acme", "widgets", 42, true)
	s.SetRepository("acme", "gadgets", 43, true)
	s.SetRepository("other", "public", 44, false)
	s.SetInstallation(1, "acme", map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"})
	s.SetCommitCompare(base, head, []byte(`{"status":"ahead","ahead_by":1}`))
	s.SetJob("acme", "widgets", 7, "completed", []byte("the job's log\n"))
	// A transport of the test's own: the fake's Close closes the default transport's idle
	// connections, which other tests of the binary may be using.
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	c := &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return fixture{s: s, c: c, clock: clk}
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

// do sends method to the fake's path with headers given as name, value pairs.
func (f fixture) do(t *testing.T, method, path string, body string, headers ...string) answer {
	t.Helper()
	url := path
	if strings.HasPrefix(path, "/") {
		url = f.s.URL() + path
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := f.c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: read the body: %v", method, url, err)
	}
	return answer{status: res.StatusCode, header: res.Header, body: got}
}

func (f fixture) get(t *testing.T, path string, headers ...string) answer {
	t.Helper()
	return f.do(t, http.MethodGet, path, "", headers...)
}

// appJWT is a JWT as an App signs one for GitHub: RS256 over its header and claims.
func appJWT(t *testing.T, key *rsa.PrivateKey, issuer any, iat, exp time.Time) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := json.Marshal(map[string]any{"iss": issuer, "iat": iat.Unix(), "exp": exp.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (f fixture) jwt(t *testing.T) string {
	t.Helper()
	now := f.clock.Now()
	return appJWT(t, f.s.AppKey(), appID, now.Add(-time.Minute), now.Add(9*time.Minute))
}

type minted struct {
	Token               string            `json:"token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

// mint asks the fake for installation's token with body, as an App does, and requires 201.
func (f fixture) mint(t *testing.T, installation int64, body string) minted {
	t.Helper()
	got := f.do(t, http.MethodPost, "/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens", body,
		"Authorization", "Bearer "+f.jwt(t), "Accept", "application/vnd.github+json")
	if got.status != http.StatusCreated {
		t.Fatalf("mint for installation %d with %s answered %d %s, want 201", installation, body, got.status, got.body)
	}
	var m minted
	if err := json.Unmarshal(got.body, &m); err != nil {
		t.Fatalf("mint answer %s: %v", got.body, err)
	}
	if m.Token == "" {
		t.Fatalf("mint answer %s names no token", got.body)
	}
	return m
}

func wantStatus(t *testing.T, what string, got answer, want int) {
	t.Helper()
	if got.status != want {
		t.Fatalf("%s answered %d (%s), want %d", what, got.status, got.body, want)
	}
}

func lastCall(t *testing.T, s *githubfake.Server) githubfake.Call {
	t.Helper()
	calls := s.Calls()
	if len(calls) == 0 {
		t.Fatal("the fake recorded no call")
	}
	return calls[len(calls)-1]
}

func TestAnETagAnswers304OnlyToTheTokenThatGotIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.mint(t, 1, `{}`).Token
	b := f.mint(t, 1, `{}`).Token
	compare := "/repos/acme/widgets/compare/" + base + "..." + head

	first := f.get(t, compare, "Authorization", "Bearer "+a)
	wantStatus(t, "token A's read", first, http.StatusOK)
	etag := first.header.Get("ETag")
	if etag == "" {
		t.Fatal("token A's 200 carries no ETag")
	}

	again := f.get(t, compare, "Authorization", "Bearer "+a, "If-None-Match", etag)
	wantStatus(t, "token A's conditional read", again, http.StatusNotModified)
	if len(again.body) != 0 {
		t.Fatalf("the 304 has a body: %q", again.body)
	}
	if call := lastCall(t, f.s); call.Charged {
		t.Fatalf("the 304 was charged: %+v", call)
	}

	other := f.get(t, compare, "Authorization", "Bearer "+b, "If-None-Match", etag)
	wantStatus(t, "token B's read with token A's ETag", other, http.StatusOK)
	if got := other.header.Get("ETag"); got == etag || got == "" {
		t.Fatalf("token B's ETag is %q, want one of its own, not token A's %q", got, etag)
	}

	scheme := f.get(t, compare, "Authorization", "token "+a, "If-None-Match", etag)
	wantStatus(t, "token A under the token scheme with its Bearer ETag", scheme, http.StatusOK)
	if got := scheme.header.Get("ETag"); got == etag {
		t.Fatalf("the token scheme got the Bearer scheme's ETag %q", got)
	}
	if call := lastCall(t, f.s); call.AuthDigest == "" || !call.Charged {
		t.Fatalf("the token scheme's 200 was recorded as %+v, want charged with an authorization digest", call)
	}
	if got := f.s.Charged(); got != 3 {
		t.Fatalf("the fake charged %d calls, want 3: the three 200s, not the 304 or the mints", got)
	}
}

func TestAShaMediaTypeValidatorCrossesTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sha := strings.Repeat("ab", 20)
	f.s.SetBody(http.MethodGet, "/repos/acme/widgets/commits/main", http.StatusOK, nil, []byte(`{"sha":"`+sha+`","commit":{"message":"m"}}`))
	a := f.mint(t, 1, `{}`).Token
	b := f.mint(t, 1, `{}`).Token
	path := "/repos/acme/widgets/commits/main"

	first := f.get(t, path, "Authorization", "Bearer "+a, "Accept", "application/vnd.github.sha")
	wantStatus(t, "token A's sha read", first, http.StatusOK)
	if string(first.body) != sha {
		t.Fatalf("the sha read's body is %q, want the commit's SHA %q", first.body, sha)
	}
	etag := first.header.Get("ETag")
	if etag != `"`+sha+`"` {
		t.Fatalf("the sha read's ETag is %q, want the SHA quoted", etag)
	}

	crossed := f.get(t, path, "Authorization", "Bearer "+b, "Accept", "application/vnd.github.sha", "If-None-Match", etag)
	wantStatus(t, "token B's conditional sha read with token A's ETag", crossed, http.StatusNotModified)

	asJSON := f.get(t, path, "Authorization", "Bearer "+b, "If-None-Match", etag)
	wantStatus(t, "token B's JSON read with the sha ETag", asJSON, http.StatusOK)
}

func TestEach200NamesItsPermissionsAndA304DoesNot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.s.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, []byte(`[]`))
	token := f.mint(t, 1, `{}`).Token
	for _, row := range []struct{ path, accepted string }{
		{"/repos/acme/widgets/compare/" + base + "..." + head, "contents=read"},
		{"/repos/acme/widgets", "metadata=read"},
		{"/repos/acme/widgets/actions/jobs/7", "actions=read"},
		{"/repos/acme/widgets/pulls", "pull_requests=read"},
		{"/rate_limit", "allows_permissionless_access=true"},
	} {
		first := f.get(t, row.path, "Authorization", "Bearer "+token)
		wantStatus(t, row.path, first, http.StatusOK)
		if got := first.header.Get("X-Accepted-GitHub-Permissions"); got != row.accepted {
			t.Errorf("%s: X-Accepted-GitHub-Permissions is %q, want %q", row.path, got, row.accepted)
		}
		etag := first.header.Get("ETag")
		if etag == "" {
			t.Fatalf("%s: the 200 carries no ETag", row.path)
		}
		again := f.get(t, row.path, "Authorization", "Bearer "+token, "If-None-Match", etag)
		wantStatus(t, row.path+" again with its ETag", again, http.StatusNotModified)
		if got, ok := again.header["X-Accepted-Github-Permissions"]; ok {
			t.Errorf("%s: the 304 carries X-Accepted-GitHub-Permissions %q", row.path, got)
		}
	}
}

func TestTwoCountersMoveByRoute(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	read := func(path string) (reset int64, used, remaining, limit int) {
		t.Helper()
		got := f.get(t, path, "Authorization", "Bearer "+token)
		wantStatus(t, path, got, http.StatusOK)
		if resource := got.header.Get("X-RateLimit-Resource"); resource != "core" {
			t.Fatalf("%s: X-RateLimit-Resource is %q, want core", path, resource)
		}
		number := func(name string) int64 {
			t.Helper()
			n, err := strconv.ParseInt(got.header.Get(name), 10, 64)
			if err != nil {
				t.Fatalf("%s: %s is %q: %v", path, name, got.header.Get(name), err)
			}
			return n
		}
		return number("X-RateLimit-Reset"), int(number("X-RateLimit-Used")), int(number("X-RateLimit-Remaining")), int(number("X-RateLimit-Limit"))
	}
	compare := "/repos/acme/widgets/compare/" + base + "..." + head
	resetA, usedA, remainingA, limit := read(compare)
	resetB, usedB, remainingB, _ := read("/repos/acme/widgets/actions/jobs/7")
	if resetA == resetB {
		t.Fatalf("a compare and an Actions read both name reset %d, want two counters", resetA)
	}
	if limit != 15000 || usedA != 1 || remainingA != limit-1 || usedB != 1 || remainingB != limit-1 {
		t.Fatalf("after one read each: compare used %d remaining %d, Actions used %d remaining %d, limit %d; want 1 and 14999 each of 15000",
			usedA, remainingA, usedB, remainingB, limit)
	}
	resetRepo, usedRepo, _, _ := read("/repos/acme/widgets")
	if resetRepo != resetB || usedRepo != 2 {
		t.Fatalf("the repository read named reset %d used %d, want the Actions counter's %d at 2", resetRepo, usedRepo, resetB)
	}
	again, usedA2, remainingA2, _ := read(compare)
	if again != resetA || usedA2 != 2 || remainingA2 != limit-2 {
		t.Fatalf("a second compare named reset %d used %d remaining %d, want reset %d used 2 remaining %d", again, usedA2, remainingA2, resetA, limit-2)
	}
	call := lastCall(t, f.s)
	if call.Resource != "core" || call.Reset != resetA || !call.Charged {
		t.Fatalf("the last call is recorded as %+v, want charged on core with reset %d", call, resetA)
	}
}

func TestANarrowedTokenReadsOnlyItsRepositories(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	narrowed := f.mint(t, 1, `{"repositories":["widgets"],"permissions":{"contents":"read"}}`)
	if narrowed.RepositorySelection != "selected" || len(narrowed.Repositories) != 1 || narrowed.Repositories[0].FullName != "acme/widgets" {
		t.Fatalf("the narrowed token's answer names selection %q and repositories %+v, want selected, acme/widgets", narrowed.RepositorySelection, narrowed.Repositories)
	}
	if want := map[string]string{"contents": "read", "metadata": "read"}; !maps.Equal(narrowed.Permissions, want) {
		t.Fatalf("the narrowed token holds %v, want %v: what it asked and metadata, which GitHub grants every token", narrowed.Permissions, want)
	}
	wide := f.mint(t, 1, `{}`)
	if wide.RepositorySelection != "all" || len(wide.Repositories) != 0 {
		t.Fatalf("the installation-wide token's answer names selection %q and repositories %+v, want all and none", wide.RepositorySelection, wide.Repositories)
	}

	wantStatus(t, "the narrowed token's read of its repository", f.get(t, "/repos/acme/widgets", "Authorization", "Bearer "+narrowed.Token), http.StatusOK)
	wantStatus(t, "the narrowed token's read of another private repository", f.get(t, "/repos/acme/gadgets", "Authorization", "Bearer "+narrowed.Token), http.StatusNotFound)
	wantStatus(t, "the narrowed token's read of another repository by id", f.get(t, "/repositories/43", "Authorization", "Bearer "+narrowed.Token), http.StatusNotFound)
	wantStatus(t, "the narrowed token's read of another owner's public repository", f.get(t, "/repos/other/public", "Authorization", "Bearer "+narrowed.Token), http.StatusOK)
	wantStatus(t, "the narrowed token's Actions read, a permission it does not hold", f.get(t, "/repos/acme/widgets/actions/jobs/7", "Authorization", "Bearer "+narrowed.Token), http.StatusForbidden)
	wantStatus(t, "the wide token's read of the other private repository", f.get(t, "/repos/acme/gadgets", "Authorization", "Bearer "+wide.Token), http.StatusOK)

	for _, body := range []string{
		`{"repositories":["missing"]}`,
		`{"permissions":{"contents":"write"}}`,
		`{"permissions":{"issues":"read"}}`,
	} {
		got := f.do(t, http.MethodPost, "/app/installations/1/access_tokens", body, "Authorization", "Bearer "+f.jwt(t))
		wantStatus(t, "a mint asking "+body, got, http.StatusUnprocessableEntity)
	}

	var found bool
	for _, token := range f.s.Minted() {
		if token.Value == narrowed.Token {
			found = true
			if token.Installation != 1 || !slices.Equal(token.Repositories, []string{"acme/widgets"}) || !maps.Equal(token.Permissions, narrowed.Permissions) || !token.Expires.Equal(narrowed.ExpiresAt) {
				t.Fatalf("Minted names the narrowed token as %+v, want installation 1, acme/widgets, %v, expiring %s", token, narrowed.Permissions, narrowed.ExpiresAt)
			}
		}
	}
	if !found {
		t.Fatal("Minted does not name the narrowed token")
	}
}

func TestALogIsARedirectToABlob(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	redirect := f.get(t, "/repos/acme/widgets/actions/jobs/7/logs", "Authorization", "Bearer "+token)
	wantStatus(t, "the log read", redirect, http.StatusFound)
	if call := lastCall(t, f.s); !call.Charged {
		t.Fatalf("the log read's 302 was not charged: %+v", call)
	}
	location := redirect.header.Get("Location")
	if !strings.HasPrefix(location, f.s.URL()+"/") {
		t.Fatalf("the log read's Location is %q, want a blob of the fake under %s", location, f.s.URL())
	}
	blob := f.get(t, location)
	wantStatus(t, "the blob read without Authorization", blob, http.StatusOK)
	if string(blob.body) != "the job's log\n" {
		t.Fatalf("the blob holds %q, want the job's log", blob.body)
	}
	if call := lastCall(t, f.s); call.Charged || call.AuthDigest != "" {
		t.Fatalf("the blob read is recorded as %+v, want uncharged and with no authorization", call)
	}
}

func TestAMintNeedsTheAppsJWT(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := f.clock.Now()
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	installationToken := f.mint(t, 1, `{}`).Token
	path := "/app/installations/1/access_tokens"
	for _, row := range []struct{ what, authorization string }{
		{"no Authorization", ""},
		{"an installation token", "Bearer " + installationToken},
		{"a JWT of another key", "Bearer " + appJWT(t, other, appID, now.Add(-time.Minute), now.Add(9*time.Minute))},
		{"a JWT of another App", "Bearer " + appJWT(t, f.s.AppKey(), "999", now.Add(-time.Minute), now.Add(9*time.Minute))},
		{"an expired JWT", "Bearer " + appJWT(t, f.s.AppKey(), appID, now.Add(-11*time.Minute), now.Add(-time.Minute))},
		{"a JWT living past ten minutes", "Bearer " + appJWT(t, f.s.AppKey(), appID, now.Add(-time.Minute), now.Add(15*time.Minute))},
		{"a JWT issued in the future", "Bearer " + appJWT(t, f.s.AppKey(), appID, now.Add(5*time.Minute), now.Add(9*time.Minute))},
	} {
		headers := []string{}
		if row.authorization != "" {
			headers = append(headers, "Authorization", row.authorization)
		}
		got := f.do(t, http.MethodPost, path, `{}`, headers...)
		wantStatus(t, "a mint with "+row.what, got, http.StatusUnauthorized)
	}

	numeric := f.do(t, http.MethodPost, path, `{}`, "Authorization", "Bearer "+appJWT(t, f.s.AppKey(), 4242, now.Add(-time.Minute), now.Add(9*time.Minute)))
	wantStatus(t, "a mint whose JWT names the App by number", numeric, http.StatusCreated)
	m := f.mint(t, 1, `{}`)
	if want := now.Add(time.Hour); !m.ExpiresAt.Equal(want) {
		t.Fatalf("the token expires at %s, want an hour on, %s", m.ExpiresAt, want)
	}
	listing := f.get(t, "/app/installations", "Authorization", "Bearer "+f.jwt(t))
	wantStatus(t, "the installations listing", listing, http.StatusOK)
	var installations []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(listing.body, &installations); err != nil {
		t.Fatalf("the listing %s: %v", listing.body, err)
	}
	if len(installations) != 1 || installations[0].ID != 1 || installations[0].Account.Login != "acme" || installations[0].Permissions["contents"] != "read" {
		t.Fatalf("the listing is %s, want installation 1 of acme holding contents read", listing.body)
	}
	wantStatus(t, "the listing with an installation token", f.get(t, "/app/installations", "Authorization", "Bearer "+installationToken), http.StatusUnauthorized)
	if got := f.s.Charged(); got != 0 {
		t.Fatalf("the fake charged %d calls, want none: an App's own calls are paid by its JWT", got)
	}
}

func TestABodyChangeChangesTheETag(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	path := "/repos/acme/widgets/pulls"
	f.s.SetBody(http.MethodGet, path, http.StatusOK, nil, []byte(`[{"number":1}]`))
	first := f.get(t, path, "Authorization", "Bearer "+token)
	wantStatus(t, "the first read", first, http.StatusOK)
	etag := first.header.Get("ETag")
	wantStatus(t, "the read with its ETag", f.get(t, path, "Authorization", "Bearer "+token, "If-None-Match", etag), http.StatusNotModified)

	f.s.SetBody(http.MethodGet, path, http.StatusOK, nil, []byte(`[{"number":1},{"number":2}]`))
	changed := f.get(t, path, "Authorization", "Bearer "+token, "If-None-Match", etag)
	wantStatus(t, "the read with the old ETag after the body changed", changed, http.StatusOK)
	if string(changed.body) != `[{"number":1},{"number":2}]` {
		t.Fatalf("the read after the change answered %s, want the new body", changed.body)
	}
	if got := changed.header.Get("ETag"); got == etag || got == "" {
		t.Fatalf("the ETag after the change is %q, want a new one, not %q", got, etag)
	}
}

func TestAnUnknownRouteIsAChargedNotFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	for _, path := range []string{"/repos/acme/widgets/no-such-route", "/no/such/route", "/repos/acme/missing"} {
		got := f.get(t, path, "Authorization", "Bearer "+token)
		wantStatus(t, path, got, http.StatusNotFound)
		if call := lastCall(t, f.s); !call.Charged || call.Resource != "core" {
			t.Fatalf("%s is recorded as %+v, want a charged call on core", path, call)
		}
		if got.header.Get("X-RateLimit-Remaining") == "" {
			t.Fatalf("%s: the 404 carries no X-RateLimit-Remaining", path)
		}
	}
}

func TestAnExpiredTokenIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	f.clock.Advance(61 * time.Minute)
	got := f.get(t, "/repos/acme/widgets", "Authorization", "Bearer "+token)
	wantStatus(t, "a read with a token past its hour", got, http.StatusUnauthorized)
	if call := lastCall(t, f.s); call.Charged {
		t.Fatalf("the refused read was charged: %+v", call)
	}
	wantStatus(t, "a read with a token of no mint", f.get(t, "/repos/acme/widgets", "Authorization", "Bearer ghs_unknown"), http.StatusUnauthorized)
}

func TestASecondaryLimitIsRelayedWithRetryAfter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	f.s.Hold(30 * time.Second)
	held := f.get(t, "/repos/acme/widgets", "Authorization", "Bearer "+token)
	wantStatus(t, "a read under a secondary limit", held, http.StatusForbidden)
	if got := held.header.Get("Retry-After"); got != "30" {
		t.Fatalf("the secondary limit's Retry-After is %q, want 30", got)
	}
	f.clock.Advance(31 * time.Second)
	wantStatus(t, "a read once the secondary limit passed", f.get(t, "/repos/acme/widgets", "Authorization", "Bearer "+token), http.StatusOK)
}

func TestAnExhaustedCounterRefusesUntilItsReset(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.mint(t, 1, `{}`).Token
	compare := "/repos/acme/widgets/compare/" + base + "..." + head
	first := f.get(t, compare, "Authorization", "Bearer "+token)
	wantStatus(t, "the first compare", first, http.StatusOK)
	reset, err := strconv.ParseInt(first.header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Exhaust(githubfake.CounterA)
	refused := f.get(t, compare, "Authorization", "Bearer "+token)
	wantStatus(t, "a compare on the exhausted counter", refused, http.StatusForbidden)
	if got := refused.header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Fatalf("the refusal's X-RateLimit-Remaining is %q, want 0", got)
	}
	wantStatus(t, "an Actions read on the other counter", f.get(t, "/repos/acme/widgets/actions/jobs/7", "Authorization", "Bearer "+token), http.StatusOK)
	f.clock.Advance(time.Unix(reset, 0).Sub(f.clock.Now()) + time.Second)
	wantStatus(t, "a compare past the counter's reset", f.get(t, compare, "Authorization", "Bearer "+token), http.StatusOK)
}
