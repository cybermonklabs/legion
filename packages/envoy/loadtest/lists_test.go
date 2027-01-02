package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

const listsMixName = "routes-INFRA-7293.txt"

var listsRoutes = []struct {
	route      string
	rate       float64
	identities []requestReader
	trees      bool
}{
	{"/api/v2/issues/{key}/comments", 153.8, []requestReader{identityAgent, identityToken}, true},
	{"/api/v2/issues/{key}/comment-threads", 61.3, nil, true},
	{"/api/v2/issues/{key}/events", 45.5, nil, true},
	{"/api/v2/me", 34.3, []requestReader{identityPerson, identityAgent, identityToken}, false},
	{"/api/v2/agents", 152.2, nil, false},
	{"/auth/whoami", 10.4, []requestReader{identityPerson}, false},
	{"/api/v2/events", 3.0, nil, true},
	{"/api/v2/me/marks", 21.8, []requestReader{identityPerson}, false},
	{"/api/v2/artifacts/{id}/comments", 26.5, nil, true},
}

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
	rates, treesRates := map[string]float64{}, map[string]float64{}
	identities := map[string][]requestReader{}
	total := 0.0
	for _, rt := range mix.Routes {
		pattern, ok := dispatchRoute(rt.Template, patterns)
		if !ok {
			t.Errorf("%s is no route of R3", rt.Name)
			continue
		}
		rates[pattern] += rt.Weight
		if rt.Trees {
			treesRates[pattern] += rt.Weight
		}
		if !slices.Contains(identities[pattern], rt.Identity) {
			identities[pattern] = append(identities[pattern], rt.Identity)
		}
		total += rt.Weight
		if path := rt.render(seedIssue{Key: "LGA-1", ArtifactID: "id"}, "LGA", nil, "123"); strings.ContainsAny(path, "{}") {
			t.Errorf("%s leaves a placeholder in %q", rt.Name, path)
		}
	}
	for _, r := range listsRoutes {
		if got := rates[r.route]; math.Abs(got-r.rate) > 1e-9 {
			t.Errorf("GET %s is driven at %g a second, want %g", r.route, got, r.rate)
		}
		wantTrees := 0.0
		if r.trees {
			wantTrees = r.rate / 2
		}
		if got := treesRates[r.route]; math.Abs(got-wantTrees) > 1e-9 {
			t.Errorf("GET %s is asked for display trees at %g a second, want %g", r.route, got, wantTrees)
		}
		for _, want := range r.identities {
			if !slices.Contains(identities[r.route], want) {
				t.Errorf("GET %s is read as %v, want %s among them", r.route, identities[r.route], want)
			}
		}
	}
	if math.Abs(total-508.8) > 1e-9 {
		t.Errorf("the mix adds up to %g a second, want 508.8", total)
	}

	sizes := listSeedSizes()
	anchored := 0
	for n := 1; n <= sizes.IssueComments; n++ {
		if n%25 != 0 && n%4 != 0 {
			anchored++
		}
	}
	const productionRosterPages = 12
	pagesOf := func(rows int) int { return (rows + listPageRows - 1) / listPageRows }
	bigDocument := "/api/v2/artifacts/" + listseed.ID("document", 1) + "/comments?limit=200"
	for list, want := range map[string]struct {
		rows int
		rate float64
	}{
		"/api/v2/issues/" + listseed.BigIssue + "/comments?limit=200":                                                    {sizes.IssueComments, 0.4 * float64(pagesOf(sizes.IssueComments))},
		"/api/v2/issues/" + listseed.BigIssue + "/comments?artifact=" + listseed.ID("anchor-document", 1) + "&limit=200": {anchored, 0.3 * float64(pagesOf(anchored))},
		bigDocument:                             {sizes.DocumentComments, 0.5 * float64(pagesOf(sizes.DocumentComments))},
		"/api/v2/me/marks?kind=agent&limit=200": {sizes.People[1].ThreadSessions, 1.6 / routePeople * float64(pagesOf(sizes.People[1].ThreadSessions)-1)},
		"/api/v2/me/marks?kind=issue&limit=200": {sizes.People[0].IssueMarks, 1.0 / routePeople * float64(pagesOf(sizes.People[0].IssueMarks)-1)},
	} {
		pages := pagesOf(want.rows)
		read := listPagesOf(mix, list, "&offset=")
		sum := 0.0
		for _, page := range []int{0, (pages - 1) / 2, pages - 1} {
			at := strconv.Itoa(page * listPageRows)
			if math.Abs(read[at]-want.rate/3) > 0.16 {
				t.Errorf("page %d of the %d of %s is read %g times a second, want a third of %g", page+1, pages, list, read[at], want.rate)
			}
			sum += read[at]
		}
		if len(read) != 3 || math.Abs(sum-want.rate) > 1e-9 {
			t.Errorf("the pages of %s are read as %v, want its first, middle and last at %g a second together", list, read, want.rate)
		}
	}
	const roster = "/api/v2/agents?limit=200&sort=session_id"
	rosterPages := listPagesOf(mix, roster, "")
	if len(rosterPages) != 3 {
		t.Errorf("the pages of %s are read as %v, want three", roster, rosterPages)
	}
	for at, rate := range rosterPages {
		if math.Abs(rate-12.6*productionRosterPages/3) > 1e-9 {
			t.Errorf("%s%s is read %g times a second, want a third of %g", roster, at, rate, 12.6*productionRosterPages)
		}
	}
	text, err := os.ReadFile(listsMixName)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/api/v2/issues/" + listseed.BigIssue + "/comments?offset=5000",
		"/api/v2/issues/" + listseed.BigIssue + "/comments?offset=9950",
		"/api/v2/issues/" + listseed.BigIssue + "/comment-threads",
		"/api/v2/issues/" + listseed.BigIssue + "/events",
		"/api/v2/artifacts/" + listseed.ID("document", 2) + "/comments",
		"/api/v2/events?after={" + eventHeadHole + "}",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the mix reads no %s", want)
		}
	}
}

func listPagesOf(mix routeMix, list, position string) map[string]float64 {
	read := map[string]float64{}
	for _, rt := range mix.Routes {
		if rest, ok := strings.CutPrefix(rt.Template, list); ok {
			if at, ok := strings.CutPrefix(rest, position); ok {
				read[at] += rt.Weight
			}
		}
	}
	return read
}

func TestEveryCommittedRouteMixSendsWholePathsOfAPIV2(t *testing.T) {
	t.Parallel()
	const specLoop, sensitivity = "routes-spec-loop-2026-11-03.txt", "routes-spec-loop-sensitivity-2026-11-07.txt"
	loop := &loopSeed{Project: "LOOP", SearchTerms: []string{"alpha beta"}, StatusTerms: []string{"needs review"}, Proposals: []loopSeedProposal{{
		Key: "LOOP-1", IDs: 1, Parts: []loopSeedPart{{ArtifactID: "part", Slug: "intro.md"}}, ReviewPages: []loopSeedPage{{ArtifactID: "review-page"}}, ReviewIndex: "review-index",
	}}}
	loop.prepare()
	one := func(id string) []string { return []string{id} }
	polls := &pollsSeed{QmapDocBlocks: one("blocks"), QmapDocCopies: one("copy"), QmapDocPlain: one("plain"), QmapAsk: one("ask"), QmapComment: one("comment"),
		QmapMessage: one("message"), AnswersSessionEmpty: one("ses-empty"), AnswersSessionFull: one("ses-full")}
	ids := &routeSeedIDs{AskIDs: []string{"ask"}, CommentIDs: []string{"comment"}, DocIDs: []string{"document"}, RefTargets: []string{"dispatch://LGA-1"},
		LargestAskID: "largest-ask", LargestCommentID: "largest-comment", LargestAsksKey: "LGA-2"}
	for i := range largestReferenceCount {
		ids.LargestRefTargets = append(ids.LargestRefTargets, fmt.Sprintf("dispatch://LGA-%d", i+3))
	}
	issue := seedIssue{Key: "LGA-1", ArtifactID: "artifact-1"}
	fromIssue := func(rt route, rng *rand.Rand) string { return rt.render(issue, "LGA", rng, "123") }
	for file, tc := range map[string]struct {
		seed   *loopSeed
		old    []string
		render func(route, *rand.Rand) string
	}{
		"":                       {nil, []string{"/api/v1/issues"}, fromIssue},
		"routes-conditional.txt": {nil, []string{"/api/v1/issues"}, fromIssue},
		listsMixName:             {nil, []string{"/auth/whoami"}, fromIssue},
		"routes-read-limits.txt": {nil, nil, func(rt route, rng *rand.Rand) string {
			rt.seedIDs = ids
			return fromIssue(rt, rng)
		}},
		"routes-polls.txt": {nil, nil, func(rt route, rng *rand.Rand) string { return rt.renderPolls(issue, "LGA", polls, rng, "123") }},
		specLoop:           {loop, nil, func(rt route, rng *rand.Rand) string { return rt.renderLoop(loop, 0, rng, "123") }},
		sensitivity:        {loop, nil, func(rt route, rng *rand.Rand) string { return rt.renderLoop(loop, 0, rng, "123") }},
	} {
		t.Run(cmp.Or(file, defaultRouteMixName), func(t *testing.T) {
			mix, err := loadRouteMix(file)
			if err != nil {
				t.Fatal(err)
			}
			if len(mix.Routes) == 0 {
				t.Fatal("the mix sends no requests")
			}
			if err := checkRouteMixSeed(mix, tc.seed); err != nil && !mix.usesPolls() {
				t.Fatalf("the mix needs another seed: %v", err)
			}
			var old []string
			for _, rt := range mix.Routes {
				path := tc.render(rt, rand.New(rand.NewPCG(1, 2)))
				if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{} ") {
					t.Errorf("%s sends an unresolved request path %q", rt.Name, path)
				}
				if route := routeTemplatePath(rt.Template); !strings.HasPrefix(route, "/api/v2/") {
					old = append(old, route)
				}
			}
			if !slices.Equal(old, tc.old) {
				t.Errorf("the mix reads %q outside /api/v2, want %q", old, tc.old)
			}
		})
	}
}

func TestATokenRouteSendsItsPersonsToken(t *testing.T) {
	t.Parallel()
	mix := mustMix(t, "1 cli token GET /api/v2/agents\n1 browser person GET /api/v2/me/marks\n1 pod agent GET /api/v2/me\n")
	tokens := personTokens{}
	for n := range routePeople {
		tokens[routePerson(n)] = "dsp_token_of_" + routePerson(n)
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
			_ = a.call(context.Background(), "GET", rt.render(seedIssue{}, "", nil, ""), cfg.requestIdentity(rt, rng), nil)
		}
	}
	for _, target := range []string{"/api/v2/agents", "/api/v2/me/marks", "/api/v2/me"} {
		if len(got[target]) != 50 {
			t.Fatalf("GET %s was sent %d requests, want the 50 of the loop: the checks below read what arrived", target, len(got[target]))
		}
	}
	people := map[string]bool{}
	for _, h := range got["/api/v2/agents"] {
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
	for _, h := range got["/api/v2/me/marks"] {
		if bearer, person, _ := strings.Cut(h, "|"); bearer != "" || !strings.HasPrefix(person, "person-") {
			t.Fatalf("a person's route was sent with %q, want the identity header alone", h)
		}
	}
	for _, h := range got["/api/v2/me"] {
		if h != "Bearer shared-token|" {
			t.Fatalf("an agent's route was sent with %q, want the shared bearer", h)
		}
	}
	if !routesUse(identityToken, mix) || routesUse(identityToken, mustMix(t, "1 pod agent GET /api/v2/me\n")) {
		t.Fatal("routesUse does not tell a mix with a token route from one without")
	}

	delete(tokens, routePerson(3))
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

func TestTheListSeedWritesTheSizesItIsAsked(t *testing.T) {
	t.Parallel()
	got := listSeedSizes()
	if got.Sessions != 22890 || got.IssueComments != 10000 || got.IssueEvents != 10000 || got.DocumentComments != 10000 ||
		len(got.People) != routePeople || got.People[0].Threads != 10000 || got.People[0].IssueMarks != 10000 ||
		got.People[1].Threads != 10000 || got.People[1].ThreadSessions != 10000 {
		t.Fatalf("the stack's list seed sizes are %+v, want c-limits': 22,890 sessions; 10,000 comments and 10,000 events on the big issue and 10,000 comments on the big document; "+
			"7 people, person-0 with 10,000 issue marks and 10,000 threads, person-1 with 10,000 threads to 10,000 sessions", got)
	}

	ctx := context.Background()
	db := storetest.Open(t)
	pool := db.Pool
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, next_number, last_seq) values ('OT', 'Other', 'someone', 2, 7)`,
		`insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, rank, last_seq)
		 values ('OT-1', 'OT', 1, 'Other', 'todo', '{"kind":"user","id":"someone"}', now(), now(), 'r000001', 9)`,
		`insert into asks (id, issue_key, author, question, created_at)
		 values ('00000000-0000-4000-8000-000000000001', 'OT-1', '{"kind":"user","id":"someone"}', 'Other?', now())`,
		`with written as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			 values ('OT-1', 1, 'ask.opened', '{"kind":"user","id":"someone"}', '{"id":"00000000-0000-4000-8000-000000000001"}', false, now())
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written`,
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

func TestTheListsMixPagesTheAgentsAtFullPagesOfTheRosterFront(t *testing.T) {
	t.Parallel()
	mix, err := loadRouteMix(listsMixName)
	if err != nil {
		t.Fatal(err)
	}
	const registered = 1000
	synthetic := make([]string, listSeedSizes().Sessions-registered)
	for i := range synthetic {
		synthetic[i] = listseed.SessionID(i)
	}
	pages := 0
	for _, rt := range mix.Routes {
		target, err := url.Parse(rt.render(seedIssue{}, "", nil, ""))
		if err != nil {
			t.Fatal(err)
		}
		query := target.Query()
		if target.Path != "/api/v2/agents" || !query.Has("after") {
			continue
		}
		pages++
		limit, err := strconv.Atoi(query.Get("limit"))
		if err != nil {
			t.Fatal(err)
		}
		at := slices.Index(synthetic, query.Get("after"))
		if query.Get("sort") != "session_id" || at < 0 || len(synthetic)-at-1 < limit {
			t.Errorf("%s does not read a full page after a session of the roster front in the order of session_id", rt.Name)
		}
	}
	if pages != 2 {
		t.Errorf("the mix reads %d pages of the agents after the first, want 2", pages)
	}
}
