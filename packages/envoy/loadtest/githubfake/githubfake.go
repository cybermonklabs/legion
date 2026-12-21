// Package githubfake is the load test's GitHub: a program a load Job runs beside the Dispatch
// server it measures, whose DISPATCH_GITHUB_API_BASE names it. It answers each REST path and each
// GraphQL query the server sends (routes, graphQL), after the time a real read of the same
// endpoint class took (the latency sample, github-latency.json), and counts each request
// by endpoint class and token class, and each installation's charged calls by counter and hour.
// The load test's judge reads those counts at CountsPath.
//
// It answers the X-RateLimit-* headers the server's counter (githubrate.Counter) reads, with the
// limits of production's installation, to each token that spends a budget of its own: an
// installation token it minted, on that installation's counters, and a user access token, on its
// user's. So the server's own counts and the fake's agree. A path
// no route names, and a GraphQL query of a field the fake does not hold, is answered 501 and
// counted unhandled, so a call the fake misses shows in a run as a count rather than as nothing.
//
// It stands in for GitHub's cost and time, not for its facts: each answer is the shape the server
// decodes, built from the request alone. The heads are the exception that matters to the reads
// the load measures: a pull request is open at the head the copy's heads list for it, or at
// HeadSHA for one they do not list, and closed where the copy holds it closed; a repository's open
// pull requests are the copy's open heads (Options.Heads), and a search of its merged pull requests
// finds the copy's merged heads (mergedSearch); a merge the fake is told of (MergesPath) closes its
// pull request as merged by its author, moves the default branch to its merge commit
// (MergeCommitSHA), and is found by that search; a comparison of two commits answers from where the
// heads put them (compare); a head's check runs, and so its GraphQL rollup, are drawn from the
// sample's check-run counts with the head's sha as the seed (Sample.CheckRunCount), as the copy's
// seed of heads draws them; and a pull request's reviews are drawn from its head's sha
// (ReviewCount).
//
// It shares no code with internal/githubtest, whose server lives and closes with one test.
package githubfake

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CountsPath is where the fake answers its counts (Counts) as JSON, and MergesPath where it is told
// of a merge (Merge). GitHub has neither path, so no request of the server's reaches them.
const (
	CountsPath = "/_githubfake/counts"
	MergesPath = "/_githubfake/merges"
)

// The token classes a request is counted under, one for each credential kind githubrate's
// counter names a call's token (its native receipts' credential): a token the fake minted, an
// installation's; a bearer with two dots, the App's JSON Web Token, whose signature the fake does
// not check; a user access token, by the prefix GitHub gives a user's token (userTokenPrefixes);
// any other bearer; and no bearer.
const (
	TokenInstallation = "installation"
	TokenAppJWT       = "app_jwt"
	TokenUser         = "user"
	TokenUnknown      = "unknown"
	TokenNone         = "none"
)

// userTokenPrefixes begin each token GitHub gives a person: a GitHub App's user access token
// (ghu_), the one a GitHub account link holds, an OAuth App's (gho_) and a personal access token
// (ghp_, github_pat_). Each spends its user's budget, never an installation's.
var userTokenPrefixes = []string{"ghu_", "gho_", "ghp_", "github_pat_"}

// The limits of each installation's counters in an hour: those of production's installation, as
// its github_rate_reading line names them (core_limit, graphql_limit). A user's counters run to
// the same limits: no reading of production's names a user's.
const (
	CoreLimit    = 15000
	GraphQLLimit = 12500
)

// The counters GitHub's X-RateLimit-Resource names, as githubrate reads them.
const (
	core    = "core"
	graphql = "graphql"
)

// window is how long each installation's counters run before they reset: GitHub's hour.
const window = time.Hour

// Latency is how long the fake waits before it answers.
type Latency string

const (
	// LatencySample waits as long as a read of the request's endpoint class took in the sample.
	LatencySample Latency = "sample"
	// LatencyNone answers at once, which leaves the costs that are not GitHub's.
	LatencyNone Latency = "0"
)

// Options is what a fake serves.
type Options struct {
	// Repositories are the copy's repositories, owner/name: the fake serves one installation for
	// each owner they name.
	Repositories []string
	Latency      Latency
	// Sample is the latency sample; nil is the capture the package holds (DefaultSample).
	Sample *Sample
	// Log takes a line for each unhandled request; nil discards them.
	Log io.Writer
	// Heads are the copy's open, closed and merged pull request heads, as the copy's database
	// holds them (ReadHeads): the fake lists each open one among its repository's open pull
	// requests, answers each closed one closed, finds each merged one in a search of its
	// repository's merged pull requests, and answers each at its sha.
	Heads []Head
}

// Head is one pull request head of the copy: its repository (owner/name), its number, its head
// commit and its state (open, closed or merged), as pull_request_heads holds them.
type Head struct {
	Repository string `json:"repo"`
	Number     int    `json:"number"`
	SHA        string `json:"sha"`
	State      string `json:"state"`
}

// Fake is the load test's GitHub. It is safe for concurrent use.
type Fake struct {
	log           io.Writer
	started       time.Time
	installations []*installation
	byOwner       map[string]*installation
	byID          map[int64]*installation
	// delays are the sample's times by endpoint class, nil when the fake answers at once.
	delays    map[string][]time.Duration
	checkRuns []int
	// types are the schema's types by name (graphQLTypes), found once.
	typesOnce sync.Once
	types     map[string]*graphQLObject
	// heads is what the fake knows of each repository's pull requests, by the repository's
	// lower-cased name (repositoryHeads). headsMu guards it, since a merge the fake is told of
	// changes it while reads read it.
	headsMu sync.RWMutex
	heads   map[string]*repositoryHeads

	mu        sync.Mutex
	draws     *rand.Rand
	tokens    map[string]*installation
	requests  map[string]map[string]int
	unhandled int
	created   int64
	// users are the counters of each user a user access token acts for, by the user's login.
	users map[string]budgets
	// tokenApps is the App that minted each installation token, by the token: its JWT's issuer.
	// apps counts each answered request by the App it is made as.
	tokenApps map[string]string
	apps      map[string]int
}

// budgets are one holder's counters by the resource GitHub names: an installation's, or a user's.
type budgets map[string]*budget

func newBudgets() budgets {
	return budgets{core: {limit: CoreLimit}, graphql: {limit: GraphQLLimit}}
}

// installation is one installation the fake serves: an owner's, labelled inst-<n> in the counts.
type installation struct {
	id           int64
	label        string
	owner        string
	repositories []string
	budgets      budgets
}

// budget is one counter of one installation or user: its limit, every call charged to it since
// the fake started, and the calls of each hour that held one.
type budget struct {
	limit   int
	charged int
	windows []Window
}

// drawSeed is the fixed seed of the delay draws, so two runs of one sample draw the same delays.
const drawSeed = 1

// New makes a fake of options. A sample it waits by must hold a repository read, the read every
// endpoint class with no sample of its own waits as.
func New(options Options) (*Fake, error) {
	sample := options.Sample
	if sample == nil {
		var err error
		if sample, err = DefaultSample(); err != nil {
			return nil, err
		}
	}
	if options.Latency != LatencySample && options.Latency != LatencyNone {
		return nil, fmt.Errorf("githubfake: latency %q is neither %q nor %q", options.Latency, LatencySample, LatencyNone)
	}
	fake := &Fake{
		log:       options.Log,
		started:   time.Now().Truncate(time.Second),
		byOwner:   map[string]*installation{},
		byID:      map[int64]*installation{},
		checkRuns: sample.checkRunCounts(),
		heads:     map[string]*repositoryHeads{},
		draws:     rand.New(rand.NewPCG(drawSeed, drawSeed)),
		tokens:    map[string]*installation{},
		requests:  map[string]map[string]int{},
		users:     map[string]budgets{},
		tokenApps: map[string]string{},
		apps:      map[string]int{},
	}
	fake.seedHeads(options.Heads)
	if fake.log == nil {
		fake.log = io.Discard
	}
	if options.Latency == LatencySample {
		fake.delays = sample.delays()
		if len(fake.delays[repositoryClass]) == 0 {
			return nil, errors.New("githubfake: the sample holds no repository read, which each endpoint class without a sample of its own waits as")
		}
	}
	owners := map[string][]string{}
	for _, repository := range options.Repositories {
		owner, err := ownerOf(repository)
		if err != nil {
			return nil, err
		}
		owners[strings.ToLower(owner)] = append(owners[strings.ToLower(owner)], repository)
	}
	if len(owners) == 0 {
		return nil, errors.New("githubfake: no repository names an owner to serve an installation for")
	}
	for n, owner := range slices.Sorted(maps.Keys(owners)) {
		repositories := owners[owner]
		slices.Sort(repositories)
		served := &installation{
			id: int64(101 + n), label: "inst-" + strconv.Itoa(n+1), owner: strings.SplitN(repositories[0], "/", 2)[0],
			repositories: slices.Compact(repositories),
			budgets:      newBudgets(),
		}
		fake.installations = append(fake.installations, served)
		fake.byOwner[owner] = served
		fake.byID[served.id] = served
	}
	return fake, nil
}

// ownerOf is the owner of repository, which must be owner/name.
func ownerOf(repository string) (string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("githubfake: repository %q is not owner/name", repository)
	}
	return owner, nil
}

// ServeHTTP answers r as GitHub would, in the shape the server reads, after the sample's time,
// counted; or answers the counts at CountsPath, or takes a merge at MergesPath.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == CountsPath {
		writeAnswer(w, jsonAnswer(http.StatusOK, f.Counts()))
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == MergesPath {
		writeAnswer(w, f.takeMerge(r))
		return
	}
	matched, params, ok := match(r)
	if !ok {
		f.refuse(w, r, "")
		return
	}
	token, held, spends := f.tokenOf(r)
	app := f.appOf(r)
	answer := matched.answer(&call{fake: f, request: r, params: params, installation: held, budgets: spends})
	if answer.unhandled != "" {
		f.refuse(w, r, answer.unhandled)
		return
	}
	// The server reads some paths conditionally (the branch rules, the GitHub proxy). GitHub
	// answers an unchanged one 304 and charges it nothing, so the budgets count as GitHub's do.
	if r.Method == http.MethodGet && answer.status == http.StatusOK {
		sum := sha256.Sum256(answer.body)
		etag := `W/"` + hex.EncodeToString(sum[:16]) + `"`
		answer.header.Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			answer.status, answer.body = http.StatusNotModified, nil
		}
	}
	if spends != nil {
		resource := cmp.Or(matched.resource, core)
		// GitHub charges no call to GET /rate_limit and no 304 an authenticated read is answered.
		charged := !matched.free && answer.status != http.StatusNotModified
		used, limit, reset := f.charge(spends, resource, charged)
		answer.header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
		answer.header.Set("X-RateLimit-Remaining", strconv.Itoa(max(limit-used, 0)))
		answer.header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		answer.header.Set("X-RateLimit-Used", strconv.Itoa(used))
		answer.header.Set("X-RateLimit-Resource", resource)
	}
	f.mu.Lock()
	if f.requests[matched.class] == nil {
		f.requests[matched.class] = map[string]int{}
	}
	f.requests[matched.class][token]++
	if app != "" {
		f.apps[app]++
	}
	f.mu.Unlock()
	f.wait(r.Context(), matched.sample)
	writeAnswer(w, answer)
}

// refuse answers r 501 and counts it unhandled: a request no route names, or one its route cannot
// answer, for the reason why gives.
func (f *Fake) refuse(w http.ResponseWriter, r *http.Request, why string) {
	f.mu.Lock()
	f.unhandled++
	f.mu.Unlock()
	line := "githubfake: no handler for " + r.Method + " " + r.URL.EscapedPath()
	if why != "" {
		line += ": " + why
	}
	_, _ = fmt.Fprintln(f.log, line)
	writeAnswer(w, jsonAnswer(http.StatusNotImplemented, map[string]string{"message": "githubfake: no handler"}))
}

// tokenOf is the class of r's bearer, the installation it is a token of when the fake minted it,
// and the counters it spends: its installation's, or, for a user access token, its user's. GitHub
// takes a token under the scheme "Bearer" or "token".
func (f *Fake) tokenOf(r *http.Request) (string, *installation, budgets) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || token == "" || (!strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token")) {
		return TokenNone, nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held := f.tokens[token]; held != nil {
		return TokenInstallation, held, held.budgets
	}
	switch {
	case strings.Count(token, ".") == 2:
		return TokenAppJWT, nil, nil
	case slices.ContainsFunc(userTokenPrefixes, func(prefix string) bool { return strings.HasPrefix(token, prefix) }):
		_, login := accountOf(token)
		if f.users[login] == nil {
			f.users[login] = newBudgets()
		}
		return TokenUser, nil, f.users[login]
	default:
		return TokenUnknown, nil, nil
	}
}

// windowAt is the start and reset of the installation window that holds now: each runs an hour,
// the first from the fake's start.
func (f *Fake) windowAt(now time.Time) (start, reset time.Time) {
	start = f.started.Add(now.Sub(f.started) / window * window)
	return start, start.Add(window)
}

// charge charges one call to the resource counter of spends when charged, and answers the
// counter's used count in the window that holds now, its limit and the window's reset.
func (f *Fake) charge(spends budgets, resource string, charged bool) (used, limit int, reset time.Time) {
	start, reset := f.windowAt(time.Now())
	f.mu.Lock()
	defer f.mu.Unlock()
	counter := spends[resource]
	last := len(counter.windows) - 1
	if charged {
		if last < 0 || !counter.windows[last].Start.Equal(start) {
			counter.windows = append(counter.windows, Window{Start: start, Reset: reset})
			last++
		}
		counter.windows[last].Used++
		counter.charged++
	}
	if last >= 0 && counter.windows[last].Start.Equal(start) {
		used = counter.windows[last].Used
	}
	return used, counter.limit, reset
}

// wait waits as long as a draw from the sample of class took, or of the repository class where
// class has no sample, or until ctx ends. A fake that answers at once has no delays.
func (f *Fake) wait(ctx context.Context, class string) {
	if f.delays == nil {
		return
	}
	delays := f.delays[class]
	if len(delays) == 0 {
		delays = f.delays[repositoryClass]
	}
	f.mu.Lock()
	delay := delays[f.draws.IntN(len(delays))]
	f.mu.Unlock()
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// Counts is what the fake has counted since it started.
type Counts struct {
	Started time.Time `json:"started"`
	// Requests is each answered request by endpoint class (the route's method and path pattern,
	// such as "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"), then by token class.
	Requests map[string]map[string]int `json:"requests"`
	// Apps is each answered request by the App it is made as, by the App's issuer in its JSON Web
	// Token (the server's App or the merge-group cancel's, each by its client id): a request under
	// the App's token, or under an installation token that token minted.
	Apps map[string]int `json:"apps,omitempty"`
	// Unhandled is each request the fake answered 501: one no route named, and a GraphQL query of
	// a field the fake does not hold.
	Unhandled int `json:"unhandled"`
	// Installations is each installation's counters by its label, inst-<n>.
	Installations map[string]InstallationCounts `json:"installations"`
}

// InstallationCounts is one installation's two counters.
type InstallationCounts struct {
	Core    Budget `json:"core"`
	GraphQL Budget `json:"graphql"`
}

// Budget is one counter of an installation: its limit in an hour, every call the fake charged it
// since it started (a judge takes the difference of two reads for a window of its own), and the
// calls of each hour that held one, as GitHub's X-RateLimit-Used named them.
type Budget struct {
	Limit   int      `json:"limit"`
	Charged int      `json:"charged"`
	Windows []Window `json:"windows"`
}

// Window is one hour of one counter, from Start to Reset, and the calls charged in it.
type Window struct {
	Start time.Time `json:"start"`
	Reset time.Time `json:"reset"`
	Used  int       `json:"used"`
}

// Counts is a copy of what the fake has counted.
func (f *Fake) Counts() Counts {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := Counts{
		Started: f.started, Requests: make(map[string]map[string]int, len(f.requests)), Unhandled: f.unhandled,
		Installations: make(map[string]InstallationCounts, len(f.installations)), Apps: maps.Clone(f.apps),
	}
	for class, byToken := range f.requests {
		counts.Requests[class] = make(map[string]int, len(byToken))
		for token, count := range byToken {
			counts.Requests[class][token] = count
		}
	}
	copyOf := func(b *budget) Budget {
		return Budget{Limit: b.limit, Charged: b.charged, Windows: append([]Window{}, b.windows...)}
	}
	for _, held := range f.installations {
		counts.Installations[held.label] = InstallationCounts{Core: copyOf(held.budgets[core]), GraphQL: copyOf(held.budgets[graphql])}
	}
	return counts
}

// answer is one answer: its status, body and headers; or, where unhandled is set, no answer, as
// the route cannot answer the request, and why.
type answer struct {
	status    int
	body      []byte
	header    http.Header
	unhandled string
}

// unhandledAnswer is the answer of a route that cannot answer its request, for the reason why.
func unhandledAnswer(why string) answer { return answer{unhandled: why} }

// noContent is GitHub's answer that holds no body.
func noContent() answer { return answer{status: http.StatusNoContent, header: http.Header{}} }

// jsonAnswer is value as GitHub's JSON answer at status. Every value is the package's own maps
// and structs of strings, numbers and times, which always encode.
func jsonAnswer(status int, value any) answer {
	body, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("githubfake: encode an answer: %v", err))
	}
	return answer{status: status, body: body, header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}}
}

// notFound is GitHub's answer for a thing it does not hold.
func notFound() answer {
	return jsonAnswer(http.StatusNotFound, map[string]string{"message": "Not Found"})
}

func writeAnswer(w http.ResponseWriter, answer answer) {
	for name, values := range answer.header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}
