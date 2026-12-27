package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const vectorProtectionQuery = "wibbleflorp"

func requireVectorProtectionSearch(t *testing.T, f accessFixture, login string, want []string) {
	t.Helper()
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := f.send(t, http.MethodGet, path+"?"+url.Values{"q": {vectorProtectionQuery}, "limit": {"20"}}.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body.String())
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
			got = append(got, hit.Kind+"/"+hit.ID)
			if hit.Snippet == "" || hit.Href == "" {
				t.Errorf("%s as %s returned an unhydrated hit %+v", path, login, hit)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || answer.Total != len(want) || answer.Reachable != len(want) || answer.Degraded != "" {
			t.Errorf("%s as %s: hits %v, total %d, reachable %d, degraded %q; want %v and counts %d without degradation",
				path, login, got, answer.Total, answer.Reachable, answer.Degraded, want, len(want))
		}
	}
}

func requireVectorProtectionRows(t *testing.T, database *store.Store, viewer store.Viewer, kind string, ids, want []string) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), viewer)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("vector reader role %q: %v, want %s", role, err, store.RequestRole)
	}
	for _, query := range []struct {
		name string
		sql  string
		args []any
	}{
		{"source", `select id::text from ` + kind + `s where id = any($1::uuid[]) order by id`, []any{ids}},
		{"vectors", `select distinct split_part(split_part(id, '#', 1), '/', 2) as source_id
			from embeddings where kind = $1 and split_part(split_part(id, '#', 1), '/', 2) = any($2::text[]) order by source_id`, []any{searchMeaningArmKinds[kind], ids}},
	} {
		rows, err := tx.Query(ctx, query.sql, query.args...)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("request-role %s rows %v: %v, want %v", query.name, got, err, want)
		}
	}
}

func requireProtectedMeaningIndex(t *testing.T, f accessFixture, database *store.Store, login, kind string, embedder *fakeEmbedder) {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), f.database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatal(err)
	}
	parameters := searchParameters{text: vectorProtectionQuery, limit: searchDefaultLimit, who: model.BrowserActor(login), viewer: viewer}
	arguments := presentMeaningArguments(t, t.Context(), f.database, parameters, queryVector(), embedder.Identity())
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open, HeldTo: viewer.HeldTo})
	settings := append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off", "set local enable_sort = off")
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, parameters.kinds.statements().meaningEvery, settings, arguments...)
	index := searchMeaningArmIndexes[kind]
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index == index && node.Loops > 0 && node.Rows > 0 {
			return
		}
	}
	t.Errorf("%s's actual request-role meaning statement did not execute %s with rows:\n%s", login, index, plan)
}

// crowdNearerWindows writes one item's windows, each nearer the query than a window at 0.5. No two vectors are equal:
// a walk of an HNSW index stops inside a crowd of equal vectors and never reaches the window beyond it, for any role.
func crowdNearerWindows(t *testing.T, database *store.Store, embedder *fakeEmbedder, kind, owner, project string) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select $1, $2 || '#c' || n, 'another window of one item', md5(n::text), md5(n::text), $3,
			       (array[s.similarity, 0, 0, sqrt(1 - s.similarity * s.similarity)] || array_fill(0::double precision, array[$6::int - 4]))::vector,
			       now(), array['b1'], $4
			  from generate_series(1, $5::int) n
			 cross join lateral (select 0.9 + 0.09 * n / $5::int::double precision as similarity) s`,
			searchMeaningArmKinds[kind], owner, embedder.Identity(), project, searchWindowCandidates+1, embed.Dimension)
		return err
	}); err != nil {
		t.Fatalf("write the nearer windows of %s: %v", owner, err)
	}
}

<<<<<<< 05a4f6ee
func TestIndexedMeaningCandidatesKeepCopiedTargetProjects(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder})
	homeIssue := f.project(t, "VECHOME")
	f.project(t, "VECSOURCE")
	source := createIssueMessage(t, f.handler, homeIssue, map[string]any{"body": "The violet instrument is ready."}, accessOwner)
	reply := createSearchCopiedTargetMessage(t, f, homeIssue, "VECSOURCE", "The violet instrument passage was not delivered.")
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+source.ID, angledVector(0.5, 2))
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+reply, angledVector(0.95, 3))
	processAllPending(t, f.database, embedder)
	var home string
	var targets []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from messages where id = $1::uuid`, reply).Scan(&home, &targets); err != nil || home != "VECHOME" || !slices.Equal(targets, []string{"VECHOME", "VECSOURCE"}) {
		t.Fatalf("copied summary home %q, targets %v: %v; want VECHOME and [VECHOME VECSOURCE]", home, targets, err)
	}
	crowdOneItemsWindows(t, f.database, embedder, "message", "message/"+reply, "VECHOME", searchWindowCandidates+1, angledVector(0.95, 3))
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func TestIndexedMeaningCandidatesKeepCopiedTargetProjects(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder})
	f.project(t, "VECHOME")
	f.project(t, "VECSOURCE")
	moved := createdIssue(t, "the issue whose quoted words are copied", f.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "VECSOURCE", "title": "A second survey", "spec": "Field notes.", "force": true,
	}, accessOwner)).Key
	source := createIssueMessage(t, f.handler, moved, map[string]any{"body": "The violet instrument is ready."}, accessOwner)
	reply := createIssueMessage(t, f.handler, moved, map[string]any{
		"body": "The copied passage is acknowledged.", "in_reply_to": source.ID, "in_reply_to_block": "b1", "quote": "violet",
	}, accessOwner)
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+source.ID, angledVector(0.5, 2))
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+reply.ID, angledVector(0.95, 3))
	processAllPending(t, f.database, embedder)
	seedExec(t, f.database, "move the issue without rewriting its copied quotation", `update issues set project_key = 'VECHOME' where key = $1`, moved)
	var home string
	var targets []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from messages where id = $1::uuid`, reply.ID).Scan(&home, &targets); err != nil || home != "VECHOME" || !slices.Equal(targets, []string{"VECSOURCE"}) {
		t.Fatalf("copied reply home %q, targets %v: %v; want VECHOME and VECSOURCE", home, targets, err)
	}
	crowdOneItemsWindows(t, f.database, embedder, "message", "message/"+reply.ID, "VECHOME", searchWindowCandidates+1, angledVector(0.95, 3))
=======
const (
	vectorHomeReader   = "vector-home@example.com"
	vectorSourceReader = "vector-source@example.com"
	vectorBothReader   = "vector-both@example.com"
)

func seedVectorReaders(t *testing.T, f accessFixture) {
	t.Helper()
>>>>>>> origin/legion/i19-e812
	f.makePrivate(t, "VECHOME")
	f.makePrivate(t, "VECSOURCE")
	for _, person := range []string{vectorHomeReader, vectorSourceReader, vectorBothReader} {
		seedMember(t, f.database, f.deps, person, "restricted", "")
	}
	accessWrite(t, f.database, "list the vector readers", func(tx pgx.Tx) error {
		for _, grant := range [][2]string{{"VECHOME", vectorHomeReader}, {"VECSOURCE", vectorSourceReader}, {"VECHOME", vectorBothReader}, {"VECSOURCE", vectorBothReader}} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, grant[0], access.PrincipalPerson, grant[1], model.Actor{Kind: "user", ID: accessOwner}); err != nil {
				return err
			}
		}
		return nil
	})
}

// TestAMeaningSearchPassesOverTheNearerWindowsOfAHiddenProject: a message of one private project holds more windows near
// the query than a scan of the index keeps, and a message of another holds a single one further off. A reader of the
// second project alone gets that one, through the index, and neither a hit nor a count of the first.
func TestAMeaningSearchPassesOverTheNearerWindowsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder})
	home, source := f.project(t, "VECHOME"), f.project(t, "VECSOURCE")
	far := createIssueMessage(t, f.handler, home, map[string]any{"body": "The violet instrument is ready."}, accessOwner).ID
	near := createIssueMessage(t, f.handler, source, map[string]any{"body": "The hidden passage is acknowledged."}, accessOwner).ID
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+far, angledVector(0.5, 2))
	processAllPending(t, f.database, embedder)
	crowdNearerWindows(t, f.database, embedder, "message", "message/"+near, "VECSOURCE")
	seedVectorReaders(t, f)
	drainThenAnalyze(t, t.Context(), f.database, "analyze")
	requests := storetest.Request(t, f.database)
<<<<<<< 05a4f6ee
	ids := []string{source.ID, reply}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	ids := []string{source.ID, reply.ID}
=======
	ids := []string{far, near}
>>>>>>> origin/legion/i19-e812
	slices.Sort(ids)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"home alone", store.Viewer{Person: vectorHomeReader, Sees: []string{"VECHOME"}}, []string{far}},
		{"source alone", store.Viewer{Person: vectorSourceReader, Sees: []string{"VECSOURCE"}}, []string{near}},
		{"both projects", store.Viewer{Person: vectorBothReader, Sees: []string{"VECHOME", "VECSOURCE"}}, ids},
		{"full member missing both", store.Viewer{Person: accessFull, Open: true}, nil},
		{"owner of every project", store.Viewer{Person: accessOwner, Sees: []string{"VECHOME", "VECSOURCE"}, Open: true}, ids},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireVectorProtectionRows(t, requests, tc.viewer, "message", ids, tc.want) })
	}
	t.Run("indexed home candidate", func(t *testing.T) {
		requireProtectedMeaningIndex(t, f, requests, vectorHomeReader, "message", embedder)
	})
	for _, tc := range []struct {
		login string
		want  []string
	}{
<<<<<<< 05a4f6ee
		{homeOnly, []string{"message/" + source.ID}},
		{sourceOnly, nil},
		{both, []string{"message/" + reply}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		{homeOnly, []string{"message/" + source.ID}},
		{sourceOnly, nil},
		{both, []string{"message/" + reply.ID}},
=======
		{vectorHomeReader, []string{"message/" + far}},
		{vectorSourceReader, []string{"message/" + near}},
		{vectorBothReader, []string{"message/" + near}},
>>>>>>> origin/legion/i19-e812
		{accessFull, nil},
<<<<<<< 05a4f6ee
		{accessOwner, []string{"message/" + reply}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		{accessOwner, []string{"message/" + reply.ID}},
=======
		{accessOwner, []string{"message/" + near}},
>>>>>>> origin/legion/i19-e812
	} {
		t.Run(fmt.Sprintf("mounted search as %s", tc.login), func(t *testing.T) { requireVectorProtectionSearch(t, f, tc.login, tc.want) })
	}
}
