package api

// row_security_metamorphic_test.go is INFRA-7193's metamorphic run (R2): the same request by the
// same viewer gives the same status, headers and body against one database with a hidden
// project's rows and against the same database without them, on every read route of the route
// table; a difference passes only through a residual channel INFRA-3862's spec accepts
// (rsmChannels), each named here.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rsmHidden is the hidden project: private, owned by rlsOwner, and listing nobody, so no viewer
// the run replays as sees it.
const rsmHidden = "HIDE"

// rsmWord is the word only the hidden project's content holds.
const rsmWord = "okapi"

// rsmTemplateKey is the key of the template the run builds its base world into once
// (storetest.OpenFrom), whose two copies are the database without the hidden project's rows and
// the one it then writes them into.
const rsmTemplateKey = "row-security-metamorphic-base-world"

// rsmGeneratorEnv set to "empty" makes the run replay no route and no viewer, which it must
// answer UNKNOWN rather than pass (INFRA-7193 R3); it names the same switch as the differential
// run's ROW_SECURITY_GENERATOR.
const rsmGeneratorEnv = "ROW_SECURITY_GENERATOR"

// rsmBase is what the base world holds that a request names: its content by project, the first
// block of the open project's spec, and the personal token of bob's whose list names the hidden
// project, which the template stores and both copies keep.
type rsmBase struct {
	content       map[string]rlsContent
	block         string
	bobListsHide  string
	aliceListsOne string
}

// rsmViewer is one viewer the run replays as, and send, its request of target to a server.
type rsmViewer struct {
	name string
	send func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder
	// sees is true for the control viewer alone, who sees the hidden project: the run requires
	// its answers to differ, so a run that compares two copies of one database cannot pass.
	sees bool
}

// rsmRequest is one request the run replays: the route it reaches and its target, and whether
// the target names an object of the hidden project.
type rsmRequest struct {
	route  string
	target string
	hidden bool
}

// rsmAnswer is one answer as the run compares it.
type rsmAnswer struct {
	status int
	header http.Header
	body   []byte
}

// TestAHiddenProjectChangesNoAnswerOfAReadRoute is INFRA-7193's metamorphic run (R2). It builds
// the base world of the row-security tests (newRLSWorldOn) into a template once, copies it twice,
// and writes a hidden project's rows (rsmWriteHidden) into one copy. It then replays every GET
// route of the route table, at a target naming the open project's objects and, where its pattern
// names an object, at one naming the hidden project's, as each viewer who does not see the hidden
// project, on fresh servers over both copies at one fake moment, and compares the status, the
// headers and the body of each pair of answers. A difference passes only through a channel of
// rsmChannels; a difference a second replay of the copy without the hidden project shows too is
// the replay's own noise and reads UNKNOWN for that route, never a pass. The control viewer, who
// sees the hidden project, must get answers that differ.
func TestAHiddenProjectChangesNoAnswerOfAReadRoute(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	embedder := &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}}
	var base rsmBase
	build := func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		if err := database.Migrate(ctx); err != nil {
			return err
		}
		if _, err := database.Pool.Exec(ctx, `alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`); err != nil {
			return err
		}
		if !t.Run("build the base world", func(t *testing.T) { base = rsmBuildBase(t, database, broker, caller, embedder) }) {
			return fmt.Errorf("the base world was not built")
		}
		return nil
	}
	without := storetest.OpenFrom(t, rsmTemplateKey, build)
	with := storetest.OpenFrom(t, rsmTemplateKey, build)
	var hidden rlsContent
	if !t.Run("write the hidden project", func(t *testing.T) { hidden = rsmWriteHidden(t, with, broker, caller, embedder, base) }) {
		t.Fatal("the hidden project was not written")
	}
	at := clocktest.New(time.Now().Add(time.Minute).UTC().Truncate(time.Second))
	config := rlsServerConfig{embedder: embedder, broker: broker, clock: at}
	serve := func(database *store.Store) *rlsServer {
		server := newRLSServer(t, database, config)
		server.awaitWork(t)
		return server
	}
	first, second, withHidden := serve(without), serve(without), serve(with)
	routes := rsmReadRoutes(first.served)
	requests := rsmRequests(t, routes, base, hidden)
	viewers := rsmViewers(t, broker, base)
	if os.Getenv(rsmGeneratorEnv) == "empty" {
		requests, viewers = nil, nil
	}
	report := rsmReplay(t, viewers, requests, first, second, withHidden)
	t.Log(report.summary(len(routes)))
	var unknown []string
	if len(routes) == 0 {
		unknown = append(unknown, "the route table holds no read route")
	}
	if len(requests) == 0 {
		unknown = append(unknown, "the run built no request")
	}
	if !slices.ContainsFunc(viewers, func(viewer rsmViewer) bool { return !viewer.sees }) {
		unknown = append(unknown, "the run replayed as no viewer who does not see the hidden project")
	}
	for _, route := range routes {
		if report.replayed[route] == 0 {
			unknown = append(unknown, "the read route "+route+" was replayed by no request")
		}
	}
	if len(viewers) > 0 && report.controlDiffers == 0 {
		unknown = append(unknown, "the control viewer, who sees the hidden project, got the same answers from both copies: the run cannot tell them apart")
	}
	unknown = append(unknown, report.noisy...)
	if len(unknown) > 0 {
		t.Errorf("UNKNOWN: the run could not judge what it was to read:\n%s", strings.Join(unknown, "\n"))
	}
	for _, finding := range report.findings {
		t.Errorf("%s", finding)
	}
}

// rsmBuildBase writes the base world into database (newRLSWorldOn): the four projects of the
// row-security tests and their content, an open remark that writes the hidden project's first
// issue's key into public text (an accepted residual, INFRA-3862 plan D13), and the personal
// tokens the run replays as.
func rsmBuildBase(t *testing.T, database *store.Store, broker *ciphertokentest.StubBroker, caller *brokerCaller, embedder *fakeEmbedder) rsmBase {
	t.Helper()
	world := newRLSWorldOn(t, database, broker, caller, embedder)
	createThreadComment(t, world.handler, world.content[rlsOpen].issue, map[string]any{
		"body": "The " + rlsWord[rlsOpen] + " " + rlsCommonWord + " waits on " + rsmHidden + "-1, whatever that is.",
	}, rlsOwner)
	base := rsmBase{content: world.content}
	base.block = rsmFirstBlock(t, world.rlsServer, world.content[rlsOpen].spec)
	base.bobListsHide = world.personalToken(t, rlsMember, rsmHidden)
	base.aliceListsOne = world.personalToken(t, rlsOwner, rlsOpen)
	awaitSettledDocuments(t, database)
	processAllPending(t, database, embedder)
	world.awaitWork(t)
	return base
}

// rsmWriteHidden writes the hidden project into database, as the world's own writes are made: the
// project, its content (seedContentWith: an issue and its spec, remarks of alice's and of bob's, a
// reply to bob, a session's remark, an ask handed to bob, a message, a project document, the open
// project's priority advanced by its issue, bob's own state of its session), while it is public,
// and then the project made private, listing nobody. Every row it writes is the hidden project's:
// it makes no priority, person or group. It answers the content.
func rsmWriteHidden(t *testing.T, database *store.Store, broker *ciphertokentest.StubBroker, caller *brokerCaller, embedder *fakeEmbedder, base rsmBase) rlsContent {
	t.Helper()
	world := &rlsWorld{broker: broker, caller: caller, embedder: embedder, content: map[string]rlsContent{}}
	world.rlsServer = newRLSServer(t, database, rlsServerConfig{embedder: embedder, broker: broker})
	world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": rsmHidden, "name": "The hidden project"}, http.StatusCreated)
	content := world.seedContentWith(t, rsmHidden, rsmWord, "", base.contentOf(rlsOpen).priority, true)
	makeRLSPrivate(t, database, world.deps.Events, rsmHidden)
	awaitSettledDocuments(t, database)
	processAllPending(t, database, embedder)
	world.awaitWork(t)
	return content
}

// rsmFirstBlock is the id of the first block of the document id, as server answers it to
// rlsOwner.
func rsmFirstBlock(t *testing.T, server *rlsServer, id string) string {
	t.Helper()
	response := server.asOK(t, rlsOwner, http.MethodGet, "/api/v1/artifacts/"+id+"/blocks", nil, http.StatusOK)
	var blocks []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &blocks); err != nil || len(blocks) == 0 {
		t.Fatalf("read the blocks of %s: %v %s", id, err, response.Body.String())
	}
	return blocks[0].ID
}

// rsmReadRoutes is every GET route of served's route table, "GET <pattern>", sorted.
func rsmReadRoutes(served *server) []string {
	var routes []string
	for _, route := range served.routes() {
		if route.Method == http.MethodGet {
			routes = append(routes, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(routes)
	return slices.Compact(routes)
}

// rsmWildcard matches a pattern's wildcard.
var rsmWildcard = regexp.MustCompile(`\{([a-z_]+)(\.\.\.)?\}`)

// rsmRequests is the run's requests: for each route, its pattern filled with the open project's
// objects (rsmFill), and, where the pattern names an object a project holds, filled with the
// hidden project's; the reads of a list's page, whose total counts what the list holds
// (rsmPageQueries); and the reads that name the hidden project by a query (rsmHiddenQueries).
func rsmRequests(t *testing.T, routes []string, base rsmBase, hidden rlsContent) []rsmRequest {
	t.Helper()
	open := base.content[rlsOpen]
	var requests []rsmRequest
	for _, route := range routes {
		pattern := strings.TrimPrefix(route, http.MethodGet+" ")
		visible := rsmFill(pattern, open, base.block)
		requests = append(requests, rsmRequest{route: route, target: visible + rsmQuery(pattern)})
		if rsmNamesAProjectObject(pattern) {
			requests = append(requests, rsmRequest{route: route, target: rsmFill(pattern, hidden, "b1") + rsmQuery(pattern), hidden: true})
		}
	}
	requests = append(requests, rsmPageQueries...)
	for _, query := range rsmHiddenQueries {
		requests = append(requests, rsmRequest{route: query.route, target: query.target, hidden: true})
	}
	return requests
}

// rsmPageQueries are the reads of a list route's page: a page carries a total of every row the
// list holds (model.IssueSummaryPage, the /api/v2 envelope), which must count no hidden row.
var rsmPageQueries = []rsmRequest{
	{route: "GET /api/v1/issues", target: "/api/v1/issues?limit=50"},
	{route: "GET /api/v1/issues", target: "/api/v1/issues?limit=1&offset=1"},
	{route: "GET /api/v2/issues", target: "/api/v2/issues?limit=1"},
	{route: "GET /api/v2/asks", target: "/api/v2/asks?limit=1"},
	{route: "GET /api/v2/projects", target: "/api/v2/projects?limit=1"},
}

// rsmHiddenQueries are the reads that name the hidden project or its word in a query rather than
// a path: a list of its issues and searches for its word, each of which must answer as for a
// project and a word nobody holds.
var rsmHiddenQueries = []rsmRequest{
	{route: "GET /api/v1/issues", target: "/api/v1/issues?project=" + rsmHidden},
	{route: "GET /api/v2/issues", target: "/api/v2/issues?project=" + rsmHidden},
	{route: "GET /api/v1/search", target: "/api/v1/search?q=" + rsmWord},
	{route: "GET /api/v1/search/results", target: "/api/v1/search/results?q=" + rsmWord},
	{route: "GET /api/v2/search-results", target: "/api/v2/search-results?q=" + rsmWord},
}

// rsmNamesAProjectObject reports whether pattern names an object a project holds: a project, an
// issue, a document, an ask, a comment, a message or a session.
func rsmNamesAProjectObject(pattern string) bool {
	for _, segment := range []string{"/projects/{key}", "/issues/{key}", "/artifacts/{id}", "/asks/{id}", "/comments/{id}", "/messages/{id}", "/agents/{session_id}", "/documents/{id}"} {
		if strings.Contains(pattern, segment) {
			return true
		}
	}
	return false
}

// rsmFill fills pattern's wildcards with content's objects: a project's key after /projects/, an
// issue's key after /issues/, each {id} by the kind the segment before it names, the session of
// content's session remark, its spec's slug and first version, and block for {block_id}.
func rsmFill(pattern string, content rlsContent, block string) string {
	segments := strings.Split(pattern, "/")
	for i, segment := range segments {
		match := rsmWildcard.FindStringSubmatch(segment)
		if match == nil {
			continue
		}
		before := ""
		if i > 0 {
			before = segments[i-1]
		}
		segments[i] = rsmValue(match[1], before, content, block)
	}
	return strings.Join(segments, "/")
}

// rsmValue is the value of one wildcard name, after the segment before.
func rsmValue(name, before string, content rlsContent, block string) string {
	switch name {
	case "key":
		if before == "projects" {
			return content.project
		}
		return content.issue
	case "id":
		switch before {
		case "artifacts", "documents":
			return content.spec
		case "asks":
			return content.ask
		case "comments":
			return content.comment
		case "messages":
			return content.message
		case "priorities":
			return content.priority
		case "marks":
			return content.issue
		}
		return "00000000-0000-4000-8000-00000000abcd"
	case "session_id":
		return content.session
	case "slug":
		return "spec"
	case "number":
		return "1"
	case "block_id":
		return block
	case "login":
		return rlsMember
	case "phase":
		return "implement"
	case "owner":
		return "acme"
	case "repo":
		return "open-repo"
	case "kind":
		return "issue"
	}
	return "x"
}

// rsmQuery is the query a route is read with: a search's word, every project's common word.
func rsmQuery(pattern string) string {
	switch pattern {
	case "/api/v1/search", "/api/v1/search/results", "/api/v2/search-results":
		return "?q=" + rlsCommonWord
	}
	return ""
}

// rsmViewers are the viewers the run replays as, none of whom sees the hidden project, and the
// control, who does: bob's browser (a full member the hidden project does not list); the browsers
// of lena (a limited member a group of HUSH's list holds), liam (one VEIL's and LIST's lists name)
// and una (one no list names); alice's broker token listing no project (alice owns the hidden
// project; her token does not list it) and alice's personal token listing the open project; bob's
// broker token and his personal token listing the hidden project (whose person does not see it);
// the deployment's shared token (a credential of no person); and alice's browser, the control.
func rsmViewers(t *testing.T, broker *ciphertokentest.StubBroker, base rsmBase) []rsmViewer {
	t.Helper()
	// Each broker token is bound to a caller of its own: a caller's signing keeps the request it
	// signed last (ciphertokentest.Caller.Signed), so two viewers replaying at once through one
	// caller would send each other's proofs.
	brokered := func(token, person string, projects ...string) func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
		caller := newBrokerCaller(t)
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Person, answer.Projects = person, projects
		broker.Says(token, answer)
		return func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
			return server.serve(t, caller.presenting(t, http.MethodGet, target, token, nil))
		}
	}
	browser := func(login string) func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
		return func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
			return server.as(t, login, http.MethodGet, target, nil)
		}
	}
	bearer := func(token string) func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
		return func(t *testing.T, server *rlsServer, target string) *httptest.ResponseRecorder {
			return server.bearer(t, token, http.MethodGet, target, nil)
		}
	}
	return []rsmViewer{
		{name: "bob's browser", send: browser(rlsMember)},
		{name: "lena's browser", send: browser(rlsGrouped)},
		{name: "liam's browser", send: browser(rlsListed)},
		{name: "una's browser", send: browser(rlsUnlisted)},
		{name: "alice's broker token listing no project", send: brokered("an-rsm-broker-token-of-alice", rlsOwner)},
		{name: "alice's personal token listing " + rlsOpen, send: bearer(base.aliceListsOne)},
		{name: "bob's broker token listing " + rsmHidden, send: brokered("an-rsm-broker-token-of-bob", rlsMember, rsmHidden)},
		{name: "bob's personal token listing " + rsmHidden, send: bearer(base.bobListsHide)},
		{name: "the deployment's shared token", send: bearer("agent-token")},
		{name: "alice's browser (the control, who sees the hidden project)", send: browser(rlsOwner), sees: true},
	}
}

// rsmReport is what a replay found: the requests of each route, each difference outside the
// channels, each route a second replay showed noisy, each channel's admitted differences, and how
// many of the control's answers differed.
type rsmReport struct {
	mu             sync.Mutex
	replayed       map[string]int
	requests       int
	findings       []string
	noisy          []string
	channels       map[string]int
	controlDiffers int
}

// summary is the report in lines.
func (r *rsmReport) summary(routes int) string {
	var b strings.Builder
	replayed := 0
	for _, n := range r.replayed {
		if n > 0 {
			replayed++
		}
	}
	fmt.Fprintf(&b, "row security metamorphic run: %d read routes in the route table, %d replayed, %d requests (each as each viewer, on three servers)\n", routes, replayed, r.requests)
	for _, channel := range rsmChannels {
		fmt.Fprintf(&b, "  residual channel %q (%s): %d differences admitted\n", channel.name, channel.from, r.channels[channel.name])
	}
	fmt.Fprintf(&b, "  the control viewer's answers that differ: %d\n", r.controlDiffers)
	fmt.Fprintf(&b, "  differences outside the channels: %d; noisy answers: %d", len(r.findings), len(r.noisy))
	return b.String()
}

// rsmReplay replays each request as each viewer on first and second, two servers over the
// database without the hidden project, and on withHidden, a server over the database with it, and
// compares the answers, each read with the replay's own clock taken out (rsmReplayClock). Each
// viewer replays in a parallel subtest of its own.
func rsmReplay(t *testing.T, viewers []rsmViewer, requests []rsmRequest, first, second, withHidden *rlsServer) *rsmReport {
	t.Helper()
	report := &rsmReport{replayed: map[string]int{}, channels: map[string]int{}}
	start := time.Now()
	t.Run("replay", func(t *testing.T) {
		for _, viewer := range viewers {
			t.Run(viewer.name, func(t *testing.T) {
				t.Parallel()
				for _, request := range requests {
					a := rsmRead(viewer.send(t, first, request.target))
					b := rsmRead(viewer.send(t, second, request.target))
					c := rsmRead(viewer.send(t, withHidden, request.target))
					span := rsmSpan{start: start, end: time.Now()}
					report.record(viewer, request, rsmDiff(a, b, span), rsmDiff(b, c, span))
				}
			})
		}
	})
	return report
}

// rsmSpan is the span of wall-clock time the replay has run for so far.
type rsmSpan struct{ start, end time.Time }

// rsmReplayClock is each member, by its name, whose value is a moment the replay itself made,
// with what that moment lies before the read: a read's own moment (as_of, the database's now()),
// the last use of a token, which each request of the replay stamps (last_used_at), and the start
// of an answers window, the read's moment less the window's 72 hours (since, from). A value of
// such a member that lies within the replay's span, less that offset, reads as the replay's
// moment: two copies of one database read a moment or two apart answer it differently, whatever
// rows they hold, while a value a hidden row moved outside that span still differs.
var rsmReplayClock = map[string]time.Duration{"as_of": 0, "last_used_at": 0, "since": 72 * time.Hour, "from": 72 * time.Hour}

// rsmReplayDuration is each member whose value is how long the read itself took: a search's
// took_ms, which no copy of the database answers the same twice.
var rsmReplayDuration = map[string]bool{"took_ms": true}

// rsmNormalize is value with each member of rsmReplayClock within span, and each member of
// rsmReplayDuration, read as the replay's own.
func rsmNormalize(value any, span rsmSpan) any {
	switch v := value.(type) {
	case map[string]any:
		for key, member := range v {
			if rsmReplayDuration[key] {
				if _, ok := member.(float64); ok {
					v[key] = "<the read's own duration>"
				}
				continue
			}
			if offset, ok := rsmReplayClock[key]; ok {
				if text, ok := member.(string); ok {
					if at, err := time.Parse(time.RFC3339Nano, text); err == nil && !at.Before(span.start.Add(-offset-2*time.Second)) && !at.After(span.end.Add(-offset+2*time.Second)) {
						v[key] = fmt.Sprintf("<the replay's moment less %s>", offset)
						continue
					}
				}
			}
			v[key] = rsmNormalize(member, span)
		}
	case []any:
		for i, member := range v {
			v[i] = rsmNormalize(member, span)
		}
	}
	return value
}

// record files one request's differences: the control's count, noise as UNKNOWN, a difference a
// channel admits under that channel, and any other as a finding.
func (r *rsmReport) record(viewer rsmViewer, request rsmRequest, noise, differences []rsmDifference) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests++
	r.replayed[request.route]++
	if viewer.sees {
		if len(differences) > 0 {
			r.controlDiffers++
		}
		return
	}
	noisy := map[string]bool{}
	for _, difference := range noise {
		noisy[difference.where] = true
		r.noisy = append(r.noisy, fmt.Sprintf("%s, %s %s: two replays of the database without the hidden project answer %s differently (%s), so the run cannot read the hidden project there", viewer.name, request.route, request.target, difference.where, difference.what))
	}
	for _, difference := range differences {
		if noisy[difference.where] {
			continue
		}
		if channel, ok := rsmChannelOf(difference); ok {
			r.channels[channel]++
			continue
		}
		r.findings = append(r.findings, fmt.Sprintf("%s, %s %s: the answer with the hidden project %s differs at %s: %s", viewer.name, request.route, request.target, rsmHiddenLabel(request), difference.where, difference.what))
	}
}

// rsmHiddenLabel says whether request names the hidden project's object.
func rsmHiddenLabel(request rsmRequest) string {
	if request.hidden {
		return "(the request names the hidden project)"
	}
	return "(the request names the open project)"
}

// rsmRead is the answer of response.
func rsmRead(response *httptest.ResponseRecorder) rsmAnswer {
	return rsmAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

// rsmDifference is one place two answers differ: where (the status, a header by name, or a member
// of the JSON body by its JSON pointer, or the body whole when it is no JSON), and what each held.
type rsmDifference struct {
	where, what string
	before, now any
}

// rsmDiff is every place a and b differ, their JSON bodies read with the replay's own clock taken
// out (rsmNormalize).
func rsmDiff(a, b rsmAnswer, span rsmSpan) []rsmDifference {
	var differences []rsmDifference
	if a.status != b.status {
		differences = append(differences, rsmDifference{where: "status", what: fmt.Sprintf("%d, then %d", a.status, b.status)})
	}
	for _, name := range rsmHeaderNames(a.header, b.header) {
		if before, now := a.header.Values(name), b.header.Values(name); !slices.Equal(before, now) {
			differences = append(differences, rsmDifference{where: "header " + name, what: fmt.Sprintf("%q, then %q", before, now), before: strings.Join(before, ","), now: strings.Join(now, ",")})
		}
	}
	var before, now any
	if json.Unmarshal(a.body, &before) == nil && json.Unmarshal(b.body, &now) == nil {
		rsmDiffJSON("", rsmNormalize(before, span), rsmNormalize(now, span), &differences)
	} else if !bytes.Equal(a.body, b.body) {
		differences = append(differences, rsmDifference{where: "body", what: fmt.Sprintf("%q, then %q", rsmCut(a.body), rsmCut(b.body))})
	}
	return differences
}

// rsmHeaderNames is every header name either holds, sorted.
func rsmHeaderNames(a, b http.Header) []string {
	var names []string
	for name := range a {
		names = append(names, name)
	}
	for name := range b {
		if _, ok := a[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// rsmDiffJSON appends every place the JSON values before and now differ, under pointer.
func rsmDiffJSON(pointer string, before, now any, differences *[]rsmDifference) {
	switch b := before.(type) {
	case map[string]any:
		n, ok := now.(map[string]any)
		if !ok {
			break
		}
		keys := make([]string, 0, len(b)+len(n))
		for key := range b {
			keys = append(keys, key)
		}
		for key := range n {
			if _, ok := b[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			rsmDiffJSON(pointer+"/"+strings.NewReplacer("~", "~0", "/", "~1").Replace(key), b[key], n[key], differences)
		}
		return
	case []any:
		n, ok := now.([]any)
		if !ok {
			break
		}
		for i := range max(len(b), len(n)) {
			var left, right any
			if i < len(b) {
				left = b[i]
			}
			if i < len(n) {
				right = n[i]
			}
			rsmDiffJSON(fmt.Sprintf("%s/%d", pointer, i), left, right, differences)
		}
		return
	}
	if rsmSame(before, now) {
		return
	}
	where := pointer
	if where == "" {
		where = "/"
	}
	*differences = append(*differences, rsmDifference{where: "body " + where, what: fmt.Sprintf("%s, then %s", rsmShow(before), rsmShow(now)), before: before, now: now})
}

// rsmSame reports whether two JSON leaves are the same.
func rsmSame(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

// rsmShow is a JSON leaf as a failure prints it, cut.
func rsmShow(value any) string {
	encoded, _ := json.Marshal(value)
	return string(rsmCut(encoded))
}

// rsmCut is data cut to 300 bytes.
func rsmCut(data []byte) []byte {
	if len(data) > 300 {
		return append(bytes.Clone(data[:300]), "…"...)
	}
	return data
}

// rsmChannel is one residual channel of INFRA-3862's spec v83 ("Accepted residuals"): its name,
// where the spec accepts it, and which differences pass through it.
type rsmChannel struct {
	name, from string
	admits     func(difference rsmDifference) bool
}

// rsmChannels is every residual channel the spec accepts. A difference passes the run only
// through one of them.
var rsmChannels = []rsmChannel{
	{
		name: "unique-key clashes on a project or issue key",
		from: "dispatch://INFRA-3862/spec, Design, Accepted residuals",
		// A clash is a write's refusal; a read route answers none.
		admits: func(rsmDifference) bool { return false },
	},
	{
		name: "monotonic event IDs and issue numbers",
		from: "dispatch://INFRA-3862/spec, Design, Accepted residuals",
		admits: func(difference rsmDifference) bool {
			return rsmMonotonicMembers.MatchString(difference.where) && rsmGrew(difference.before, difference.now)
		},
	},
	{
		name: "issue keys written into public text",
		from: "dispatch://INFRA-3862/spec, Design, Accepted residuals",
		// The base world writes the hidden issue's key into a public remark before the hidden
		// project exists, so that text is the same in both copies, and nothing it holds may
		// differ.
		admits: func(rsmDifference) bool { return false },
	},
}

// rsmMonotonicMembers matches the places an answer carries the event log's position, which grows
// with every event of every project: the newest event's id or sequence and a cursor past it.
var rsmMonotonicMembers = regexp.MustCompile(`^(body /(next_cursor|cursor|last_event_id|horizon|latest_event_id|head|max_id)|header (X-Dispatch-Event-Horizon|X-Dispatch-Cursor))$`)

// rsmGrew reports whether a number grew from before to now.
func rsmGrew(before, now any) bool {
	left, ok := rsmNumber(before)
	if !ok {
		return false
	}
	right, ok := rsmNumber(now)
	return ok && right > left
}

// rsmNumber is value as a number: a JSON number, or a header's decimal text.
func rsmNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case string:
		var n float64
		if _, err := fmt.Sscan(v, &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

// rsmChannelOf is the channel a difference passes through, and false where none does.
func rsmChannelOf(difference rsmDifference) (string, bool) {
	for _, channel := range rsmChannels {
		if channel.admits(difference) {
			return channel.name, true
		}
	}
	return "", false
}

// contentOf is the content the base world holds of project.
func (b rsmBase) contentOf(project string) rlsContent { return b.content[project] }
