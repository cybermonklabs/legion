package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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

// vectorSetsServer is a server whose process registered setup (vectorsets.Register), each key
// with the embedder that embeds a search of its set and its floor, over a database of its own.
func vectorSetsServer(t *testing.T, setup vectorsets.Setup) (http.Handler, *store.Store, Deps, *vectorsets.Sets) {
	t.Helper()
	database := storetest.Open(t)
	sets, err := vectorsets.Register(context.Background(), database, setup)
	if err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	handler, _, deps := newTestServer(t, testServerOptions{store: database, vectorSets: sets})
	return handler, database, deps, sets
}

// searchKey is key with the embedder that embeds a search of its set, at floor.
func searchKey(key vectorsets.Key, embedder embed.Embedder, floor float64) *vectorsets.Key {
	key.Embedder, key.Floor = embedder, floor
	return &key
}

// mainCurrentKey is the current embedder of these tests at main's text and size, whose set the
// embeddings store holds.
var mainCurrentKey = vectorsets.Key{Identity: embed.BedrockModel, TextVersion: itemblocks.TextOne, Dimension: embed.DefaultDimension}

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
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{
		Current: searchKey(mainCurrentKey, &fakeEmbedder{}, vectorsets.DefaultFloor),
		Next:    searchKey(nextSetKey, setEmbedder{identity: nextSetIdentity, dimension: nextSetSize}, vectorsets.DefaultFloor),
	})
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
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{Current: searchKey(nextSetKey, embedder, vectorsets.DefaultFloor)})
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

// mainCountsOf is one set of counts in main's contract, field by field: the answer a reader of
// main's shape must read.
func mainCountsOf(counts model.SearchCoverageCounts) mainSearchCoverageCounts {
	return mainSearchCoverageCounts{
		Items: counts.Items, Current: counts.Current, Lacking: counts.Lacking, Failed: counts.Failed,
		OldestLackingSeconds: counts.OldestLackingSeconds,
	}
}

// mainsShapeOf is report in main's contract, built field by field rather than encoded with this
// tree's tags and decoded again: a member this tree renamed is then a member main's reader no
// longer finds, which the comparison fails on, where a round trip through the current encoder
// would leave both sides without it.
func mainsShapeOf(report model.SearchCoverage) mainSearchCoverage {
	shape := mainSearchCoverage{
		Identity: report.Identity, Place: report.Place, Model: report.Model,
		Total: mainCountsOf(report.Total),
		Kinds: mainSearchCoverageKinds{
			Issue:         mainCountsOf(report.Kinds.Issue),
			DocumentBlock: mainCountsOf(report.Kinds.DocumentBlock),
			CommentBlock:  mainCountsOf(report.Kinds.CommentBlock),
			MessageBlock:  mainCountsOf(report.Kinds.MessageBlock),
			AskPart:       mainCountsOf(report.Kinds.AskPart),
		},
	}
	for _, kind := range report.NotIndexed {
		shape.NotIndexed = append(shape.NotIndexed, mainSearchCoverageNotIndexed{Kind: kind.Kind, Items: kind.Items})
	}
	return shape
}

// RC4's "so its deployed readers still read it" (dispatch://INFRA-5538, cc-next-set): the answer
// while the next set fills (with next and no last_move) and the answer after the move (with both),
// each decoded with a copy of main's model.SearchCoverage kept here, hold in every field of main's
// the current set's counts, those main's own report of the current set answers, and none of the
// next set's; the new members are top-level, never under kinds.
func TestTheCoverageAnswerDecodesWithMainsShapeDuringTheSwitchAndAfterTheMove(t *testing.T) {
	t.Parallel()
	handler, database, sets, _ := switchingServer(t)
	want := mainsShapeOf(currentSetsCoverage(t, database, embed.BedrockModel))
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
			if wanted := slices.Contains(members, member); held != wanted {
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

// The readers over two vector sets (dispatch://INFRA-5538, RC4 and RC7, the plan's "Readers", the
// check cc-next-set): search and the related-item check read the current set alone until search
// moves, then the next set alone at its own floor, each from one snapshot of the sets taken before
// it embeds its query, and the closing setup reads the moved set and nothing of the old one.

// The project, the query and the texts of the readers' tests. No item holds a word of the query
// or of the check's text, so what each answers is its meaning list alone.
const (
	setSearchProject = "NSET"
	setSearchQuery   = "zymurgy cartography"
	setRelatedText   = "Cartography of zymurgy"
	setSearchSpec    = "Body text."
	// nextSetFloor is the next set's floor: above lanternTitle's similarity in the next set, which
	// is above the current set's floor (vectorsets.DefaultFloor).
	nextSetFloor = 0.6
)

// The issues of the readers' tests: astrolabeTitle's is near the query in the current set (0.9)
// and far from it in the next (0); quarryTitle's is at 0.8 in the next set and lanternTitle's at
// 0.5, between the two sets' floors (nextSetMarkers); every other issue is far from the query in
// the current set.
const (
	astrolabeTitle = "Astrolabe calibration routine"
	quarryTitle    = "Quarry gravel tally"
	lanternTitle   = "Lantern oil ledger"
)

var setSearchTitles = []string{astrolabeTitle, quarryTitle, lanternTitle, "Harbour pilot rota", "Orchard pruning plan", "Tannery hide count"}

// nextSetMarkers is the similarities to the query the next set's embedder gives the passages of
// three of the issues, by a word of each title, which every text of an issue's own passages and
// the issue's own text hold at text version 2.
var nextSetMarkers = []nextSetMarker{{"Astrolabe", 0}, {"Quarry", 0.8}, {"Lantern", 0.5}}

// nextSetMarker is a word a text holds and the cosine similarity to the query nextSetEmbedder
// gives that text.
type nextSetMarker struct {
	word       string
	similarity float64
}

// nextSetEmbedder embeds under its identity (nextSetIdentity where it names none) at nextSetSize:
// every query as the unit vector of dimension 0, and each text the queue embeds at the similarity
// to it of the first of markers the text holds, or at rest when it holds none; batch texts a call
// at most (Bedrock's limits where batch is 0).
type nextSetEmbedder struct {
	identity string
	markers  []nextSetMarker
	rest     float64
	batch    int
}

func (e nextSetEmbedder) Identity() string {
	if e.identity != "" {
		return e.identity
	}
	return nextSetIdentity
}

func (e nextSetEmbedder) Limits() embed.Limits { return setEmbedder{batch: e.batch}.Limits() }

func (e nextSetEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		similarity := e.rest
		if inputType == embed.InputQuery {
			similarity = 1
		} else {
			for _, marker := range e.markers {
				if strings.Contains(text, marker.word) {
					similarity = marker.similarity
					break
				}
			}
		}
		vectors[i] = nextSetVector(similarity)
	}
	return vectors, nil
}

// nextSetVector is a vector of nextSetSize whose cosine similarity to nextSetEmbedder's query
// vector is similarity.
func nextSetVector(similarity float64) []float32 {
	vector := make([]float32, nextSetSize)
	vector[0] = float32(similarity)
	vector[1] = float32(math.Sqrt(1 - similarity*similarity))
	return vector
}

// watchedEmbedder is an embedder whose calls a test reads: the texts the queue had it embed, and
// how many queries it embedded. While its queries are held (holdQueries), each query call says so
// on held and waits for the release or for its context to end.
type watchedEmbedder struct {
	embed.Embedder
	queries atomic.Int32
	mu      sync.Mutex
	texts   []string
	hold    chan struct{}
	held    chan struct{}
}

func (w *watchedEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	w.mu.Lock()
	hold, held := w.hold, w.held
	if inputType != embed.InputQuery {
		w.texts = append(w.texts, texts...)
	}
	w.mu.Unlock()
	if inputType == embed.InputQuery {
		w.queries.Add(1)
		if hold != nil {
			held <- struct{}{}
			select {
			case <-hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return w.Embedder.Embed(ctx, texts, inputType)
}

// holdQueries holds each query call from now until release: each held call is told on held.
func (w *watchedEmbedder) holdQueries() (held <-chan struct{}, release func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	hold := make(chan struct{})
	w.hold, w.held = hold, make(chan struct{}, 8)
	return w.held, func() {
		w.mu.Lock()
		w.hold = nil
		w.mu.Unlock()
		close(hold)
	}
}

// embedded is every text the queue had w embed, in the order it embedded them.
func (w *watchedEmbedder) embedded() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.texts)
}

// setSearchWorld is a server whose process holds the current embedder's set, the embeddings
// store's, at main's floor, and a next set at nextSetSize and text version 2 at nextSetFloor, over
// one project's issues of setSearchTitles, each issue and its spec windowed in both sets and the
// current set wholly embedded.
type setSearchWorld struct {
	handler       http.Handler
	database      *store.Store
	deps          Deps
	served        *server
	sets          *vectorsets.Sets
	current, next *watchedEmbedder
	keys          map[string]string
}

// newSetSearchWorld builds a setSearchWorld whose next set's queries next embeds. Its next set
// holds a row for each issue and each window, and no vector yet (fillNext).
func newSetSearchWorld(t *testing.T, next nextSetEmbedder) *setSearchWorld {
	t.Helper()
	w := &setSearchWorld{
		current: &watchedEmbedder{Embedder: &fakeEmbedder{vectors: map[string][]float32{
			issueEmbeddingText(astrolabeTitle, setSearchSpec): angledVector(0.9, 2),
			setSearchQuery: queryVector(),
			setRelatedText: queryVector(),
		}}},
		next: &watchedEmbedder{Embedder: next},
		keys: map[string]string{},
	}
	w.database = storetest.Open(t)
	var err error
	if w.sets, err = vectorsets.Register(context.Background(), w.database, vectorsets.Setup{
		Current: searchKey(mainCurrentKey, w.current, vectorsets.DefaultFloor),
		Next:    searchKey(nextSetKey, w.next, nextSetFloor),
	}); err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	w.handler, _, w.deps, w.served = newRegisteredTestServer(t, testServerOptions{store: w.database, vectorSets: w.sets, relatedBound: meaningVerdictBound(t)})
	createSuggestionProject(t, w.handler, setSearchProject)
	for _, title := range setSearchTitles {
		w.keys[title] = createSearchIssue(t, w.handler, setSearchProject, title, setSearchSpec)
	}
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, w.current)
	return w
}

// nextSet is the world's next set.
func (w *setSearchWorld) nextSet() vectorsets.Set { return *w.sets.State().Next }

// fillNext runs the next set's queue with embedder, up to batches batches (0 for no bound).
func (w *setSearchWorld) fillNext(t *testing.T, embedder embed.Embedder, batches int) int {
	t.Helper()
	return embedSet(t, w.database, w.nextSet(), embedder, batches)
}

// move records a move of search from the current set to the next and has the process read it.
func (w *setSearchWorld) move(t *testing.T) {
	t.Helper()
	recordMove(t, w.database, w.sets.State(), 0, 0, 0)
	if err := w.sets.Reload(context.Background()); err != nil {
		t.Fatalf("read the sets again after the move: %v", err)
	}
	if !w.sets.State().Moved {
		t.Fatal("the process's state read no move after one was recorded")
	}
}

// checker is a direct server on the world's dependencies that runs the related-item check.
func (w *setSearchWorld) checker(t *testing.T) *server {
	t.Helper()
	return directServer(w.deps).withRelatedBound(meaningVerdictBound(t))
}

// keysOf is the keys of titles' issues, in key order.
func (w *setSearchWorld) keysOf(titles ...string) []string {
	keys := make([]string, len(titles))
	for i, title := range titles {
		keys[i] = w.keys[title]
	}
	slices.Sort(keys)
	return keys
}

// setSearchTarget is the search of the query held to issues.
var setSearchTarget = "/api/v1/search?" + url.Values{"q": {setSearchQuery}, "kind": {"issue"}, "limit": {"50"}}.Encode()

// searchedIssuesOf is the keys of the issues response answers, in key order, failing t unless it
// answered 200 with meaning, not degraded.
func searchedIssuesOf(t *testing.T, what string, response *httptest.ResponseRecorder) []string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: the search answered %d %s", what, response.Code, response.Body.String())
	}
	body := decodeBody[displaymodel.SearchResponse](t, response)
	if body.Degraded != "" {
		t.Fatalf("%s: the search answered degraded (%s), want meaning search", what, body.Degraded)
	}
	keys := []string{}
	for _, result := range body.Results {
		keys = append(keys, result.ID)
	}
	slices.Sort(keys)
	return keys
}

// issuesSearched is the keys of the issues a search of the query answers on handler.
func issuesSearched(t *testing.T, what string, handler http.Handler) []string {
	t.Helper()
	return searchedIssuesOf(t, what, dispatchRequest(t, handler, http.MethodGet, setSearchTarget, nil, "alice"))
}

// relatedIssuesOf is the issues suggestions offers, in key order, failing t unless the check
// searched by meaning.
func relatedIssuesOf(t *testing.T, what string, suggestions *model.Suggestions) []string {
	t.Helper()
	if suggestions.Search != relatedMeaningAndKeywords {
		t.Fatalf("%s: the check answered %+v, want it to search by meaning and keywords", what, suggestions)
	}
	return slices.Compact(slices.Sorted(slices.Values(relatedOwnerKeys(suggestions.Related))))
}

// relatedIssues is the issues the related-item check of the check's text offers on srv.
func relatedIssues(t *testing.T, what string, srv *server) []string {
	t.Helper()
	return relatedIssuesOf(t, what, srv.relatedCheck(context.Background(), relatedInput{
		project: setSearchProject, text: setRelatedText, viewer: fixedRelatedViewer(everyProjectViewer)}))
}

// commentBlocksEmbedding is where meaning search stands on the first block of comment, as
// GET /api/v1/comments/{id}/blocks answers it.
func commentBlocksEmbedding(t *testing.T, handler http.Handler, comment string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment+"/blocks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the blocks of comment %s: %d %s", comment, response.Code, response.Body.String())
	}
	blocks := decodeBody[model.ItemBlocks](t, response)
	if !blocks.Indexed || len(blocks.Blocks) == 0 {
		t.Fatalf("comment %s answers no indexed block: %+v", comment, blocks)
	}
	return blocks.Blocks[0].Embedding
}

// RC4's "every reader reads only the current set" while a next set at 1,024 dimensions and text
// version 2 is half filled: a search and the related-item check answer the current set's one near
// issue and none of the issues the next set holds near the query, the next set's embedder embeds
// no query, and the request's snapshot is the current set's at main's floor. The fixture's own
// control is that the next set holds, embedded near the query, issues a read of it would answer.
func TestSearchAndTheRelatedCheckReadOnlyTheCurrentSetUntilTheMove(t *testing.T) {
	t.Parallel()
	w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers, rest: 1})
	next := w.nextSet()
	total, _ := setCountsOf(t, w.database, next)
	embedded := w.fillNext(t, nextSetEmbedder{markers: nextSetMarkers, rest: 1, batch: int(total.Items / 2)}, 1)
	if embedded == 0 || int64(embedded) >= total.Items {
		t.Fatalf("the next set's queue embedded %d of its %d items, want about half", embedded, total.Items)
	}
	var nearInTheNextSet int
	if err := w.database.Pool.QueryRow(context.Background(), `
		select count(*) from embedding_set_rows where set_id = $1 and kind = 'issue' and embedding is not null and id <> $2`,
		next.ID, w.keys[astrolabeTitle]).Scan(&nearInTheNextSet); err != nil {
		t.Fatalf("count the next set's embedded issues: %v", err)
	}
	if nearInTheNextSet == 0 {
		t.Fatalf("the next set holds no embedded issue near the query, so a read of it would answer nothing this test can see")
	}

	if read := w.sets.Snapshot(); read.Set != *w.sets.State().Current || read.Floor != vectorsets.DefaultFloor || read.Embedder != embed.Embedder(w.current) {
		t.Fatalf("the snapshot before the move is %+v, want the current set at main's floor with its embedder", read)
	}
	want := w.keysOf(astrolabeTitle)
	if got := issuesSearched(t, "before the move", w.handler); !slices.Equal(got, want) {
		t.Errorf("before the move the search answers the issues %v, want %v, the current set's alone", got, want)
	}
	all := decodeBody[displaymodel.SearchResponse](t, dispatchRequest(t, w.handler, http.MethodGet,
		"/api/v1/search?"+url.Values{"q": {setSearchQuery}}.Encode(), nil, "alice"))
	if len(all.Results) != 1 || all.Results[0].Kind != "issue" || all.Results[0].ID != w.keys[astrolabeTitle] {
		t.Errorf("before the move a search of every kind answers %+v, want the current set's one near issue %s", all.Results, w.keys[astrolabeTitle])
	}
	if got := relatedIssues(t, "before the move", w.checker(t)); !slices.Equal(got, want) {
		t.Errorf("before the move the related-item check offers %v, want %v, the current set's alone", got, want)
	}
	if queries := w.next.queries.Load(); queries != 0 {
		t.Errorf("the next set's embedder embedded %d queries before the move, want none", queries)
	}
}

// RC4's move and RC7's floor of each set: before the move search and the related-item check answer
// the current set, and a block the current set embedded reads embedded; a recorded move changes
// nothing until the process reads it; then both answer the next set alone at its own floor (0.6):
// the issue at 0.8 and not the one at 0.5, which main's floor would keep, nor the current set's
// near issue, each with a query the next set's embedder embedded, and the block, which the next
// set has not embedded, reads pending.
func TestTheMoveSwitchesSearchAndTheRelatedCheckToTheNextSetAtItsFloor(t *testing.T) {
	t.Parallel()
	w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers})
	w.fillNext(t, w.next, 0)
	checker := w.checker(t)
	current := w.keysOf(astrolabeTitle)
	if got := issuesSearched(t, "before the move", w.handler); !slices.Equal(got, current) {
		t.Errorf("before the move the search answers %v, want %v", got, current)
	}
	if got := relatedIssues(t, "before the move", checker); !slices.Equal(got, current) {
		t.Errorf("before the move the related-item check offers %v, want %v", got, current)
	}
	comment := createThreadComment(t, w.handler, w.keys[quarryTitle], map[string]any{"body": "A remark on the tally."}, "alice")
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, w.current)
	if state := commentBlocksEmbedding(t, w.handler, comment.ID); state != model.BlockEmbedded {
		t.Errorf("before the move the comment's block reads %q, want %q from the current set", state, model.BlockEmbedded)
	}

	recordMove(t, w.database, w.sets.State(), 0, 0, 0)
	if got := issuesSearched(t, "with the move recorded and not yet read", w.handler); !slices.Equal(got, current) {
		t.Errorf("with the move recorded and not yet read the search answers %v, want the current set's %v", got, current)
	}
	if err := w.sets.Reload(context.Background()); err != nil {
		t.Fatalf("read the sets again after the move: %v", err)
	}
	if read := w.sets.Snapshot(); read.Set != w.nextSet() || read.Floor != nextSetFloor || read.Embedder != embed.Embedder(w.next) {
		t.Fatalf("the snapshot after the move is %+v, want the next set at its floor %v with its embedder", read, nextSetFloor)
	}
	currentQueries, nextQueries := w.current.queries.Load(), w.next.queries.Load()
	moved := w.keysOf(quarryTitle)
	if got := issuesSearched(t, "after the move", w.handler); !slices.Equal(got, moved) {
		t.Errorf("after the move the search answers %v, want %v: the next set alone, at its floor %v", got, moved, nextSetFloor)
	}
	if got := relatedIssues(t, "after the move", checker); !slices.Equal(got, moved) {
		t.Errorf("after the move the related-item check offers %v, want %v: the next set alone, at its floor %v", got, moved, nextSetFloor)
	}
	if got := w.current.queries.Load(); got != currentQueries {
		t.Errorf("after the move the current set's embedder embedded %d more queries, want none", got-currentQueries)
	}
	if got := w.next.queries.Load(); got < nextQueries+2 {
		t.Errorf("after the move the next set's embedder embedded %d queries, want one for the search and one for the check", got-nextQueries)
	}
	if state := commentBlocksEmbedding(t, w.handler, comment.ID); state != model.BlockEmbeddingPending {
		t.Errorf("after the move the comment's block reads %q, want %q, the next set having not embedded it", state, model.BlockEmbeddingPending)
	}
}

// refusingQueries is an embedder whose every call fails, under the identity of the embedder it
// stands in for: a search of its set falls back to keywords for searchFallbackEmbedFailed, and
// no meaning statement runs.
type refusingQueries struct{ embed.Embedder }

func (refusingQueries) Embed(context.Context, []string, embed.InputType) ([][]float32, error) {
	return nil, errors.New("the model service refused the query")
}

// recordOfASearch is the record of one search of target on the world's server, read from
// search_records once the server's background work has stored it (search_record_test.go).
func (w *setSearchWorld) recordOfASearch(t *testing.T, what, target string) storedSearchRecord {
	t.Helper()
	id := searchIDOf(t, what, serveSearch(w.handler, searchAs(target, "alice", "dispatch/1.4.0 (vector-set-record)")))
	w.served.detached.Wait()
	return oneSearchRecord(t, w.database, "id = $1::uuid", id)
}

// namedSet is the vector set record names, as a failure reads it.
func namedSet(record storedSearchRecord) string {
	if record.Embedder == nil && record.TextVersion == nil {
		return "no vector set"
	}
	version := "no text version"
	if record.TextVersion != nil {
		version = "text version " + strconv.Itoa(*record.TextVersion)
	}
	return fmt.Sprintf("%q at %s", deref(record.Embedder), version)
}

// requireRecordNamesTheSet fails the test unless record names identity at version.
func requireRecordNamesTheSet(t *testing.T, what string, record storedSearchRecord, identity string, version itemblocks.TextVersion) {
	t.Helper()
	if record.Embedder == nil || *record.Embedder != identity || record.TextVersion == nil || *record.TextVersion != version.Number() {
		t.Errorf("%s names %s, want %q at text version %d", what, namedSet(record), identity, version.Number())
	}
}

// requireRecordNamesNoSet fails the test unless record names no vector set at all.
func requireRecordNamesNoSet(t *testing.T, what string, record storedSearchRecord) {
	t.Helper()
	if record.Embedder != nil || record.TextVersion != nil {
		t.Errorf("%s names %s, want none: its answer read no vector set", what, namedSet(record))
	}
}

// RC4's record of the set that answered (dispatch://INFRA-5536/spec#b-ra2-1-record): a search
// whose meaning statement ran names the set it read, the identity its vectors are of and the
// version of the text they embed - the current set, the embeddings store's, before the move, and
// the moved set, at its own identity and text version, after it. A search that read no set names
// none: a keyword-only one, and one that fell back because its query embedding failed, whose
// embedder is the set's own.
func TestTheRecordNamesTheSetTheMeaningStatementRead(t *testing.T) {
	t.Parallel()
	w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers})
	w.fillNext(t, w.next, 0)

	before := w.recordOfASearch(t, "a search before the move", setSearchTarget)
	requireRecordNamesTheSet(t, "before the move a search's record", before, embed.BedrockModel, itemblocks.TextOne)

	keywords := w.recordOfASearch(t, "a keyword-only search", setSearchTarget+"&keywords_only=true")
	if !keywords.KeywordsOnly {
		t.Errorf("the record of the search asked for keywords only does not hold keywords_only")
	}
	requireRecordNamesNoSet(t, "a keyword-only search's record", keywords)

	w.move(t)
	after := w.recordOfASearch(t, "a search after the move", setSearchTarget)
	requireRecordNamesTheSet(t, "after the move a search's record", after, nextSetIdentity, itemblocks.TextTwo)

	// The next set's embedder refuses from here, and nothing else searches this world, so the
	// search below is the only call that meets it.
	w.next.Embedder = refusingQueries{w.next.Embedder}
	fellBack := w.recordOfASearch(t, "a search whose query embedding failed", setSearchTarget)
	if deref(fellBack.FallbackReason) != searchFallbackEmbedFailed {
		t.Errorf("the search whose query embedding failed fell back for %q, want %q", deref(fellBack.FallbackReason), searchFallbackEmbedFailed)
	}
	requireRecordNamesNoSet(t, "the record of a search that fell back", fellBack)
}

// RC4's "never mixes two sets in one search", in two cases.
//
// A move met in flight: a search and a related-item check whose query the current set's embedder
// holds while the move is recorded and read answer from the current set, the set of the snapshot
// each took before it embedded, with the current set's vector, and the next search and check
// answer from the next set. A request that read the sets again after its embedding would read the
// next set with the current embedder's vector of another size, which Postgres refuses, or answer
// the next set's issue.
//
// Two sets of the new store at one size: from the second change of model on, the current set (a
// set of the new store since the first move) and the next set both keep their rows in
// embedding_set_rows, and only the set's id in each meaning read (meaningSetMatch) holds a read to
// one of them. The first case cannot see that id go, since its current set is the embeddings
// store's and the next set alone is of the new store. Here both sets are at 1,024 dimensions, so
// the cast to a set's size refuses no row of the other set; both hold rows of the same issues and
// windows, each set wholly embedded by its own embedder; and each embedder holds another issue
// near the query. Before the move a search and the check answer the current set's near issue
// alone, and after it the next set's alone: an answer of the other set's near issue is a read of
// the other set's rows. The fixture's own control is that each set holds its own near issue near
// the query and the other set's near issue far from it.
func TestNoSearchMixesTwoSets(t *testing.T) {
	t.Parallel()
	t.Run("a move met in flight", func(t *testing.T) {
		t.Parallel()
		w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers})
		w.fillNext(t, w.next, 0)
		w.served.queryEmbedBound = time.Hour
		checker := w.checker(t)
		checker.queryEmbedBound = time.Hour

		held, release := w.current.holdQueries()
		searched := make(chan *httptest.ResponseRecorder, 1)
		checked := make(chan *model.Suggestions, 1)
		go func() { searched <- dispatchRequest(t, w.handler, http.MethodGet, setSearchTarget, nil, "alice") }()
		go func() {
			checked <- checker.relatedCheck(context.Background(), relatedInput{
				project: setSearchProject, text: setRelatedText, viewer: fixedRelatedViewer(everyProjectViewer)})
		}()
		testwait.Receive(t, "the search's or the check's query embedding", held)
		testwait.Receive(t, "the other of the two query embeddings", held)
		w.move(t)
		release()

		current := w.keysOf(astrolabeTitle)
		if got := searchedIssuesOf(t, "the search the move met", testwait.Receive(t, "the search's answer", searched)); !slices.Equal(got, current) {
			t.Errorf("the search the move met in flight answers %v, want %v from the set it started on", got, current)
		}
		if got := relatedIssuesOf(t, "the check the move met", testwait.Receive(t, "the check's answer", checked)); !slices.Equal(got, current) {
			t.Errorf("the check the move met in flight offers %v, want %v from the set it started on", got, current)
		}
		moved := w.keysOf(quarryTitle)
		if got := issuesSearched(t, "after the move", w.handler); !slices.Equal(got, moved) {
			t.Errorf("the next search answers %v, want %v from the next set", got, moved)
		}
		if got := relatedIssues(t, "after the move", checker); !slices.Equal(got, moved) {
			t.Errorf("the next check offers %v, want %v from the next set", got, moved)
		}
	})
	t.Run("two sets of the new store at one size", func(t *testing.T) {
		t.Parallel()
		// laterSetIdentity is the identity of a second change of model: the next set's, which the
		// registry keys apart from the current set's (nextSetKey) by its identity alone.
		const laterSetIdentity = "azure:example.services.ai.azure.com/embed-v-6-0"
		currentEmbedder := nextSetEmbedder{markers: []nextSetMarker{{"Astrolabe", 0.9}}}
		nextEmbedder := nextSetEmbedder{identity: laterSetIdentity, markers: []nextSetMarker{{"Quarry", 0.8}}}
		handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{
			Current: searchKey(nextSetKey, currentEmbedder, vectorsets.DefaultFloor),
			Next: searchKey(vectorsets.Key{Identity: laterSetIdentity, TextVersion: itemblocks.TextTwo, Dimension: nextSetSize},
				nextEmbedder, vectorsets.DefaultFloor),
		})
		current, next := *sets.State().Current, *sets.State().Next
		if current.Store != vectorsets.SetRowsStore || next.Store != vectorsets.SetRowsStore || current.Dimension != next.Dimension {
			t.Fatalf("registered %s and %s, want two sets of the new store at one size", current, next)
		}
		createSuggestionProject(t, handler, setSearchProject)
		keys := map[string]string{}
		for _, title := range setSearchTitles {
			keys[title] = createSearchIssue(t, handler, setSearchProject, title, setSearchSpec)
		}
		windowOwedOwners(t, deps)
		for _, filled := range []struct {
			set      vectorsets.Set
			embedder embed.Embedder
		}{{current, currentEmbedder}, {next, nextEmbedder}} {
			embedSet(t, database, filled.set, filled.embedder, 0)
			if total, _ := setCountsOf(t, database, filled.set); total.Items == 0 || total.Current != total.Items {
				t.Fatalf("%s holds %+v once its own embedder ran its queue, want every item embedded", filled.set, total)
			}
		}
		ctx := context.Background()
		var unmatched int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from (
				(select kind, id from embedding_set_rows where set_id = $1 except select kind, id from embedding_set_rows where set_id = $2)
				union all
				(select kind, id from embedding_set_rows where set_id = $2 except select kind, id from embedding_set_rows where set_id = $1)
			) unmatched`, current.ID, next.ID).Scan(&unmatched); err != nil {
			t.Fatalf("compare the owners of the two sets' rows: %v", err)
		}
		if unmatched != 0 {
			t.Fatalf("%d rows of one set have no row of the same owner in the other, want rows of the same issues and windows in both", unmatched)
		}

		// heldSet is one of the two sets as a failure names it, with the key of the issue near the
		// query in that set alone.
		type heldSet struct {
			name string
			set  vectorsets.Set
			near string
		}
		currentHeld := heldSet{"the current set", current, keys[astrolabeTitle]}
		nextHeld := heldSet{"the next set", next, keys[quarryTitle]}
		query := make([]float32, nextSetSize)
		query[0] = 1
		// similarity is the cosine similarity to the query of issue's row in held's set, by the
		// distance the set's readers order by (vectorsets.OrderExpression).
		similarity := func(held heldSet, issue string) float64 {
			t.Helper()
			var got float64
			if err := database.Pool.QueryRow(ctx, `
				select 1 - (`+vectorsets.OrderExpression(held.set, "embedding", "$2::vector")+`)
				from embedding_set_rows where set_id = $1 and kind = 'issue' and id = $3 and embedding is not null`,
				held.set.ID, embed.Literal(query), issue).Scan(&got); err != nil {
				t.Fatalf("read the similarity to the query of %s's row in %s: %v", issue, held.name, err)
			}
			return got
		}
		for _, pair := range [][2]heldSet{{currentHeld, nextHeld}, {nextHeld, currentHeld}} {
			held, other := pair[0], pair[1]
			if got := similarity(held, held.near); got < vectorsets.DefaultFloor {
				t.Fatalf("%s holds %s at %.2f to the query, under the floor %v, so a read of its rows would answer nothing this test can see",
					held.name, held.near, got, vectorsets.DefaultFloor)
			}
			if got := similarity(held, other.near); got >= vectorsets.DefaultFloor {
				t.Fatalf("%s holds %s, the near issue of %s, at %.2f to the query, at or above the floor %v, so an answer of it would not say which set's row was read",
					held.name, other.near, other.name, got, vectorsets.DefaultFloor)
			}
		}

		// requireServes fails t unless got, the issues what answered, is the issue near the query
		// in serves alone, and names an answer of the issue near it in other alone: a row of the
		// set the request does not serve.
		requireServes := func(what string, got []string, serves, other heldSet) {
			t.Helper()
			if slices.Contains(got, other.near) {
				t.Errorf("%s answers %v, with %s, which is near the query only in %s: it read a row of %s, which it does not serve",
					what, got, other.near, other.name, other.name)
			} else if !slices.Equal(got, []string{serves.near}) {
				t.Errorf("%s answers %v, want %s alone, the near issue of %s, the set it serves", what, got, serves.near, serves.name)
			}
		}
		checker := directServer(deps).withRelatedBound(meaningVerdictBound(t))
		if read := sets.Snapshot(); read.Set != current {
			t.Fatalf("the snapshot before the move reads %s, want the current set %s", read.Set, current)
		}
		requireServes("before the move the search", issuesSearched(t, "before the move", handler), currentHeld, nextHeld)
		requireServes("before the move the related-item check", relatedIssues(t, "before the move", checker), currentHeld, nextHeld)

		recordMove(t, database, sets.State(), 0, 0, 0)
		if err := sets.Reload(ctx); err != nil {
			t.Fatalf("read the sets again after the move: %v", err)
		}
		if read := sets.Snapshot(); !sets.State().Moved || read.Set != next {
			t.Fatalf("after the move the snapshot reads %s, want the next set %s", read.Set, next)
		}
		requireServes("after the move the search", issuesSearched(t, "after the move", handler), nextHeld, currentHeld)
		requireServes("after the move the related-item check", relatedIssues(t, "after the move", checker), nextHeld, currentHeld)
	})
}

// RC1, RC2 and RC4's "each set embeds its own text": the current set's queue embeds main's texts
// (text version 1), which name no owner by its key, and the next set's queue embeds text version
// 2's, whose every passage of the issue and the issue itself start with the issue's key and title;
// each embedder embedded its own set's stored texts alone.
func TestEachSetEmbedsTheTextOfItsOwnVersion(t *testing.T) {
	t.Parallel()
	w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers})
	key := w.keys[astrolabeTitle]
	const commentBody, messageBody = "The tide table is late.", "Lamp wicks are trimmed."
	createThreadComment(t, w.handler, key, map[string]any{"body": commentBody}, "alice")
	createIssueMessage(t, w.handler, key, map[string]any{"body": messageBody}, "alice")
	windowOwedOwners(t, w.deps)
	processAllPending(t, w.database, w.current)
	w.fillNext(t, w.next, 0)
	owner := func(kind itemblocks.OwnerKind) itemblocks.WindowOwner {
		return itemblocks.WindowOwner{Kind: kind, IssueKey: key, IssueTitle: astrolabeTitle}
	}
	keyLine := key + ": " + astrolabeTitle
	for _, set := range []struct {
		name     string
		embedder *watchedEmbedder
		version  itemblocks.TextVersion
		stored   string
		want     []string
	}{
		{"the current set", w.current, itemblocks.TextOne,
			`select text_snapshot from embeddings`,
			[]string{
				issueEmbeddingText(astrolabeTitle, setSearchSpec),
				itemblocks.PassageContext(itemblocks.TextOne, owner(itemblocks.CommentOwner), "") + "\n\n" + commentBody,
				itemblocks.PassageContext(itemblocks.TextOne, owner(itemblocks.MessageOwner), "") + "\n\n" + messageBody,
			}},
		{"the next set", w.next, itemblocks.TextTwo,
			`select text_snapshot from embedding_set_rows where set_id = ` + strconv.FormatInt(w.nextSet().ID, 10),
			[]string{
				keyLine + "\n\n" + setSearchSpec + "\n",
				itemblocks.PassageContext(itemblocks.TextTwo, owner(itemblocks.CommentOwner), "") + "\n\n" + commentBody,
				itemblocks.PassageContext(itemblocks.TextTwo, owner(itemblocks.MessageOwner), "") + "\n\n" + messageBody,
			}},
	} {
		texts := set.embedder.embedded()
		for _, want := range set.want {
			if !slices.Contains(texts, want) {
				t.Errorf("%s's queue embedded no text %q of text version %d; it embedded %q", set.name, want, set.version.Number(), texts)
			}
		}
		rows, err := w.database.Pool.Query(context.Background(), set.stored)
		if err != nil {
			t.Fatalf("read %s's texts: %v", set.name, err)
		}
		stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s's texts: %v", set.name, err)
		}
		for _, text := range texts {
			if !slices.Contains(stored, text) {
				t.Errorf("%s's embedder embedded %q, which is no text of its own set", set.name, text)
			}
			switch owned := strings.Contains(text, astrolabeTitle); {
			case set.version == itemblocks.TextOne && strings.Contains(text, keyLine):
				t.Errorf("%s's queue embedded %q, which names its owner by its key as text version 2 does", set.name, text)
			case set.version == itemblocks.TextTwo && owned && !strings.HasPrefix(text, keyLine):
				t.Errorf("%s's queue embedded %q, a text of %s that does not start with its key and title", set.name, text, key)
			}
		}
	}
}

// RC4's closing setup: once search has moved, a process set up with the moved set's embedder as
// its current one and no next embedder takes the moved set (its catalog row, of the new store),
// and its first search and related-item check answer at once from the moved set's stored vectors
// at its floor while another session holds embeddings in access exclusive mode, so neither reads a
// row of the old set: a read of it would wait on that lock, which pg_locks says.
func TestTheClosingSetupAnswersFromTheMovedSetAndReadsNoOldRow(t *testing.T) {
	t.Parallel()
	w := newSetSearchWorld(t, nextSetEmbedder{markers: nextSetMarkers})
	w.fillNext(t, w.next, 0)
	w.move(t)
	moved := w.nextSet()
	ctx := context.Background()
	closingEmbedder := &watchedEmbedder{Embedder: nextSetEmbedder{markers: nextSetMarkers}}
	closing, err := vectorsets.Register(ctx, w.database, vectorsets.Setup{Current: searchKey(nextSetKey, closingEmbedder, nextSetFloor)})
	if err != nil {
		t.Fatalf("register the closing setup: %v", err)
	}
	if state := closing.State(); state.Current == nil || *state.Current != moved || state.Next != nil {
		t.Fatalf("the closing setup registered %+v, want the moved set %s as its current set and no next set", state, moved)
	}
	handler, _, deps := newTestServer(t, testServerOptions{store: w.database, vectorSets: closing})
	checker := directServer(deps).withRelatedBound(meaningVerdictBound(t))

	lock, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the session that locks embeddings: %v", err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `lock table embeddings in access exclusive mode`); err != nil {
		t.Fatalf("lock embeddings: %v", err)
	}
	// waitingOnEmbeddings is every statement of this database waiting on a relation's lock, while
	// embeddings is the one relation a session here holds locked.
	waitingOnEmbeddings := func() string {
		var waiting string
		if err := w.database.Pool.QueryRow(ctx, `
			select coalesce(string_agg(query, ' | '), '') from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("relation")).Scan(&waiting); err != nil {
			t.Fatalf("read the statements waiting on a lock: %v", err)
		}
		return waiting
	}
	searched := make(chan *httptest.ResponseRecorder, 1)
	go func() { searched <- dispatchRequest(t, handler, http.MethodGet, setSearchTarget, nil, "alice") }()
	var response *httptest.ResponseRecorder
	if waiting := testwait.Until(t, "the closing setup's first search to answer, or to wait on the lock of embeddings", func() (string, bool) {
		select {
		case response = <-searched:
			return "", true
		default:
		}
		waiting := waitingOnEmbeddings()
		return waiting, waiting != ""
	}); waiting != "" {
		t.Fatalf("the closing setup's first search reads the old set: it waits on the lock of embeddings, in %s", waiting)
	}
	want := w.keysOf(quarryTitle)
	if got := searchedIssuesOf(t, "the closing setup's first search", response); !slices.Equal(got, want) {
		t.Errorf("the closing setup's first search answers %v, want %v from the moved set at its floor %v", got, want, nextSetFloor)
	}
	checked := make(chan *model.Suggestions, 1)
	go func() {
		checked <- checker.relatedCheck(ctx, relatedInput{
			project: setSearchProject, text: setRelatedText, viewer: fixedRelatedViewer(everyProjectViewer)})
	}()
	var suggestions *model.Suggestions
	if waiting := testwait.Until(t, "the closing setup's first check to answer, or to wait on the lock of embeddings", func() (string, bool) {
		select {
		case suggestions = <-checked:
			return "", true
		default:
		}
		waiting := waitingOnEmbeddings()
		return waiting, waiting != ""
	}); waiting != "" {
		t.Fatalf("the closing setup's first related-item check reads the old set: it waits on the lock of embeddings, in %s", waiting)
	}
	if got := relatedIssuesOf(t, "the closing setup's first check", suggestions); !slices.Equal(got, want) {
		t.Errorf("the closing setup's first related-item check offers %v, want %v from the moved set at its floor", got, want)
	}
	if closingEmbedder.queries.Load() == 0 {
		t.Error("the closing setup's embedder embedded no query")
	}
}

// mainMeaningForms is main's meaning statements by their sha256, the form each is the golden of
// (testdata/main_meaning_statements/SHA256SUMS).
func mainMeaningForms(t *testing.T) map[string]string {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(mainMeaningStatementsDir, mainMeaningStatementsManifest))
	if err != nil {
		t.Fatalf("read main's meaning statements: %v", err)
	}
	forms := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(manifest), "\n"), "\n") {
		sum, form, _ := strings.Cut(line, "  ")
		forms[sum] = form
	}
	return forms
}

// RC4's "with no next embedder configured, nothing live changes": a process with a current
// embedder alone reads the embeddings store's set at main's floor, and every statement a search
// (of every project, of one project and filtered) and a related-item check (of one project, and of
// a question, with its cross-project leg) send that reads a vector set is main's text byte for
// byte (its golden), bound to main's floor and to the embedder's identity, so every answer is
// main's; each answers the near issue.
func TestWithNoNextEmbedderTheFloorAndEveryAnswerAreMains(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(astrolabeTitle, setSearchSpec): angledVector(0.9, 2),
		setSearchQuery: queryVector(),
		setRelatedText: queryVector(),
	}}
	sent := &statementCounter{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, tracer: sent})
	read := deps.VectorSets.Snapshot()
	if read.Set.Store != vectorsets.EmbeddingsStore || read.Floor != searchMeaningFloor || read.Embedder == nil || read.Embedder.Identity() != embed.BedrockModel {
		t.Fatalf("the snapshot with no next embedder is %+v, want the embeddings store's set at main's floor %v with the embedder", read, searchMeaningFloor)
	}
	if next := deps.VectorSets.State().Next; next != nil {
		t.Fatalf("a process with no next embedder registered the next set %s", next)
	}
	createSuggestionProject(t, handler, setSearchProject)
	near := createSearchIssue(t, handler, setSearchProject, astrolabeTitle, setSearchSpec)
	createSearchIssue(t, handler, setSearchProject, quarryTitle, setSearchSpec)
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, true)
	mark := sent.mark()

	for _, query := range []url.Values{
		{"q": {setSearchQuery}},
		{"q": {setSearchQuery}, "project": {setSearchProject}},
		{"q": {setSearchQuery}, "project": {setSearchProject}, "author": {"alice"}},
	} {
		response := searchResponseOn(t, handler, "/api/v1/search", query.Encode())
		if response.Degraded != "" || searchResultOf(response, "issue", near) == nil {
			t.Errorf("the search %s answers %+v, want meaning search answering %s", query.Encode(), response, near)
		}
	}
	checker := directServer(deps).withRelatedBound(meaningVerdictBound(t))
	for _, input := range []relatedInput{
		{project: setSearchProject, text: setRelatedText, viewer: fixedRelatedViewer(everyProjectViewer)},
		{project: setSearchProject, text: setRelatedText, question: true, viewer: fixedRelatedViewer(everyProjectViewer)},
	} {
		if offered := relatedIssuesOf(t, "the check", checker.relatedCheck(context.Background(), input)); !slices.Contains(offered, near) {
			t.Errorf("the check %+v offers %v, want %s", input, offered, near)
		}
	}

	forms := mainMeaningForms(t)
	ran := map[string]int{}
	sent.mu.Lock()
	statements := slices.Clone(sent.sent[mark:])
	sent.mu.Unlock()
	for _, statement := range statements {
		if !readsAVectorSet(sqlWhitespace.ReplaceAllString(strings.ToLower(statement.sql), " ")) {
			continue
		}
		form, mains := forms[sha256Hex(statement.sql)]
		if !mains {
			t.Errorf("the server sent a statement that reads a vector set and is none of main's:\n%s", statement.sql)
			continue
		}
		ran[form]++
		floorAt, identityAt := 9, 10
		if form == "relatedOtherProjectsSQL.sql" {
			floorAt, identityAt = 3, 2
		}
		if len(statement.args) <= max(floorAt, identityAt) || statement.args[floorAt] != any(float64(searchMeaningFloor)) ||
			statement.args[identityAt] != any(embed.BedrockModel) {
			t.Errorf("%s was bound to %v, want main's floor %v at $%d and %s at $%d", form, statement.args, searchMeaningFloor, floorAt+1, embed.BedrockModel, identityAt+1)
		}
	}
	for _, form := range []string{
		"kinds-00-meaningEvery.sql", "kinds-00-meaningScoped.sql", "kinds-00-meaningJoined.sql",
		"relatedMeaningScopedQuery.sql", "relatedOtherProjectsSQL.sql",
	} {
		if ran[form] == 0 {
			t.Errorf("no search or check sent main's %s, so nothing here holds it: the server sent %v", form, ran)
		}
	}
}

// TestANewStoreSetGivesKeywordDocumentsAndCommentsTheMeaningOfTheirOwnWindowsInIt is
// TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows over a set of
// the new store, the set search reads: the own-window legs (searchOwnWindowLegs) give that set's
// candidates the reach they give the embeddings store's, read from the set's rows. Of two comments
// the word matches alike, the one whose window in the set means the query leads, though the other
// leads by keywords alone; of two documents the word matches alike, the older one, whose window in
// the set means the query, leads, though the newer leads by keywords alone, and it alone names a
// block. The search's record names the meaning-every shape and the set. The same windows' rows in
// embeddings hold no vector, so an own-window read of embeddings would give neither item the
// meaning of its window, and the page would stand in keyword order.
//
// The plan of the statement that search runs, over the set's rows grown with thousands of windows
// of other owners (growSetWindows), reads the comment and the document windows from
// embedding_set_rows through embedding_set_rows_window_owner alone, keyed on the window's kind,
// its owner and the set, and reads no embeddings, as
// TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner and
// TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore hold the embeddings store's reads to
// embeddings_window_owner (setWindowsRead, ownWindowRowsRead).
func TestANewStoreSetGivesKeywordDocumentsAndCommentsTheMeaningOfTheirOwnWindowsInIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := setEmbedder{identity: nextSetIdentity, dimension: nextSetSize}
	database := storetest.Open(t)
	sets, err := vectorsets.Register(ctx, database, vectorsets.Setup{Current: searchKey(nextSetKey, own, nextSetFloor)})
	if err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	set := *sets.State().Current
	if set.Store != vectorsets.SetRowsStore {
		t.Fatalf("registered %s, want a set of the new store for search to read", set)
	}
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database, vectorSets: sets})
	issue := createInteractionIssue(t, handler, "SETW", "Survey kit", "The kit list.")
	first := searchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	second := searchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	lower, higher := min(first, second), max(first, second)
	older := createProjectDocument(t, handler, "SETW", "notes-one.md", "# Notes\n\nAstrolabe sighting one.\n")
	newer := createProjectDocument(t, handler, "SETW", "notes-two.md", "# Notes\n\nAstrolabe sighting two.\n")
	windowOwedOwners(t, deps)
	embedSet(t, database, set, own, 0)
	// Each owner's windows in the set at the similarity to the query the test gives them: near it,
	// above the set's floor, for the higher comment and the older document, and far from it, under
	// the floor, for the other two.
	for _, owner := range []struct {
		kind, key  string
		similarity float64
	}{
		{refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(higher), 0.9},
		{refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(lower), 0.1},
		{refs.DocumentWindowKind, older.ID, 0.9},
		{refs.DocumentWindowKind, newer.ID, 0.1},
	} {
		written, err := database.Pool.Exec(ctx, `update embedding_set_rows set embedding = $4::vector
			where set_id = $1 and kind = $2 and split_part(id, '#', 1) = $3 and embedded_hash is not null`,
			set.ID, owner.kind, owner.key, embed.Literal(nextSetVector(owner.similarity)))
		if err != nil || written.RowsAffected() == 0 {
			t.Fatalf("set the embedded windows of %s %s in %s at %.1f to the query: %d rows, %v",
				owner.kind, owner.key, set, owner.similarity, written.RowsAffected(), err)
		}
	}
	var embedded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind in ($1, $2) and embedding is not null`,
		refs.ItemComment.WindowKind(), refs.DocumentWindowKind).Scan(&embedded); err != nil {
		t.Fatalf("count the embedded comment and document windows of embeddings: %v", err)
	}
	if embedded != 0 {
		t.Fatalf("embeddings holds %d comment or document windows with a vector, want none: a read of them would then give meaning too", embedded)
	}

	const target = "/api/v1/search/results?q=astrolabe&kind=comment&kind=document"
	answer := searchUnindexedKinds(t, handler, target)
	want := map[string][]string{"comment": {higher, lower}, "document": {older.ID, newer.ID}}
	if answer.degraded != "" || fmt.Sprint(answer.hits) != fmt.Sprint(want) {
		t.Errorf("%s answered %v (degraded %q), want %v: the comment and the document whose own windows in %s mean the query lead their kinds",
			target, answer.hits, answer.degraded, want, set)
	}
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", answer.record)
	if record.Shape != searchShapeMeaningEvery {
		t.Errorf("%s ran the shape %q, want %q", target, record.Shape, searchShapeMeaningEvery)
	}
	requireRecordNamesTheSet(t, "the record of "+target, record, nextSetIdentity, itemblocks.TextTwo)
	for _, result := range searchResponseOn(t, handler, "/api/v1/search", "q=astrolabe&kind=document").Results {
		if named := result.BlockID != nil; named != (result.ID == older.ID) {
			t.Errorf("the document %s names a block: %t, want a block for %s alone, whose window in %s means the query", result.ID, named, older.ID, set)
		}
	}

	growSetWindows(t, database, set)
	kinds := searchNoKind &^ (1<<searchCommentKind | 1<<searchDocumentKind)
	parameters := SearchParameters{Text: "astrolabe", kinds: kinds, limit: searchDefaultLimit, Viewer: everyProjectViewer}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, kinds.statementsOf(set, 0).meaningEvery,
		searchScanSettings(searchMeaningScan, searchStatementBound),
		presentSetMeaningArguments(t, ctx, database, parameters, nextSetVector(1), nextSetFloor, nextSetIdentity)...)
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		if node.Relation == vectorsets.EmbeddingsStore.String() {
			t.Errorf("the statement over %s reads %s:\n%s", set, node, explaintest.Outline(t, plan))
		}
	}
	for _, windowKind := range []string{refs.ItemComment.WindowKind(), refs.DocumentWindowKind} {
		vectors, through := setWindowsRead(nodes, windowKind)
		if vectors == 0 || len(through) == 0 || slices.ContainsFunc(through, func(index string) bool { return index != "embedding_set_rows_window_owner" }) {
			t.Errorf("the statement over %s read %.0f %s vectors, through %v, want some, through embedding_set_rows_window_owner alone:\n%s",
				set, vectors, windowKind, through, explaintest.Outline(t, plan))
		}
	}
}

// growSetWindows is growOwnWindows over set's rows in embedding_set_rows: it adds ownWindowsGrown
// document windows and as many comment windows to set, each of an owner of its own that no
// document or comment is, with no vector, and analyzes the table, so its planner prices a read of
// every window of either kind in the set at thousands of rows and a read of one owner's at about
// one, as production's planner does.
func growSetWindows(t *testing.T, database *store.Store, set vectorsets.Set) {
	t.Helper()
	ctx := context.Background()
	written, err := database.Pool.Exec(ctx, `
		insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, covers)
		select $1, k.kind, k.prefix || gen_random_uuid() || '#b1', 'A window of no item', md5(k.kind || n), md5(k.kind || n), array['b1']
		from generate_series(1, $2::int) n
		cross join (values ('`+refs.DocumentWindowKind+`', ''), ('`+refs.ItemComment.WindowKind()+`', '`+refs.ItemComment.WindowOwnerKey("")+`')) k(kind, prefix)
	`, set.ID, ownWindowsGrown)
	if err != nil {
		t.Fatalf("grow the document and comment windows of %s: %v", set, err)
	}
	if written.RowsAffected() != 2*ownWindowsGrown {
		t.Fatalf("grew %d windows of %s, want %d", written.RowsAffected(), set, 2*ownWindowsGrown)
	}
	if _, err := database.Pool.Exec(ctx, "analyze embedding_set_rows"); err != nil {
		t.Fatalf("analyze embedding_set_rows: %v", err)
	}
}

// setWindowsRead is ownWindowRowsRead over the rows of a set of the new store: the live rows that
// the plan's reads of windowKind's windows in embedding_set_rows hand up, summed over their loops,
// of the reads that test the set's predicate (searchOwnWindowLeg's vector read, meaningSetMatch,
// whose embedded_hash test the count's read lacks), and the index each read of those windows goes
// through, "" for a read through none.
func setWindowsRead(nodes []explaintest.Node, windowKind string) (vectors float64, through []string) {
	for _, node := range nodes {
		if !strings.Contains(node.IndexCond+" "+node.Filter+" "+node.RecheckCond, windowKind) {
			continue
		}
		relation := node.Relation
		for at := node.Parent; relation == "" && at >= 0; at = nodes[at].Parent {
			relation = nodes[at].Relation
		}
		if relation != vectorsets.SetRowsStore.String() {
			continue
		}
		switch node.Type {
		case "Bitmap Index Scan":
			through = append(through, node.Index)
			continue
		case "Bitmap Heap Scan":
		default:
			through = append(through, node.Index)
		}
		if strings.Contains(node.Filter, "embedded_hash") {
			vectors += (node.Rows + node.RowsRemovedByFilter) * node.Loops
		}
	}
	return vectors, through
}
