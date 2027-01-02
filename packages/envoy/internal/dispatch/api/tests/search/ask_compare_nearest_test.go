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
}

func newNearestWorld(t *testing.T) *nearestWorld {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	w := &nearestWorld{handler: handler, database: database, deps: deps, random: rand.New(rand.NewPCG(7, 11)),
		before: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)}
	giveEmbeddings(t, database)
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
	id := uuid.NewString()
	at := cmp.Or(row.at, w.before.Add(-time.Hour))
	state := cmp.Or(row.state, "answered")
	apitest.SeedExec(t, w.database, "a question", `
		insert into asks (id, issue_key, artifact_id, author, question, state, answer, resolution)
		values ($1::uuid, nullif($2, ''), nullif($3, '')::uuid, '{"kind":"session","id":"session-of-a-test"}', 'Which brush do we use?', $4,
			case when $4 = 'answered' then jsonb_build_object('user', 'dana@example.com', 'selected', '[]'::jsonb, 'text', 'The wide one.', 'at', $5::text) end,
			case when $4 = 'resolved' then jsonb_build_object('kind', 'resolved', 'reason', 'The shed is gone.', 'actor', '{"kind":"user","id":"alice"}'::jsonb, 'at', $5::text) end)`,
		id, row.issue, row.document, state, at.Format(time.RFC3339Nano))
	for number, window := range row.windows {
		w.store(t, id, number+1, cmp.Or(row.identity, w.embedder.Identity()), window)
	}
	return id
}

func (w *nearestWorld) store(t *testing.T, ask string, number int, identity string, window []float32) {
	t.Helper()
	apitest.SeedExec(t, w.database, "a question's vector", `
		insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', 'ask/' || $1 || '#b' || $2::int, 'a window', 'a hash', 'a hash', $3, $4::vector, now(), array['b' || $2::int])`,
		ask, number, identity, embed.Literal(window))
}

func (w *nearestWorld) place(t *testing.T, ask string, window []float32) {
	t.Helper()
	apitest.WindowTexts(t, w.database, "ask_part", "ask/"+ask)
	apitest.SeedExec(t, w.database, "the vectors of an ask", `
		update embeddings_with_vectors set embedding = $2::vector, model = $3, embedded_hash = content_hash, embedded_at = now()
		 where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1`, ask, embed.Literal(window), w.embedder.Identity())
}

func nearestTo(ctx context.Context, server *core.Server, sought compare.Sought) ([]string, error) {
	finder := searchkit.NewNearestAsks(server)
	vectors, err := finder.Vectors(ctx, sought)
	if err != nil {
		return nil, err
	}
	return finder.Nearest(ctx, sought, vectors)
}

func (w *nearestWorld) nearest(t *testing.T, sought compare.Sought) []string {
	t.Helper()
	deps := w.deps
	deps.Embedder = w.embedder
	found, err := nearestTo(t.Context(), testserver.DirectServer(deps).Server, sought)
	if err != nil {
		t.Fatalf("find the nearest questions: %v", err)
	}
	return found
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

func halfPrecision(x float32) float32 {
	bits := math.Float32bits(x)
	sign, magnitude := bits&0x80000000, bits&^0x80000000
	switch abs := math.Float32frombits(magnitude); {
	case abs >= 65520:
		return math.Float32frombits(sign | 0x7f800000)
	case abs < 0x1p-14:
		return math.Float32frombits(sign | math.Float32bits(float32(math.RoundToEven(float64(abs)/0x1p-24)*0x1p-24)))
	default:
		magnitude += 0x0fff + (magnitude>>13)&1
		return math.Float32frombits(sign | magnitude&^0x1fff)
	}
}

func halfVector(vector []float32) []float32 {
	half := make([]float32, len(vector))
	for axis, x := range vector {
		half[axis] = halfPrecision(x)
	}
	return half
}

func exactlyNearest(windows [][]float32, stored map[string][][]float32) []string {
	distances := map[string]float64{}
	for ask, held := range stored {
		distances[ask] = math.Inf(1)
		for _, window := range windows {
			for _, vector := range held {
				distances[ask] = min(distances[ask], cosineDistance(halfVector(window), halfVector(vector)))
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
	got := w.nearest(t, w.sought)
	for what, ask := range left {
		if at := slices.Index(got, ask); at >= 0 {
			t.Errorf("the question %s stands at place %d, want it left out", what, at+1)
		}
	}
	if !slices.Equal(got, want[:nearestLimit]) {
		t.Fatalf("the nearest questions are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want[:nearestLimit], "\n"))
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
	if got, want := w.nearest(t, alone), exactlyNearest(w.windows, inProject)[:nearestLimit]; !slices.Equal(got, want) {
		t.Fatalf("for a question on no issue the nearest questions are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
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
	reserved := apitest.CreateSearchAsk(t, w.handler, w.home, "Which key opens the shed?", "Brass", "Iron")
	apitest.AnswerSearchAsk(t, w.handler, reserved, map[string]any{"text": "The brass one."})
	w.place(t, reserved, w.beside())
	apitest.SeedExec(t, w.database, "a question reserved for its author",
		`update graph_nodes set visibility = $2 where kind = 'ask' and id = $1`, reserved, graphstore.VisibilityAuthor)

	if got := w.nearest(t, reader); !slices.Equal(got, want) {
		t.Errorf("beside the hidden questions the reader finds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := w.nearest(t, every); !slices.Equal(got, wantEvery) {
		t.Errorf("beside the hidden questions the reader finds %d questions, want the same %d", len(got), len(wantEvery))
	}

	seesBoth := w.nearest(t, w.sought)
	if len(seesBoth) != nearestLimit {
		t.Fatalf("a reader of both projects finds %d questions, want %d", len(seesBoth), nearestLimit)
	}
	for _, ask := range seesBoth {
		if !slices.Contains(onParent, ask) {
			t.Fatalf("a reader of both projects finds %s, want the parent's questions alone, or they are not nearer than the others", ask)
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
		if got := w.nearest(t, sought); !slices.Equal(got, step.want) {
			t.Errorf("where %s the nearest questions are %v, want %v", step.name, got, step.want)
		}
	}
}

// The nearest read compares the copies in meaning_vectors exactly. With sequential scans and sorts
// off, Postgres walks a graph of the copies for each statement that can use it, which the control
// shows on a graph that the test builds over every partition.
func TestTheNearestReadWalksNoSharedIndex(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	for range nearestLimit + 4 {
		w.seed(t, nearestRow{issue: w.other, windows: [][]float32{w.vector()}})
		w.seed(t, nearestRow{issue: w.cousin, windows: [][]float32{w.vector()}})
	}
	apitest.SeedExec(t, w.database, "a graph of every copy", `create index nearest_walk_control on meaning_vectors using hnsw (embedding halfvec_cosine_ops)`)
	var graphs []string
	if err := w.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(c.relname::text), '{}') from pg_class c join pg_am a on a.oid = c.relam
		where c.relkind = 'i' and a.amname in ('hnsw', 'ivfflat')`).Scan(&graphs); err != nil {
		t.Fatal(err)
	}
	walksNone := func(t testing.TB, plan json.RawMessage) {
		t.Helper()
		read := false
		for _, scan := range explaintest.Scans(t, plan) {
			read = read || strings.HasPrefix(scan.Relation, "meaning_vectors")
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			if slices.Contains(graphs, scan.Index) {
				t.Errorf("the statement walks %s:\n%s", scan.Index, explaintest.Outline(t, plan))
			}
		}
		if !read {
			t.Errorf("the statement reads no copy:\n%s", explaintest.Outline(t, plan))
		}
	}
	pushed := []string{"set enable_seqscan = off", "set enable_sort = off", "set enable_bitmapscan = off"}
	control := explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, `
		select id from meaning_vectors where kind = 'ask_part' order by embedding <=> $1::vector::halfvec(1536) limit 20`,
		pushed, embed.Literal(w.windows[0]))
	explaintest.RequireControlFails(t, "the nearest windows of every project", "the control",
		"a walk of a graph of the copies", control, func(tb testing.TB) { walksNone(tb, control) })
	for name, settings := range map[string][]string{"as the server plans it": nil, "with the walk made cheap": pushed} {
		t.Run(name, func(t *testing.T) {
			walksNone(t, explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, searchkit.NearestAsksSQLForTest, settings,
				searchkit.NearestAsksArgumentsForTest(w.windows, w.embedder.Identity(), w.sought)...))
		})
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
		if found, err := nearestTo(t.Context(), testserver.DirectServer(deps).Server, read.sought); err == nil {
			t.Errorf("with %s the read gives %v, want an error", name, found)
		}
	}
}

// TestTheNearestReadSaysThatItFailedWhileTheFillRuns holds the read of the nearest answered
// questions to an error while the fill of meaning_vectors has not ended, and while no read of the
// fill's record has answered, because a question can lack its copy then: the near-copy comparison is
// then recorded as not made, not made over part of the questions. The control is the same read once
// the fill has ended, which finds the question.
func TestTheNearestReadSaysThatItFailedWhileTheFillRuns(t *testing.T) {
	t.Parallel()
	w := newNearestWorld(t)
	answered := w.seed(t, nearestRow{issue: w.other, windows: w.windows})
	if found := w.nearest(t, w.sought); !slices.Contains(found, answered) {
		t.Fatalf("control: once the fill has ended the read gives %v, want %s among them", found, answered)
	}
	deps := w.deps
	deps.Embedder = w.embedder
	const unfilled = "no read says that the fill of meaning_vectors has ended"
	apitest.SeedExec(t, w.database, "the fill not ended", `update public.meaning_vectors_fill set done = false`)
	found, err := nearestTo(t.Context(), testserver.DirectServer(deps).Server, w.sought)
	if err == nil || !strings.Contains(err.Error(), unfilled) {
		t.Errorf("while the fill runs the read gives %v and the error %v, want the error that the fill has not ended", found, err)
	}

	apitest.SeedExec(t, w.database, "the fill ended", `update public.meaning_vectors_fill set done = true`)
	unread := testserver.DirectServer(deps).Server
	core.FillRecordReadLastForTest(&unread.MeaningVectorsFill).Store(int32(core.FillUnread))
	core.FillRecordReadRereadAtForTest(&unread.MeaningVectorsFill).Store(math.MaxInt64)
	found, err = nearestTo(t.Context(), unread, w.sought)
	if err == nil || !strings.Contains(err.Error(), unfilled) {
		t.Errorf("while no read of the fill's record has answered the read gives %v and the error %v, want the error that no read says the fill has ended", found, err)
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
			found, err := nearestTo(t.Context(), server, w.sought)
			answer <- reading{found, err}
		}()
		return answer
	}
	done, err := searchkit.ServerNearestTurnForTest(server, t.Context())
	if err != nil {
		t.Fatalf("take a turn that is free: %v", err)
	}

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
