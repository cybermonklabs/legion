// Package githubfake is a stand-in for GitHub's REST API that behaves as the measured one in the
// ways a cache in front of GitHub depends on, so that a test of the gateway, its stores and the
// airlock in front of it can show what GitHub would have charged.
//
// What it copies from measurements of GitHub:
//
//   - An ETag is a digest of the answer's body, the request's exact Authorization text and its
//     canonical Accept, so a validator answers 304 only to the token, and the scheme word, that got
//     it; another token of the same installation, or the same token under "token" in place of
//     "Bearer", gets a charged 200 with an ETag of its own.
//   - An answer in the media type application/vnd.github.sha has the SHA itself as its ETag, so
//     its validator answers 304 to every token.
//   - A 304 moves no counter and carries no X-Accepted-GitHub-Permissions; every other answer to
//     an installation token carries X-RateLimit-Limit, -Remaining, -Used, -Reset and -Resource
//     (core), and every 200 and 302 carries the route's accepted permissions.
//   - Each installation has two core counters of 15,000 an hour with resets of their own: a
//     compare, a pull request read and a commit read move counter A, every other read counter B.
//   - An installation token is minted only on the App's JWT (RS256, verified against AppKey); a
//     token asked for named repositories and permissions holds those alone, and metadata read,
//     which GitHub grants every token; it lasts an hour. A private repository the token does not
//     reach answers 404, as GitHub hides it; a public one answers every token.
//   - A job's log answers 302 to a blob the fake serves with no Authorization.
//   - An unknown route answers 404, charged.
//
// A route a test needs beyond the built-in ones is a body of its own (SetBody), or a handler of its
// own (Handle), which takes precedence over everything else and is charged nothing.
//
// Each request is recorded (Calls) before its answer is written, so a test that has read an answer
// reads its record too.
package githubfake

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Option sets up a fake at its start.
type Option func(*config)

type config struct {
	appID string
	key   *rsa.PrivateKey
}

// WithAppID names the App whose JWTs the fake takes: the JWT's iss, as a string or a number.
// Without it the App is "1".
func WithAppID(id string) Option { return func(c *config) { c.appID = id } }

// WithAppKey makes key the App's key, for a test that needs a key of its own. Without it every
// fake of the process shares one key, made once, since a key of its own costs each start a key
// generation.
func WithAppKey(key *rsa.PrivateKey) Option { return func(c *config) { c.key = key } }

var shared struct {
	once sync.Once
	key  *rsa.PrivateKey
	err  error
}

func sharedKey() (*rsa.PrivateKey, error) {
	shared.once.Do(func() { shared.key, shared.err = rsa.GenerateKey(rand.Reader, 2048) })
	return shared.key, shared.err
}

// Call is one request the fake received: its method, escaped path, raw query and Accept as sent;
// the hex SHA-256 of its exact Authorization text ("" without one); the status it answered;
// whether the answer moved a counter (Charged); and the counter the answer named in its
// X-RateLimit headers, by resource and reset ("" and 0 where it named none).
type Call struct {
	Method, Path, RawQuery, Accept string
	AuthDigest                     string
	Status                         int
	Charged                        bool
	Resource                       string
	Reset                          int64
}

// Token is an installation token the fake minted: its value, its installation, the repositories it
// reaches as lowercase "owner/name" (nil: every repository its installation reaches), the
// permissions it holds and its expiry.
type Token struct {
	Value        string
	Installation int64
	Repositories []string
	Permissions  map[string]string
	Expires      time.Time
}

type installation struct {
	id           int64
	account      string
	permissions  map[string]string
	repositories []string // lowercase "owner/name"; nil: every repository of account
}

type repository struct {
	owner, name string
	id          int64
	private     bool
}

func (r *repository) key() string { return strings.ToLower(r.owner + "/" + r.name) }

type job struct {
	id     int64
	status string
	blob   string
}

type body struct {
	status int
	header http.Header
	body   []byte
}

// Server is a running fake.
type Server struct {
	appID string
	key   *rsa.PrivateKey
	extra *http.ServeMux
	url   string
	http  *http.Server
	done  chan struct{}
	close sync.Once

	mu            sync.Mutex
	now           func() time.Time
	installations map[int64]*installation
	repositories  map[string]*repository // by lowercase "owner/name"
	compares      map[string][]byte      // by "base...head"
	jobs          map[string]*job        // by lowercase "owner/name" and id
	blobs         map[string][]byte
	bodies        map[string]*body // by bodyKey
	tokens        map[string]*Token
	minted        []Token
	windows       map[int64]*[2]window
	holdUntil     time.Time
	calls         []Call
}

// Start serves a fake on a loopback port for t, closed when t ends.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	s, err := Serve("127.0.0.1:0", opts...)
	if err != nil {
		t.Fatalf("githubfake: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

// Serve serves a fake on addr until Close.
func Serve(addr string, opts ...Option) (*Server, error) {
	cfg := config{appID: "1"}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.key == nil {
		key, err := sharedKey()
		if err != nil {
			return nil, err
		}
		cfg.key = key
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{
		appID:         cfg.appID,
		key:           cfg.key,
		extra:         http.NewServeMux(),
		url:           "http://" + listener.Addr().String(),
		done:          make(chan struct{}),
		now:           time.Now,
		installations: map[int64]*installation{},
		repositories:  map[string]*repository{},
		compares:      map[string][]byte{},
		jobs:          map[string]*job{},
		blobs:         map[string][]byte{},
		bodies:        map[string]*body{},
		tokens:        map[string]*Token{},
		windows:       map[int64]*[2]window{},
	}
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: time.Minute}
	go func() {
		defer close(s.done)
		_ = s.http.Serve(listener)
	}()
	return s, nil
}

// URL is the fake's base address, http://<host>:<port>, which stands for https://api.github.com.
func (s *Server) URL() string { return s.url }

// Close stops the fake and waits for it to stop serving. Its handlers fail no test, so a request
// whose connection the close cuts fails only at its client.
func (s *Server) Close() {
	s.close.Do(func() {
		_ = s.http.Close()
		<-s.done
	})
}

// Handle serves pattern (net/http's ServeMux pattern syntax) with h, ahead of every route of the
// fake's own. Its requests are recorded, with the status h answered, and charged nothing.
func (s *Server) Handle(pattern string, h http.HandlerFunc) { s.extra.HandleFunc(pattern, h) }

// Calls is every request the fake received since its start or the last ResetCalls, in order.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Charged counts the Calls that moved a counter.
func (s *Server) Charged() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.Charged {
			n++
		}
	}
	return n
}

// ResetCalls forgets every recorded call; the counters keep what they counted.
func (s *Server) ResetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

// AppKey is the App's private key, whose public half verifies the JWTs the fake takes.
func (s *Server) AppKey() *rsa.PrivateKey { return s.key }

// Now makes now the fake's clock: tokens expire, counters reset and holds pass by it.
func (s *Server) Now(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// SetInstallation makes installation id of account, holding permissions (and metadata read, which
// every installation holds) on repositories, each a name of account or "account/name"; no
// repository means every repository of account.
func (s *Server) SetInstallation(id int64, account string, permissions map[string]string, repositories ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := maps.Clone(permissions)
	if held == nil {
		held = map[string]string{}
	}
	if _, ok := held["metadata"]; !ok {
		held["metadata"] = "read"
	}
	in := &installation{id: id, account: account, permissions: held}
	for _, name := range repositories {
		in.repositories = append(in.repositories, fullName(account, name))
	}
	slices.Sort(in.repositories)
	s.installations[id] = in
}

// SetRepository makes owner/name a repository of id, private or public.
func (s *Server) SetRepository(owner, name string, id int64, private bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &repository{owner: owner, name: name, id: id, private: private}
	s.repositories[r.key()] = r
}

// SetBody makes method on path answer status with header and body, in every repository path's
// spelling: a path of /repos/{owner}/{repo}/... answers under /repositories/{id}/... too, and
// needs that repository set and reached by the token, as GitHub's routes do. A path with a query
// answers that raw query alone; one without, every query its own does not. A changed body has a
// changed ETag. The answer moves the counter of its route; its X-Accepted-GitHub-Permissions is the
// route's unless header sets one, and a header that sets it to "" makes an answer that names none.
func (s *Server) SetBody(method, path string, status int, header http.Header, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	route, query, _ := strings.Cut(path, "?")
	canonical := http.Header{}
	for name, values := range header {
		key := http.CanonicalHeaderKey(name)
		canonical[key] = append(canonical[key], values...)
	}
	s.bodies[bodyKey(method, normalizePath(route), query)] = &body{status: status, header: canonical, body: bytes.Clone(b)}
}

// SetCommitCompare makes a compare of base and head, in any repository the token reaches, answer
// body: GET /repos/{owner}/{repo}/compare/{base}...{head} and the two-dot form.
func (s *Server) SetCommitCompare(base, head string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compares[strings.ToLower(base+"..."+head)] = bytes.Clone(b)
}

// Minted is every installation token the fake minted, in order.
func (s *Server) Minted() []Token {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Token, len(s.minted))
	for i, t := range s.minted {
		t.Repositories = slices.Clone(t.Repositories)
		t.Permissions = maps.Clone(t.Permissions)
		out[i] = t
	}
	return out
}

func fullName(account, name string) string {
	if strings.Contains(name, "/") {
		return strings.ToLower(name)
	}
	return strings.ToLower(account + "/" + name)
}

func bodyKey(method, path, query string) string {
	return method + " " + path + "?" + query
}

// normalizePath lowercases the owner and the name of a /repos/{owner}/{repo} path, which GitHub
// reads in any case.
func normalizePath(path string) string {
	segments := strings.Split(path, "/")
	if len(segments) >= 4 && segments[0] == "" && segments[1] == "repos" {
		segments[2] = strings.ToLower(segments[2])
		segments[3] = strings.ToLower(segments[3])
	}
	return strings.Join(segments, "/")
}

// reply is an answer the fake has decided on, which ServeHTTP records before it writes it.
type reply struct {
	status int
	header http.Header
	body   []byte
}

func jsonReply(status int, v any) reply {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return reply{status: status, header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}, body: b}
}

const docs = "https://docs.github.com/rest"

func message(status int, text string) reply {
	return jsonReply(status, map[string]string{"message": text, "documentation_url": docs})
}

func notFound() reply { return message(http.StatusNotFound, "Not Found") }

// ServeHTTP answers one request and records it before the answer is written.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := Call{
		Method:     r.Method,
		Path:       r.URL.EscapedPath(),
		RawQuery:   r.URL.RawQuery,
		Accept:     r.Header.Get("Accept"),
		AuthDigest: authDigest(r.Header.Get("Authorization")),
	}
	var rep reply
	if h, pattern := s.extra.Handler(r); pattern != "" {
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, r)
		rep = reply{status: recorder.Code, header: recorder.Header(), body: recorder.Body.Bytes()}
	} else {
		rep = s.serve(r, &call)
	}
	call.Status = rep.status
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()

	for k, v := range rep.header {
		w.Header()[k] = v
	}
	if rep.status != http.StatusNotModified {
		w.Header().Set("Content-Length", strconv.Itoa(len(rep.body)))
	}
	w.WriteHeader(rep.status)
	if r.Method != http.MethodHead && rep.status != http.StatusNotModified {
		_, _ = w.Write(rep.body)
	}
}

func authDigest(authorization string) string {
	if authorization == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(authorization))
	return hex.EncodeToString(sum[:])
}

// segments splits an escaped path into its unescaped segments, refusing an empty one or one that
// does not unescape.
func segments(escaped string) ([]string, bool) {
	if !strings.HasPrefix(escaped, "/") {
		return nil, false
	}
	parts := strings.Split(escaped[1:], "/")
	for i, p := range parts {
		unescaped, err := url.PathUnescape(p)
		if err != nil || unescaped == "" {
			return nil, false
		}
		parts[i] = unescaped
	}
	return parts, true
}

func (s *Server) serve(r *http.Request, call *Call) reply {
	segs, ok := segments(r.URL.EscapedPath())
	if !ok {
		return notFound()
	}
	switch segs[0] {
	case "blobs":
		return s.blob(r, segs)
	case "app":
		return s.app(r, segs)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	token, ok := s.installationToken(r.Header.Get("Authorization"), now)
	if !ok {
		return message(http.StatusUnauthorized, "Bad credentials")
	}
	free := len(segs) == 1 && segs[0] == "rate_limit"
	counter := counterOf(segs)
	win := s.window(token.Installation, counter, now)
	stamp := func(rep reply) reply {
		win.stamp(rep.header)
		call.Resource, call.Reset = "core", win.reset
		return rep
	}

	if now.Before(s.holdUntil) {
		rep := message(http.StatusForbidden, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")
		rep.header.Set("Retry-After", strconv.FormatInt(int64((s.holdUntil.Sub(now)+time.Second-1)/time.Second), 10))
		return stamp(rep)
	}
	if !free && win.used >= limit {
		return stamp(message(http.StatusForbidden, "API rate limit exceeded for installation ID "+strconv.FormatInt(token.Installation, 10)+"."))
	}

	rep, accepted := s.resolve(r, segs, token)
	if accepted != "" {
		if !satisfies(token.Permissions, accepted) {
			rep = message(http.StatusForbidden, "Resource not accessible by integration")
		}
		rep.header.Set("X-Accepted-GitHub-Permissions", accepted)
	}
	if rep.status == http.StatusOK {
		rep = withValidator(rep, r)
		if rep.status == http.StatusNotModified {
			rep.header.Del("X-Accepted-GitHub-Permissions")
			return stamp(rep)
		}
	}
	if !free {
		win.used++
		call.Charged = true
	}
	return stamp(rep)
}

// repositoryOf reads the repository a /repos/{owner}/{repo}/... or /repositories/{id}/... path
// names and the segments after it; repo is false for a path of neither shape, and r is nil for a
// repository the fake does not hold.
func (s *Server) repositoryOf(segs []string) (r *repository, rest []string, repo bool) {
	switch {
	case len(segs) >= 3 && segs[0] == "repos":
		return s.repositories[strings.ToLower(segs[1]+"/"+segs[2])], segs[3:], true
	case len(segs) >= 2 && segs[0] == "repositories":
		id, err := strconv.ParseInt(segs[1], 10, 64)
		if err != nil {
			return nil, segs[2:], true
		}
		for _, candidate := range s.repositories {
			if candidate.id == id {
				return candidate, segs[2:], true
			}
		}
		return nil, segs[2:], true
	}
	return nil, nil, false
}

// resolve decides the answer to an installation token's request, and the permissions its route
// accepts ("" for an answer that names none). The caller holds s.mu.
func (s *Server) resolve(r *http.Request, segs []string, token *Token) (reply, string) {
	repo, rest, isRepo := s.repositoryOf(segs)
	path := "/" + strings.Join(segs, "/")
	if isRepo {
		if repo == nil || !s.reaches(token, repo) {
			return notFound(), ""
		}
		path = "/repos/" + repo.key()
		if len(rest) > 0 {
			path += "/" + strings.Join(rest, "/")
		}
	}
	if b, ok := s.body(r.Method, path, r.URL.RawQuery); ok {
		rep := reply{status: b.status, header: b.header.Clone(), body: bytes.Clone(b.body)}
		if rep.header.Get("Content-Type") == "" {
			rep.header.Set("Content-Type", "application/json; charset=utf-8")
		}
		accepted := defaultAccepted(segs, isRepo, rest)
		if values, set := rep.header[http.CanonicalHeaderKey("X-Accepted-GitHub-Permissions")]; set {
			accepted = strings.Join(values, ", ")
			rep.header.Del("X-Accepted-GitHub-Permissions")
		}
		return rep, accepted
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return notFound(), ""
	}
	switch {
	case !isRepo && path == "/rate_limit":
		return s.rateLimit(token), "allows_permissionless_access=true"
	case isRepo && len(rest) == 0:
		return jsonReply(http.StatusOK, repoJSON(repo)), "metadata=read"
	case isRepo && len(rest) == 2 && rest[0] == "compare":
		b, ok := s.compares[compareKey(rest[1])]
		if !ok {
			return notFound(), ""
		}
		return reply{status: http.StatusOK, header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}, body: bytes.Clone(b)}, "contents=read"
	case isRepo && len(rest) >= 3 && rest[0] == "actions" && rest[1] == "jobs":
		return s.actionsJob(repo, rest[2:])
	}
	return notFound(), ""
}

// body is the SetBody answer for method on path and query: the query's own, else the path's, and
// for HEAD the GET answer where none was set for HEAD. The caller holds s.mu.
func (s *Server) body(method, path, query string) (*body, bool) {
	methods := []string{method}
	if method == http.MethodHead {
		methods = append(methods, http.MethodGet)
	}
	for _, m := range methods {
		if query != "" {
			if b, ok := s.bodies[bodyKey(m, path, query)]; ok {
				return b, true
			}
		}
		if b, ok := s.bodies[bodyKey(m, path, "")]; ok {
			return b, true
		}
	}
	return nil, false
}

// compareKey reads a compare's {base}...{head} or {base}..{head}.
func compareKey(basehead string) string {
	if base, head, ok := strings.Cut(basehead, "..."); ok {
		return strings.ToLower(base + "..." + head)
	}
	if base, head, ok := strings.Cut(basehead, ".."); ok {
		return strings.ToLower(base + "..." + head)
	}
	return ""
}

// defaultAccepted is the X-Accepted-GitHub-Permissions GitHub names for a route, by the part of the
// API it reads.
func defaultAccepted(segs []string, isRepo bool, rest []string) string {
	if !isRepo {
		if len(segs) == 1 && segs[0] == "rate_limit" {
			return "allows_permissionless_access=true"
		}
		return "metadata=read"
	}
	if len(rest) == 0 {
		return "metadata=read"
	}
	switch rest[0] {
	case "pulls":
		return "pull_requests=read"
	case "issues":
		return "issues=read"
	case "actions":
		return "actions=read"
	case "check-runs", "check-suites":
		return "checks=read"
	case "statuses":
		return "statuses=read"
	case "compare", "commits", "contents", "git", "branches", "tarball", "zipball", "readme":
		return "contents=read"
	}
	return "metadata=read"
}

// reaches reports whether token reads repo: every token reads a public repository; a private one
// only a token of its owner's installation that reaches it. The caller holds s.mu.
func (s *Server) reaches(token *Token, repo *repository) bool {
	if !repo.private {
		return true
	}
	in := s.installations[token.Installation]
	if in == nil || !strings.EqualFold(in.account, repo.owner) {
		return false
	}
	if token.Repositories != nil {
		return slices.Contains(token.Repositories, repo.key())
	}
	return in.repositories == nil || slices.Contains(in.repositories, repo.key())
}

func repoJSON(r *repository) map[string]any {
	visibility := "public"
	if r.private {
		visibility = "private"
	}
	return map[string]any{
		"id":             r.id,
		"name":           r.name,
		"full_name":      r.owner + "/" + r.name,
		"private":        r.private,
		"visibility":     visibility,
		"owner":          map[string]any{"login": r.owner},
		"default_branch": "main",
	}
}

// satisfies reports whether held meets accepted, GitHub's X-Accepted-GitHub-Permissions:
// alternatives separated by semicolons, each a conjunction of name=level separated by commas.
func satisfies(held map[string]string, accepted string) bool {
	for _, alternative := range strings.Split(accepted, ";") {
		all := true
		for _, term := range strings.Split(alternative, ",") {
			name, level, _ := strings.Cut(strings.TrimSpace(term), "=")
			if name == "allows_permissionless_access" && level == "true" {
				continue
			}
			if rank(held[name]) == 0 || rank(held[name]) < rank(level) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

func rank(level string) int {
	switch level {
	case "read":
		return 1
	case "write":
		return 2
	case "admin":
		return 3
	}
	return 0
}
