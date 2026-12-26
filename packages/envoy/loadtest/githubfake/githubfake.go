// Package githubfake is the load test's GitHub: a program a load Job runs beside the Dispatch
// server it measures, whose DISPATCH_GITHUB_API_BASE names it. It answers each REST path and each
// GraphQL query the server sends (routes, graphQL), after the time a real read of the same
// endpoint class took (the latency sample, github-latency.json), and counts each request
// by endpoint class and token class, and by the dependency of a results answer it reads
// (DependencyOf), and each installation's charged points by counter and hour. The load test's judge
// reads those counts at CountsPath.
//
// It answers the X-RateLimit-* headers the server's counter (githubrate.Counter) reads, with the
// limits of production's installation, to each token that spends a budget of its own: an
// installation token it minted, on that installation's counters, and a user access token, on its
// user's. So the server's own counts and the fake's agree. While a run switches them (LimitsPath),
// an installation token's answers name the limits the run set in place of production's. A path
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
// seed of heads draws them; a head's check runs are those of one completed GitHub Actions check
// suite and of its workflow run's one attempt, which the head's check-suites and workflow-runs
// lists answer, all made, and run in parallel for a minute, a minute before the fake was last told
// to make every head's CI (CIMadePath), or at 2026-12-01 until it is; and a pull request's reviews
// are drawn from its head's sha (ReviewCount). A pull request's merge-queue enqueue and removal
// are each made at the second the fake is read for it, in whole seconds as GitHub's createdAt
// is, and the server journals a queue move by its kind, head and time: so two moves of one kind
// and head read in one second are one row, as two such moves GitHub made in one second are.
//
// A repository the fake is told a history of (HistoryPath, History) answers from that history in
// place of the heads, as GitHub answers: its default branch; a commit's message, parents and date
// (GET .../commits/{ref}, a branch naming its tip, and .../git/commits/{sha}); a branch's tip; a
// pull request's title, author, head and base, state and merge, in REST and GraphQL, and its
// commits with their messages; a commit's pull requests, those whose commits hold it and the
// merged one whose merge commit it is; and a comparison of base...head, each a commit or a branch
// of the history, by their merge base (Ancestry), the commits head holds that base does not
// (ahead_by) and those base holds that head does not (behind_by), and its status, identical,
// ahead, behind or diverged. It lists the commits head holds oldest first, as GitHub does: the
// newest 250 of them where the read asks for no page, else per_page of them a page, 250 where it
// names none and at most 1000. A whole sha the history does not hold is answered from the heads,
// as in a repository without a history: it stands for a commit of production's that the history
// does not model, which the copy's results and the replay's writes name, and GitHub's refusal of
// it would turn each of those into a refused write or an unknown answer. A name that is neither a
// whole sha nor a branch of the history is answered as GitHub answers a branch it lacks: a
// comparison naming it and its ref (git/ref/heads) 404 "Not Found", a commit of it and its pull
// requests 422 "No commit found for SHA: <name>", and git/commits of it 404. A pull request the
// history does not hold is answered from the heads. A move (MovesPath, Move) puts a branch at a
// commit of the history, and the merge it carries merges its pull request there; a merge told at
// MergesPath merges the pull request at its planned merge commit, else MergeCommitSHA, with the
// base's tip and the head as its parents, and moves the base there; a GET of MovesPath lists each
// move the fake took, a merge's included (MoveRecord).
//
// A rule (RulesPath, Rule) counts the requests of one endpoint class to one repository whose path
// after the repository names its names: a name is named where it is one of the path's segments
// whole, or a run of them joined by slashes, and each side of a comparison's three dots is such a
// segment. The first rule with a Status to match a request, while it has answered fewer than its
// Times, answers that Status in its place, which the fake counts under the request's classes and
// charges no installation. A GET of CIMadePath answers when every head's CI was last made.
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
	"sync/atomic"
	"time"
)

// CountsPath is where the fake answers its counts (Counts) as JSON, and MergesPath where it is told
// of a merge (Merge). LimitsPath switches the limits it answers each installation's token: a PUT of
// {"core": N, "graphql": N}, either alone, each a positive count, answers each named counter's limit
// as N from the next answer on, its remaining count N less the hour's points; a DELETE answers
// production's again; each answers 200 with the limits answered now, as {"core": N, "graphql": N}.
// The counts keep production's limits. A POST to CIMadePath makes every head's CI anew: each of a
// head's check suites, check runs and workflow runs is made (created_at, started_at and
// run_started_at) a minute before the fake's clock, in whole seconds, which it answers as
// {"made_at": T}, and completed (completed_at and updated_at) at that clock, so no time it answers
// is after the call, and the same on every read from then on; a GET answers that T, or 2026-12-01
// until a POST, as {"made_at": T}. GitHub has none of these paths, so no request of the server's
// reaches them. The fake counts neither a GET of CountsPath, a POST of MergesPath, nor any request
// to LimitsPath or CIMadePath; another method at CountsPath or MergesPath is a path no route
// names, answered 501 and counted unhandled.
const (
	CountsPath = "/_githubfake/counts"
	MergesPath = "/_githubfake/merges"
	LimitsPath = "/_githubfake/limits"
	CIMadePath = "/_githubfake/ci-made"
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

var userTokenPrefixes = []string{"ghu_", "gho_", "ghp_", "github_pat_"}

// The limits of each installation's counters in an hour: those of production's installation, as
// its github_rate_reading line names them (core_limit, graphql_limit). A user's counters run to
// the same limits: no reading of production's names a user's.
const (
	CoreLimit    = 15000
	GraphQLLimit = 12500
)

const (
	core    = "core"
	graphql = "graphql"
)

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
	Repositories []string
	Latency      Latency
	Sample       *Sample
	Log          io.Writer
	Heads        []Head
	GraphQLCosts []GraphQLCost

	graphQLTableSHA256 string
}

// GraphQLCost prices an exact query-string SHA-256 and an optional named JSON variable subset.
type GraphQLCost struct {
	Kind        string         `json:"kind"`
	QuerySHA256 string         `json:"query_sha256"`
	Variables   map[string]any `json:"variables,omitempty"`
	Cost        int            `json:"cost"`
	Source      string         `json:"source"`
}

// GraphQLPricing counts priced requests by kind and unpriced requests by exact query fingerprint.
// TableSHA256 hashes the supplied file bytes for Command, or the ordered table's JSON encoding
// for direct Options. A nil table has no hash.
type GraphQLPricing struct {
	TableSHA256 string         `json:"table_sha256"`
	Priced      map[string]int `json:"priced"`
	Unpriced    map[string]int `json:"unpriced"`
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
	delays        map[string][]time.Duration
	checkRuns     []int
	typesOnce     sync.Once
	types         map[string]*graphQLObject
	headsMu       sync.RWMutex
	heads         map[string]*repositoryHeads
	histories     map[string]*historyModel
	moves         []MoveRecord
	ciMade        atomic.Int64
	armedRules    atomic.Int64
	graphQLCosts  map[string][]GraphQLCost

	mu             sync.Mutex
	draws          *rand.Rand
	tokens         map[string]*installation
	requests       map[string]map[string]int
	dependencies   map[string]int
	unhandled      int
	created        int64
	users          map[string]budgets
	tokenApps      map[string]string
	apps           map[string]int
	rules          map[string]*armedRule
	ruleShelves    map[string]*ruleShelf
	ruleSeq        int
	graphQLPricing GraphQLPricing
}

type budgets map[string]*budget

func newBudgets() budgets {
	return budgets{core: {limit: CoreLimit}, graphql: {limit: GraphQLLimit}}
}

type installation struct {
	id           int64
	label        string
	owner        string
	repositories []string
	budgets      budgets
}

type budget struct {
	limit    int
	answered int
	charged  int
	windows  []Window
}

func (b *budget) answeredLimit() int { return cmp.Or(b.answered, b.limit) }

const drawSeed = 1

// New makes a fake of options. It validates and copies the GraphQL cost table, preserving its order.
// A sample it waits by must hold a repository read, the read every endpoint class with no sample
// of its own waits as.
func New(options Options) (*Fake, error) {
	table, encoded, err := prepareGraphQLCosts(options.GraphQLCosts)
	if err != nil {
		return nil, err
	}
	tableHash := options.graphQLTableSHA256
	if tableHash == "" && table != nil {
		sum := sha256.Sum256(encoded)
		tableHash = hex.EncodeToString(sum[:])
	}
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
		log:          options.Log,
		started:      time.Now().Truncate(time.Second),
		byOwner:      map[string]*installation{},
		byID:         map[int64]*installation{},
		checkRuns:    sample.checkRunCounts(),
		heads:        map[string]*repositoryHeads{},
		histories:    map[string]*historyModel{},
		draws:        rand.New(rand.NewPCG(drawSeed, drawSeed)),
		tokens:       map[string]*installation{},
		requests:     map[string]map[string]int{},
		dependencies: map[string]int{},
		users:        map[string]budgets{},
		tokenApps:    map[string]string{},
		apps:         map[string]int{},
		rules:        map[string]*armedRule{},
		ruleShelves:  map[string]*ruleShelf{},
		graphQLCosts: map[string][]GraphQLCost{},
		graphQLPricing: GraphQLPricing{
			TableSHA256: tableHash, Priced: map[string]int{}, Unpriced: map[string]int{},
		},
	}
	for _, entry := range table {
		fake.graphQLCosts[entry.QuerySHA256] = append(fake.graphQLCosts[entry.QuerySHA256], entry)
	}
	fake.ciMade.Store(recorded.Unix())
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

func ownerOf(repository string) (string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("githubfake: repository %q is not owner/name", repository)
	}
	return owner, nil
}

// ServeHTTP answers r as GitHub would, in the shape the server reads, after the sample's time,
// counted, or the Status of the first rule (RulesPath) that refuses it; or answers the counts at
// CountsPath, takes a merge at MergesPath, switches the limits it answers at LimitsPath, makes
// every head's CI anew or answers when it last did at CIMadePath, takes a history at HistoryPath,
// takes a move or answers the moves it took at MovesPath, or arms a rule at RulesPath.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == CountsPath {
		writeAnswer(w, jsonAnswer(http.StatusOK, f.Counts()))
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == MergesPath {
		writeAnswer(w, f.takeMerge(r))
		return
	}
	switch r.URL.Path {
	case LimitsPath:
		writeAnswer(w, f.switchLimits(r))
		return
	case CIMadePath:
		writeAnswer(w, f.makeCI(r))
		return
	case HistoryPath:
		writeAnswer(w, f.takeHistory(r))
		return
	case MovesPath:
		writeAnswer(w, f.takeMove(r))
		return
	case RulesPath:
		writeAnswer(w, f.armRule(r))
		return
	}
	matched, params, ok := match(r)
	if !ok {
		f.refuse(w, r, "")
		return
	}
	token, held, spends := f.tokenOf(r)
	app := f.appOf(r)
	if refusal, refused := f.applyRules(matched, params, r); refused {
		f.count(matched, params, r, token, app)
		f.wait(r.Context(), matched.sample)
		writeAnswer(w, refusal)
		return
	}
	answer := matched.answer(&call{fake: f, request: r, params: params, installation: held, budgets: spends})
	if answer.unhandled != "" {
		f.refuse(w, r, answer.unhandled)
		return
	}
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
		points := 0
		if !matched.free && answer.status != http.StatusNotModified {
			points = cmp.Or(answer.cost, 1)
		}
		used, limit, reset := f.charge(spends, resource, points)
		answer.header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
		answer.header.Set("X-RateLimit-Remaining", strconv.Itoa(max(limit-used, 0)))
		answer.header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		answer.header.Set("X-RateLimit-Used", strconv.Itoa(used))
		answer.header.Set("X-RateLimit-Resource", resource)
	}
	f.count(matched, params, r, token, app)
	f.wait(r.Context(), matched.sample)
	writeAnswer(w, answer)
}

func (f *Fake) count(matched route, params map[string]string, r *http.Request, token, app string) {
	dependency := matched.dependencyOf(r, params)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requests[matched.class] == nil {
		f.requests[matched.class] = map[string]int{}
	}
	f.requests[matched.class][token]++
	f.dependencies[dependency]++
	if app != "" {
		f.apps[app]++
	}
}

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

func (f *Fake) switchLimits(r *http.Request) answer {
	production := 0
	set := map[string]*int{core: &production, graphql: &production}
	switch r.Method {
	case http.MethodDelete:
	case http.MethodPut:
		var asked struct {
			Core    *int `json:"core"`
			GraphQL *int `json:"graphql"`
		}
		decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&asked); err != nil {
			return jsonAnswer(http.StatusBadRequest, map[string]string{"message": `githubfake: the limits are no {"core": N, "graphql": N}: ` + err.Error()})
		}
		set = map[string]*int{core: asked.Core, graphql: asked.GraphQL}
		if asked.Core == nil && asked.GraphQL == nil {
			return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: the limits name neither core nor graphql"})
		}
		for resource, limit := range set {
			if limit != nil && *limit <= 0 {
				return jsonAnswer(http.StatusBadRequest, map[string]string{"message": fmt.Sprintf("githubfake: the %s limit %d is no positive count", resource, *limit)})
			}
		}
	default:
		return methodNotAllowed(http.MethodPut, http.MethodDelete)
	}
	f.mu.Lock()
	for _, held := range f.installations {
		for resource, limit := range set {
			if limit != nil {
				held.budgets[resource].answered = *limit
			}
		}
	}
	first := f.installations[0].budgets
	answered := map[string]int{core: first[core].answeredLimit(), graphql: first[graphql].answeredLimit()}
	f.mu.Unlock()
	_, _ = fmt.Fprintf(f.log, "githubfake: each installation's token is answered the limits core %d, graphql %d\n", answered[core], answered[graphql])
	return jsonAnswer(http.StatusOK, answered)
}

func (f *Fake) makeCI(r *http.Request) answer {
	if r.Method == http.MethodGet {
		return jsonAnswer(http.StatusOK, map[string]time.Time{"made_at": time.Unix(f.ciMade.Load(), 0).UTC()})
	}
	if r.Method != http.MethodPost {
		return methodNotAllowed(http.MethodGet, http.MethodPost)
	}
	made := time.Now().UTC().Truncate(time.Second).Add(-ciTook)
	f.ciMade.Store(made.Unix())
	_, _ = fmt.Fprintf(f.log, "githubfake: every head's CI is made at %s\n", made.Format(time.RFC3339))
	return jsonAnswer(http.StatusOK, map[string]time.Time{"made_at": made})
}

func methodNotAllowed(allowed ...string) answer {
	refused := jsonAnswer(http.StatusMethodNotAllowed, map[string]string{"message": "githubfake: this path takes " + strings.Join(allowed, " or ")})
	refused.header.Set("Allow", strings.Join(allowed, ", "))
	return refused
}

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

func (f *Fake) windowAt(now time.Time) (start, reset time.Time) {
	start = f.started.Add(now.Sub(f.started) / window * window)
	return start, start.Add(window)
}

func (f *Fake) charge(spends budgets, resource string, points int) (used, limit int, reset time.Time) {
	start, reset := f.windowAt(time.Now())
	f.mu.Lock()
	defer f.mu.Unlock()
	counter := spends[resource]
	last := len(counter.windows) - 1
	if points > 0 {
		if last < 0 || !counter.windows[last].Start.Equal(start) {
			counter.windows = append(counter.windows, Window{Start: start, Reset: reset})
			last++
		}
		counter.windows[last].Used += points
		counter.charged += points
	}
	if last >= 0 && counter.windows[last].Start.Equal(start) {
		used = counter.windows[last].Used
	}
	return used, counter.answeredLimit(), reset
}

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

// Counts is what the fake has counted since it started: each request by endpoint class and token
// class, and by the dependency of a results answer it reads (Dependencies, each of the Dependency*
// keys present, DependencyOf), each armed rule's counts by its ID (Rules), each installation's
// charged points, and GraphQL pricing coverage.
type Counts struct {
	Started        time.Time                     `json:"started"`
	Requests       map[string]map[string]int     `json:"requests"`
	Dependencies   map[string]int                `json:"dependencies"`
	Rules          map[string]RuleCounts         `json:"rules,omitempty"`
	Apps           map[string]int                `json:"apps,omitempty"`
	Unhandled      int                           `json:"unhandled"`
	Installations  map[string]InstallationCounts `json:"installations"`
	GraphQLPricing *GraphQLPricing               `json:"graphql_pricing,omitempty"`
}

// InstallationCounts is one installation's two counters.
type InstallationCounts struct {
	Core    Budget `json:"core"`
	GraphQL Budget `json:"graphql"`
}

// Budget is one counter of an installation: its limit in an hour, production's even while the fake
// answers a switched limit (LimitsPath), every point the fake charged it since it started (a judge
// takes the difference of two reads for a window of its own), and the points of each hour that held
// one, as GitHub's X-RateLimit-Used named them.
type Budget struct {
	Limit   int      `json:"limit"`
	Charged int      `json:"charged"`
	Windows []Window `json:"windows"`
}

// Window is one hour of one counter, from Start to Reset, and the points charged in it.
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
		Dependencies:  make(map[string]int, len(dependencies)),
		Installations: make(map[string]InstallationCounts, len(f.installations)), Apps: maps.Clone(f.apps),
		GraphQLPricing: &GraphQLPricing{
			TableSHA256: f.graphQLPricing.TableSHA256,
			Priced:      maps.Clone(f.graphQLPricing.Priced), Unpriced: maps.Clone(f.graphQLPricing.Unpriced),
		},
	}
	for _, dependency := range dependencies {
		counts.Dependencies[dependency] = f.dependencies[dependency]
	}
	if len(f.rules) > 0 {
		counts.Rules = make(map[string]RuleCounts, len(f.rules))
		for id, armed := range f.rules {
			counts.Rules[id] = armed.counts
		}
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

type answer struct {
	status    int
	body      []byte
	header    http.Header
	unhandled string
	cost      int
}

func unhandledAnswer(why string) answer { return answer{unhandled: why} }

func noContent() answer { return answer{status: http.StatusNoContent, header: http.Header{}} }

func jsonAnswer(status int, value any) answer {
	body, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("githubfake: encode an answer: %v", err))
	}
	return answer{status: status, body: body, header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}}
}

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
