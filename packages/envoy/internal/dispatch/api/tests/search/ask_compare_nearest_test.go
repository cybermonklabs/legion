//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	nearestLimit = 20
	nearestFull  = "dana@example.com"
)

type nearestWorld struct {
	handler        http.Handler
	database       *store.Store
	deps           core.Deps
	home, other    string
	parent, cousin string
	random         *rand.Rand
	before         time.Time
	windows        [][]float32
	nearby         int
	sought         compare.Sought
	embedder       *apitest.FakeEmbedder
	walks          bool
	stuck, once    bool
	items          map[core.MeaningItemKind]int
	read           string
}

func newNearestWorld(t *testing.T) *nearestWorld {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	w := &nearestWorld{handler: handler, database: database, deps: deps, random: rand.New(rand.NewPCG(7, 11)),
		before: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)}
	for _, project := range []string{"DEMO", "ELDER"} {
		apitest.CreateSuggestionProject(t, handler, project)
	}
	w.home = apitest.CreateSearchIssue(t, handler, "DEMO", "Paint the shed", "How the shed is painted.")
	w.other = apitest.CreateSearchIssue(t, handler, "DEMO", "Mend the fence", "How the fence is mended.")
	w.parent = apitest.CreateSearchIssue(t, handler, "ELDER", "Restore the garden", "How the garden is restored.")
	w.cousin = apitest.CreateSearchIssue(t, handler, "ELDER", "Dig the pond", "How the pond is dug.")
	testserver.SeedMember(t, database, deps, nearestFull, "full", "")

	question := "Which colour does the shed get? " + strings.Repeat("The old paint peels on the south wall. ", 22)
	options := []model.AskOption{
		{Label: "Green", Description: strings.Repeat("It hides the moss. ", 14)},
		{Label: "Blue"},
		{Label: "Red", Description: strings.Repeat("It matches the barn. ", 14)},
	}
	texts := w.storedTexts(t, question, options)
	if len(texts) != 2 {
		t.Fatalf("the new question has the windows %q, want two, or no case compares a second one", texts)
	}
	w.embedder = &apitest.FakeEmbedder{Vectors: map[string][]float32{},
		ErrFor: map[embed.InputType]error{embed.InputQuery: errors.New("a stored question is no search query")}}
	for _, text := range texts {
		vector := w.vector()
		w.windows = append(w.windows, vector)
		w.embedder.Vectors[text] = vector
	}
	w.sought = compare.Sought{Question: question, Options: options, Project: "DEMO", Issue: &w.home, Parent: &w.parent,
		Viewer: w.viewer(t, nearestFull), AnsweredBefore: w.before, Limit: nearestLimit}
	return w
}

func (w *nearestWorld) storedTexts(t *testing.T, question string, options []model.AskOption) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.other+"/asks",
		map[string]any{"question": question, "options": options}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("ask the question: status=%d body=%s", response.Code, response.Body.String())
	}
	texts := apitest.WindowTexts(t, w.database, "ask_part", "ask/"+apitest.DecodeBody[model.Ask](t, response).ID)
	return slices.Sorted(maps.Values(texts))
}

func (w *nearestWorld) viewer(t *testing.T, person string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(person))
	if err != nil {
		t.Fatalf("read what %s may see: %v", person, err)
	}
	return viewer
}

func (w *nearestWorld) vector() []float32 {
	vector := make([]float32, embed.Dimension)
	for axis := range 8 {
		vector[axis] = float32(w.random.NormFloat64())
	}
	return vector
}

func (w *nearestWorld) beside() []float32 {
	w.nearby++
	vector := slices.Clone(w.windows[0])
	vector[8] = 0.01 * float32(w.nearby)
	return vector
}

type nearestRow struct {
	issue, document string
	state           string
	at              time.Time
	identity        string
	windows         [][]float32
}

func (w *nearestWorld) seed(t *testing.T, row nearestRow) string {
	t.Helper()
	return w.seedAll(t, row)[0]
}

func (w *nearestWorld) seedAll(t *testing.T, rows ...nearestRow) []string {
	t.Helper()
	var ids, issues, documents, states, times, parts, identities, vectors []string
	var numbers []int
	for _, row := range rows {
		id := uuid.NewString()
		ids, issues, documents = append(ids, id), append(issues, row.issue), append(documents, row.document)
		states = append(states, cmp.Or(row.state, "answered"))
		times = append(times, cmp.Or(row.at, w.before.Add(-time.Hour)).Format(time.RFC3339Nano))
		for number, window := range row.windows {
			parts, numbers = append(parts, id), append(numbers, number+1)
			identities, vectors = append(identities, cmp.Or(row.identity, w.embedder.Identity())), append(vectors, embed.Literal(window))
		}
	}
	apitest.SeedExec(t, w.database, "questions", `
		insert into asks (id, issue_key, artifact_id, author, question, state, answer, resolution)
		select id::uuid, nullif(issue, ''), nullif(document, '')::uuid, '{"kind":"session","id":"session-of-a-test"}', 'Which brush do we use?', state,
			case when state = 'answered' then jsonb_build_object('user', 'dana@example.com', 'selected', '[]'::jsonb, 'text', 'The wide one.', 'at', at) end,
			case when state = 'resolved' then jsonb_build_object('kind', 'resolved', 'reason', 'The shed is gone.', 'actor', '{"kind":"user","id":"alice"}'::jsonb, 'at', at) end
		  from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[]) row (id, issue, document, state, at)`,
		ids, issues, documents, states, times)
	apitest.SeedExec(t, w.database, "the questions' vectors", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'ask_part', 'ask/' || ask || '#b' || number, 'a window', 'a hash', 'a hash', model, vector::vector, now(), array['b' || number]
		  from unnest($1::text[], $2::int[], $3::text[], $4::text[]) row (ask, number, model, vector)`,
		parts, numbers, identities, vectors)
	return ids
}

func (w *nearestWorld) place(t *testing.T, ask string, window []float32) {
	t.Helper()
	apitest.WindowTexts(t, w.database, "ask_part", "ask/"+ask)
	apitest.SeedExec(t, w.database, "the vectors of an ask", `
		update embeddings set embedding = $2::vector, model = $3, embedded_hash = content_hash, embedded_at = now()
		 where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1`, ask, embed.Literal(window), w.embedder.Identity())
}

func (w *nearestWorld) reserve(t *testing.T, asks ...string) {
	t.Helper()
	apitest.SeedExec(t, w.database, "questions that only their author may read", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'ask', id, 'ask', $2, $3, now(), '{"kind":"session","id":"session-of-a-test"}', 0 from unnest($1::text[]) id
		on conflict (kind, id) do update set visibility = excluded.visibility`, asks, graphstore.VisibilityAuthor, graphstore.StateLive)
}

func nearestTo(ctx context.Context, server *core.Server, sought compare.Sought) (found []string, read string, err error) {
	finder := searchkit.NewNearestAsks(server)
	vectors, err := finder.Vectors(ctx, sought)
	if err != nil {
		return nil, "", err
	}
	return finder.Nearest(ctx, sought, vectors)
}

func (w *nearestWorld) nearest(t *testing.T, sought compare.Sought) []string {
	t.Helper()
	deps := w.deps
	deps.Embedder = w.embedder
	found, read, err := nearestTo(t.Context(), w.server(deps), sought)
	if err != nil {
		t.Fatalf("find the nearest questions: %v", err)
	}
	w.read = read
	return found
}

func (w *nearestWorld) server(deps core.Deps) *core.Server {
	served := testserver.DirectServer(deps)
	w.items = map[core.MeaningItemKind]int{}
	served.Hooks.ForceMeaningVectorWalk, served.MeaningColdBudget = w.walks, 50*time.Millisecond
	served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
		w.items[item.Kind]++
		switch walk := item.Kind == searchkit.MeaningWalkItemForTest; {
		case walk && w.stuck:
			return []string{"select pg_sleep(30)"}
		case walk && w.once:
			return []string{"set local hnsw.iterative_scan = off"}
		}
		return nil
	}
	return served.Server
}

func (w *nearestWorld) fill(t *testing.T, done bool) {
	t.Helper()
	apitest.SeedExec(t, w.database, "whether the fill of meaning_vectors is done", `update meaning_vectors_fill set done = $1`, done)
}

func (w *nearestWorld) eachRead(t *testing.T, check func(t *testing.T)) {
	t.Helper()
	windows := len(w.windows)
	for _, read := range []struct {
		name         string
		set          func()
		read         string
		walks, exact int
	}{
		{"before the fill is done", func() { w.fill(t, false) }, "fill_not_done", 0, 0},
		{"compared one by one", func() { w.fill(t, true) }, "small", 0, windows},
		{"before the project's index is built", func() { w.walks = true }, "graph_missing", 0, windows},
		{"along the project's own index", func() { buildWalkTwinGraphs(t, w.database, "DEMO") }, "index", windows, 0},
		{"after a walk that reached its time limit", func() {
			apitest.SeedExec(t, w.database, "no index in memory", `delete from public.meaning_vectors_residency`)
			w.stuck = true
		}, "graph_cold", 1, 0},
		{"with no record of what is in memory", func() { failTheReachRead(t, w.database) }, "reach_failed", 0, 0},
		{"with no record of the fill", func() {
			apitest.SeedExec(t, w.database, "take the fill's record away", `alter table public.meaning_vectors_fill rename to meaning_vectors_fill_away`)
		}, "fill_unread", 0, 0},
	} {
		read.set()
		t.Run(read.name, func(t *testing.T) {
			check(t)
			if w.read != read.read {
				t.Errorf("the last read says that it read by %q, want %q", w.read, read.read)
			}
			if walks, exact := w.items[searchkit.MeaningWalkItemForTest], w.items[searchkit.MeaningExactItemForTest]; walks != read.walks || exact != read.exact {
				t.Errorf("the last read walked %d times and compared the project's vectors one by one %d times, want %d and %d", walks, exact, read.walks, read.exact)
			}
		})
	}
}

func cosineDistance(a, b []float32) float64 {
	var product, ofA, ofB float64
	for axis := range a {
		product += float64(a[axis]) * float64(b[axis])
		ofA += float64(a[axis]) * float64(a[axis])
		ofB += float64(b[axis]) * float64(b[axis])
	}
	return 1 - product/math.Sqrt(ofA*ofB)
}

func exactlyNearest(windows [][]float32, stored map[string][][]float32) []string {
	distances := map[string]float64{}
	for ask, held := range stored {
		distances[ask] = math.Inf(1)
		for _, window := range windows {
			for _, vector := range held {
				distances[ask] = min(distances[ask], cosineDistance(window, vector))
			}
		}
	}
	return slices.SortedFunc(maps.Keys(distances), func(a, b string) int {
		return cmp.Or(cmp.Compare(distances[a], distances[b]), strings.Compare(a, b))
	})
}

// Each question that must not count holds the new question's own vector, so one that counted would
// stand first.
func TestTheNearestAnsweredQuestionsAreTheExactOnes(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	stored := map[string][][]float32{}
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	for number := range 24 {
		row := nearestRow{issue: []string{w.home, w.other, "", w.parent}[number%4]}
		if row.issue == "" {
			row.document = document.ID
		}
		for range 1 + number%3 {
			row.windows = append(row.windows, w.vector())
		}
		stored[w.seed(t, row)] = row.windows
	}
	twin := w.beside()
	for range 3 {
		stored[w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.vector(), twin}})] = [][]float32{twin}
	}

	chosen := apitest.CreateSearchAsk(t, w.handler, w.home, "Which ladder do we borrow?", "The tall one", "The short one")
	apitest.AnswerSearchAsk(t, w.handler, chosen, map[string]any{"selected": []string{"The tall one"}})
	const blockQuestion = "Which hinge does the gate get?"
	spec := "# Spec\n\nHow the gate is hung.\n\n:::ask{#hinge urgency=\"med\" multiple=\"false\"}\n" + blockQuestion + "\n:::\n"
	gate := testserver.CreateAdviceIssue(t, w.handler, "DEMO", "Hang the gate", &spec)
	block := apitest.IndexedDecisionBlocks(t, w.handler, gate.Key, gate.PrimaryArtifactID, map[string]string{"hinge": blockQuestion})["hinge"]
	apitest.AnswerSearchAsk(t, w.handler, block, map[string]any{"text": "The brass one."})
	for _, ask := range []string{chosen, block} {
		vector := w.beside()
		w.place(t, ask, vector)
		stored[ask] = [][]float32{vector}
	}
	late := apitest.CreateSearchAsk(t, w.handler, w.home, "Which rope holds the swing?", "Hemp", "Nylon")
	stored[late] = [][]float32{w.beside()}
	w.place(t, late, stored[late][0])
	apitest.AnswerSearchAsk(t, w.handler, late, map[string]any{"text": "The hemp one."})
	apitest.WindowOwedItems(t, w.database)
	var waits bool
	if err := w.database.Pool.QueryRow(t.Context(), `
		select exists (select from embedding_queue q join embeddings e using (kind, id)
		 where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1 and q.content_hash <> e.embedded_hash)`, late).Scan(&waits); err != nil || !waits {
		t.Fatalf("control: the text of %s with its answer waits for its vector: %t, %v", late, waits, err)
	}

	own := [][]float32{w.windows[0]}
	open := apitest.CreateSearchAsk(t, w.handler, w.home, "Which bucket do we fill?", "Tin", "Zinc")
	w.place(t, open, own[0])
	requested := apitest.SessionRequest(t, w.handler, http.MethodPost,
		"/api/v1/artifacts/"+gate.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask.ID
	apitest.AnswerSearchAsk(t, w.handler, approval, map[string]any{"selected": []string{"Request changes"}, "text": "Name the hinge."})
	w.place(t, approval, own[0])
	left := map[string]string{
		"open":                        open,
		"a request for approval":      approval,
		"open by its row":             w.seed(t, nearestRow{issue: w.home, state: "open", windows: own}),
		"resolved":                    w.seed(t, nearestRow{issue: w.home, state: "resolved", windows: own}),
		"answered at the bound":       w.seed(t, nearestRow{issue: w.home, at: w.before, windows: own}),
		"answered after the bound":    w.seed(t, nearestRow{issue: w.parent, at: w.before.Add(time.Minute), windows: own}),
		"beside the parent issue":     w.seed(t, nearestRow{issue: w.cousin, windows: own}),
		"with another model's vector": w.seed(t, nearestRow{issue: w.home, identity: "another-model", windows: own}),
		"with no vector":              w.seed(t, nearestRow{issue: w.home}),
	}

	want := exactlyNearest(w.windows, stored)
	if len(want) <= nearestLimit {
		t.Fatalf("the world holds %d questions that count, want more than the limit %d", len(want), nearestLimit)
	}
	firstAlone := exactlyNearest(w.windows[:1], stored)
	if slices.Equal(firstAlone[:nearestLimit], want[:nearestLimit]) {
		t.Fatal("the first window alone gives the same questions, so nothing shows that the second one counts")
	}
	alone := w.sought
	alone.Issue, alone.Parent = nil, nil
	inProject := maps.Clone(stored)
	for ask := range stored {
		var issue *string
		if err := w.database.Pool.QueryRow(t.Context(), `select issue_key from asks where id = $1::uuid`, ask).Scan(&issue); err != nil {
			t.Fatalf("read the issue of a question: %v", err)
		}
		if issue != nil && *issue == w.parent {
			delete(inProject, ask)
		}
	}
	w.eachRead(t, func(t *testing.T) {
		got := w.nearest(t, w.sought)
		for what, ask := range left {
			if at := slices.Index(got, ask); at >= 0 {
				t.Errorf("the question %s stands at place %d, want it left out", what, at+1)
			}
		}
		if !slices.Equal(got, want[:nearestLimit]) {
			t.Errorf("the nearest questions are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want[:nearestLimit], "\n"))
		}
		if got, want := w.nearest(t, alone), exactlyNearest(w.windows, inProject)[:nearestLimit]; !slices.Equal(got, want) {
			t.Errorf("for a question on no issue the nearest questions are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestAHiddenQuestionChangesNoNearestOne(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	const member = "robin@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	reader := w.sought
	reader.Viewer = w.viewer(t, member)
	stored := map[string][][]float32{}
	for range nearestLimit + 4 {
		windows := [][]float32{w.vector()}
		stored[w.seed(t, nearestRow{issue: w.other, windows: windows})] = windows
	}
	every := reader
	every.Limit = 10 * nearestLimit
	want, wantEvery := w.nearest(t, reader), w.nearest(t, every)
	if exact := exactlyNearest(w.windows, stored); !slices.Equal(want, exact[:nearestLimit]) || !slices.Equal(wantEvery, exact) {
		t.Fatalf("before the hidden questions the reader finds %d and %d questions, want the exact %d and %d",
			len(want), len(wantEvery), nearestLimit, len(exact))
	}

	var onParent []string
	for range 2 * nearestLimit {
		onParent = append(onParent, w.seed(t, nearestRow{issue: w.parent, windows: [][]float32{w.beside()}}))
		w.seed(t, nearestRow{issue: w.cousin, windows: [][]float32{w.beside()}})
	}
	var reserved []string
	for range 2 * nearestLimit {
		reserved = append(reserved, w.seed(t, nearestRow{issue: w.home, windows: [][]float32{w.beside()}}))
	}
	w.reserve(t, reserved...)

	w.eachRead(t, func(t *testing.T) {
		seesBoth := w.nearest(t, w.sought)
		if len(seesBoth) != nearestLimit {
			t.Fatalf("a reader of both projects finds %d questions, want %d", len(seesBoth), nearestLimit)
		}
		for _, ask := range seesBoth {
			if !slices.Contains(onParent, ask) {
				t.Fatalf("a reader of both projects finds %s, want the parent's questions alone, or they are not nearer than the others", ask)
			}
		}
		if got := w.nearest(t, reader); !slices.Equal(got, want) {
			t.Errorf("beside the hidden questions the reader finds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if got := w.nearest(t, every); !slices.Equal(got, wantEvery) {
			t.Errorf("beside the hidden questions the reader finds %d questions, want the same %d", len(got), len(wantEvery))
		}
	})
}

// A question that is gone leaves a dead entry in the index until its next vacuum. The index holds half
// of each number's precision, so two questions at almost one distance can change places.
func TestQuestionsHiddenAfterTheIndexHeldThemTakeNoPlace(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	sought := w.sought
	sought.Parent = nil
	var far, beside []nearestRow
	for range 450 {
		far = append(far, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
	}
	for range 250 {
		beside = append(beside, nearestRow{issue: w.other, windows: [][]float32{w.beside()}})
	}
	stored := map[string][][]float32{}
	for index, ask := range w.seedAll(t, far...) {
		stored[ask] = far[index].windows
	}
	near := w.seedAll(t, beside...)
	buildWalkTwinGraphs(t, w.database, "DEMO")
	apitest.SeedExec(t, w.database, "the hidden questions keep their places in the graph",
		"alter table "+meaningVectorPartitionOf(t, w.database, "DEMO")+" set (autovacuum_enabled = false)")
	w.walks = true
	if got := w.nearest(t, sought); w.read != "index" || slices.ContainsFunc(got, func(ask string) bool { return !slices.Contains(near, ask) }) {
		t.Fatalf("control: before they are hidden the search reads by %q and finds %v, want a walk that finds the near questions alone", w.read, got)
	}
	want := slices.Sorted(slices.Values(exactlyNearest(w.windows, stored)[:nearestLimit]))
	for _, step := range []struct {
		name string
		hide func()
	}{
		{"reserved for their author", func() { w.reserve(t, near...) }},
		{"gone", func() {
			apitest.SeedExec(t, w.database, "questions that are gone", `delete from asks where id = any($1::text[]::uuid[])`, near)
		}},
	} {
		step.hide()
		for _, ends := range []struct {
			once bool
			read string
		}{{false, "index"}, {true, "walk_short"}} {
			w.once = ends.once
			if got := slices.Sorted(slices.Values(w.nearest(t, sought))); !slices.Equal(got, want) || w.read != ends.read {
				t.Errorf("once the near questions are %s, and a walk ends at its first 400 vectors: %t, the search reads by %q and finds\n%s\nwant that it reads by %q and finds\n%s",
					step.name, ends.once, w.read, strings.Join(got, "\n"), ends.read, strings.Join(want, "\n"))
			}
		}
	}
}

func TestAPrivateProjectGivesNoNearestQuestion(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	mine := w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.windows[0]}})
	parents := w.seed(t, nearestRow{issue: w.parent, windows: [][]float32{w.beside()}})
	sought := w.sought
	sought.Viewer = apitest.EveryProjectViewer
	for _, step := range []struct {
		name string
		do   func()
		want []string
	}{
		{"both projects are public", func() {}, []string{mine, parents}},
		{"the parent's project is private", func() { testserver.MakeProjectPrivate(t, w.database, w.deps, "ELDER") }, []string{mine}},
		{"both projects are private", func() { testserver.MakeProjectPrivate(t, w.database, w.deps, "DEMO") }, nil},
		{"the question's own project is private", func() {
			apitest.SeedExec(t, w.database, "make ELDER public", `update projects set visibility = 'public' where key = 'ELDER'`)
		}, nil},
	} {
		step.do()
		for _, filled := range []bool{true, false} {
			w.fill(t, filled)
			if got := w.nearest(t, sought); !slices.Equal(got, step.want) {
				t.Errorf("where %s, and the fill is done: %t, the nearest questions are %v, want %v", step.name, filled, got, step.want)
			}
		}
	}
}

// With sequential scans and sorts off, Postgres walks the shared index for each statement that can
// use it, which the control shows.
func TestTheNearestReadWalksNoSharedIndex(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	for range nearestLimit + 4 {
		w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
		w.seed(t, nearestRow{issue: w.cousin, windows: [][]float32{w.vector()}})
	}
	walksNone := func(t testing.TB, plan json.RawMessage) {
		t.Helper()
		read := false
		for _, scan := range explaintest.Scans(t, plan) {
			read = read || scan.Relation == "embeddings"
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			if strings.HasPrefix(scan.Index, "embeddings_cosine") {
				t.Errorf("the statement walks %s:\n%s", scan.Index, explaintest.Outline(t, plan))
			}
		}
		if !read {
			t.Errorf("the statement reads no vector:\n%s", explaintest.Outline(t, plan))
		}
	}
	pushed := []string{"set enable_seqscan = off", "set enable_sort = off", "set enable_bitmapscan = off"}
	control := explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, `
		select id from embeddings where kind = 'ask_part' and embedding is not null order by embedding <=> $1::vector limit 20`,
		pushed, embed.Literal(w.windows[0]))
	explaintest.RequireControlFails(t, "the nearest windows of every project", "the control",
		"a walk of the shared index from a read of the project's own vectors", control, func(tb testing.TB) { walksNone(tb, control) })
	for name, settings := range map[string][]string{"as the server plans it": nil, "with the walk made cheap": pushed} {
		t.Run(name, func(t *testing.T) {
			walksNone(t, explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, searchkit.NearestAsksSQLForTest, settings,
				searchkit.NearestAsksArgumentsForTest(w.windows, w.embedder.Identity(), w.sought)...))
		})
	}
}

func TestTheNearestReadWalksItsProjectsOwnIndex(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	for range nearestLimit + 4 {
		w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
		w.seed(t, nearestRow{issue: w.cousin, windows: [][]float32{w.vector()}})
	}
	buildWalkTwinGraphs(t, w.database, "DEMO")
	w.walks = true
	partition := meaningVectorPartitionOf(t, w.database, "DEMO")
	plans := &apitest.ReportedPlans{}
	w.deps.Store = apitest.ExplainedStoreOf(t, w.database, 4, plans.Notice)
	w.nearest(t, w.sought)
	walked := 0
	for _, plan := range plans.Take(t) {
		for _, scan := range explaintest.IndexScans(t, plan) {
			if strings.HasPrefix(scan.Index, "embeddings_cosine") {
				t.Errorf("a statement walks the index %s, which all projects share:\n%s", scan.Index, explaintest.Outline(t, plan))
			}
			if scan.Index == store.MeaningGraphName(partition, "ask") {
				walked++
			}
		}
	}
	if walked != len(w.windows) {
		t.Errorf("the statements walk the index of DEMO's questions %d times, want once for each of the %d vectors", walked, len(w.windows))
	}
}

func TestTheNearestReadKeepsTheVectorsOutOfItsSorts(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	for range 4 * nearestLimit {
		w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
	}
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, searchkit.NearestAsksSQLForTest, []string{"set work_mem = '64kB'"},
		searchkit.NearestAsksArgumentsForTest(w.windows, w.embedder.Identity(), w.sought)...)
	if written := explaintest.Nodes(t, plan)[0].TempWrittenBlocks; written > 0 {
		t.Errorf("the statement writes %.0f blocks to temporary files, want none:\n%s", written, explaintest.Outline(t, plan))
	}
}

func TestTheNearestReadSaysThatItFailed(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	w.seed(t, nearestRow{issue: w.other, windows: w.windows})
	unresolved := w.sought
	unresolved.Viewer = model.Viewer{}
	for name, read := range map[string]struct {
		embedder embed.Embedder
		sought   compare.Sought
	}{
		"no embedder":              {nil, w.sought},
		"an embedder that failed":  {&apitest.FakeEmbedder{Err: errors.New("the model service did not answer")}, w.sought},
		"a viewer nobody resolved": {w.embedder, unresolved},
	} {
		deps := w.deps
		deps.Embedder = read.embedder
		if found, _, err := nearestTo(t.Context(), testserver.DirectServer(deps).Server, read.sought); err == nil {
			t.Errorf("with %s the read gives %v, want an error", name, found)
		}
	}
}

func TestANearestReadThatRunsOutOfTimeSaysHowItRead(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	var seeded []nearestRow
	for range 30 {
		seeded = append(seeded, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
	}
	w.seedAll(t, seeded...)
	deps := w.deps
	deps.Embedder = w.embedder
	for _, c := range []struct {
		name, want string
		set        func()
		slow       core.MeaningItemKind
	}{
		{"a project so small that a walk would not be faster", "small", func() {}, searchkit.MeaningExactItemForTest},
		{"a comparison with every question, for want of an index", "graph_missing", func() { w.walks = true }, searchkit.MeaningExactItemForTest},
		{"a walk of the index", "index", func() { buildWalkTwinGraphs(t, w.database, "DEMO") }, searchkit.MeaningWalkItemForTest},
		{"a comparison with every question after a walk that ended short", "walk_short", func() { w.once = true }, searchkit.MeaningShortItemForTest},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.set()
			served := w.server(deps)
			asked, stop := context.WithCancel(t.Context())
			defer stop()
			prepare := served.Hooks.BeforeMeaningItem
			served.Hooks.BeforeMeaningItem = func(ctx context.Context, item core.MeaningItemSeen) []string {
				if item.Kind == c.slow {
					stop()
				}
				return prepare(ctx, item)
			}
			if found, read, err := nearestTo(asked, served, w.sought); err == nil || read != c.want {
				t.Errorf("the search finds %d questions, says that it read by %q and ends with %v, want %q and an error", len(found), read, err, c.want)
			}
		})
	}
	lock, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table meaning_vectors_residency`); err != nil {
		t.Fatal(err)
	}
	asked, stop := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer stop()
	if _, read, err := nearestTo(asked, w.server(deps), w.sought); err == nil || read != "" {
		t.Errorf("a search that cannot read the indexes' state in time says that it read by %q and ends with %v, want no word and an error", read, err)
	}
}

func TestTheNearestReadsTakeTurns(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	near := w.seed(t, nearestRow{issue: w.other, windows: w.windows})
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	deps := w.deps
	deps.Embedder, deps.Clock = w.embedder, fake
	server := testserver.DirectServer(deps).Server

	type reading struct {
		found []string
		err   error
	}
	read := func() <-chan reading {
		answer := make(chan reading, 1)
		go func() {
			found, _, err := nearestTo(t.Context(), server, w.sought)
			answer <- reading{found, err}
		}()
		return answer
	}
	turn := func() (done func()) {
		t.Helper()
		done, err := searchkit.ServerNearestTurnForTest(server, t.Context())
		if err != nil {
			t.Fatalf("take a turn that is free: %v", err)
		}
		return done
	}
	turn()
	if got := testwait.Receive(t, "the answer of a read beside one that holds its turn", read()); got.err != nil || !slices.Equal(got.found, []string{near}) {
		t.Fatalf("a read beside one that holds its turn gives %v and %v, want %s", got.found, got.err, near)
	}
	done := turn()

	late := read()
	fake.AwaitArmedAt(t, "a read that waits for its turn", start.Add(searchkit.NearestWaitForTest))
	fake.Advance(searchkit.NearestWaitForTest)
	if got := testwait.Receive(t, "the answer of a read that gets no turn", late); !errors.Is(got.err, compare.ErrBusy) {
		t.Errorf("a read that got no turn in %s gives %v and %v, want compare.ErrBusy", searchkit.NearestWaitForTest, got.found, got.err)
	}

	next := read()
	fake.AwaitArmedAt(t, "a second read that waits for its turn", start.Add(2*searchkit.NearestWaitForTest))
	done()
	if got := testwait.Receive(t, "the answer of a read whose turn comes", next); got.err != nil || !slices.Equal(got.found, []string{near}) {
		t.Errorf("a read whose turn came gives %v and %v, want %s", got.found, got.err, near)
	}
	if got := testwait.Receive(t, "the answer of a read after one that ended", read()); got.err != nil {
		t.Errorf("the read after one that ended gives %v, want its turn back", got.err)
	}
}
