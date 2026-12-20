package stockgit

import (
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// The predicate an issue pod's vws sidecar keys its token on (Legion's vwsTokenKey), and
// workspace-init keys its --virtual provisioning on: a git+https address alone is a git server.
// The repository cache's address, with or without a trailing "/", is none, and neither is an
// https address with a path, with or without .git, nor a git+ address of another transport, each
// of which the cluster's admission of a virtual pod refuses.
func TestIsGitServer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		store string
		git   bool
	}{
		{"https://legion-cache-acme-widgets.legion.svc:8418", false},
		{"https://legion-cache-acme-widgets.legion.svc:8418/", false},
		{"git+https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", true},
		{"git+https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke.git", true},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", false},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke.git", false},
		{"git+http://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", false},
		{"git+ssh://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", false},
		{"", false},
	} {
		if got := IsGitServer(tc.store); got != tc.git {
			t.Errorf("IsGitServer(%q) = %v, want %v", tc.store, got, tc.git)
		}
	}
	if got, want := RepositoryURL("git+https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke"), "https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke"; got != want {
		t.Errorf("RepositoryURL = %q, want %q", got, want)
	}
}

// Env numbers its three pairs after the caller's own, which stay where they were, and counts all
// four. The control is the pairs numbered from zero, which takes the caller's pair's place.
func TestEnvKeepsTheCallersPairs(t *testing.T) {
	t.Parallel()
	caller := []string{"HOME=/home/x", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.askPass", "GIT_CONFIG_VALUE_0="}
	remote := Remote{URL: "https://cache.example/acme/widgets", Token: "ghs_x", CAFile: "/etc/ca.pem"}
	env, err := remote.Env(caller)
	if err != nil {
		t.Fatal(err)
	}
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_x"))
	want := map[string]string{
		"GIT_CONFIG_COUNT":   "4",
		"GIT_CONFIG_KEY_0":   "core.askPass",
		"GIT_CONFIG_VALUE_0": "",
		"GIT_CONFIG_KEY_1":   "http.https://cache.example/acme/widgets.extraHeader",
		"GIT_CONFIG_VALUE_1": header,
		"GIT_CONFIG_KEY_2":   "http.https://cache.example/acme/widgets.followRedirects",
		"GIT_CONFIG_VALUE_2": "false",
		"GIT_CONFIG_KEY_3":   "http.https://cache.example/acme/widgets.sslCAInfo",
		"GIT_CONFIG_VALUE_3": "/etc/ca.pem",
		"HOME":               "/home/x",
	}
	if got := lastValues(env); !maps.Equal(got, want) {
		t.Errorf("Env = %q, want the values %q", env, want)
	}
	if control := lastValues(append(slices.Clone(caller), "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.x.extraHeader", "GIT_CONFIG_VALUE_0=y")); control["GIT_CONFIG_KEY_0"] == "core.askPass" {
		t.Error("the control, pairs numbered from zero, kept the caller's pair: the check cannot fail")
	}
	for _, tc := range []struct {
		name   string
		remote Remote
	}{
		{"an http address", Remote{URL: "http://cache.example/acme/widgets", Token: "t"}},
		{"user information", Remote{URL: "https://x-access-token:secret@cache.example/acme/widgets", Token: "t"}},
		{"no token", Remote{URL: "https://cache.example/acme/widgets"}},
		{"a relative CA file", Remote{URL: "https://cache.example/acme/widgets", Token: "t", CAFile: "ca.pem"}},
	} {
		if _, err := tc.remote.Env(nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("Env of %s = %v, want a refusal that quotes no credential", tc.name, err)
		}
	}
	if _, err := remote.Env([]string{"GIT_CONFIG_COUNT=two"}); err == nil {
		t.Error("Env took a GIT_CONFIG_COUNT that is no count")
	}
}

// A redirect from the cache is refused, so the lease never reaches the host it names: Fetch from a
// cache that redirects every request to another server, a git server trusted by the same CA that
// serves a request with no credential too (open), fails, and that server is never asked. The
// control is the header and CA alone, Env before it refused redirects, with git's default of
// following the first one: the fetch goes on at the other server, which reads the lease on git's
// requests after the first.
func TestARedirectFromTheCacheCarriesNoLease(t *testing.T) {
	t.Parallel()
	target := serveGitCache(t)
	target.open.Store(true)
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.url+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	remote := Remote{URL: redirector.URL + "/acme/widgets", Token: target.token, CAFile: target.caFile}
	dir := target.newRepository(t)
	err := remote.Fetch(t.Context(), dir, target.env, []string{"--no-tags"}, "+refs/heads/main:refs/heads/main")
	if err == nil {
		t.Error("Fetch from a redirecting cache succeeded, want git's refusal of the redirect")
	}
	if got := target.authorizations("acme/widgets"); len(got) != 0 {
		t.Errorf("the redirect's target read %q, want no request (Fetch: %v)", got, err)
	}
	t.Logf("Fetch from the redirecting cache: %v", err)

	followed := append(slices.Clone(target.env), "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http."+remote.URL+".extraHeader", "GIT_CONFIG_VALUE_0=Authorization: "+basic(target.token),
		"GIT_CONFIG_KEY_1=http."+remote.URL+".sslCAInfo", "GIT_CONFIG_VALUE_1="+target.caFile)
	if out, err := gitIn(dir, followed, "fetch", "--no-tags", remote.URL, "+refs/heads/main:refs/heads/followed"); err != nil {
		t.Fatalf("the control, the redirect followed, failed: %v %q", err, out)
	}
	if got := target.authorizations("acme/widgets"); !slices.Contains(got, basic(target.token)) {
		t.Errorf("the control reached the redirect's target with %q, want the lease: the check cannot fail", got)
	}
}

// A fetch from the git cache, which admits the token as Basic auth of x-access-token alone
// (gitCache), brings the repository; the same fetch with the token as a Bearer header, as `vwsd
// checkout` sent it, is refused.
func TestFetchSendsBasicAuthTheCacheAdmits(t *testing.T) {
	t.Parallel()
	cache := serveGitCache(t)
	remote := cache.remote("acme/widgets")
	dir := cache.newRepository(t)
	if err := remote.Fetch(t.Context(), dir, cache.env, []string{"--no-tags"}, "+refs/heads/main:refs/heads/main"); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := cache.authorizations("acme/widgets"); len(got) == 0 || slices.ContainsFunc(got, func(a string) bool { return a != basic(cache.token) }) {
		t.Errorf("the cache read %q, want Basic x-access-token on every request", got)
	}
	bearer := append(slices.Clone(cache.env), "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http."+remote.URL+".extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer "+cache.token,
		"GIT_CONFIG_KEY_1=http."+remote.URL+".sslCAInfo", "GIT_CONFIG_VALUE_1="+cache.caFile)
	out, err := gitIn(dir, bearer, "fetch", "--no-tags", remote.URL, "+refs/heads/main:refs/heads/bearer")
	if err == nil || !strings.Contains(out, "403") {
		t.Errorf("a fetch with the token as Bearer = %v %q, want the cache's 403", err, out)
	}
}

// The credential and the CA are git's for the remote's URL alone: a fetch from another repository
// on the same cache, under the same environment, presents no credential (its TLS trusted by the
// caller's own pair, which Env kept) and, without that pair, does not trust the cache at all. The
// controls set the same two keys for every URL, which reach the other repository.
func TestTheCredentialAndCAAreScopedToTheRemote(t *testing.T) {
	t.Parallel()
	cache := serveGitCache(t)
	widgets, gadgets := cache.remote("acme/widgets"), cache.remote("acme/gadgets")
	trustGadgets := append(slices.Clone(cache.env), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http."+gadgets.URL+".sslCAInfo", "GIT_CONFIG_VALUE_0="+cache.caFile)
	env, err := widgets.Env(trustGadgets)
	if err != nil {
		t.Fatal(err)
	}
	dir := cache.newRepository(t)
	if out, err := gitIn(dir, env, "fetch", "--no-tags", gadgets.URL, "+refs/heads/main:refs/heads/gadgets"); err == nil {
		t.Errorf("a fetch from acme/gadgets under acme/widgets' credential succeeded: %q", out)
	}
	if got := cache.authorizations("acme/gadgets"); len(got) == 0 || slices.ContainsFunc(got, func(a string) bool { return a != "" }) {
		t.Errorf("the cache read %q from acme/gadgets, want requests that carry no credential", got)
	}

	onlyWidgets, err := widgets.Env(cache.env)
	if err != nil {
		t.Fatal(err)
	}
	before := len(cache.authorizations("acme/gadgets"))
	if out, err := gitIn(dir, onlyWidgets, "fetch", "--no-tags", gadgets.URL, "+refs/heads/main:refs/heads/gadgets"); err == nil {
		t.Errorf("a fetch from acme/gadgets trusting acme/widgets' CA alone succeeded: %q", out)
	}
	if after := len(cache.authorizations("acme/gadgets")); after != before {
		t.Errorf("a fetch from acme/gadgets trusting acme/widgets' CA alone reached the cache %d times, want none", after-before)
	}

	unscoped := append(slices.Clone(cache.env), "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0="+"Authorization: "+basic(cache.token),
		"GIT_CONFIG_KEY_1=http.sslCAInfo", "GIT_CONFIG_VALUE_1="+cache.caFile)
	if out, err := gitIn(dir, unscoped, "fetch", "--no-tags", gadgets.URL, "+refs/heads/main:refs/heads/gadgets"); err != nil {
		t.Fatalf("the control, a credential and CA for every URL, failed acme/gadgets: %v %q", err, out)
	}
	if got := cache.authorizations("acme/gadgets"); !slices.Contains(got, basic(cache.token)) {
		t.Errorf("the control reached acme/gadgets with %q, want the credential: the check cannot fail", got)
	}
}

// The token is in no argv and no file: the argv of the git Fetch starts (a git first on the test
// process's PATH, where exec looks git up, that records it) and every file of the repository hold
// neither the token nor its Basic encoding. The controls show both readings find the credential
// where it is put: in a `-c` of git's argv, and in the repository's configuration. It sets the
// process's PATH, so it runs alone.
func TestTheTokenIsInNoArgvAndNoFile(t *testing.T) {
	cache := serveGitCache(t)
	remote := cache.remote("acme/widgets")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, argv := t.TempDir(), filepath.Join(t.TempDir(), "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argv + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	env := cache.env
	dir := cache.newRepository(t)
	leaked := func(text string) bool {
		return strings.Contains(text, cache.token) || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte("x-access-token:"+cache.token)))
	}
	if err := remote.Fetch(t.Context(), dir, env, []string{"--no-tags"}, "+refs/heads/main:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(argv)
	if err != nil || !strings.Contains(string(recorded), "fetch") {
		t.Fatalf("the recording git read %q (%v), want Fetch's argv", recorded, err)
	}
	if leaked(string(recorded)) {
		t.Errorf("the argv of Fetch's git holds the credential: %q", recorded)
	}
	if file := fileHolding(t, dir, leaked); file != "" {
		t.Errorf("%s holds the credential", file)
	}

	if out, err := gitIn(dir, env, "-c", "http."+remote.URL+".extraHeader=Authorization: "+basic(cache.token), "-c", "http."+remote.URL+".sslCAInfo="+cache.caFile, "fetch", "--no-tags", remote.URL, "main"); err != nil {
		t.Fatalf("the argv control's fetch: %v %q", err, out)
	}
	if recorded, _ := os.ReadFile(argv); !leaked(string(recorded)) {
		t.Error("the control, the credential in a -c of git's argv, is not in the recorded argv: the check cannot fail")
	}
	if out, err := gitIn(dir, cache.env, "config", "http."+remote.URL+".extraHeader", "Authorization: "+basic(cache.token)); err != nil {
		t.Fatalf("the file control's config: %v %q", err, out)
	}
	if fileHolding(t, dir, leaked) == "" {
		t.Error("the control, the credential in the repository's configuration, is in no file: the check cannot fail")
	}
}

// gitCache is the git cache as its design admits readers: a real git http-backend over TLS, under
// a certificate caFile trusts, serving acme/widgets and acme/gadgets, which hold one commit on
// main. A request with no Authorization gets 401 and WWW-Authenticate: Basic, unless the cache is
// open (open), as a host a redirect names may be; one with Basic auth of x-access-token and token
// is served; every other, a Bearer token among them, gets 403. It records each request's
// Authorization by repository.
type gitCache struct {
	url, caFile, token string
	// env is the environment every git of a test runs in: no system or global configuration, a
	// home of its own, and no prompt.
	env  []string
	open atomic.Bool

	mu   sync.Mutex
	seen map[string][]string
}

func serveGitCache(t *testing.T) *gitCache {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the git cache runs a real git http-backend: %v", err)
	}
	root, home := t.TempDir(), t.TempDir()
	c := &gitCache{token: "ghs_cachereader", seen: map[string][]string{},
		env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"}}
	seed := filepath.Join(t.TempDir(), "seed")
	for _, args := range [][]string{{"init", "-q", "-b", "main", seed}, {"-C", seed, "commit", "-q", "--allow-empty", "-m", "seed"}} {
		if out, err := gitIn(root, c.env, args...); err != nil {
			t.Fatalf("git %q: %v %s", args, err, out)
		}
	}
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		bare := filepath.Join(root, filepath.FromSlash(repo))
		for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", bare}, {"-C", seed, "push", "-q", bare, "main"}} {
			if out, err := gitIn(root, c.env, args...); err != nil {
				t.Fatalf("git %q: %v %s", args, err, out)
			}
		}
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + home}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segments := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
		repo := strings.Join(segments[:min(2, len(segments))], "/")
		header := r.Header.Get("Authorization")
		c.mu.Lock()
		c.seen[repo] = append(c.seen[repo], header)
		c.mu.Unlock()
		user, password, ok := r.BasicAuth()
		switch {
		case header == "" && c.open.Load():
			backend.ServeHTTP(w, r)
		case header == "":
			w.Header().Set("WWW-Authenticate", `Basic realm="git-cache"`)
			http.Error(w, "a credential is required", http.StatusUnauthorized)
		case !ok || user != "x-access-token" || password != c.token:
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			backend.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	c.url = server.URL
	c.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(c.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return c
}

// remote is repo on the cache, read with the cache's token and trusting its CA.
func (c *gitCache) remote(repo string) Remote {
	return Remote{URL: c.url + "/" + repo, Token: c.token, CAFile: c.caFile}
}

func (c *gitCache) authorizations(repo string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen[repo])
}

// newRepository is an empty repository of the test's own to fetch into.
func (c *gitCache) newRepository(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if out, err := gitIn(filepath.Dir(dir), c.env, "init", "-q", dir); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return dir
}

func basic(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

// gitIn runs git args in dir under env and answers its combined output.
func gitIn(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// fileHolding is the first file under dir whose contents leaked reports, "" for none. A file gone
// before the walk reads it is passed over: a fetch starts git's auto-maintenance in the
// background, whose lock files come and go under objects/ while the walk runs.
func fileHolding(t *testing.T, dir string, leaked func(string) bool) string {
	t.Helper()
	found := ""
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() || found != "" {
			return err
		}
		body, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && leaked(string(body)) {
			found = path
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// lastValues is env's value of each name, the last entry winning, as os/exec takes it.
func lastValues(env []string) map[string]string {
	values := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	return values
}
