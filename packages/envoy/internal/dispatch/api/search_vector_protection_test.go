package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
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
// HNSW prunes a farther window's links to a crowd of equal ones, and the index then never reaches that window. Write
// that window after the crowd, so it links to the crowd's nearest one.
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

func TestIndexedMeaningCandidatesKeepCanonicalPersonParties(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder})
	seedMember(t, f.database, f.deps, "vector-stranger@example.com", "restricted", "")
	const session = "vector-owned-conversation"
	seedExec(t, f.database, "an unplaced conversation", `insert into agent_sessions (id) values ($1)`, session)
	var file string
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'vector-notes', 'vector-notes.txt', 'doc', jsonb_build_object('kind', 'user', 'id', $2::text)) returning id::text`, session, accessRestricted).Scan(&file); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the person's version of their conversation file", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, 'A personal field notebook.', jsonb_build_array(jsonb_build_object('kind', 'user', 'id', $2::text)))`, file, accessRestricted)
	own, other := uuid.NewString(), uuid.NewString()
	seedExec(t, f.database, "a person's words and another credential's words on the same conversation file", `
		insert into asks (id, artifact_id, author, question) values
		($1::uuid, $3::uuid, jsonb_build_object('kind', 'user', 'id', $4::text), 'Where is the spare key kept?'),
		($2::uuid, $3::uuid, jsonb_build_object('kind', 'session', 'id', $5::text), 'When does the other watch begin?')`, own, other, file, accessRestricted, session)
	var project *string
	var owner string
	var parties []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, owner, parties from asks where id = $1::uuid`, own).Scan(&project, &owner, &parties); err != nil ||
		project != nil || owner != "person:"+accessRestricted || !slices.Equal(parties, []string{"person:" + accessRestricted}) {
		t.Fatalf("person's ask project %v, owner %q, parties %v: %v; want no project and the canonical person party", project, owner, parties, err)
	}
	crowdNearerWindows(t, f.database, embedder, "ask", "ask/"+other, "")
	seedExec(t, f.database, "the person's meaning-only window", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', 'ask/' || $1 || '#b1', 'Where is the spare key kept?', 'own-vector', 'own-vector', $2, $3::vector, now(), array['b1'])`, own, embedder.Identity(), embed.Literal(angledVector(0.5, 2)))
	drainThenAnalyze(t, t.Context(), f.database, "analyze")
	requests := storetest.Request(t, f.database)
	all := []string{own, other}
	slices.Sort(all)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"person party", store.Viewer{Person: accessRestricted}, []string{own}},
		{"unrelated person", store.Viewer{Person: "vector-stranger@example.com"}, nil},
		{"session name alone", store.Viewer{Session: session}, nil},
		{"full member", store.Viewer{Person: accessFull, Open: true}, all},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { requireVectorProtectionRows(t, requests, tc.viewer, "ask", all, tc.want) })
	}
	t.Run("indexed person candidate", func(t *testing.T) {
		requireProtectedMeaningIndex(t, f, requests, accessRestricted, "ask", embedder)
	})
	t.Run("person opens own meaning hit", func(t *testing.T) {
		requireVectorProtectionSearch(t, f, accessRestricted, []string{"ask/" + own})
	})
	t.Run("unrelated person sees no hit or count", func(t *testing.T) {
		requireVectorProtectionSearch(t, f, "vector-stranger@example.com", nil)
	})
	t.Run("full member sees the nearer credential's words", func(t *testing.T) {
		requireVectorProtectionSearch(t, f, accessFull, []string{"ask/" + other})
	})
}

const (
	vectorHomeReader   = "vector-home@example.com"
	vectorSourceReader = "vector-source@example.com"
	vectorBothReader   = "vector-both@example.com"
)

func seedVectorReaders(t *testing.T, f accessFixture) {
	t.Helper()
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

func TestIndexedMeaningCandidatesKeepCopiedTargetProjects(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder})
	issue := f.project(t, "VECHOME")
	f.project(t, "VECSOURCE")
	source := createIssueMessage(t, f.handler, issue, map[string]any{"body": "The violet instrument is ready."}, accessOwner).ID
	reply := uuid.NewString()
	seedExec(t, f.database, "a stored message that holds another project's words", `
		insert into messages (id, issue_key, author, body, copied_project_keys)
		values ($1::uuid, $2, jsonb_build_object('kind', 'user', 'id', $3::text), 'The copied passage is acknowledged.', array['VECSOURCE'])`,
		reply, issue, accessOwner)
	var home string
	var targets []string
	if err := f.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from messages where id = $1::uuid`, reply).Scan(&home, &targets); err != nil || home != "VECHOME" || !slices.Equal(targets, []string{"VECSOURCE"}) {
		t.Fatalf("stored-only copied reply home %q, targets %v: %v; want VECHOME and VECSOURCE, though no request writes this cross-project issue message", home, targets, err)
	}
	crowdNearerWindows(t, f.database, embedder, "message", "message/"+reply, "VECHOME")
	embedWindowsAs(t, f.database, embedder, "message_block", "message/"+source, angledVector(0.5, 2))
	processAllPending(t, f.database, embedder)
	seedVectorReaders(t, f)
	drainThenAnalyze(t, t.Context(), f.database, "analyze")
	requests := storetest.Request(t, f.database)
	ids := []string{source, reply}
	slices.Sort(ids)
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"home alone", store.Viewer{Person: vectorHomeReader, Sees: []string{"VECHOME"}}, []string{source}},
		{"source alone", store.Viewer{Person: vectorSourceReader, Sees: []string{"VECSOURCE"}}, nil},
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
		{vectorHomeReader, []string{"message/" + source}},
		{vectorSourceReader, nil},
		{vectorBothReader, []string{"message/" + reply}},
		{accessFull, nil},
		{accessOwner, []string{"message/" + reply}},
	} {
		t.Run(fmt.Sprintf("mounted search as %s", tc.login), func(t *testing.T) { requireVectorProtectionSearch(t, f, tc.login, tc.want) })
	}
}

func TestMeaningWindowsFollowAnAsksProjectWhileItsQuotationKeepsTheOldOne(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{vectorProtectionQuery: queryVector()}}
	f := newAccessFixture(t, testServerOptions{embedder: embedder, files: filestest.NewMemory()})
	f.project(t, "VECHOME")
	f.project(t, "VECSOURCE")
	conversation := newQuotedConversation(t, f, "VECHOME", "VECSOURCE")
	source := conversation.post(t, conversation.sourceToken, "asks", map[string]any{"question": "Where is the violet instrument kept?"})
	reply := conversation.post(t, "agent-token", "comments", map[string]any{
		"body": "The copied passage is acknowledged.", "ask_id": source, "reply_to_block": "b1", "quote": "violet",
	})
	embedWindowsAs(t, f.database, embedder, "ask_part", "ask/"+source, angledVector(0.5, 2))
	embedWindowsAs(t, f.database, embedder, "comment_block", "comment/"+reply, angledVector(0.95, 3))
	processAllPending(t, f.database, embedder)
	requireProjects := func(want string) (embedded string) {
		t.Helper()
		var written, window, home, copied string
		var targets, copiedTargets []string
		if err := f.database.Pool.QueryRow(t.Context(), `
			select source.project_key, live.project_key, live.text_snapshot,
			       reply.project_key, reply.target_project_keys, copied.project_key, copied.target_project_keys
			from asks source
			join embeddings live on live.kind = 'ask_part' and split_part(live.id, '#', 1) = 'ask/' || source.id::text
			join comments reply on reply.id = $2::uuid
			join embeddings copied on copied.kind = 'comment_block' and split_part(copied.id, '#', 1) = 'comment/' || reply.id::text
			where source.id = $1::uuid`, source, reply).Scan(&written, &window, &embedded, &home, &targets, &copied, &copiedTargets); err != nil ||
			written != want || window != want || home != "VECHOME" || !slices.Equal(targets, []string{"VECSOURCE"}) ||
			copied != "VECHOME" || !slices.Equal(copiedTargets, []string{"VECSOURCE"}) {
			t.Fatalf("source project %q, its window %q, copied reply home %q, targets %v, its window home %q, targets %v: %v; want the source and its window in %s, and the reply and its window in VECHOME with VECSOURCE",
				written, window, home, targets, copied, copiedTargets, err, want)
		}
		return embedded
	}
	before := requireProjects("VECSOURCE")
	conversation.replace(t, "asks/"+source, map[string]any{"question": "Where is the violet instrument kept today?"})
	if after := requireProjects("VECHOME"); after != before {
		t.Fatalf("the source's window was rebuilt from %q to %q, so its project does not show propagation", before, after)
	}
	embedWindowsAs(t, f.database, embedder, "ask_part", "ask/"+source, angledVector(0.5, 2))
	processAllPending(t, f.database, embedder)
	conversation.placeFile(t)
	seedVectorReaders(t, f)
	drainThenAnalyze(t, t.Context(), f.database, "analyze")
	requests := storetest.Request(t, f.database)
	for _, tc := range []struct {
		name          string
		viewer        store.Viewer
		asks, replies []string
	}{
		{"home alone", store.Viewer{Person: vectorHomeReader, Sees: []string{"VECHOME"}}, []string{source}, nil},
		{"source alone", store.Viewer{Person: vectorSourceReader, Sees: []string{"VECSOURCE"}}, nil, nil},
		{"both projects", store.Viewer{Person: vectorBothReader, Sees: []string{"VECHOME", "VECSOURCE"}}, []string{source}, []string{reply}},
		{"full member missing both", store.Viewer{Person: accessFull, Open: true}, nil, nil},
		{"owner of every project", store.Viewer{Person: accessOwner, Sees: []string{"VECHOME", "VECSOURCE"}, Open: true}, []string{source}, []string{reply}},
		{"no viewer", store.Viewer{}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireVectorProtectionRows(t, requests, tc.viewer, "ask", []string{source}, tc.asks)
			requireVectorProtectionRows(t, requests, tc.viewer, "comment", []string{reply}, tc.replies)
		})
	}
	t.Run("indexed home candidate", func(t *testing.T) {
		requireProtectedMeaningIndex(t, f, requests, vectorHomeReader, "ask", embedder)
	})
	for _, tc := range []struct {
		login string
		want  []string
	}{
		{vectorHomeReader, []string{"ask/" + source}},
		{vectorSourceReader, nil},
		{vectorBothReader, []string{"ask/" + source}},
		{accessFull, nil},
		{accessOwner, []string{"ask/" + source}},
	} {
		t.Run(fmt.Sprintf("mounted search as %s", tc.login), func(t *testing.T) { requireVectorProtectionSearch(t, f, tc.login, tc.want) })
	}
}
