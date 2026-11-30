package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// The coverage route over the vector sets of dispatch://INFRA-5538 (RC4, the plan's "Counts, the
// coverage route and \"filled\"", and the check cc-next-set): its fields count the current set
// alone, as on main, next counts the next set alone, last_move is the newest move's record, and a
// current set of the new store answers 503 SEARCH_COVERAGE_NOT_FILLED until it is filled.

// nextSetIdentity is the next embedder's identity in these tests: another deployment than the
// current embedder's (fakeEmbedder, embed.BedrockModel).
const nextSetIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"

// nextSetSize is the next set's size: another size than the embeddings store's.
const nextSetSize = 1024

// setEmbedder embeds every text as one unit vector of its size, under its identity, batch texts
// a call at most (Bedrock's limits where batch is 0).
type setEmbedder struct {
	identity  string
	dimension int
	batch     int
}

func (e setEmbedder) Identity() string { return e.identity }

func (e setEmbedder) Limits() embed.Limits {
	limits := new(embed.BedrockClient).Limits()
	if e.batch > 0 {
		limits.MaxBatchTexts = e.batch
	}
	return limits
}

func (e setEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i := range vectors {
		vectors[i] = make([]float32, e.dimension)
		vectors[i][0] = 1
	}
	return vectors, nil
}

// vectorSetsServer is a server whose process registered setup (vectorsets.Register) and embeds
// search queries with embedder, over a database of its own.
func vectorSetsServer(t *testing.T, setup vectorsets.Setup, embedder embed.Embedder) (http.Handler, *store.Store, Deps, *vectorsets.Sets) {
	t.Helper()
	database := storetest.Open(t)
	sets, err := vectorsets.Register(context.Background(), database, setup)
	if err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	handler, _, deps := newTestServer(t, testServerOptions{store: database, embedder: embedder, vectorSets: sets})
	return handler, database, deps, sets
}

// mainCurrentKey is the current embedder of these tests at main's text and size, whose set the
// embeddings store holds.
var mainCurrentKey = vectorsets.Key{Identity: embed.BedrockModel, TextVersion: itemblocks.TextOne, Dimension: embed.Dimension}

// nextSetKey is the next embedder of these tests, at text version 2 and nextSetSize.
var nextSetKey = vectorsets.Key{Identity: nextSetIdentity, TextVersion: itemblocks.TextTwo, Dimension: nextSetSize}

// embedSet runs set's queue (embedqueue.ProcessBatch) with embedder, batch after batch, up to
// batches batches (0 for no bound), and answers how many rows it embedded.
func embedSet(t *testing.T, database *store.Store, set vectorsets.Set, embedder embed.Embedder, batches int) int {
	t.Helper()
	deps := embedqueue.Deps{Store: database, Embedder: embedder, Set: set}
	embedded := 0
	for batch := 0; batches == 0 || batch < batches; batch++ {
		succeeded, failed, blocked, _, err := embedqueue.ProcessBatch(context.Background(), deps)
		if err != nil {
			t.Fatalf("embed %s: %v", set, err)
		}
		embedded += succeeded
		if succeeded+failed == 0 || blocked {
			break
		}
	}
	return embedded
}

// setCountsOf is set's counts as its rows hold them, kind by kind, read from embedding_set_rows
// itself: items (a row whose text has something to embed), current (of those, a row holding a
// vector of its current text), failed (dead and not current) and lacking (the rest). An oldest
// lacking age is not read; the caller holds it to whether anything lacks.
func setCountsOf(t *testing.T, database *store.Store, set vectorsets.Set) (model.SearchCoverageCounts, map[string]model.SearchCoverageCounts) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind, count(*),
		       count(*) filter (where embedding is not null and embedded_hash = content_hash),
		       count(*) filter (where dead and not coalesce(embedding is not null and embedded_hash = content_hash, false))
		from embedding_set_rows where set_id = $1 and text_snapshot ~ '[^[:space:]]'
		group by kind`, set.ID)
	if err != nil {
		t.Fatalf("count the rows of %s: %v", set, err)
	}
	kinds := map[string]model.SearchCoverageCounts{}
	var total model.SearchCoverageCounts
	var kind string
	var counts model.SearchCoverageCounts
	if _, err := pgx.ForEachRow(rows, []any{&kind, &counts.Items, &counts.Current, &counts.Failed}, func() error {
		counts.Lacking = counts.Items - counts.Current - counts.Failed
		kinds[kind] = counts
		total.Items += counts.Items
		total.Current += counts.Current
		total.Failed += counts.Failed
		total.Lacking += counts.Lacking
		return nil
	}); err != nil {
		t.Fatalf("count the rows of %s: %v", set, err)
	}
	return total, kinds
}

// requireCountsOf fails the test unless got holds want's items, current, lacking and failed
// counts, and an oldest lacking age exactly when something lacks.
func requireCountsOf(t *testing.T, what string, got, want model.SearchCoverageCounts) {
	t.Helper()
	if got.Items != want.Items || got.Current != want.Current || got.Lacking != want.Lacking || got.Failed != want.Failed ||
		(got.OldestLackingSeconds != nil) != (want.Lacking > 0) {
		t.Errorf("%s = items %d, current %d, lacking %d, failed %d, an oldest age %t; want items %d, current %d, lacking %d, failed %d and an oldest age only where something lacks",
			what, got.Items, got.Current, got.Lacking, got.Failed, got.OldestLackingSeconds != nil, want.Items, want.Current, want.Lacking, want.Failed)
	}
}

// requireSetCounts fails the test unless total and kinds count set's rows alone (setCountsOf).
func requireSetCounts(t *testing.T, database *store.Store, set vectorsets.Set, what string, total model.SearchCoverageCounts, kinds model.SearchCoverageKinds) {
	t.Helper()
	wantTotal, wantKinds := setCountsOf(t, database, set)
	requireCountsOf(t, what+" total", total, wantTotal)
	for kind, counts := range coverageKinds(model.SearchCoverage{Kinds: kinds}) {
		requireCountsOf(t, what+" "+kind, counts, wantKinds[kind])
	}
}

// currentSetsCoverage is what the route's existing fields answer for the current set alone: main's
// report of the embeddings store's set under the current embedder's identity (embedqueue.Coverage),
// with no next set and no move.
func currentSetsCoverage(t *testing.T, database *store.Store, identity string) model.SearchCoverage {
	t.Helper()
	report, err := embedqueue.Coverage(context.Background(), database, identity)
	if err != nil {
		t.Fatalf("the current set's coverage: %v", err)
	}
	return report
}

// withoutTheSets is report with its next set and its move left out: the fields main answers.
func withoutTheSets(report model.SearchCoverage) model.SearchCoverage {
	report.Next, report.LastMove = nil, nil
	return report
}

// switchingServer is a server whose process holds the current embedder's set, the embeddings
// store's, and a next set of another size at text version 2, over seedSearchCorpus's items, each
// owner windowed in both sets, the current set wholly embedded and the next set about half, with
// the coverage counts filled. It answers what the next set embedded.
func switchingServer(t *testing.T) (http.Handler, *store.Store, *vectorsets.Sets, int) {
	t.Helper()
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{Current: &mainCurrentKey, Next: &nextSetKey}, &fakeEmbedder{})
	seedSearchCorpus(t, handler)
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)
	processAllPending(t, database, &fakeEmbedder{})
	next := *sets.State().Next
	total, _ := setCountsOf(t, database, next)
	if total.Items < 4 || total.Current != 0 {
		t.Fatalf("the next set holds %+v before its queue runs, want at least one item of four kinds and none embedded", total)
	}
	embedded := embedSet(t, database, next, setEmbedder{identity: nextSetIdentity, dimension: nextSetSize, batch: int(total.Items / 2)}, 1)
	if embedded == 0 || int64(embedded) >= total.Items {
		t.Fatalf("the next set's queue embedded %d of its %d items, want about half", embedded, total.Items)
	}
	return handler, database, sets, embedded
}

// recordMove records a move from the process's current set to its next one with the counts
// given, and answers its moment.
func recordMove(t *testing.T, database *store.Store, state *vectorsets.State, toLacking, toFailed, fromFailed int64) time.Time {
	t.Helper()
	var movedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		insert into embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed)
		values ($1, $2, $3, $4, $5) returning moved_at`,
		state.Current.ID, state.Next.ID, toLacking, toFailed, fromFailed).Scan(&movedAt); err != nil {
		t.Fatalf("record the move: %v", err)
	}
	return movedAt
}

// RC4's coverage answer while a next set fills and once search has moved (dispatch://INFRA-5538):
// the route keeps every field and identity stays the bare current embedder's identity, and they
// count the current set alone, equal to main's report of it; next counts the next set alone, about
// half embedded, which no field above counts, with its identity, place, model, text version and
// size, not filled; there is no last_move before a move, and once one is recorded last_move holds
// its moment, both sets' identity and text version, and the counts the test recorded with it.
func TestTheCoverageAnswerKeepsItsFieldsAndAddsTheNextSetAndTheMove(t *testing.T) {
	t.Parallel()
	handler, database, sets, embedded := switchingServer(t)
	state := sets.State()
	next := *state.Next

	report := searchCoverageResponse(t, handler)
	if current := currentSetsCoverage(t, database, embed.BedrockModel); !reflect.DeepEqual(withoutTheSets(report), current) {
		t.Errorf("the route's fields are\n%+v\nwant the current set's alone, main's report of it\n%+v", withoutTheSets(report), current)
	}
	requireCoverageIdentity(t, report, embed.BedrockModel, "bedrock", embed.BedrockModel)
	if report.Next == nil {
		t.Fatalf("the answer holds no next set while one fills: %+v", report)
	}
	place, name := embed.IdentityPlace(nextSetIdentity)
	if got := *report.Next; got.Identity != nextSetIdentity || got.Place != place || got.Model != name ||
		got.TextVersion != 2 || got.Size != nextSetSize || got.Filled {
		t.Errorf("next = identity %q, place %q, model %q, text version %d, size %d, filled %t; want %q, %q, %q, 2, %d, not filled",
			got.Identity, got.Place, got.Model, got.TextVersion, got.Size, got.Filled, nextSetIdentity, place, name, nextSetSize)
	}
	requireSetCounts(t, database, next, "next", report.Next.Total, report.Next.Kinds)
	if report.Next.Total.Current != int64(embedded) {
		t.Errorf("next total current = %d, want the %d its own queue embedded", report.Next.Total.Current, embedded)
	}
	if report.LastMove != nil {
		t.Errorf("the answer holds a last move %+v before any move", *report.LastMove)
	}

	movedAt := recordMove(t, database, state, 0, 3, 5)
	moved := searchCoverageResponse(t, handler)
	if current := currentSetsCoverage(t, database, embed.BedrockModel); !reflect.DeepEqual(withoutTheSets(moved), current) {
		t.Errorf("after the move the route's fields are\n%+v\nwant the current set's alone\n%+v", withoutTheSets(moved), current)
	}
	if moved.LastMove == nil {
		t.Fatalf("the answer holds no last move once one is recorded")
	}
	if got := *moved.LastMove; !got.MovedAt.Equal(movedAt) || deref(got.From.Identity) != embed.BedrockModel || got.From.TextVersion != 1 ||
		deref(got.To.Identity) != nextSetIdentity || got.To.TextVersion != 2 || got.ToLacking != 0 || got.ToFailed != 3 || got.FromFailed != 5 {
		t.Errorf("last_move = %+v (from %q, to %q), want moved at %v from %q at text version 1 to %q at text version 2, to_lacking 0, to_failed 3, from_failed 5",
			got, deref(got.From.Identity), deref(got.To.Identity), movedAt, embed.BedrockModel, nextSetIdentity)
	}
}

// coverageAnswer reads target as alice and answers its status and its body.
func coverageAnswer(t *testing.T, handler http.Handler, target string) (int, string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	return response.Code, response.Body.String()
}

// RC4's "until then": the coverage route of a process whose current set is a set of the new store
// (here at text version 2 and nextSetSize) answers 503 SEARCH_COVERAGE_NOT_FILLED on both API
// versions while that set is not filled, though the embeddings store's counts are, and every item
// of the set is embedded; once the set is filled (its indexes, the marks of its owners written,
// every issue held, and the fold) it answers the set's own counts under the set's identity; and a
// set whose index is gone answers 503 again until the builder builds it, as a set restored with
// its fill recorded before its indexes are built.
func TestACurrentSetOfTheNewStoreAnswersNotFilledUntilFilled(t *testing.T) {
	t.Parallel()
	embedder := setEmbedder{identity: nextSetIdentity, dimension: nextSetSize}
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{Current: &nextSetKey}, embedder)
	ctx := context.Background()
	set := *sets.State().Current
	if set.Store != vectorsets.SetRowsStore {
		t.Fatalf("the current embedder at text version 2 registered %s, want a set of the new store", set)
	}
	seedSearchCorpus(t, handler)
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)
	embedSet(t, database, set, embedder, 0)
	requireNotFilled := func(when string) {
		t.Helper()
		for _, target := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			if status, body := coverageAnswer(t, handler, target); status != http.StatusServiceUnavailable || !strings.Contains(body, "SEARCH_COVERAGE_NOT_FILLED") {
				t.Fatalf("%s, %s answers %d %s; want 503 SEARCH_COVERAGE_NOT_FILLED", when, target, status, body)
			}
		}
	}
	requireNotFilled("with the set not filled")

	if err := vectorsets.BuildIndexes(ctx, database); err != nil {
		t.Fatalf("build the set's indexes: %v", err)
	}
	if err := vectorsets.MarkOwners(ctx, database); err != nil {
		t.Fatalf("mark the set's owners: %v", err)
	}
	windowOwedOwners(t, deps)
	if err := embedqueue.Cover(ctx, embedqueue.Deps{Store: database, Embedder: embedder, Set: set}); err != nil {
		t.Fatalf("the set's coverage pass: %v", err)
	}
	embedSet(t, database, set, embedder, 0)
	foldSets := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, vectorsets.CountsLock); err != nil {
				return err
			}
			return vectorsets.Fold(ctx, tx)
		}); err != nil {
			t.Fatalf("fold the sets' counts: %v", err)
		}
	}
	foldSets()
	report := searchCoverageResponse(t, handler)
	place, name := embed.IdentityPlace(nextSetIdentity)
	requireCoverageIdentity(t, report, nextSetIdentity, place, name)
	requireSetCounts(t, database, set, "the filled set's", report.Total, report.Kinds)
	if report.Total.Items == 0 || report.Total.Lacking != 0 || report.Next != nil {
		t.Errorf("the filled set's total = %+v with next %v, want items, none lacking, and no next set", report.Total, report.Next)
	}
	if status, body := coverageAnswer(t, handler, "/api/v2/search-coverage"); status != http.StatusOK {
		t.Errorf("/api/v2/search-coverage answers %d %s once the set is filled, want 200", status, body)
	}

	mustExecAPI(t, database, "drop index "+vectorsets.IndexNames(set)[len(vectorsets.IndexNames(set))-1])
	requireNotFilled("with one of the filled set's indexes gone")
	if err := vectorsets.BuildIndexes(ctx, database); err != nil {
		t.Fatalf("build the set's indexes again: %v", err)
	}
	searchCoverageResponse(t, handler)
}

// mustExecAPI runs statement on database, failing the test on an error.
func mustExecAPI(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// mainSearchCoverage is main's model.SearchCoverage as it stood before dispatch://INFRA-5538, each
// type copied with its JSON tags: the contract every deployed reader of the coverage route decodes
// with (the plan's "Shared shapes").
type mainSearchCoverage struct {
	Identity   *string                        `json:"identity"`
	Place      *string                        `json:"place"`
	Model      *string                        `json:"model"`
	Total      mainSearchCoverageCounts       `json:"total"`
	Kinds      mainSearchCoverageKinds        `json:"kinds"`
	NotIndexed []mainSearchCoverageNotIndexed `json:"not_indexed"`
}

type mainSearchCoverageKinds struct {
	Issue         mainSearchCoverageCounts `json:"issue"`
	DocumentBlock mainSearchCoverageCounts `json:"document_block"`
	CommentBlock  mainSearchCoverageCounts `json:"comment_block"`
	MessageBlock  mainSearchCoverageCounts `json:"message_block"`
	AskPart       mainSearchCoverageCounts `json:"ask_part"`
}

type mainSearchCoverageNotIndexed struct {
	Kind  string `json:"kind"`
	Items int64  `json:"items"`
}

type mainSearchCoverageCounts struct {
	Items                int64  `json:"items"`
	Current              int64  `json:"current"`
	Lacking              int64  `json:"lacking"`
	Failed               int64  `json:"failed"`
	OldestLackingSeconds *int64 `json:"oldest_lacking_seconds"`
}

// decodedAsMain decodes body with main's contract, as a deployed reader does: a member it does not
// know is left aside.
func decodedAsMain(t *testing.T, body []byte) mainSearchCoverage {
	t.Helper()
	var decoded mainSearchCoverage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode the coverage answer with main's contract: %v: %s", err, body)
	}
	return decoded
}

// RC4's "so its deployed readers still read it" (dispatch://INFRA-5538, cc-next-set): the answer
// while the next set fills (with next and no last_move) and the answer after the move (with both),
// each decoded with a copy of main's model.SearchCoverage kept here, hold in every field of main's
// the current set's counts, those main's own report of the current set answers, and none of the
// next set's; the new members are top-level, never under kinds.
func TestTheCoverageAnswerDecodesWithMainsShapeDuringTheSwitchAndAfterTheMove(t *testing.T) {
	t.Parallel()
	handler, database, sets, _ := switchingServer(t)
	current := currentSetsCoverage(t, database, embed.BedrockModel)
	encoded, err := json.Marshal(current)
	if err != nil {
		t.Fatalf("encode the current set's report: %v", err)
	}
	want := decodedAsMain(t, encoded)
	read := func(when string, members ...string) {
		t.Helper()
		status, body := coverageAnswer(t, handler, "/api/v1/search/coverage")
		if status != http.StatusOK {
			t.Fatalf("%s the route answers %d %s", when, status, body)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &top); err != nil {
			t.Fatalf("%s: decode the answer's members: %v", when, err)
		}
		for _, member := range []string{"next", "last_move"} {
			_, held := top[member]
			if wanted := strings.Contains(strings.Join(members, " "), member); held != wanted {
				t.Errorf("%s the answer holds %s %t, want %t: %s", when, member, held, wanted, body)
			}
		}
		var kinds map[string]json.RawMessage
		if err := json.Unmarshal(top["kinds"], &kinds); err != nil || len(kinds) != 5 {
			t.Errorf("%s the answer's kinds are %v (%v), want main's five and nothing beside them", when, kinds, err)
		}
		if got := decodedAsMain(t, []byte(body)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s the answer decoded with main's contract is\n%+v\nwant the current set's counts\n%+v", when, got, want)
		}
	}
	read("while the next set fills", "next")
	recordMove(t, database, sets.State(), 0, 0, 0)
	if err := sets.Reload(context.Background()); err != nil {
		t.Fatalf("read the sets again after the move: %v", err)
	}
	if !sets.State().Moved {
		t.Fatalf("the process's state read no move after one was recorded")
	}
	read("after the move", "next", "last_move")
}
