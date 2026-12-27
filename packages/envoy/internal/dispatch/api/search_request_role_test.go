package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func setSearchReader(t testing.TB, ctx context.Context, tx pgx.Tx, viewer model.Viewer) {
	t.Helper()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', case when $1::boolean
		then coalesce((select string_agg(key, ',') from public.projects), '') else $2 end, true),
		set_config('dispatch.viewer_person', $3, true), set_config('dispatch.viewer_session', $4, true),
		set_config('dispatch.viewer_open', case when $5::boolean then 'true' else 'false' end, true)`,
		viewer.All, strings.Join(viewer.Sees, ","), viewer.Person, viewer.Session, viewer.Open || viewer.All); err != nil {
		t.Fatalf("set the search reader: %v", err)
	}
}

func TestKeywordSearchKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible := f.project(t, "INDEXOPEN")
	hidden := f.project(t, "INDEXHIDE")
	f.makePrivate(t, "INDEXHIDE")
	seedExec(t, f.database, "matching indexed titles", `update issues set title = 'Astrolabium survey' where key = any($1::text[])`, []string{visible, hidden})
	ctx := context.Background()
	drainSearchItems(t, ctx, f.database)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		response := f.send(t, http.MethodGet, path+"?"+url.Values{"q": {"astrolabium"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode(), nil, accessFull)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		answer := decodeBody[struct {
			Results []displaymodel.SearchResult `json:"results"`
			Items   []displaymodel.SearchResult `json:"items"`
			Total   int                         `json:"total"`
		}](t, response)
		hits := append(answer.Results, answer.Items...)
		if !slices.ContainsFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.ID == visible }) ||
			slices.ContainsFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.ID == hidden }) || answer.Total != 1 {
			t.Fatalf("%s: hits %+v total %d; want only %s", path, hits, answer.Total, visible)
		}
	}
	requests, err := store.OpenRequestStore(ctx, f.database)
	if err != nil {
		t.Fatal(err)
	}
	reader, _ := storetest.WithOwnRequestStatements(store.WithViewer(ctx, store.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true}))
	rows, err := requests.Pool.Query(reader, `select id from dispatch_search_items('body', 'astrolabium', ''::tsquery, '{}'::text[], array['issue'], '', '', null, null, 'search_items_bm25_issue', 100, null, null, null)`)
	if err != nil {
		t.Fatalf("read the candidates under the request role: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, []string{visible}) {
		t.Fatalf("candidates under the request role: %v (%v), want %s alone", ids, err, visible)
	}
	if _, err := requests.Pool.Exec(reader, `select from search_items`); !store.ReadSQLState(err).Is("42501") {
		t.Fatalf("a request's read of search_items returned %v, want it refused with SQLSTATE 42501", err)
	}

	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	setSearchReader(t, ctx, tx, model.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true})
	var inner string
	if err := tx.QueryRow(ctx, `select public.dispatch_search_items_statement('body', 'search_items_bm25_issue', false, false)`).Scan(&inner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `prepare candidate_scan(text, tsquery, text[], text[], text, text, timestamptz, timestamptz, tid[], text[], jsonb, int) as `+inner); err != nil {
		t.Fatalf("prepare the candidate statement: %v", err)
	}
	plan := func() string {
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (format json) execute candidate_scan('astrolabium', ''::tsquery, '{}', '{issue}', '', '', null, null, null, null, null, 100)`,
			pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
			t.Fatalf("explain the candidate statement: %v", err)
		}
		return string(raw)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	if got := plan(); !strings.Contains(got, `"search_items_bm25_issue"`) {
		t.Fatalf("the candidate statement lost its keyword index: %s", got)
	}
	if _, err := tx.Exec(ctx, `set local enable_indexscan = off; set local enable_seqscan = on; set local enable_sort = on; set local plan_cache_mode = force_custom_plan`); err != nil {
		t.Fatal(err)
	}
	if got := plan(); strings.Contains(got, `"Index Name": "search_items_bm25_issue"`) {
		t.Fatalf("the control still reads the keyword index, so the check proves nothing: %s", got)
	}
	requireKeywordProtectionRows(t, requests, store.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true}, "issue", []string{visible})
	requireKeywordProtectionIndexes(t, f.database, model.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true}, "issue")
}

const keywordProtectionWord = "astrolabium"

func requireKeywordProtectionRows(t *testing.T, requests *store.Store, viewer store.Viewer, kind string, want []string) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), viewer)
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("keyword reader role %q: %v, want %s", role, err, store.RequestRole)
	}
	requireClosedToRequest(t, ctx, tx, "search_items")
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	require := func(name, statement string, args ...any) {
		t.Helper()
		rows, err := tx.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s candidates: %v", name, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s candidates %v: %v; want %v", name, got, err, want)
		}
	}
	for _, scan := range []struct {
		mode, index string
	}{
		{"body", searchBM25KindIndex(kind)},
		{"body", searchBM25Index},
		{"title", searchBM25KindNameIndex(kind)},
		{"names", ""},
		{"words", ""},
	} {
		if (scan.mode == "title" || scan.mode == "names") && !searchBM25Named(kind) {
			continue
		}
		statement := `select s.id from public.dispatch_search_items($1, $2, ''::tsquery, '{}'::text[], array[$3]::text[],
			'', '', null, null, $4, 100, null::tid[], array[$2]::text[], null::jsonb) s order by s.id`
		args := []any{scan.mode, keywordProtectionWord, kind, scan.index}
		if scan.mode == "words" {
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from public.dispatch_search_condition_words(
				plainto_tsquery('english', $1), 100, `+searchConditionWordsBudgetLiteral+`, null::jsonb) where kind = $2`, keywordProtectionWord, kind).Scan(&count); err != nil || count != len(want) {
				t.Errorf("request-role GIN candidates %d: %v; want %d", count, err, len(want))
			}
			statement = `select s.id from public.dispatch_search_items('keyed', '', ''::tsquery, '{}'::text[], array[$2]::text[],
				'', '', null, null, '', 100,
				array(select w.item from public.dispatch_search_condition_words(plainto_tsquery('english', $1), 100, ` + searchConditionWordsBudgetLiteral + `, null::jsonb) w),
				null::text[], null::jsonb) s order by s.id`
			args = []any{keywordProtectionWord, kind}
		}
		require(scan.mode+" "+scan.index, statement, args...)
	}
	require("built-in", `select c.id from public.dispatch_search_builtin_candidates($1, $1, ''::tsquery, '{}'::text[], array[$2]::text[],
		'', '', null, null, null::jsonb) c order by c.id`, keywordProtectionWord, kind)
	kinds, ok := parseSearchKinds([]string{kind})
	if !ok {
		t.Fatalf("invalid keyword fixture kind %q", kind)
	}
	parameters := searchParameters{text: keywordProtectionWord, kinds: kinds, who: model.BrowserActor(viewer.Person),
		viewer: model.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open, HeldTo: viewer.HeldTo}}
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRow(ctx, parameters.bm25Count(), searchBM25CountArguments(parameters, engine)...).Scan(&count); err != nil || count != len(want) {
		t.Errorf("request-role keyword count %d: %v; want %d", count, err, len(want))
	}
}

func requireKeywordProtectionIndexes(t *testing.T, database *store.Store, viewer model.Viewer, kind string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	setSearchReader(t, ctx, tx, viewer)
	for _, scan := range []struct {
		mode, index string
	}{
		{"body", searchBM25KindIndex(kind)},
		{"body", searchBM25Index},
		{"title", searchBM25KindNameIndex(kind)},
		{"condition_words", searchBM25CountIndex},
		{"condition", searchBM25CountIndex},
	} {
		if scan.mode == "title" && !searchBM25Named(kind) {
			continue
		}
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
			t.Fatal(err)
		}
		index := scan.index
		if scan.index == searchBM25CountIndex {
			index = ""
			if _, err := tx.Exec(ctx, `set local enable_bitmapscan = on; set local work_mem = '16MB'`); err != nil {
				t.Fatal(err)
			}
		}
		var statement string
		if err := tx.QueryRow(ctx, `select public.dispatch_search_items_statement($1, $2, false, false)`, scan.mode, index).Scan(&statement); err != nil {
			t.Fatal(err)
		}
		parameters := []string{
			store.QuoteLiteral(keywordProtectionWord), `plainto_tsquery('english', ` + store.QuoteLiteral(keywordProtectionWord) + `)`,
			`'{}'::text[]`, `array[` + store.QuoteLiteral(kind) + `]::text[]`, `''::text`, `''::text`,
			`null::timestamptz`, `null::timestamptz`, `null::tid[]`, `array[` + store.QuoteLiteral(keywordProtectionWord) + `]::text[]`, `null::jsonb`, `100`,
		}
		if scan.mode == "condition_words" {
			parameters[0], parameters[3] = `''::text`, `'{}'::text[]`
		}
		statement = bindSearchStatement(statement, parameters)
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (analyze, format json) `+statement).Scan(&raw); err != nil {
			t.Fatalf("explain %s %s: %v", scan.mode, scan.index, err)
		}
		plan := explaintest.OnePlan(t, raw)
		used := false
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Index == scan.index && node.Loops > 0 && node.Rows > 0 {
				used = true
			}
		}
		if !used {
			t.Errorf("%s did not execute %s with rows:\n%s", scan.mode, scan.index, raw)
		}
	}
}
<<<<<<< 05a4f6ee

func requireKeywordProtectionSearch(t *testing.T, f accessFixture, login, kind string, want []string) {
	t.Helper()
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		response := f.send(t, http.MethodGet, path+"?"+url.Values{
			"q": {keywordProtectionWord}, "kind": {kind}, "keywords_only": {"true"}, "limit": {"20"},
		}.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body)
		}
		answer := decodeBody[struct {
			Results   []displaymodel.SearchResult `json:"results"`
			Items     []displaymodel.SearchResult `json:"items"`
			Total     int                         `json:"total"`
			Reachable int                         `json:"reachable"`
			Degraded  string                      `json:"degraded"`
		}](t, response)
		got := make([]string, 0, len(answer.Results)+len(answer.Items))
		for _, hit := range append(answer.Results, answer.Items...) {
			got = append(got, hit.ID)
			if hit.Kind != kind || hit.Snippet == "" || hit.Href == "" {
				t.Errorf("%s as %s returned an unhydrated or wrong-kind hit %+v", path, login, hit)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || answer.Total != len(want) || answer.Reachable != len(want) || answer.Degraded != "" {
			t.Errorf("%s as %s: hits %v, total %d, reachable %d, degraded %q; want %v and counts %d without degradation",
				path, login, got, answer.Total, answer.Reachable, answer.Degraded, want, len(want))
		}
	}
}

func TestIndexedKeywordCandidatesKeepCanonicalPersonParties(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const session, stranger = "keyword-owned-conversation", "keyword-stranger@example.com"
	seedMember(t, f.database, f.deps, stranger, "restricted", "")
	seedExec(t, f.database, "an unplaced conversation", `insert into agent_sessions (id) values ($1)`, session)
	var file string
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'keyword-notes', 'keyword-notes.txt', 'doc', jsonb_build_object('kind', 'user', 'id', $2::text)) returning id::text`, session, accessRestricted).Scan(&file); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the person's conversation file version", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, 'A personal field notebook.', jsonb_build_array(jsonb_build_object('kind', 'user', 'id', $2::text)))`, file, accessRestricted)
	own, other := uuid.NewString(), uuid.NewString()
	seedExec(t, f.database, "different credentials' matching words on one conversation file", `
		insert into asks (id, artifact_id, author, question) values
		($1::uuid, $3::uuid, jsonb_build_object('kind', 'user', 'id', $4::text), 'Where is the astrolabium survey kept?'),
		($2::uuid, $3::uuid, jsonb_build_object('kind', 'session', 'id', $5::text), 'When does the astrolabium survey begin?')`, own, other, file, accessRestricted, session)
	var project *string
	var owner string
	var parties []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, owner, parties from asks where id = $1::uuid`, own).Scan(&project, &owner, &parties); err != nil ||
		project != nil || owner != "person:"+accessRestricted || !slices.Equal(parties, []string{"person:" + accessRestricted}) {
		t.Fatalf("person's ask project %v, owner %q, parties %v: %v; want no project and the canonical person party", project, owner, parties, err)
	}
	drainSearchItems(t, t.Context(), f.database)
	requests := storetest.Request(t, f.database)
	all := []string{own, other}
	slices.Sort(all)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"person party", store.Viewer{Person: accessRestricted}, []string{own}},
		{"unrelated person", store.Viewer{Person: stranger}, nil},
		{"unrelated person naming the session", store.Viewer{Person: stranger, Session: session}, nil},
		{"session name alone", store.Viewer{Session: session}, nil},
		{"full member", store.Viewer{Person: accessFull, Open: true}, all},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireKeywordProtectionRows(t, requests, tc.viewer, "ask", tc.want) })
	}
	requireKeywordProtectionIndexes(t, f.database, model.Viewer{Person: accessRestricted}, "ask")
	for _, tc := range []struct {
		login string
		want  []string
	}{{accessRestricted, []string{own}}, {stranger, nil}, {accessFull, all}} {
		t.Run("mounted as "+tc.login, func(t *testing.T) { requireKeywordProtectionSearch(t, f, tc.login, "ask", tc.want) })
	}
}

func createSearchCopiedTargetMessage(t *testing.T, f accessFixture, issue, sourceProject, body string) string {
	t.Helper()
	ctx := store.WithSystemWork(t.Context())
	document, message := uuid.NewString(), uuid.NewString()
	seedExec(t, f.database, "the undelivered event's source document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, $2, 'source', 'Source', 'doc', jsonb_build_object('kind', 'user', 'id', $3::text))`,
		document, sourceProject, accessOwner)
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	source := issueOwner(issue).event("artifact.created", model.BrowserActor(accessOwner), map[string]any{})
	event, err := f.deps.Events.Append(ctx, tx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	served := directServer(f.deps)
	_, err = served.postSystemMessage(ctx, model.Actor{Kind: "system", ID: "dispatch-outbox"},
		model.SystemMessage{ID: message, IssueKey: issue, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the posted undelivered summary's source identity", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, artifact_id, event_type, keeps, reason, window_opened_at, message_id, posted_at)
		values ($1, 'reviewer', $2, $3, 'artifact.created', 1, 'expired', now(), $4, now())`, event.ID, issue, document, message)
	if taken, repaired, err := f.database.DrainUndeliveredMarks(ctx); err != nil || taken != 1 || repaired != 1 {
		t.Fatalf("repair the copied search source took=%d repaired=%d error=%v, want one of each", taken, repaired, err)
	}
	return message
}

func TestIndexedKeywordCandidatesKeepCopiedTargetProjects(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	homeIssue := f.project(t, "KEYHOME")
	f.project(t, "KEYSOURCE")
	source := createIssueMessage(t, f.handler, homeIssue, map[string]any{"body": "The astrolabium survey instrument is ready."}, accessOwner)
	reply := createSearchCopiedTargetMessage(t, f, homeIssue, "KEYSOURCE", "The astrolabium survey passage was not delivered.")
	var home string
	var targets []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from messages where id = $1::uuid`, reply).Scan(&home, &targets); err != nil ||
		home != "KEYHOME" || !slices.Equal(targets, []string{"KEYHOME", "KEYSOURCE"}) {
		t.Fatalf("copied summary home %q, targets %v: %v; want KEYHOME and [KEYHOME KEYSOURCE]", home, targets, err)
	}
	f.makePrivate(t, "KEYHOME")
	f.makePrivate(t, "KEYSOURCE")
	const homeOnly, sourceOnly, both = "keyword-home@example.com", "keyword-source@example.com", "keyword-both@example.com"
	for _, person := range []string{homeOnly, sourceOnly, both} {
		seedMember(t, f.database, f.deps, person, "restricted", "")
	}
	accessWrite(t, f.database, "list the keyword readers", func(tx pgx.Tx) error {
		for _, grant := range [][2]string{{"KEYHOME", homeOnly}, {"KEYSOURCE", sourceOnly}, {"KEYHOME", both}, {"KEYSOURCE", both}} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, grant[0], access.PrincipalPerson, grant[1], model.BrowserActor(accessOwner)); err != nil {
				return err
			}
		}
		return nil
	})
	drainSearchItems(t, t.Context(), f.database)
	requests := storetest.Request(t, f.database)
	all := []string{source.ID, reply}
	slices.Sort(all)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"home alone", store.Viewer{Person: homeOnly, Sees: []string{"KEYHOME"}}, []string{source.ID}},
		{"source alone", store.Viewer{Person: sourceOnly, Sees: []string{"KEYSOURCE"}}, nil},
		{"both projects", store.Viewer{Person: both, Sees: []string{"KEYHOME", "KEYSOURCE"}}, all},
		{"full member missing both", store.Viewer{Person: accessFull, Open: true}, nil},
		{"owner of both projects", store.Viewer{Person: accessOwner, Sees: []string{"KEYHOME", "KEYSOURCE"}, Open: true}, all},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireKeywordProtectionRows(t, requests, tc.viewer, "message", tc.want) })
	}
	requireKeywordProtectionIndexes(t, f.database, model.Viewer{Person: homeOnly, Sees: []string{"KEYHOME"}}, "message")
	for _, tc := range []struct {
		login string
		want  []string
	}{{homeOnly, []string{source.ID}}, {sourceOnly, nil}, {both, all}, {accessFull, nil}, {accessOwner, all}} {
		t.Run("mounted as "+tc.login, func(t *testing.T) { requireKeywordProtectionSearch(t, f, tc.login, "message", tc.want) })
	}
}
||||||| d853902591c6066fe414bd7f2036c97f2a665487

func requireKeywordProtectionSearch(t *testing.T, f accessFixture, login, kind string, want []string) {
	t.Helper()
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		response := f.send(t, http.MethodGet, path+"?"+url.Values{
			"q": {keywordProtectionWord}, "kind": {kind}, "keywords_only": {"true"}, "limit": {"20"},
		}.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body)
		}
		answer := decodeBody[struct {
			Results   []displaymodel.SearchResult `json:"results"`
			Items     []displaymodel.SearchResult `json:"items"`
			Total     int                         `json:"total"`
			Reachable int                         `json:"reachable"`
			Degraded  string                      `json:"degraded"`
		}](t, response)
		got := make([]string, 0, len(answer.Results)+len(answer.Items))
		for _, hit := range append(answer.Results, answer.Items...) {
			got = append(got, hit.ID)
			if hit.Kind != kind || hit.Snippet == "" || hit.Href == "" {
				t.Errorf("%s as %s returned an unhydrated or wrong-kind hit %+v", path, login, hit)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || answer.Total != len(want) || answer.Reachable != len(want) || answer.Degraded != "" {
			t.Errorf("%s as %s: hits %v, total %d, reachable %d, degraded %q; want %v and counts %d without degradation",
				path, login, got, answer.Total, answer.Reachable, answer.Degraded, want, len(want))
		}
	}
}

func TestIndexedKeywordCandidatesKeepCanonicalPersonParties(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const session, stranger = "keyword-owned-conversation", "keyword-stranger@example.com"
	seedMember(t, f.database, f.deps, stranger, "restricted", "")
	seedExec(t, f.database, "an unplaced conversation", `insert into agent_sessions (id) values ($1)`, session)
	var file string
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'keyword-notes', 'keyword-notes.txt', 'doc', jsonb_build_object('kind', 'user', 'id', $2::text)) returning id::text`, session, accessRestricted).Scan(&file); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the person's conversation file version", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, 'A personal field notebook.', jsonb_build_array(jsonb_build_object('kind', 'user', 'id', $2::text)))`, file, accessRestricted)
	own, other := uuid.NewString(), uuid.NewString()
	seedExec(t, f.database, "different credentials' matching words on one conversation file", `
		insert into asks (id, artifact_id, author, question) values
		($1::uuid, $3::uuid, jsonb_build_object('kind', 'user', 'id', $4::text), 'Where is the astrolabium survey kept?'),
		($2::uuid, $3::uuid, jsonb_build_object('kind', 'session', 'id', $5::text), 'When does the astrolabium survey begin?')`, own, other, file, accessRestricted, session)
	var project *string
	var owner string
	var parties []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, owner, parties from asks where id = $1::uuid`, own).Scan(&project, &owner, &parties); err != nil ||
		project != nil || owner != "person:"+accessRestricted || !slices.Equal(parties, []string{"person:" + accessRestricted}) {
		t.Fatalf("person's ask project %v, owner %q, parties %v: %v; want no project and the canonical person party", project, owner, parties, err)
	}
	drainSearchItems(t, t.Context(), f.database)
	requests := storetest.Request(t, f.database)
	all := []string{own, other}
	slices.Sort(all)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"person party", store.Viewer{Person: accessRestricted}, []string{own}},
		{"unrelated person", store.Viewer{Person: stranger}, nil},
		{"unrelated person naming the session", store.Viewer{Person: stranger, Session: session}, nil},
		{"session name alone", store.Viewer{Session: session}, nil},
		{"full member", store.Viewer{Person: accessFull, Open: true}, all},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireKeywordProtectionRows(t, requests, tc.viewer, "ask", tc.want) })
	}
	requireKeywordProtectionIndexes(t, f.database, model.Viewer{Person: accessRestricted}, "ask")
	for _, tc := range []struct {
		login string
		want  []string
	}{{accessRestricted, []string{own}}, {stranger, nil}, {accessFull, all}} {
		t.Run("mounted as "+tc.login, func(t *testing.T) { requireKeywordProtectionSearch(t, f, tc.login, "ask", tc.want) })
	}
}

func TestIndexedKeywordCandidatesKeepCopiedTargetProjects(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "KEYHOME")
	f.project(t, "KEYSOURCE")
	moved := createdIssue(t, "the issue whose keyword quote is copied", f.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "KEYSOURCE", "title": "A second survey", "spec": "Field notes.", "force": true,
	}, accessOwner)).Key
	source := createIssueMessage(t, f.handler, moved, map[string]any{"body": "The astrolabium survey instrument is ready."}, accessOwner)
	reply := createIssueMessage(t, f.handler, moved, map[string]any{
		"body": "The astrolabium survey passage is acknowledged.", "in_reply_to": source.ID, "in_reply_to_block": "b1", "quote": "astrolabium",
	}, accessOwner)
	seedExec(t, f.database, "move the issue without rewriting its copied quotation", `update issues set project_key = 'KEYHOME' where key = $1`, moved)
	var home string
	var targets []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from messages where id = $1::uuid`, reply.ID).Scan(&home, &targets); err != nil ||
		home != "KEYHOME" || !slices.Equal(targets, []string{"KEYSOURCE"}) {
		t.Fatalf("copied reply home %q, targets %v: %v; want KEYHOME and KEYSOURCE", home, targets, err)
	}
	f.makePrivate(t, "KEYHOME")
	f.makePrivate(t, "KEYSOURCE")
	const homeOnly, sourceOnly, both = "keyword-home@example.com", "keyword-source@example.com", "keyword-both@example.com"
	for _, person := range []string{homeOnly, sourceOnly, both} {
		seedMember(t, f.database, f.deps, person, "restricted", "")
	}
	accessWrite(t, f.database, "list the keyword readers", func(tx pgx.Tx) error {
		for _, grant := range [][2]string{{"KEYHOME", homeOnly}, {"KEYSOURCE", sourceOnly}, {"KEYHOME", both}, {"KEYSOURCE", both}} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, grant[0], access.PrincipalPerson, grant[1], model.BrowserActor(accessOwner)); err != nil {
				return err
			}
		}
		return nil
	})
	drainSearchItems(t, t.Context(), f.database)
	requests := storetest.Request(t, f.database)
	all := []string{source.ID, reply.ID}
	slices.Sort(all)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"home alone", store.Viewer{Person: homeOnly, Sees: []string{"KEYHOME"}}, []string{source.ID}},
		{"source alone", store.Viewer{Person: sourceOnly, Sees: []string{"KEYSOURCE"}}, nil},
		{"both projects", store.Viewer{Person: both, Sees: []string{"KEYHOME", "KEYSOURCE"}}, all},
		{"full member missing both", store.Viewer{Person: accessFull, Open: true}, nil},
		{"owner of both projects", store.Viewer{Person: accessOwner, Sees: []string{"KEYHOME", "KEYSOURCE"}, Open: true}, all},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireKeywordProtectionRows(t, requests, tc.viewer, "message", tc.want) })
	}
	requireKeywordProtectionIndexes(t, f.database, model.Viewer{Person: homeOnly, Sees: []string{"KEYHOME"}}, "message")
	for _, tc := range []struct {
		login string
		want  []string
	}{{homeOnly, []string{source.ID}}, {sourceOnly, nil}, {both, all}, {accessFull, nil}, {accessOwner, all}} {
		t.Run("mounted as "+tc.login, func(t *testing.T) { requireKeywordProtectionSearch(t, f, tc.login, "message", tc.want) })
	}
}
=======
>>>>>>> origin/legion/i19-e812
