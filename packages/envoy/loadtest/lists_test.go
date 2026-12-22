package main

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

// listsMixName is the committed route mix of dispatch://INFRA-7293's read limits.
const listsMixName = "routes-INFRA-7293.txt"

// listsRoutes are the routes of R3, each at the larger of ten times its baseline mean a second and
// 1, with the identities its rows name (the plan's table "Each route of this issue (R3)").
var listsRoutes = []struct {
	route      string
	rate       float64
	identities []identity
}{
	{"/api/v1/issues/{key}/comments", 184.0, nil},
	{"/api/v1/issues/{key}/events", 44.5, nil},
	{"/api/v1/whoami", 33.3, []identity{identityAgent, identityToken}},
	{"/api/v1/agents", 12.6, nil},
	{"/auth/whoami", 10.4, []identity{identityPerson}},
	{"/api/v1/events/log", 2.0, nil},
	{"/api/v1/me/agents/state", 1.6, []identity{identityPerson}},
	{"/api/v1/me/state", 1.0, []identity{identityPerson}},
	{"/api/v1/artifacts/{id}/comments", 1.0, nil},
	{"/api/v2/agents", 1.0, nil},
	{"/api/v2/me/marks", 1.0, []identity{identityPerson}},
	{"/api/v2/issues/{key}/comments", 1.0, nil},
	{"/api/v2/artifacts/{id}/comments", 1.0, nil},
	{"/api/v2/issues/{key}/events", 1.0, nil},
	{"/api/v2/events", 1.0, nil},
	{"/api/v2/me", 1.0, []identity{identityPerson, identityAgent, identityToken}},
}

// TestTheListsMixNamesEveryRouteOfThisIssueAtItsRate holds routes-INFRA-7293.txt to R3's routes:
// every line is a GET one of them serves, each route's lines add up to its rate a second, each
// route the table names an identity for is read with each of them, the routes of the list seed's
// big issue and big document name them by the keys the list seed gives them, and every line
// renders with no placeholder left. The lines add up to 297.4, the rate the Job's step requests.
func TestTheListsMixNamesEveryRouteOfThisIssueAtItsRate(t *testing.T) {
	t.Parallel()
	mix, err := loadRouteMix(listsMixName)
	if err != nil {
		t.Fatal(err)
	}
	patterns := make([]string, len(listsRoutes))
	for i, r := range listsRoutes {
		patterns[i] = r.route
	}
	rates := map[string]float64{}
	identities := map[string][]identity{}
	total := 0.0
	for _, rt := range mix.Routes {
		pattern, ok := dispatchRoute(rt.Template, patterns)
		if !ok {
			t.Errorf("%s is no route of R3", rt.Name)
			continue
		}
		rates[pattern] += rt.Weight
		if !slices.Contains(identities[pattern], rt.Identity) {
			identities[pattern] = append(identities[pattern], rt.Identity)
		}
		total += rt.Weight
		if path := rt.render(seedIssue{Key: "LGA-1", ArtifactID: "id"}, "LGA", "123"); strings.ContainsAny(path, "{}") {
			t.Errorf("%s leaves a placeholder in %q", rt.Name, path)
		}
	}
	for _, r := range listsRoutes {
		if got := rates[r.route]; math.Abs(got-r.rate) > 1e-9 {
			t.Errorf("GET %s is driven at %g a second, want %g", r.route, got, r.rate)
		}
		for _, want := range r.identities {
			if !slices.Contains(identities[r.route], want) {
				t.Errorf("GET %s is read as %v, want %s among them", r.route, identities[r.route], want)
			}
		}
	}
	if math.Abs(total-297.4) > 1e-9 {
		t.Errorf("the mix adds up to %g a second, want 297.4", total)
	}
	text, err := os.ReadFile(listsMixName)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/api/v1/issues/" + listseed.BigIssue + "/comments",
		"/api/v1/issues/" + listseed.BigIssue + "/comments?artifact=" + listseed.ID("anchor-document", 1),
		"/api/v1/issues/" + listseed.BigIssue + "/events",
		"/api/v2/issues/" + listseed.BigIssue + "/comments?offset=9950",
		"/api/v2/issues/" + listseed.BigIssue + "/events",
		"/api/v1/artifacts/" + listseed.ID("document", 1) + "/comments",
		"/api/v2/artifacts/" + listseed.ID("document", 1) + "/comments",
		"/api/v1/events/log?after={" + eventHeadHole + "}",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the mix reads no %s", want)
		}
	}
}

// TestATokenRouteSendsItsPersonsToken: a route of the token identity is sent with the bearer of
// one of person-0 to person-6's own agent tokens and no identity header, a person's route with
// the identity header alone, and an agent's with the stack's shared bearer; the tokens file is
// written readable by its owner alone, and one that lacks a person is refused by that person.
//
//nolint:paralleltest // it runs a server (httptest.NewServer) that the token routes send their requests to.
func TestATokenRouteSendsItsPersonsToken(t *testing.T) {
	mix := mustMix(t, "1 cli token GET /api/v1/whoami\n1 browser person GET /api/v1/me/state\n1 pod agent GET /api/v2/me\n")
	tokens := personTokens{}
	for n := range routePeople {
		tokens[listseed.Login(n)] = "dsp_token_of_" + listseed.Login(n)
	}
	path := filepath.Join(t.TempDir(), tokensFileName)
	if err := writeTokens(path, tokens); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("the tokens file's mode is %v, want 0600", info.Mode().Perm())
	}
	read, err := readTokens(path)
	if err != nil || len(read) != routePeople {
		t.Fatalf("the tokens file read back as %d tokens, %v", len(read), err)
	}

	var mu sync.Mutex
	got := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] = append(got[r.URL.Path], r.Header.Get("Authorization")+"|"+r.Header.Get("X-Dispatch-User"))
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "shared-token", 4)
	cfg := runConfig{routes: mix, tokens: read}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		for i := range mix.Routes {
			rt := &mix.Routes[i]
			_ = a.call(context.Background(), "GET", rt.render(seedIssue{}, "", ""), cfg.requestIdentity(rt, rng), nil)
		}
	}
	for _, target := range []string{"/api/v1/whoami", "/api/v1/me/state", "/api/v2/me"} {
		if len(got[target]) != 50 {
			t.Fatalf("GET %s was sent %d requests, want the 50 of the loop: the checks below read what arrived", target, len(got[target]))
		}
	}
	people := map[string]bool{}
	for _, h := range got["/api/v1/whoami"] {
		bearer, person, _ := strings.Cut(h, "|")
		login, ok := strings.CutPrefix(bearer, "Bearer dsp_token_of_")
		if !ok || person != "" || read[login] == "" {
			t.Fatalf("a token route was sent with %q, want one person's own token and no identity header", h)
		}
		people[login] = true
	}
	if len(people) < 2 {
		t.Fatalf("50 token reads were sent as %v, want the people drawn among person-0 to person-6", people)
	}
	for _, h := range got["/api/v1/me/state"] {
		if bearer, person, _ := strings.Cut(h, "|"); bearer != "" || !strings.HasPrefix(person, "person-") {
			t.Fatalf("a person's route was sent with %q, want the identity header alone", h)
		}
	}
	for _, h := range got["/api/v2/me"] {
		if h != "Bearer shared-token|" {
			t.Fatalf("an agent's route was sent with %q, want the shared bearer", h)
		}
	}
	usesToken := func(rt route) bool { return rt.Identity == identityToken }
	if !routesAny(usesToken, mix) || routesAny(usesToken, mustMix(t, "1 pod agent GET /api/v2/me\n")) {
		t.Fatal("routesAny does not tell a mix with a token route from one without")
	}

	delete(tokens, listseed.Login(3))
	if err := writeTokens(path, tokens); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokens(path); err == nil || !strings.Contains(err.Error(), "no token of person-3") {
		t.Fatalf("a tokens file without person-3's was read with %v, want a refusal naming person-3", err)
	}
}

func mustMix(t *testing.T, text string) routeMix {
	t.Helper()
	m, err := parseRouteMix("test", text)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestTheListSeedWritesTheSizesItIsAsked seeds the list seed as `loadgen seed-lists` seeds it
// (seedLists) on a database that already holds rows of its own, as the stack's database holds
// cmd/dispatch-seed's and the stack's own seed when the list seed runs, and reads its counts back
// by SQL: the roster's sessions, the asks with one ask.opened event each, the big issue's comments
// and events, the big document's comments and each person's threads and marks of each kind. The
// rows already there keep their events and counters, and the stored roster is stale, so Dispatch
// asks the listener's front for its own. listSeedSizes are c-limits' sizes.
//
//nolint:paralleltest // it writes a database of the server DISPATCH_TEST_DATABASE_URL names (storetest.Open).
func TestTheListSeedWritesTheSizesItIsAsked(t *testing.T) {
	got := listSeedSizes()
	if got.Sessions != 22890 || got.IssueComments != 10000 || got.IssueEvents != 10000 || got.DocumentComments != 10000 ||
		len(got.People) != 7 || got.People[0].Threads != 10000 || got.People[0].IssueMarks != 10000 ||
		got.People[1].Threads != 10000 || got.People[1].ThreadSessions != 10000 {
		t.Fatalf("the stack's list seed sizes are %+v, want c-limits': 22,890 sessions; 10,000 comments and 10,000 events on the big issue and 10,000 comments on the big document; "+
			"7 people, person-0 with 10,000 issue marks and 10,000 threads, person-1 with 10,000 threads to 10,000 sessions", got)
	}

	ctx := context.Background()
	db := storetest.Open(t)
	pool := db.Pool
	// A project of another seed, with an issue, its ask and that ask's ask.opened event, and a
	// counter that stands above its events, as no writer of the list seed's would leave it.
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, next_number, last_seq) values ('OT', 'Other', 'someone', 2, 7)`,
		`insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, rank, last_seq)
		 values ('OT-1', 'OT', 1, 'Other', 'todo', '{"kind":"user","id":"someone"}', now(), now(), 'r000001', 9)`,
		`insert into asks (id, issue_key, author, question, created_at)
		 values ('00000000-0000-4000-8000-000000000001', 'OT-1', '{"kind":"user","id":"someone"}', 'Other?', now())`,
		`insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		 values ('OT-1', 1, 'ask.opened', '{"kind":"user","id":"someone"}', '{"id":"00000000-0000-4000-8000-000000000001"}', false, now(), now())`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the other seed's rows: %v", err)
		}
	}
	sizes := listseed.Sizes{
		Sessions: 40, SessionEvents: 30, Asks: 20, IssueComments: 60, IssueEvents: 25, DocumentComments: 55,
		People: []listseed.Person{
			{Threads: 12, ThreadSessions: 4, IssueMarks: 9, DocumentMarks: 8, ThreadMarks: 7, MessageMarks: 3, AskMarks: 6},
			{Threads: 5, ThreadSessions: 5, IssueMarks: 2, DocumentMarks: 1, ThreadMarks: 1, MessageMarks: 1, AskMarks: 1},
		},
	}
	corpus, err := seedLists(ctx, pool, sizes)
	if err != nil {
		t.Fatal(err)
	}
	count := func(what, query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return n
	}
	type seedCount struct {
		what      string
		got, want int
	}
	checks := []seedCount{
		{"roster sessions", count("roster sessions", `select jsonb_array_length(sessions) from route_roster`), sizes.Sessions},
		{"stale stored rosters", count("stale stored rosters", `select count(*) from route_roster where expires_at <= sent_at`), 1},
		{"asks", count("asks", `select count(*) from asks where issue_key is distinct from 'OT-1'`), sizes.Asks + 2},
		{"ask.opened events of the seed's asks", count("ask.opened events", `select count(*) from events where type = 'ask.opened' and payload->>'id' = any($1::text[])`, append(append([]string(nil), corpus.Asks...), corpus.IssueAsk, corpus.DocumentAsk)), sizes.Asks + 2},
		{"the other seed's ask.opened events", count("the other seed's events", `select count(*) from events where issue_key = 'OT-1'`), 1},
		{"the other project's counter", count("the other project's counter", `select last_seq from projects where key = 'OT'`), 7},
		{"the other issue's counter", count("the other issue's counter", `select last_seq from issues where key = 'OT-1'`), 9},
		{"the big issue's comments", count("issue comments", `select count(*) from comments where issue_key = $1`, listseed.BigIssue), sizes.IssueComments},
		{"the big issue's events", count("issue events", `select count(*) from events where issue_key = $1 and type <> 'ask.opened'`, listseed.BigIssue), sizes.IssueEvents},
		{"the big document's comments", count("document comments", `select count(*) from comments where artifact_id = $1`, corpus.BigDocument), sizes.DocumentComments},
		{"the sessions' events", count("session events", `select count(*) from events where project_key = $1`, listseed.SecondProject), sizes.SessionEvents},
	}
	for index, person := range sizes.People {
		login := listseed.Login(index)
		checks = append(checks,
			seedCount{login + "'s threads", count("threads", `select count(*) from messages where author->>'id' = $1 and in_reply_to is null`, login), person.Threads},
			seedCount{login + "'s issue marks", count("issue marks", `select count(*) from user_issue_state where login = $1`, login), person.IssueMarks},
			seedCount{login + "'s document marks", count("document marks", `select count(*) from user_document_reads where login = $1`, login), person.DocumentMarks},
			seedCount{login + "'s thread marks", count("thread marks", `select count(*) from user_threads where login = $1 and kind = 'comment'`, login), person.ThreadMarks},
			seedCount{login + "'s message marks", count("message marks", `select count(*) from user_agent_thread_dismissed where login = $1`, login), person.MessageMarks},
			seedCount{login + "'s ask marks", count("ask marks", `select count(*) from user_ask_snooze where login = $1`, login), person.AskMarks},
		)
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.what, c.got, c.want)
		}
	}
	var roster []json.RawMessage
	if err := pool.QueryRow(ctx, `select sessions from route_roster`).Scan(&roster); err != nil || len(roster) != len(corpus.Sessions) {
		t.Fatalf("the stored roster holds %d sessions (%v), want the corpus's %d", len(roster), err, len(corpus.Sessions))
	}
}
