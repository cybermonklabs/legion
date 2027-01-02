package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func changedDrawer(t *testing.T, url string, doc mixDocument, rec copyRecord, changes ...string) (*mixRun, *mixDrawer) {
	t.Helper()
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, changes: changes}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	pools, err := loadMixPools(context.Background(), url, s)
	if err != nil {
		t.Fatal(err)
	}
	if s, err = planMixSetup(o, doc, "", rec, "", pools); err != nil {
		t.Fatal(err)
	}
	return newMixRun(s, newLogger("test", io.Discard)), newMixDrawer(s, []string{traceSession}, 7159, nil)
}

func itemReadRoute(mount, caller string, keys ...mixKeySpread) mixRoute {
	route := targetRoute(mount, caller, map[string]float64{"2xx": 1000})
	route.Kind, route.Keys = kindRead, keys
	return route
}

func copyValue(t *testing.T, database *store.Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func copyExec(t *testing.T, database *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func waitForRows(t *testing.T, database *store.Store, what string, atLeast int, from string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+from).Scan(&rows); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return rows, rows >= atLeast
	})
}

type citedItems struct {
	refs, reads, ids []string
}

func seedCitedItems(t *testing.T, database *store.Store, handler http.Handler, project string) citedItems {
	t.Helper()
	issue := project + "-1"
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": project, "name": "Reads of " + project})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": project, "title": "The cited issue", "spec": "# Cited\n\nThe cited paragraph.\n"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", "alice", map[string]any{"body": "The cited comment."})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", "alice", map[string]any{"question": "Cite this ask?", "urgency": "low",
		"options": []map[string]any{{"label": "Yes", "description": "Cite it."}}})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", "alice", map[string]any{"body": "The cited message."})
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", "alice", map[string]any{"name": "charter.md", "content": "# Charter\n\nThe cited document.\n"})
	comment := copyValue(t, database, `select id::text from comments where issue_key = $1`, issue)
	ask := copyValue(t, database, `select id::text from asks where issue_key = $1`, issue)
	message := copyValue(t, database, `select id::text from messages where issue_key = $1`, issue)
	charter := copyValue(t, database, `select slug from artifacts where issue_key is null and project_key = $1 and slug like 'charter%'`, project)
	block := "dispatch://" + issue + "/spec#b-" + text.EncodeBlockID(copyValue(t, database,
		`select b.block_id from document_blocks b join artifacts a on a.id = b.artifact_id where a.issue_key = $1 and b.type = 'paragraph'`, issue))
	return citedItems{
		refs: []string{"dispatch://" + issue, block, "dispatch://" + issue + "/comment/" + comment, "dispatch://" + issue + "/ask/" + ask,
			"dispatch://" + issue + "/message/" + message, "dispatch://" + project + "/artifact/" + charter},
		reads: []string{"/api/v1/issues/" + issue + "/summary", "/api/v1/references?" + url.Values{"to": {block}, "view": {"node"}}.Encode(),
			"/api/v1/comments/" + comment, "/api/v1/asks/" + ask, "/api/v1/issues/" + issue + "/messages/" + message,
			"/api/v1/projects/" + project + "/artifacts/" + charter + "/summary"},
		ids: []string{comment, ask, message, project + "-", "/" + project + "/"},
	}
}

func seedSearchDay(t *testing.T, database *store.Store, daysAgo, records int, caller, filters string) {
	t.Helper()
	copyExec(t, database, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters,
			keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version)
		select gen_random_uuid(), (date_trunc('day', now() at time zone 'utc') - make_interval(days => $1) + n * interval '1 minute') at time zone 'utc',
			'/api/v1/search', $3, 'alice', 'Mozilla/5.0', 'seeded words', false, $4::jsonb, false, 20, 0, 0, false, 'keyword', '{}', '{}', '[]'::jsonb, 1000, 'ok', 200, 'seeded'
		from generate_series(1, $2::int) n`, daysAgo, records, caller, filters)
}

func answeredRead[T any](t *testing.T, answer *httptest.ResponseRecorder, req mixRequest) T {
	t.Helper()
	var body T
	if answer.Code != http.StatusOK {
		t.Fatalf("%s answered %d: %.500s", req.path, answer.Code, answer.Body.String())
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s answered %.500s: %v", req.path, answer.Body.String(), err)
	}
	return body
}

func TestTheReplaysReadsNameItemsTheCopyHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	hidden := seedCitedItems(t, database, handler, "PV")
	cited := seedCitedItems(t, database, handler, "RD")
	for _, project := range []string{"PV", "RD"} {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": project, "title": "The citing issue",
			"spec": "# Citing\n\n" + strings.Join(slices.Concat(cited.refs, hidden.refs), "\n\n") + "\n"})
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/RD-2/comments", "alice", map[string]any{"body": "Alice's second comment."})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/RD-2/comments", "bob", map[string]any{"body": "Bob's comment."})
	for range 4 {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/PV-2/comments", "carol", map[string]any{"body": "Carol's private comment."})
	}
	waitForRows(t, database, "the references of the citing specs", 24, `refs r join artifacts a on a.id::text = r.from_id
		where r.from_kind = 'artifact' and a.issue_key in ('PV-2', 'RD-2')`)
	waitForRows(t, database, "the block links of the citing specs", 4, `block_refs r join artifacts a on a.id = r.artifact_id
		where r.to_kind = 'block' and a.issue_key in ('PV-2', 'RD-2')`)
	waitForRows(t, database, "the authors of the comments", 8, `graph_tuples where kind = 'authored_by' and from_kind = 'comment' and asserted`)
	copyExec(t, database, `insert into user_threads (login, thread_id, kind, project_key, read_through) values ('alice', gen_random_uuid(), 'comment', 'RD', now())`)
	const shown, everyProject = `{"projects":["RD"],"project_count":1}`, `{}`
	seedSearchDay(t, database, 9, 1, "user", shown)
	seedSearchDay(t, database, 2, 550, "user", shown)
	seedSearchDay(t, database, 2, 60, "user", everyProject)
	seedSearchDay(t, database, 1, 3, "token", shown)
	seedSearchDay(t, database, 0, 1, "session", everyProject)
	seedSearchDay(t, database, 0, 2, "user", everyProject)
	seedSearchDay(t, database, 0, 2, "user", `{"projects":["PV"],"project_count":1}`)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if pages, err := loadMixSearchPages(ctx, conn.Conn(), 100, nil); err != nil || len(pages) != 9 {
		t.Fatalf("with every project public the replay reads %d pages of search records (%v), want 9", len(pages), err)
	}
	copyExec(t, database, `update projects set visibility = 'private' where key = 'PV'`)

	_, d := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), mixDocument{Schema: mixSchema, Routes: []mixRoute{
		itemReadRoute("GET /api/v1/block-links", accesslog.KindSession),
		itemReadRoute("GET /api/v2/block-links", accesslog.KindSession),
		itemReadRoute("GET /api/v1/reference-reads", accesslog.KindSession),
		itemReadRoute("GET /api/v2/reference-reads", accesslog.KindSession),
		itemReadRoute("GET /api/v1/search-records", accesslog.KindSession),
		itemReadRoute("GET /api/v2/search-records", accesslog.KindSession),
		itemReadRoute("GET /api/v1/people/{login}/nodes", mixPersonKind, spreadOf("login", []string{"login-1", "login-2"})),
	}}, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "RD", Issues: 2}}})
	d.s.moveAddresses(routesOfTheServer())
	for _, route := range []string{"block-links", "reference-reads"} {
		v1, v2 := d.s.pools.itemQueries["GET /api/v1/"+route], d.s.pools.itemQueries["GET /api/v2/"+route]
		if len(v1) == 0 || len(v2) == 0 || &v1[0] != &v2[0] {
			t.Errorf("the two versions of %s draw from lists of %d and %d, want one list made once", route, len(v1), len(v2))
		}
	}
	servers := &mixSetup{listText: serversClauses(t)}
	for name, list := range map[string]struct {
		load func(context.Context, *pgx.Conn, *mixSetup) ([]string, error)
		got  []string
	}{
		"the block links":           {loadMixBlockLinks, d.s.pools.itemQueries["GET /api/v1/block-links"]},
		"the reference reads":       {loadMixReferenceReads, d.s.pools.itemQueries["GET /api/v1/reference-reads"]},
		"the people with a comment": {loadMixCommenters, d.s.pools.commenters},
	} {
		if want, err := list.load(ctx, conn.Conn(), servers); err != nil || len(want) == 0 || !slices.Equal(list.got, want) {
			t.Errorf("%s are %v, and by the server's clauses %v (%v)", name, list.got, want, err)
		}
	}

	paths, reads, people := map[string]map[string]bool{}, map[string]bool{}, map[string]bool{}
	records := map[string]map[string]bool{}
	r := rand.New(rand.NewPCG(7159, 5))
	for range 2000 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("the replay skipped a read of %s", req.entry.Name)
		}
		mount := req.entry.Name
		if paths[mount] == nil {
			paths[mount], records[mount] = map[string]bool{}, map[string]bool{}
		}
		if paths[mount][req.path] {
			continue
		}
		paths[mount][req.path] = true
		decoded, err := url.QueryUnescape(req.path)
		if err != nil {
			t.Fatal(err)
		}
		if decoded, err = url.QueryUnescape(decoded); err != nil {
			t.Fatal(err)
		}
		for _, id := range hidden.ids {
			if strings.Contains(decoded, id) {
				t.Errorf("%s names %s of a private project", req.path, id)
			}
		}
		answer := sendAsTheReplay(t, ctx, handler, req)
		switch {
		case strings.HasSuffix(mount, "/block-links"):
			got := answeredRead[struct {
				Links []json.RawMessage `json:"links"`
				Items []json.RawMessage `json:"items"`
			}](t, answer, req)
			links := got.Links
			if strings.HasPrefix(req.path, "/api/v2/") {
				links = got.Items
			}
			if len(links) == 0 {
				t.Errorf("%s answered no link: %s", req.path, answer.Body.String())
			}
		case strings.HasSuffix(mount, "/reference-reads"):
			for _, member := range answeredRead[struct {
				Items []struct {
					Read   string          `json:"read"`
					Status int             `json:"status"`
					Body   json.RawMessage `json:"body"`
				} `json:"items"`
			}](t, answer, req).Items {
				reads[member.Read] = true
				if member.Status != http.StatusOK {
					t.Errorf("the member %s answered %d: %s", member.Read, member.Status, member.Body)
				}
			}
		case strings.HasSuffix(mount, "/search-records"):
			for _, record := range answeredRead[struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
			}](t, answer, req).Items {
				records[mount][record.ID] = true
			}
		default:
			got := answeredRead[struct {
				Person string `json:"person"`
				Total  int    `json:"total"`
			}](t, answer, req)
			people[got.Person] = true
			if got.Total == 0 {
				t.Errorf("%s answered no node", req.path)
			}
		}
	}
	for _, read := range cited.reads {
		if !reads[read] {
			t.Errorf("no read of references named %s; they named %v", read, sortedKeys(reads))
		}
	}
	if got := sortedKeys(people); !slices.Equal(got, []string{"alice", "bob"}) {
		t.Errorf("the pages read are those of %v, want alice and bob", got)
	}
	if top := d.s.pools.commenters; !slices.Equal(top, []string{"alice", "bob"}) {
		t.Errorf("the people by comments are %v, want alice and then bob", top)
	}
	for mount, pages := range map[string]int{"GET /api/v1/search-records": 7, "GET /api/v2/search-records": 3} {
		if len(paths[mount]) != pages || len(records[mount]) != 553 {
			t.Errorf("%s read %d records on %d pages, want 553 on %d", mount, len(records[mount]), len(paths[mount]), pages)
		}
	}
}

func TestTheReplaysReferenceReadsStayWithinOneRequest(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"/api/v1/issues/RD-1/summary", "/api/v1/projects/RD/artifacts/" + strings.Repeat("a", 200) + "/summary"} {
		sent := 0
		for _, batch := range mixReadBatches(slices.Repeat([]string{read}, 1000)) {
			query, err := url.ParseQuery(batch)
			if err != nil {
				t.Fatal(err)
			}
			if len(query["read"]) > contracts.ReferenceTargetsMax || len(batch) > mixReferenceReadQueryChars {
				t.Errorf("one request carries %d reads in %d characters", len(query["read"]), len(batch))
			}
			sent += len(query["read"])
		}
		if sent != 1000 {
			t.Errorf("the requests carry %d of 1000 reads", sent)
		}
	}
}

func TestTheReplaysSessionReadsNameRegisteredSessions(t *testing.T) {
	t.Parallel()
	const registered = 120
	database := storetest.Open(t)
	rows := make([]listenerwire.SessionInfo, registered)
	for i := range rows {
		rows[i] = listenerwire.SessionInfo{SessionID: sessionID(i), State: "live", Title: "Session", Dir: "/work", MachineID: "machine", Host: "host",
			Capabilities: []string{}, Topics: []string{}, Roles: []string{}, LastSeen: time.Now().UnixMilli()}
	}
	roster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	}))
	t.Cleanup(roster.Close)
	handler := newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) { in.EnvoyURL = roster.URL })

	small := itemReadRoute("GET /api/v1/agents/states", accesslog.KindSession)
	small.AnswerBytes = mixBytes{P50: 0, P95: 3553}
	large := itemReadRoute("GET /api/v2/agents/states", accesslog.KindSession)
	large.AnswerBytes = mixBytes{P50: 200_000, P95: 200_000}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{small, large,
		itemReadRoute("GET /api/v1/agents/pods", accesslog.KindSession), itemReadRoute("GET /api/v2/agents/pods", accesslog.KindSession)}}
	doc.Sessions.Day.Peak = registered
	_, planned := changedDrawer(t, isolatedTestDatabaseURL(t, t.Context(), database), doc, copyRecord{Multiple: 1})
	d := newMixDrawer(planned.s, planned.s.sessionIDs(), 7159, nil)

	readers, sizes := map[string]string{}, map[string]map[int]bool{}
	r := rand.New(rand.NewPCG(7159, 6))
	for range 600 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("the replay skipped a read of %s", req.entry.Name)
		}
		_, raw, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		ids := query["id"]
		if distinct := slices.Compact(slices.Sorted(slices.Values(ids))); len(ids) == 0 || len(ids) > contracts.KnownSessionsMax || len(distinct) != len(ids) {
			t.Fatalf("%s names %d ids, %d of them distinct", req.entry.Name, len(ids), len(distinct))
		}
		if sizes[req.entry.Name] == nil {
			sizes[req.entry.Name] = map[int]bool{}
		}
		sizes[req.entry.Name][len(ids)] = true
		total := answeredRead[struct {
			Total int `json:"total"`
		}](t, sendAsTheReplay(t, t.Context(), handler, req), req).Total
		if !strings.HasSuffix(req.entry.Route, "/agents/states") {
			continue
		}
		if total != len(ids) {
			t.Errorf("%s answered %d of the %d sessions it names", req.path, total, len(ids))
		}
		poller := req.entry.Name + " " + req.reader
		if before, polled := readers[poller]; polled && before != req.path {
			t.Errorf("%s asked for %s and then for %s", poller, before, req.path)
		}
		readers[poller] = req.path
	}
	distinct := map[string]bool{}
	for _, path := range readers {
		distinct[path] = true
	}
	if len(distinct) < registered/2 {
		t.Errorf("%d readers asked for %d sets of sessions", len(readers), len(distinct))
	}
	for name, want := range map[string][]int{"GET /api/v1/agents/pods": {20, 100}, "GET /api/v2/agents/pods": {20, 100}, "GET /api/v2/agents/states": {100}} {
		var got []int
		for size := range sizes[name] {
			got = append(got, size)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%s names %v sessions, want %v", name, got, want)
		}
	}
	for size := range sizes["GET /api/v1/agents/states"] {
		if size > 3553/mixAgentStateRowBytes {
			t.Errorf("GET /api/v1/agents/states names %d sessions, more than an answer of 3,553 bytes holds", size)
		}
	}
}

func TestTheReplaysForwardMergeReadsNameAnApprovedHeadAndALaterOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	worker := httptest.NewServer(&stubMergeWindow{latency: time.Millisecond, lg: log.New(io.Discard, "", 0)})
	t.Cleanup(worker.Close)
	_, pemText := githubtest.Key(t)
	handler := newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) {
		in.App = &auth.AppConfig{ID: 4242, ClientID: "Iv1.reads", PEM: pemText}
		in.GitHubAPIBase = github.URL
		in.ConflictWorker = conflicts.NewClient(worker.URL, worker.Client())
	})
	approved, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for number, review := range []struct{ state, commit string }{{"APPROVED", approved}, {"APPROVED", head}, {"CHANGES_REQUESTED", approved}, {"APPROVED", "head-1"}} {
		copyExec(t, database, `insert into pull_request_heads (repo, number, head_sha, base_ref, state) values ('acme/widgets', $1, $2, 'main', 'open')`, number+1, head)
		copyExec(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
			values ('acme/widgets', $1::int, 'alice', $1::int, $2, $3, now())`, number+1, review.state, review.commit)
	}
	_, d := changedDrawer(t, isolatedTestDatabaseURL(t, t.Context(), database), mixDocument{Schema: mixSchema, Routes: []mixRoute{
		itemReadRoute("GET /api/v2/repositories/{owner}/{repo}/forward-merge", accesslog.KindSession, spreadOf("owner", []string{"owner-2"}), spreadOf("repo", []string{"repo-2"}))}},
		copyRecord{Multiple: 1})
	r := rand.New(rand.NewPCG(7159, 7))
	for range 20 {
		req, ok := d.draw(r)
		if want := "/api/v2/repositories/acme/widgets/forward-merge?base=main&from=" + approved + "&to=" + head; !ok || req.path != want {
			t.Fatalf("the replay sends %s, want %s", req.path, want)
		}
		got := answeredRead[struct {
			Read   bool   `json:"read"`
			Reason string `json:"reason"`
		}](t, sendAsTheReplay(t, t.Context(), handler, req), req)
		if !got.Read {
			t.Fatalf("%s read no pair: %s", req.path, got.Reason)
		}
	}
}

func TestTheReplaysMembershipReadsAskForEveryMember(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	issuer := oidctest.New(t)
	key := oidctest.NewES256Key(t, "replay-service")
	issuer.Publish(key)
	verifier := oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer.URL()}}, testMintAudience)
	if err := verifier.Discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	handler := newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) {
		in.OIDC = verifier
		in.AccessAccounts = []core.ServiceSubject{{Subject: testRunnerSubject}}
	})
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "RD", "name": "Reads"})
	_, d := changedDrawer(t, isolatedTestDatabaseURL(t, t.Context(), database), mixDocument{Schema: mixSchema, Routes: []mixRoute{
		itemReadRoute("GET /api/v1/projects/{key}/membership", accesslog.KindService, spreadOf("key", []string{"RD"})),
		itemReadRoute("GET /api/v2/projects/{key}/membership", accesslog.KindService, spreadOf("key", []string{"RD"}))}},
		copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "RD", Issues: 1}}})
	token := issuer.Mint(t, key, issuer.Claims(testRunnerSubject, testMintAudience))
	r := rand.New(rand.NewPCG(7159, 8))
	sent := map[string]bool{}
	for range 40 {
		req, ok := d.draw(r)
		if !ok || !strings.HasSuffix(req.path, "/projects/RD/membership") {
			t.Fatalf("the replay sends %s", req.path)
		}
		read := httptest.NewRequestWithContext(t.Context(), req.method, req.path, nil)
		read.Header.Set("Authorization", "Bearer "+token)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, read)
		answeredRead[map[string]any](t, answer, req)
		sent[req.path] = true
	}
	if len(sent) != 2 {
		t.Errorf("the replay sent %v, want the route of each version", sortedKeys(sent))
	}
}

func TestTheReplayRefusesTheReadsWhoseItemsTheCopyLacks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	reasons := map[string]string{
		"GET /api/v1/block-links":                               "the copy holds none",
		"GET /api/v2/block-links":                               "the copy holds none",
		"GET /api/v1/reference-reads":                           "the copy holds none",
		"GET /api/v2/reference-reads":                           "the copy holds none",
		"GET /api/v1/search-records":                            "the copy holds none",
		"GET /api/v2/search-records":                            "the copy holds none",
		"GET /api/v1/people/{login}/nodes":                      "the copy holds none",
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge": "the copy holds no pull request with both",
	}
	needNone := []string{"GET /api/v1/agents/states", "GET /api/v2/agents/states", "GET /api/v1/agents/pods", "GET /api/v2/agents/pods",
		"GET /api/v1/projects/{key}/membership", "GET /api/v2/projects/{key}/membership"}
	doc := mixDocument{Schema: mixSchema}
	doc.Sessions.Day.Peak = 4
	for _, mount := range append(sortedKeys(reasons), needNone...) {
		doc.Routes = append(doc.Routes, itemReadRoute(mount, accesslog.KindSession))
	}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "RD", Issues: 1}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}
	first, err := planMixSetup(o, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the plan made before the copy is read refuses: %v", err)
	}
	pools, err := loadMixPools(context.Background(), isolatedTestDatabaseURL(t, t.Context(), database), first)
	if err != nil {
		t.Fatal(err)
	}
	_, err = planMixSetup(o, doc, "", rec, "", pools)
	if err == nil {
		t.Fatal("the plan over an empty copy refuses nothing")
	}
	lines := strings.Split(err.Error(), "\n")
	for mount, reason := range reasons {
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, mount+" (") && strings.Contains(line, reason) }) {
			t.Errorf("the plan does not refuse %s with %q: %v", mount, reason, err)
		}
	}
	for _, mount := range needNone {
		if strings.Contains(err.Error(), mount+" (") {
			t.Errorf("the plan refuses %s, which names no item of the copy: %v", mount, err)
		}
	}
}
