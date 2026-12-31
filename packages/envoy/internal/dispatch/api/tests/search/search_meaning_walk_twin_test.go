//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	walkTwinQuery         = "zenithprobe"
	walkTwinMarker        = "concealed"
	walkTwinReader        = "bob"
	walkTwinCheckTitle    = "Zenithprobe quillon"
	walkTwinCheckText     = "Zenithprobe quillon."
	walkTwinItems         = 60
	walkTwinHiddenPassing = 2*walkTwinItems + 3
)

func walkTwinVector(text string) []float32 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(text))
	sum := hash.Sum64()
	axis := 2 + int(sum%1000)
	lower := strings.ToLower(text)
	similarity := 0.40 + float64((sum>>16)%400)/1000
	if number := walkTwinNumber.FindString(text); number != "" {
		n, _ := strconv.Atoi(number)
		if n > 0 && n <= 20 && !strings.Contains(lower, walkTwinMarker) {
			similarity = 0.60 + float64(n)/1000
			return walkTwinDecoy(similarity, axis, 1500+int(sum%30))
		}
		similarity = 0.40 + 0.36*float64(n%walkTwinItems)/walkTwinItems
	}
	if strings.Contains(lower, walkTwinMarker) {
		similarity = 0.85 + float64((sum>>16)%100)/1000
	}
	return apitest.AngledVector(similarity, axis)
}

func walkTwinDecoy(similarity float64, prefixAxis, tailAxis int) []float32 {
	vector := make([]float32, embed.Dimension)
	vector[0], vector[prefixAxis] = float32(similarity), 0.4
	vector[tailAxis] = float32(math.Sqrt(1 - similarity*similarity - 0.16))
	return vector
}

var walkTwinNumber = regexp.MustCompile(`\d+`)

type walkTwinEmbedder struct{}

func (walkTwinEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		if inputType == embed.InputQuery {
			out[index] = apitest.QueryVector()
			continue
		}
		out[index] = walkTwinVector(text)
	}
	return out, nil
}

func (walkTwinEmbedder) Identity() string     { return embed.BedrockModel }
func (walkTwinEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func walkTwinServerOptions(t testing.TB, database *store.Store, tracer pgx.QueryTracer) testserver.TestServerOptions {
	t.Helper()
	options := hiddenRowsServerOptions(t, database)
	options.Embedder, options.Tracer = walkTwinEmbedder{}, tracer
	options.MeaningVectorArms = true
	options.MeaningVectorExactWindows = 1
	return options
}

func walkTwinBaseFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, walkTwinBaseUsers)
	return storetest.Filled{
		Key: "five readable kinds with prefix-near decoys for the walk-twin fixture and its twin",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := walkTwinServerOptions(t, database, nil)
			options.SearchItemsWorkerRuns = false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer func() {
				stop()
				(*api.ServerReadWorkersForTest(served)).Wait()
			}()
			writeWalkTwinBase(t, handler, database, deps, served)
			t.Logf("wrote the walk-twin template in %v", time.Since(started).Round(time.Millisecond))
			return nil
		},
	}
}

func writeWalkTwinBase(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) {
	t.Helper()
	ctx := context.Background()
	home := apitest.CreateInteractionIssue(t, handler, "HOME", "Home thread", "").Key
	log := apitest.CreateSearchIssue(t, handler, "HOME", fmt.Sprintf("Home log %d", walkTwinItems), "")
	side := apitest.CreateInteractionIssue(t, handler, "SIDE", "Side thread", "").Key
	writes := []func(n int){
		func(n int) {
			apitest.CreateSearchIssue(t, handler, "HOME", fmt.Sprintf("Meridian ledger %d", n), "")
		},
		func(n int) {
			apitest.CreateSearchAsk(t, handler, home, fmt.Sprintf("Is meridian gauge %d steady?", n), "Yes", "No")
		},
		func(n int) {
			apitest.CreateIssueMessage(t, handler, log, map[string]any{"body": fmt.Sprintf("Meridian log entry %d.", n)}, "alice")
		},
		func(n int) {
			ask := apitest.CreateSearchAsk(t, handler, side, fmt.Sprintf("Where is meridian valve %d kept?", n), "North", "South")
			apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": fmt.Sprintf("Valve %d is in the north shed.", n)})
		},
		func(n int) {
			apitest.CreateSearchIssue(t, handler, "SIDE", fmt.Sprintf("Meridian beacon %d", n), "")
		},
		func(n int) {
			apitest.CreateIssueMessage(t, handler, side, map[string]any{"body": fmt.Sprintf("Meridian side note %d.", n)}, "alice")
		},
	}
	for _, issue := range []string{home, side} {
		writes = append(writes, func(n int) {
			testserver.UploadIssueDocument(t, handler, issue, fmt.Sprintf("chart-%d.md", n), fmt.Sprintf("# Meridian chart %d\n\nMeridian chart %d of the survey.\n", n, n))
		}, func(n int) {
			apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": fmt.Sprintf("Meridian remark %d.", n)}, "alice")
		})
	}
	writeWalkTwinKindsTogether(t, walkTwinItems, writes...)
	apitest.CreateInteractionIssue(t, handler, "PRIV", "Private thread", "")
	testserver.SeedMember(t, database, deps, walkTwinReader, "full", "")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, walkTwinEmbedder{})
	apitest.DrainSearchItems(t, ctx, database)
	buildWalkTwinGraphs(t, database, "HOME", "SIDE", "PRIV")
	testserver.MakeProjectPrivate(t, database, deps, "PRIV")
}

func buildWalkTwinGraphs(t testing.TB, database *store.Store, projects ...string) {
	t.Helper()
	ctx := context.Background()
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	apitest.SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the partitions' graphs: %v", err)
	}
	for _, project := range projects {
		for _, kind := range store.MeaningGraphKinds {
			var valid bool
			if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
				where indexrelid = to_regclass('public.' || public.meaning_vectors_partition_name($1) || $2)), false)`,
				project, store.MeaningGraphName("", kind.Key)).Scan(&valid); err != nil || !valid {
				t.Fatalf("%s's partition holds no valid %s graph: valid=%t error=%v", project, kind.Key, valid, err)
			}
		}
	}
	apitest.SeedExec(t, database, "analyze the fixture", `analyze`)
	markMeaningVectorGraphsResident(t, database)
}

func markMeaningVectorGraphsResident(t testing.TB, database *store.Store) {
	t.Helper()
	suffixes := make([]string, len(store.MeaningGraphKinds))
	for index, kind := range store.MeaningGraphKinds {
		suffixes[index] = store.MeaningGraphName("", kind.Key)
	}
	apitest.SeedExec(t, database, "no earlier residency record", `delete from public.meaning_vectors_residency`)
	apitest.SeedExec(t, database, "no earlier residency epoch", `delete from public.meaning_vectors_residency_epochs`)
	apitest.SeedExec(t, database, "a residency epoch of the server's start", `insert into public.meaning_vectors_residency_epochs (singleton, epoch, server_started)
		values (true, gen_random_uuid(), pg_postmaster_start_time())`)
	apitest.SeedExec(t, database, "each graph resident", `insert into public.meaning_vectors_residency
		(graph_oid, graph_filenode, partition_oid, partition_filenode, epoch, read_at)
		select x.oid, pg_relation_filenode(x.oid), c.oid, pg_relation_filenode(c.oid), e.epoch, now()
		  from pg_inherits h
		  join pg_class c on c.oid = h.inhrelid
		  cross join unnest($1::text[]) s(suffix)
		  join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix
		  cross join (select epoch from public.meaning_vectors_residency_epochs) e
		 where h.inhparent = 'public.meaning_vectors'::regclass`, suffixes)
}

type walkTwinWorld struct {
	side       string
	database   *store.Store
	deps       core.Deps
	served     *api.ServerForTest
	production http.Handler
	lowered    http.Handler
	exact      http.Handler
	unmerged   http.Handler
	cut        asof.Cut
	hidden     []string
}

const walkTwinCarol = "carol@example.com"

const (
	walkTwinWalkDepth  = 15
	walkTwinMergeDepth = 20
)

var walkTwinWalkLowered = []core.MeaningSettingForTest{*core.NewMeaningSettingForTest(core.MeaningSettingFieldsForTest{Name: "hnsw.ef_search", Value: "1", Restore: "400"}), *core.NewMeaningSettingForTest(core.MeaningSettingFieldsForTest{Name: "hnsw.max_scan_tuples", Value: "20", Restore: "20000"})}

func walkTwinTuning(kind store.MeaningGraphKind) store.MeaningGraphKind {
	kind.L, kind.D, kind.OneProjectDepth = walkTwinWalkDepth, walkTwinMergeDepth, walkTwinWalkDepth
	return kind
}

type walkTwinServerNeeds struct {
	lowered, exact, unmerged bool
}

func newWalkTwinWorld(t *testing.T, side string, filled storetest.Filled, needs walkTwinServerNeeds) *walkTwinWorld {
	t.Helper()
	w := walkTwinWorldOn(t, side, storetest.OpenFilled(t, filled), needs)
	testserver.SeedMember(t, w.database, w.deps, walkTwinCarol, "restricted", "HOME")
	return w
}

func walkTwinWorldOn(t *testing.T, side string, database *store.Store, needs walkTwinServerNeeds) *walkTwinWorld {
	t.Helper()
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	return walkTwinServersOn(t, side, database, needs)
}

func walkTwinServersOn(t *testing.T, side string, database *store.Store, needs walkTwinServerNeeds) *walkTwinWorld {
	t.Helper()
	production, _, deps, served := testserver.NewRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
	served.MeaningGraphTuning = walkTwinTuning
	world := &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: production}
	if needs.lowered {
		lowered, _, _, loweredServer := testserver.NewRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
		loweredServer.MeaningGraphTuning = walkTwinTuning
		loweredServer.MeaningWalkSettings = walkTwinWalkLowered
		world.lowered = lowered
	}
	if needs.exact {
		exactOptions := walkTwinServerOptions(t, database, nil)
		exactOptions.MeaningVectorExactWindows = 1 << 30
		world.exact, _, _, _ = testserver.NewRegisteredTestServer(t, exactOptions)
	}
	if needs.unmerged {
		unmerged, _, _, unmergedServer := testserver.NewRegisteredTestServer(t, walkTwinServerOptions(t, database, nil))
		unmergedServer.MeaningWalkSettings = walkTwinWalkLowered
		unmergedServer.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			kind = walkTwinTuning(kind)
			kind.D = walkTwinMergeDepth
			return kind
		}
		world.unmerged = unmerged
	}
	return world
}

func (w *walkTwinWorld) beside(t *testing.T, needs walkTwinServerNeeds) *walkTwinWorld {
	t.Helper()
	own := walkTwinServersOn(t, w.side, w.database, needs)
	own.cut, own.hidden = w.cut, w.hidden
	return own
}

func writeWalkTwinKindsTogether(t testing.TB, items int, writes ...func(n int)) {
	t.Helper()
	var kinds sync.WaitGroup
	for _, write := range writes {
		kinds.Go(func() {
			for n := range items {
				write(n + 1)
			}
		})
	}
	kinds.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

func newWalkTwinFixture(t *testing.T, needs walkTwinServerNeeds) *walkTwinWorld {
	t.Helper()
	w := walkTwinWorldOn(t, "fixture", storetest.OpenFilled(t, walkTwinHiddenFilled(t, walkTwinBaseFilled(t))), needs)
	w.hidden = *walkTwinHiddenItems.Load()
	var copies string
	if err := w.database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(project_key || ' ' || kind, n), '{}')::text
		from (select project_key, kind, count(*) as n from public.meaning_vectors group by 1, 2) c`).Scan(&copies); err != nil {
		t.Fatalf("count the fixture's copies: %v", err)
	}
	t.Logf("the fixture's copies by project and kind: %s", copies)
	return w
}

func newWalkTwinPair(t *testing.T, fixtureNeeds, twinNeeds walkTwinServerNeeds) (fixture, twin *walkTwinWorld) {
	t.Helper()
	fixture = newWalkTwinFixture(t, fixtureNeeds)
	twin = newWalkTwinWorld(t, "twin", walkTwinBaseFilled(t), twinNeeds)
	twin.settle(t)
	return fixture, twin
}

func (w *walkTwinWorld) handler(lowered bool) http.Handler {
	if lowered {
		return w.lowered
	}
	return w.production
}

func (w *walkTwinWorld) settle(t *testing.T) {
	t.Helper()
	settleWalkTwin(t, w.served, w.deps, w.database)
}

func settleWalkTwin(t testing.TB, served *api.ServerForTest, deps core.Deps, database *store.Store) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, walkTwinEmbedder{})
	apitest.DrainSearchItems(t, t.Context(), database)
}

func (w *walkTwinWorld) deleteMessage(t *testing.T, what, id string) {
	t.Helper()
	copies := func() (n int) {
		if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from meaning_vectors where kind = 'message_block' and owner_id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("%s: count the copies of %s: %v", w.side, what, err)
		}
		return n
	}
	if copies() == 0 {
		t.Fatalf("%s: %s has no copy in meaning_vectors before its delete, so its delete removes none", w.side, what)
	}
	apitest.WantStatus(t, w.side+": delete "+what, apitest.DispatchRequest(t, w.production, http.MethodDelete, "/api/v1/messages/"+id, nil, "alice"), http.StatusOK)
	w.settle(t)
	if n := copies(); n != 0 {
		t.Errorf("%s: %s keeps %d copies in meaning_vectors after its delete, want none", w.side, what, n)
	}
}

func (w *walkTwinWorld) takeCut(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.SafeHorizon(t, w.served)
	w.cut = apitest.DatabaseCut(t, w.database)
	apitest.FillTextVersionsPast(t, w.database, w.cut)
}

var walkTwinHiddenItems atomic.Pointer[[]string]

func walkTwinHiddenFilled(t testing.TB, base storetest.Filled) storetest.Filled {
	t.Helper()
	requireEagerUser(t, walkTwinHiddenUsers)
	return storetest.Filled{
		Key:  "the walk-twin fixture: carol on HOME, and rows of PRIV nearer the query than every readable row",
		From: &base,
		Fill: func(_ context.Context, database *store.Store) error {
			database.TextVersionsReachMargin = apitest.AsOfReachMargin
			markMeaningVectorGraphsResident(t, database)
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, walkTwinServerOptions(t, database, nil))
			defer func() {
				stop()
				(*api.ServerReadWorkersForTest(served)).Wait()
			}()
			served.MeaningGraphTuning = walkTwinTuning
			testserver.SeedMember(t, database, deps, walkTwinCarol, "restricted", "HOME")
			hidden := writeWalkTwinHiddenRows(t, handler, database, deps, served)
			walkTwinHiddenItems.Store(&hidden)
			return nil
		},
	}
}

func writeWalkTwinHiddenRows(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) []string {
	t.Helper()
	var host string
	if err := database.Pool.QueryRow(t.Context(), `select key from issues where project_key = 'PRIV' and title = 'Private thread'`).Scan(&host); err != nil {
		t.Fatalf("find PRIV's host issue: %v", err)
	}
	hidden := make([][]string, 5)
	keep := func(kind int, item string) { hidden[kind] = append(hidden[kind], item) }
	writeWalkTwinKindsTogether(t, walkTwinHiddenPassing,
		func(n int) {
			keep(0, "issue "+apitest.CreateSearchIssue(t, handler, "PRIV", fmt.Sprintf("Concealed meridian ledger %d", n), ""))
		},
		func(n int) {
			if n > walkTwinItems {
				return
			}
			ask := apitest.CreateSearchAsk(t, handler, host, fmt.Sprintf("Concealed meridian valve %d?", n), "Yes", "No")
			apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": fmt.Sprintf("Concealed valve %d is in the vault.", n)})
			keep(1, "ask "+ask)
		},
		func(n int) {
			if n > walkTwinItems {
				return
			}
			keep(2, "message "+apitest.CreateIssueMessage(t, handler, host, map[string]any{"body": fmt.Sprintf("Concealed meridian log %d.", n)}, "alice").ID)
		},
		func(n int) {
			keep(3, "document "+testserver.UploadIssueDocument(t, handler, host, fmt.Sprintf("concealed-%d.md", n), fmt.Sprintf("# Concealed chart %d\n\nConcealed chart %d of the vault.\n", n, n)).ID)
		},
		func(n int) {
			keep(4, "comment "+apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments",
				map[string]any{"body": fmt.Sprintf("Concealed remark %d.", n)}, "alice")).ID)
		},
	)
	settleWalkTwin(t, served, deps, database)
	return slices.Concat(hidden...)
}

type walkTwinAnswer struct {
	exact   string
	named   []string
	related []string
	others  []string
}

func (w *walkTwinWorld) filteredMeaningListWith(t *testing.T, target string, handler http.Handler, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListRead(t, target, handler, reader, true)
}

func (w *walkTwinWorld) meaningList(t *testing.T, target string, lowered bool) walkTwinAnswer {
	t.Helper()
	return w.meaningListAs(t, target, lowered, walkTwinReader)
}

func (w *walkTwinWorld) meaningListAs(t *testing.T, target string, lowered bool, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListWith(t, target, w.handler(lowered), reader)
}

func (w *walkTwinWorld) meaningListWith(t *testing.T, target string, handler http.Handler, reader string) walkTwinAnswer {
	t.Helper()
	return w.meaningListRead(t, target, handler, reader, false)
}

func (w *walkTwinWorld) meaningListRead(t *testing.T, target string, handler http.Handler, reader string, filtered bool) walkTwinAnswer {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	what := fmt.Sprintf("%s: GET %s as %s", w.side, target, reader)
	response := apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader), http.StatusOK)
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		page := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
		results, total, reachable, capped, degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		results, total, reachable, capped, degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	if degraded != "" && !filtered {
		t.Errorf("%s answered degraded %q, want a full answer with its meaning list", what, degraded)
	}
	if len(results) == 0 {
		t.Errorf("%s answered no meaning hit, so it compares no meaning list", what)
	}
	var answer walkTwinAnswer
	ranked := make([]string, len(results))
	for index, result := range results {
		answer.named = append(answer.named, result.Kind+" "+result.ID)
		ranked[index] = fmt.Sprintf("%s %s %.9f", result.Kind, result.ID, result.Rank)
	}
	answer.exact = fmt.Sprintf("total=%d total_capped=%t reachable=%d hits=%s", total, capped, reachable, strings.Join(ranked, ", "))
	if filtered {
		answer.exact = fmt.Sprintf("degraded=%q %s", degraded, answer.exact)
	}
	api.ServerDetachedForTest(w.served).Wait()
	return answer
}

func (w *walkTwinWorld) related(t *testing.T, lowered bool) walkTwinAnswer {
	t.Helper()
	return w.relatedWith(t, w.handler(lowered))
}

func (w *walkTwinWorld) relatedWith(t *testing.T, handler http.Handler) walkTwinAnswer {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	what := fmt.Sprintf("%s: the related-item check of HOME as %s", w.side, walkTwinReader)
	response := apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
	var answer walkTwinAnswer
	var related, others []string
	for _, item := range offered.Related {
		related = append(related, item.Kind+" "+item.ID)
	}
	for _, item := range offered.OtherProjects {
		others = append(others, item.Kind+" "+item.ID)
	}
	if len(others) == 0 {
		t.Errorf("%s offers no question of another project (%s), so its cross-project leg is not compared", what, offered.Search)
	}
	for _, kind := range []string{"issue", "ask", "message"} {
		if !slices.ContainsFunc(related, func(item string) bool { return strings.HasPrefix(item, kind+" ") }) {
			t.Errorf("%s offers %v (%s), want one %s among them, so that arm's answer is compared", what, related, offered.Search, kind)
		}
	}
	answer.named = append(slices.Clone(related), others...)
	answer.related, answer.others = related, others
	answer.exact = fmt.Sprintf("outcome=%s search=%s missing=%q related=%v other_projects=%v", offered.Outcome, offered.Search, offered.Missing, related, others)
	api.ServerDetachedForTest(w.served).Wait()
	return answer
}

func walkTwinPresentForms(kind string) []struct{ name, target string } {
	query := "q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", apiMoveSearch.SearchMaxLimitForTest)
	v1, v2 := "/api/v1/search/results?"+query, "/api/v2/search-results?"+query
	return []struct{ name, target string }{
		{"no project", v1},
		{"one project", v1 + "&project=HOME"},
		{"status set", v1 + "&status=triage"},
		{"author set", v1 + "&author=alice"},
		{"updated_since set", v1 + "&updated_since=2000-01-01T00:00:00Z"},
		{"one project, updated_since set", v1 + "&project=HOME&updated_since=2000-01-01T00:00:00Z"},
		{"two projects", v2 + "&project=HOME&project=SIDE"},
		{"two projects, from set", v2 + "&project=HOME&project=SIDE&from=2000-01-01T00:00:00Z"},
		{"a date window's end", v2 + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
		{"two projects, a date window's end", v2 + "&project=HOME&project=SIDE&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
	}
}

var walkTwinSettings = []struct {
	name    string
	lowered bool
}{{"production's settings", false}, {"lowered settings", true}}

type walkTwinFilteredForm struct {
	name, target string
	filter       walkTwinPassFilter
	projects     []string
}

func walkTwinFilteredForms(kind, reader string) []walkTwinFilteredForm {
	present := walkTwinPresentForms(kind)
	forms := slices.Clone(present[2:6])
	forms = append(forms, present[7:]...)
	var out []walkTwinFilteredForm
	for _, form := range forms {
		filter := walkTwinPassFilters[2]
		if strings.Contains(form.target, "&status=") {
			filter = walkTwinPassFilters[0]
		} else if strings.Contains(form.target, "&author=") {
			filter = walkTwinPassFilters[1]
		}
		projects := []string{"HOME", "SIDE"}
		if reader == walkTwinCarol || strings.Contains(form.target, "&project=HOME") && !strings.Contains(form.target, "&project=SIDE") {
			projects = []string{"HOME"}
		}
		out = append(out, walkTwinFilteredForm{form.name, form.target, filter, projects})
	}
	return out
}

type walkTwinPassFilter struct{ form, passing string }

var walkTwinPassFilters = []walkTwinPassFilter{
	{"status set", `select (select count(*) from issues where ($1 = '' or project_key = $1) and status = 'triage')
		+ (select count(*) from search_items s join issues i on i.key = s.issue_key
		    where ($1 = '' or s.project_key = $1) and s.kind = $2 and i.status = 'triage')`},
	{"author set", `select count(*) from search_items where ($1 = '' or project_key = $1) and kind = $2 and author ->> 'id' = 'alice'`},
	{"updated_since set", `select count(*) from search_items where ($1 = '' or project_key = $1) and kind = $2 and written_at >= '2000-01-01T00:00:00Z'`},
}

func (w *walkTwinWorld) passing(t *testing.T, filter walkTwinPassFilter, kind, project string) int64 {
	t.Helper()
	var n int64
	if err := w.database.Pool.QueryRow(t.Context(), filter.passing, project, kind).Scan(&n); err != nil {
		t.Fatalf("%s: count the %s rows %s passes: %v", w.side, kind, filter.form, err)
	}
	return n
}

type walkTwinFiltered struct {
	world   *walkTwinWorld
	handler http.Handler
	served  *api.ServerForTest

	mu           sync.Mutex
	passRows     int64
	exactWindows int64
	allowance    time.Duration
	events       []core.MeaningFilteredEventForTest
}

func (f *walkTwinFiltered) setExactWindows(windows int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exactWindows = windows
}

func pairWalkTwinFilteredBounds(t testing.TB, a, b *walkTwinFiltered) {
	t.Helper()
	bound := apitest.SharedWaitBound(t)
	for _, f := range []*walkTwinFiltered{a, b} {
		f.mu.Lock()
		f.allowance = bound
		f.mu.Unlock()
		(*api.ServerSearchBoundForTest(f.served)) = bound
	}
}

func newWalkTwinFiltered(t *testing.T, w *walkTwinWorld) *walkTwinFiltered {
	t.Helper()
	options := walkTwinServerOptions(t, w.database, nil)
	options.Clock = clocktest.New(time.Now())
	f := &walkTwinFiltered{world: w}
	f.handler, _, _, f.served = testserver.NewRegisteredTestServer(t, options)
	bound := apitest.SharedWaitBound(t)
	(*api.ServerSearchBoundForTest(f.served)) = bound
	f.allowance = bound
	f.served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
		f.mu.Lock()
		defer f.mu.Unlock()
		(*core.MeaningFilteredBudgetAllowanceForTest(&budget)), (*core.MeaningFilteredBudgetPassRowsForTest(&budget)) = f.allowance, f.passRows
		if f.exactWindows > 0 {
			(*core.MeaningFilteredBudgetExactWindowsForTest(&budget)) = f.exactWindows
		}
		return budget
	}
	f.served.MeaningFilteredSeen = func(event core.MeaningFilteredEventForTest) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
	}
	return f
}

var walkTwinPathNames = [...]string{
	core.MeaningFilteredPassForTest: "pass", core.MeaningFilteredCodeForTest: "code read", core.MeaningFilteredWalkForTest: "walk",
	core.MeaningFilteredFallbackForTest: "fallback", core.MeaningFilteredFirstSearchForTest: "first-search walk", core.MeaningFilteredKeptForTest: "kept items",
}

func (f *walkTwinFiltered) list(t *testing.T, target, graph string, rows int64) (walkTwinAnswer, map[string][]string) {
	t.Helper()
	return f.listAs(t, target, graph, rows, false, walkTwinReader)
}

func (f *walkTwinFiltered) listAs(t *testing.T, target, graph string, rows int64, lowered bool, reader string) (walkTwinAnswer, map[string][]string) {
	t.Helper()
	f.mu.Lock()
	f.passRows, f.events = rows, nil
	walked := f.exactWindows > 0
	f.mu.Unlock()
	f.served.MeaningWalkSettings = nil
	if lowered {
		f.served.MeaningWalkSettings = walkTwinWalkLowered
	}
	var answer walkTwinAnswer
	if walked {
		answer = f.world.filteredMeaningListWith(t, target, f.handler, reader)
	} else {
		answer = f.world.meaningListWith(t, target, f.handler, reader)
	}
	api.ServerDetachedForTest(f.served).Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	started := map[string][]string{}
	for _, event := range f.events {
		if core.MeaningFilteredEventStartedForTest(&event) && core.MeaningFilteredEventGraphForTest(&event) == graph && core.MeaningFilteredEventProjectForTest(&event) != "" {
			started[core.MeaningFilteredEventProjectForTest(&event)] = append(started[core.MeaningFilteredEventProjectForTest(&event)], walkTwinPathNames[core.MeaningFilteredEventPathForTest(&event)])
		}
	}
	return answer, started
}

// TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk holds a server whose vector arms are on
// over a finished meaning_vectors fill, as every server here is, to the answers it would give were
// the hidden project's rows never written. Before that a search walks the graphs of embeddings,
// which hold every project's windows, so a hidden row can change which readable items it finds, and
// TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow holds what it still owes the reader.
//
// The related-item check offers one item for each issue, so HOME's asks and its messages hang on two
// issues: on one, either kind would hide the other's arm.
//
// The reads of one test run beside each other inside its own -parallel slot (apitest.SideBySide), on
// one fixture and its twin, each through servers of its own (walkTwinWorld.beside). Documents and
// comments are in TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk.
func TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk(t *testing.T) {
	t.Parallel()
	compare, wait := walkTwinsSideBySide(t)
	for _, kind := range store.MeaningGraphKinds {
		if !slices.Contains(filteredKinds, kind.Key) {
			compare("present search of "+kind.Key, walkTwinServerNeeds{lowered: true, exact: true, unmerged: true}, comparePresentWalkTwins(kind))
		}
	}
	compare("the related-item check", walkTwinServerNeeds{lowered: true, exact: true}, func(t *testing.T, fixture, twin *walkTwinWorld) {
		var lowered walkTwinAnswer
		for _, settings := range walkTwinSettings {
			what := fmt.Sprintf("the check of HOME at %s", settings.name)
			got := fixture.related(t, settings.lowered)
			want := twin.related(t, settings.lowered)
			if got.exact != want.exact {
				t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
			}
			if !slices.Equal(got.related, want.related) {
				t.Errorf("%s: the related arms answered\n  %v\nwhere the twin answered\n  %v", what, got.related, want.related)
			}
			if !slices.Equal(got.others, want.others) {
				t.Errorf("%s: the cross-project ask arm answered\n  %v\nwhere the twin answered\n  %v", what, got.others, want.others)
			}
			if settings.lowered {
				lowered = got
			}
		}
		exact := fixture.relatedWith(t, fixture.exact)
		if slices.Equal(lowered.related, exact.related) {
			t.Error("the related-item check of HOME at the lowered settings answered the related items an exact read answers, so its meaning stage walked no slice approximately")
		}
		if slices.Equal(lowered.others, exact.others) {
			t.Error("its cross-project leg at the lowered settings offered what an exact read offers, so it walked no slice approximately")
		}
	})
	wait()
}

// TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk holds what
// TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk does, for documents and comments, in a
// search of the present and in filtered slices.
func TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk(t *testing.T) {
	t.Parallel()
	compare, wait := walkTwinsSideBySide(t)
	for _, kind := range store.MeaningGraphKinds {
		if slices.Contains(filteredKinds, kind.Key) {
			compare("present search of "+kind.Key, walkTwinServerNeeds{lowered: true, exact: true, unmerged: true}, comparePresentWalkTwins(kind))
		}
	}
	compare("filtered slices beside a hidden project past R", walkTwinServerNeeds{}, func(t *testing.T, fixture, twin *walkTwinWorld) {
		fixtureReads, twinReads := newWalkTwinFiltered(t, fixture), newWalkTwinFiltered(t, twin)
		pairWalkTwinFilteredBounds(t, fixtureReads, twinReads)
		for _, kind := range filteredKinds {
			forms := walkTwinPresentForms(kind)
			for _, filter := range walkTwinPassFilters {
				at := slices.IndexFunc(forms, func(form struct{ name, target string }) bool { return form.name == filter.form })
				rows := twin.passing(t, filter, kind, "")
				if hidden := fixture.passing(t, filter, kind, "PRIV"); hidden <= rows {
					t.Fatalf("PRIV holds %d %s rows %s passes, want more than R %d", hidden, kind, filter.form, rows)
				}
				what := fmt.Sprintf("the %s arm, %s, at R %d", kind, filter.form, rows)
				got, gotStarted := fixtureReads.list(t, forms[at].target, kind, rows)
				want, wantStarted := twinReads.list(t, forms[at].target, kind, rows)
				if got.exact != want.exact {
					t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
				}
				for _, side := range []struct {
					name    string
					started map[string][]string
				}{{fixture.side, gotStarted}, {twin.side, wantStarted}} {
					for _, project := range []string{"HOME", "SIDE"} {
						if !slices.Equal(side.started[project], []string{walkTwinPathNames[core.MeaningFilteredCodeForTest]}) {
							t.Errorf("%s: the %s's %s slice started %v, want one code read", what, side.name, project, side.started[project])
						}
					}
				}
			}
		}
	})
	wait()
}

// TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk holds what
// TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk does, for a search at a past time.
func TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk(t *testing.T) {
	t.Parallel()
	compare, wait := walkTwinsSideBySide(t)
	compare("search at a past time", walkTwinServerNeeds{lowered: true, exact: true}, func(t *testing.T, fixture, twin *walkTwinWorld) {
		for _, kind := range []string{"issue", "ask", "message"} {
			approximate := false
			query := "/api/v1/search/results?q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", apiMoveSearch.SearchMaxLimitForTest)
			for _, form := range []struct{ name, target string }{
				{"no project", query}, {"one project", query + "&project=HOME"},
			} {
				for _, reader := range []string{walkTwinReader, walkTwinCarol} {
					for _, settings := range walkTwinSettings {
						what := fmt.Sprintf("the %s arm at the cut, %s, as %s, at %s", kind, form.name, reader, settings.name)
						got := fixture.meaningListAs(t, testserver.WithAsOf(t, form.target, fixture.cut), settings.lowered, reader)
						want := twin.meaningListAs(t, testserver.WithAsOf(t, form.target, twin.cut), settings.lowered, reader)
						if got.exact != want.exact {
							t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
						}
						if settings.lowered {
							exact := fixture.meaningListWith(t, testserver.WithAsOf(t, form.target, fixture.cut), fixture.lowered, reader)
							approximate = approximate || !slices.Equal(got.named, exact.named)
						}
					}
				}
			}
			if !approximate {
				t.Errorf("the %s arm at the cut at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind)
			}
		}
	})
	wait()
}

func comparePresentWalkTwins(kind store.MeaningGraphKind) func(t *testing.T, fixture, twin *walkTwinWorld) {
	return func(t *testing.T, fixture, twin *walkTwinWorld) {
		search := strings.TrimSuffix(strings.TrimSuffix(kind.Key, "_part"), "_block")
		approximate := false
		for _, form := range walkTwinPresentForms(search) {
			for _, reader := range []string{walkTwinReader, walkTwinCarol} {
				for _, settings := range walkTwinSettings {
					what := fmt.Sprintf("the %s arm, %s, as %s, at %s", kind.Key, form.name, reader, settings.name)
					got := fixture.meaningListAs(t, form.target, settings.lowered, reader)
					want := twin.meaningListAs(t, form.target, settings.lowered, reader)
					if got.exact != want.exact {
						t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
					}
					if settings.lowered {
						exact := fixture.meaningListWith(t, form.target, fixture.exact, reader)
						approximate = approximate || !slices.Equal(got.named, exact.named)
					}
				}
			}
		}
		if !approximate {
			t.Errorf("the %s arm at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind.Key)
		}
		target := walkTwinPresentForms(search)[6].target
		merged := fixture.meaningList(t, target, true)
		unmerged := fixture.meaningListWith(t, target, fixture.unmerged, walkTwinReader)
		if len(unmerged.named) <= len(merged.named) {
			t.Errorf("the %s arm answered %d rows with merge depth %d and %d with depth %d, so no compared merge cut walk rows",
				kind.Key, len(merged.named), walkTwinMergeDepth, len(unmerged.named), 2*walkTwinWalkDepth)
		}
	}
}

func walkTwinsSideBySide(t *testing.T) (compare func(name string, fixtureNeeds walkTwinServerNeeds, read func(t *testing.T, fixture, twin *walkTwinWorld)), wait func()) {
	t.Helper()
	fixture, twin := newWalkTwinPair(t, walkTwinServerNeeds{}, walkTwinServerNeeds{})
	fixture.takeCut(t)
	twin.takeCut(t)
	run, wait := apitest.SideBySide(t)
	return func(name string, fixtureNeeds walkTwinServerNeeds, read func(t *testing.T, fixture, twin *walkTwinWorld)) {
		run(name, func(t *testing.T) {
			twinNeeds := walkTwinServerNeeds{lowered: fixtureNeeds.lowered}
			read(t, fixture.beside(t, fixtureNeeds), twin.beside(t, twinNeeds))
		})
	}, wait
}

// TestHiddenVectorsChangeNoMeaningResultAfterADelete holds what
// TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk does, once a readable and a hidden message
// are deleted, before VACUUM removes their vectors from the graphs and after it.
func TestHiddenVectorsChangeNoMeaningResultAfterADelete(t *testing.T) {
	t.Parallel()
	needs := walkTwinServerNeeds{lowered: true}
	fixture, twin := newWalkTwinPair(t, needs, needs)
	fixture.takeCut(t)
	twin.takeCut(t)
	for _, w := range []*walkTwinWorld{fixture, twin} {
		apitest.SeedExec(t, w.database, "retain deleted message copies", `
			create function keep_test_message_vectors() returns trigger language plpgsql as $$ begin return null; end; $$;
			create trigger keep_test_message_vectors before delete on public.meaning_vectors
			for each row when (old.kind = 'message_block') execute function keep_test_message_vectors()`)
		var id string
		if err := w.database.Pool.QueryRow(t.Context(), `select m.id::text from messages m join issues i on i.key = m.issue_key
			where i.project_key = 'HOME' and m.body = 'Meridian log entry 1.'`).Scan(&id); err != nil {
			t.Fatalf("%s: find the readable message to delete: %v", w.side, err)
		}
		w.deleteMessage(t, "the same readable message", id)
	}
	var hidden string
	if err := fixture.database.Pool.QueryRow(t.Context(), `select m.id::text from messages m join issues i on i.key = m.issue_key
		where i.project_key = 'PRIV' and m.body = 'Concealed meridian log 1.'`).Scan(&hidden); err != nil {
		t.Fatalf("find the hidden message to delete: %v", err)
	}
	fixture.deleteMessage(t, "the hidden message", hidden)
	t.Run("after the deletes", func(t *testing.T) { compareWalkTwinsAfterDeletes(t, fixture, twin) })
	for _, w := range []*walkTwinWorld{fixture, twin} {
		vacuumMeaningCopies(t, w.database)
	}
	t.Run("after VACUUM", func(t *testing.T) { compareWalkTwinsAfterDeletes(t, fixture, twin) })
}

func compareWalkTwinsAfterDeletes(t *testing.T, fixture, twin *walkTwinWorld) {
	t.Helper()
	for _, atCut := range []bool{false, true} {
		for _, form := range walkTwinPresentForms("message")[:2] {
			for _, reader := range []string{walkTwinReader, walkTwinCarol} {
				target, twinTarget := form.target, form.target
				if atCut {
					target = testserver.WithAsOf(t, target, fixture.cut)
					twinTarget = testserver.WithAsOf(t, twinTarget, twin.cut)
				}
				got := fixture.meaningListAs(t, target, true, reader)
				want := twin.meaningListAs(t, twinTarget, true, reader)
				if got.exact != want.exact {
					t.Errorf("the message arm, %s, as %s, at the cut %t, at lowered settings answered\n  %s\nwhere the twin answered\n  %s",
						form.name, reader, atCut, got.exact, want.exact)
				}
			}
		}
	}
	got := fixture.related(t, true)
	want := twin.related(t, true)
	if got.exact != want.exact || !slices.Equal(got.related, want.related) || !slices.Equal(got.others, want.others) {
		t.Errorf("the check of HOME at lowered settings answered\n  %+v\nwhere the twin answered\n  %+v", got, want)
	}
}

// TestHiddenVectorsMadeReadableAppearInEachMeaningResult is the control of the tests of hidden
// vectors: once PRIV is public, its rows appear in the search of each kind, in the search at a past
// time and in the related-item check.
func TestHiddenVectorsMadeReadableAppearInEachMeaningResult(t *testing.T) {
	t.Parallel()
	fixture := newWalkTwinFixture(t, walkTwinServerNeeds{})
	fixture.takeCut(t)
	apitest.AccessWrite(t, fixture.database, "make PRIV public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, fixture.deps.Events, "PRIV", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	holdsHidden := func(answer walkTwinAnswer) bool {
		return slices.ContainsFunc(answer.named, func(item string) bool { return slices.Contains(fixture.hidden, item) })
	}
	for _, kind := range store.MeaningGraphKinds {
		target := walkTwinPresentForms(kind.Key)[0].target
		if answer := fixture.meaningList(t, target, false); !holdsHidden(answer) {
			t.Errorf("the %s arm answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
		}
		if kind.Key == "document" || kind.Key == "comment" {
			continue
		}
		if answer := fixture.meaningList(t, testserver.WithAsOf(t, target, fixture.cut), false); !holdsHidden(answer) {
			t.Errorf("the %s arm at the cut answers %v once PRIV is public, want a row of PRIV among them", kind.Key, answer.named)
		}
	}
	if answer := fixture.related(t, false); !holdsHidden(answer) {
		t.Errorf("the related-item check offers %v once PRIV is public, want an answered question of PRIV among them", answer.named)
	}
}

var meaningVacuumRemoved = regexp.MustCompile(`(?:tuples: |index scans: .*?)([0-9]+) removed|([0-9]+) dead item identifiers removed`)
var meaningVacuumRemaining = regexp.MustCompile(`([0-9]+) are dead but not yet removable`)

func vacuumMeaningCopies(t *testing.T, database *store.Store) {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	var notices []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { notices = append(notices, notice.Message) }
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the meaning vector vacuum's connection: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	vacuum := func() (removed, remaining int) {
		notices = nil
		matched := false
		if _, err := conn.Exec(t.Context(), `vacuum (verbose, index_cleanup on, disable_page_skipping on) public.meaning_vectors`); err != nil {
			t.Fatalf("vacuum the meaning vector partitions: %v", err)
		}
		for _, notice := range notices {
			for _, match := range meaningVacuumRemoved.FindAllStringSubmatch(notice, -1) {
				matched = true
				n, err := strconv.Atoi(match[1] + match[2])
				if err != nil {
					t.Fatal(err)
				}
				removed += n
			}
			for _, match := range meaningVacuumRemaining.FindAllStringSubmatch(notice, -1) {
				n, err := strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
				remaining += n
			}
		}
		if !matched {
			t.Fatal("VACUUM's report has no line that this test can read")
		}
		return removed, remaining
	}
	removed := 0
	testwait.Until(t, "VACUUM to leave no dead meaning vector tuple that an older snapshot of its database holds", func() (string, bool) {
		n, remaining := vacuum()
		removed += n
		return fmt.Sprintf("%d dead tuples not yet removable", remaining), remaining == 0
	})
	if n, remaining := vacuum(); n != 0 || remaining != 0 {
		t.Errorf("one more meaning vector vacuum removed %d dead tuples or index entries and left %d dead tuples: %s", n, remaining, strings.Join(notices, "\n"))
	}
	t.Logf("VACUUM meaning_vectors removed %d dead tuples or index entries; one more pass removed none", removed)
	if removed == 0 {
		t.Fatal("VACUUM removed no dead meaning vector tuple or index entry, so it tested no cleanup")
	}
}

// TestHiddenVectorsChangeNoFilteredDocumentMeaningResult holds a filtered search of documents by
// meaning, on servers whose vector arms are on over a finished meaning_vectors fill, to the answers
// it would give were the hidden project's rows never written.
func TestHiddenVectorsChangeNoFilteredDocumentMeaningResult(t *testing.T) {
	t.Parallel()
	testHiddenVectorsChangeNoFilteredMeaningResult(t, "document")
}

// TestHiddenVectorsChangeNoFilteredCommentMeaningResult holds what
// TestHiddenVectorsChangeNoFilteredDocumentMeaningResult does, for comments.
func TestHiddenVectorsChangeNoFilteredCommentMeaningResult(t *testing.T) {
	t.Parallel()
	testHiddenVectorsChangeNoFilteredMeaningResult(t, "comment")
}

func testHiddenVectorsChangeNoFilteredMeaningResult(t *testing.T, kind string) {
	t.Helper()
	fixture, twin := newWalkTwinPair(t, walkTwinServerNeeds{exact: true}, walkTwinServerNeeds{})
	fixtureReads, twinReads := newWalkTwinFiltered(t, fixture), newWalkTwinFiltered(t, twin)
	pairWalkTwinFilteredBounds(t, fixtureReads, twinReads)
	fixtureReads.served.MeaningGraphTuning, twinReads.served.MeaningGraphTuning = walkTwinTuning, walkTwinTuning
	approximate := false
	for _, reader := range []string{walkTwinReader, walkTwinCarol} {
		for _, form := range walkTwinFilteredForms(kind, reader) {
			rows := twin.passing(t, form.filter, kind, "")
			if hidden := fixture.passing(t, form.filter, kind, "PRIV"); hidden <= rows {
				t.Fatalf("PRIV holds %d %s rows %s passes, want more than R %d", hidden, kind, form.name, rows)
			}
			for _, walked := range []bool{false, true} {
				windows := int64(0)
				if walked {
					windows = 1
				}
				fixtureReads.setExactWindows(windows)
				twinReads.setExactWindows(windows)
				for _, settings := range walkTwinSettings {
					what := fmt.Sprintf("the %s arm, %s, as %s, at %s, filtered walk %t, at R %d", kind, form.name, reader, settings.name, walked, rows)
					got, gotStarted := fixtureReads.listAs(t, form.target, kind, rows, settings.lowered, reader)
					want, wantStarted := twinReads.listAs(t, form.target, kind, rows, settings.lowered, reader)
					if got.exact != want.exact {
						t.Errorf("%s answered\n  %s\nwhere the twin answered\n  %s", what, got.exact, want.exact)
					}
					for _, side := range []struct {
						name    string
						started map[string][]string
					}{{fixture.side, gotStarted}, {twin.side, wantStarted}} {
						for _, project := range form.projects {
							if !walked && !slices.Equal(side.started[project], []string{walkTwinPathNames[core.MeaningFilteredCodeForTest]}) {
								t.Errorf("%s: the %s's %s slice started %v, want one code read", what, side.name, project, side.started[project])
							}
							if walked && !slices.Equal(side.started[project], []string{walkTwinPathNames[core.MeaningFilteredWalkForTest]}) {
								t.Errorf("%s: the %s's %s slice started %v, want one filtered walk", what, side.name, project, side.started[project])
							}
						}
					}
					if walked && settings.lowered {
						exact := fixture.meaningListWith(t, form.target, fixture.exact, reader)
						approximate = approximate || !slices.Equal(got.named, exact.named)
					}
				}
			}
		}
	}
	if !approximate {
		t.Errorf("the filtered %s arm at the lowered settings answered what an exact read answers in every form, so no compared read walked approximately", kind)
	}
}
