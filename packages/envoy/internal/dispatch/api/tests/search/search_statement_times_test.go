//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	countMoves      = time.Minute
	walkMoves       = 2 * time.Minute
	exactMoves      = 3 * time.Minute
	firstExactMoves = 4 * time.Minute
	candidatesMoves = 5 * time.Minute
	pageMoves       = 7 * time.Minute
	importMoves     = 11 * time.Minute
	testsMoves      = 13 * time.Minute
	distancesMoves  = 17 * time.Minute
)

type runningClock struct {
	armed atomic.Bool
	ahead atomic.Int64
}

func (p *runningClock) now() time.Time {
	return time.Now().Add(time.Duration(p.ahead.Load()))
}

func (p *runningClock) move(by time.Duration) {
	if p.armed.Load() {
		p.ahead.Add(int64(by))
	}
}

type statementPartClock struct{ runningClock }

func (p *statementPartClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchkit.SearchHeadlineSelectSQLForTest) {
		p.move(pageMoves)
	}
	if strings.Contains(data.SQL, "set transaction snapshot") {
		p.move(importMoves)
	}
	return ctx
}

func (*statementPartClock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*statementPartClock) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *statementPartClock) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if strings.HasPrefix(data.SQL, bm25CountSQLStart) {
		p.move(countMoves)
	}
}

func (*statementPartClock) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestASearchByMeaningRecordsThePartsOfItsStatement(t *testing.T) {
	t.Parallel()
	const small, large = "PTSM", "PTLA"
	parts := &statementPartClock{}
	w := newArmsWorld(t, small, testserver.TestServerOptions{MeaningVectorExactWindows: 20, EmbedBudget: apitest.PastTheRun, Tracer: parts,
		Clock: clocktest.WithNow(clock.Real(), parts.now)})
	w.growProject(t, large, 25)
	graphs(t, w.database)
	searchkit.NewMeaningVectorResidency().Prewarm(context.Background(), w.database, time.Minute)
	if resident := residentProjects(t, w.database); !slices.Contains(resident, large) {
		t.Fatalf("the prewarm records %v resident, want %s among them, so its comment arm walks", resident, large)
	}
	testserver.EndSearchStatementsAt(t, w.served, 12*time.Hour)
	query := url.Values{"q": {searchAtCutQuery}}
	wantNames := []string{"bm25_read", "statement_round_1", "statement_slowest_walk", "statement_slowest_exact",
		"statement_round_2", "statement_page", "statement_count", "statement_helpers", "statement"}
	var walks []searchkit.SearchWalkForTest
	search := func(t *testing.T) (map[string]time.Duration, int) {
		t.Helper()
		target := armsTarget("/api/v1/search", query)
		response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", "dispatch/1.4.0 (statement-parts)"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
		}
		id := apitest.SearchIDOf(t, target, response)
		api.ServerDetachedForTest(w.served).Wait()
		var stored string
		if err := w.database.Pool.QueryRow(t.Context(), `
			select jsonb_pretty(jsonb_build_object('searched_at', searched_at, 'source', source, 'shape', shape, 'status', status,
				'fallback_reason', fallback_reason, 'total_us', total_us, 'embed_us', embed_us, 'steps', steps))
			from search_records where id = $1::uuid`, id).Scan(&stored); err != nil {
			t.Fatalf("read the stored record: %v", err)
		}
		t.Logf("the stored record: %s", stored)
		took, names := map[string]time.Duration{}, []string{}
		record := searchRecordThroughAPI(t, w.handler, id)
		for _, step := range record.Steps {
			if step.Name != "bm25_read" && !strings.HasPrefix(step.Name, "statement") {
				continue
			}
			names = append(names, step.Name)
			took[step.Name] = time.Duration(step.US) * time.Microsecond
			if step.Name == "statement_round_1" {
				walks = step.Walks
			}
			if step.Outcome != "ok" || (step.Path != "") != (step.Name == "bm25_read") || step.Calls != nil || step.Dropped != nil {
				t.Errorf("the step %+v holds more than its name, its time and ok, and the keyword read's path", step)
			}
		}
		if !slices.Equal(names, wantNames) {
			t.Fatalf("the keyword read, the statement and its parts are %v, want %v", names, wantNames)
		}
		if record.Total == nil {
			t.Fatal("the search records no total")
		}
		return took, *record.Total
	}

	t.Run("within the statement", func(t *testing.T) {
		w.warmPool(t)
		took, _ := search(t)
		sum := took["statement_count"] + took["statement_round_1"] + took["statement_round_2"] + took["statement_page"]
		if sum > took["statement"] {
			t.Errorf("the count, the rounds and the page took %s, past the statement's %s", sum, took["statement"])
		}
	})

	t.Run("each on its own", func(t *testing.T) {
		var walked, exacts, tests, distances, candidates int
		w.served.Hooks.MeaningArmsInline = true
		w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
			switch core.MeaningItemSeenKindForTest(&seen) {
			case searchkit.MeaningWalkItemForTest:
				walked++
				parts.move(walkMoves)
			case searchkit.MeaningExactItemForTest:
				if exacts++; exacts == 1 {
					parts.move(firstExactMoves)
				} else {
					parts.move(exactMoves)
				}
			case searchkit.MeaningTestsItemForTest:
				tests++
				parts.move(testsMoves)
			case searchkit.MeaningDistancesItemForTest:
				distances++
				parts.move(distancesMoves)
			case searchkit.MeaningCandidatesItemForTest:
				candidates++
				parts.move(candidatesMoves)
			default:
				t.Errorf("the search ran an item of the kind %s, whose time this test does not set", searchkit.MeaningItemMarkerForTest[core.MeaningItemSeenKindForTest(&seen)])
			}
			return nil
		}
		parts.armed.Store(true)
		took, _ := search(t)
		if walked < 1 || exacts < 2 || tests < 1 || distances < 1 || candidates < 1 {
			t.Fatalf("the search ran %d walks, %d exact reads, %d tests and %d distance reads of walked rows and %d candidate statements, want at least 1, 2, 1, 1 and 1",
				walked, exacts, tests, distances, candidates)
		}
		if len(walks) != walked || slices.ContainsFunc(walks, func(walk searchkit.SearchWalkForTest) bool {
			return walk.Kind != "comment" || walk.Project != large || walk.Rows < 1 || walk.Rows > walk.Limit
		}) {
			t.Errorf("the record names the walks %+v, want the %d of %s's comments that ran, each with the rows that it returned", walks, walked, large)
		}
		for name, want := range map[string]time.Duration{
			"statement_count":         countMoves,
			"statement_round_1":       time.Duration(walked)*walkMoves + firstExactMoves + time.Duration(exacts-1)*exactMoves + time.Duration(tests)*testsMoves + time.Duration(distances)*distancesMoves,
			"statement_slowest_walk":  walkMoves,
			"statement_slowest_exact": firstExactMoves,
			"statement_round_2":       time.Duration(candidates) * candidatesMoves,
			"statement_page":          pageMoves,
		} {
			if got := took[name]; got < want || got >= want+time.Minute {
				t.Errorf("%s took %s, want the %s that passed in it and less than a minute more", name, got, want)
			}
		}
	})

	t.Run("the arms off", func(t *testing.T) {
		parts.armed.Store(false)
		(*api.ServerDepsForTest(w.served)).MeaningVectorArms = false
		wantNames = []string{"bm25_read", "statement_page", "statement_count", "statement"}
		search(t)

		apitest.SearchComment(t, w.handler, w.issue, "bob", "The "+searchAtCutQuery+" is moored.")
		query.Set("author", "bob")
		wantNames = []string{"bm25_read", "statement_page", "statement"}
		if _, total := search(t); total != 1 {
			t.Errorf("the search by bob totals %d, want his one comment", total)
		}
	})
}

func helpersStepOf(t *testing.T, w *armsWorld, client string) searchkit.SearchStep {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	record := searchRecordThroughAPI(t, w.handler, oneSearchRecord(t, w.database, "client = $1", client).ID)
	at := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == "statement_helpers" })
	if at < 0 || record.Steps[at].Helpers == nil {
		t.Fatalf("the search records the steps %v, want one that says what its helpers did", searchStepNames(record.Steps))
	}
	return record.Steps[at]
}

func TestASearchWhoseHelpersGetNoConnectionRecordsThatNoneOpened(t *testing.T) {
	t.Parallel()
	const client = "dispatch/1.4.0 (no-helper-connection)"
	w := newArmsWorld(t, "PHNO", testserver.TestServerOptions{})
	api.ServerDetachedForTest(w.served).Wait()
	release := w.holdPool(t)
	w.served.MeaningArmsAcquire = 0
	response := apitest.ServeSearch(w.handler, apitest.SearchAs(armsTarget("/api/v1/search", url.Values{"q": {searchAtCutQuery}}), "alice", client))
	release()
	if response.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s, want 200", response.Code, response.Body)
	}
	step := helpersStepOf(t, w, client)
	if want := (searchkit.SearchHelpersForTest{Asked: 4}); *step.Helpers != want || step.US != 0 || step.Outcome != core.SearchOutcomeOK {
		t.Errorf("the search records its helpers as %+v, held %d us and %s, want %+v, held 0 us and ok", *step.Helpers, step.US, step.Outcome, want)
	}
}

func TestASearchRecordsHowLongItsHelperHeldItsConnection(t *testing.T) {
	t.Parallel()
	const held = 10 * time.Minute
	for _, row := range []struct {
		name, outcome string
		leaves        bool
	}{
		{"a search that answers", core.SearchOutcomeOK, false},
		{"a search whose client leaves", core.SearchOutcomeCanceled, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := "dispatch/1.4.0 (" + row.name + ")"
			ahead := &statementPartClock{}
			ahead.armed.Store(true)
			w := newArmsWorld(t, "PHHE", testserver.TestServerOptions{EmbedBudget: apitest.PastTheRun, MeaningQueueHelpers: 1,
				Clock: clocktest.WithNow(clock.Real(), ahead.now)})
			api.ServerDetachedForTest(w.served).Wait()
			testserver.EndSearchStatementsAt(t, w.served, 12*time.Hour)
			request, leave := context.WithCancel(t.Context())
			defer leave()
			var once sync.Once
			w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
				if core.MeaningItemSeenRoleForTest(&seen) != searchkit.MeaningConn0ForTest {
					once.Do(func() {
						ahead.move(held)
						if row.leaves {
							leave()
						}
					})
				}
				return nil
			}
			w.served.Hooks.MeaningConn0OffShared = true
			w.warmPool(t)
			apitest.ServeSearch(w.handler, apitest.SearchAs(armsTarget("/api/v1/search", url.Values{"q": {searchAtCutQuery}}), "alice", client).WithContext(request))
			step := helpersStepOf(t, w, client)
			if want := (searchkit.SearchHelpersForTest{Asked: 1, Opened: 1}); *step.Helpers != want || step.Outcome != row.outcome {
				t.Errorf("the search records its helpers as %+v and %s, want %+v and %s", *step.Helpers, step.Outcome, want, row.outcome)
			}
			if got := time.Duration(step.US) * time.Microsecond; got < held || got >= held+time.Minute {
				t.Errorf("the helper held its connection %s, want the %s that passed while it read and less than a minute more", got, held)
			}
		})
	}
}

func TestAHelpersTimeHoldsTheImportOfItsSnapshot(t *testing.T) {
	t.Parallel()
	parts := &statementPartClock{}
	ahead := clocktest.WithNow(clock.Real(), parts.now)
	w := newArmsWorld(t, "PHIM", testserver.TestServerOptions{Tracer: parts, Clock: ahead})
	exporting, err := w.database.Pool.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporting.Rollback(context.Background()) }()
	var snapshot string
	if err := exporting.QueryRow(t.Context(), searchkit.MeaningArmsExportSQLForTest).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	q := searchkit.ServerNewMeaningQueueForTest(w.served.Server, searchkit.SearchParameters{Clock: ahead}, nil, nil, ahead.Now().Add(time.Hour), "")
	parts.armed.Store(true)
	_, release, err := searchkit.MeaningQueueOpenHelperForTest(q, t.Context(), snapshot)
	parts.armed.Store(false)
	if err != nil {
		t.Fatalf("open a helper: %v", err)
	}
	release()
	if held := time.Duration(searchkit.MeaningQueueHelpersHeldForTest(q).Load()); held < importMoves || held >= importMoves+time.Minute {
		t.Errorf("the helper held its connection %s, want the %s of its snapshot's import and less than a minute more", held, importMoves)
	}
}

func TestAHelperOnARequestPoolReadsUnderTheSearchsViewer(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "PHRQ")
	deps := *api.ServerDepsForTest(w.served)
	deps.Store = storetest.Request(t, w.database)
	served := testserver.DirectServer(deps)
	served.MeaningArmsAcquire = time.Minute
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PHRQ"}})
	exporting, err := deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporting.Rollback(context.Background()) }()
	var snapshot string
	if err := exporting.QueryRow(ctx, searchkit.MeaningArmsExportSQLForTest).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	q := searchkit.ServerNewMeaningQueueForTest(served.Server, searchkit.SearchParameters{Clock: clock.Real()}, nil, nil, time.Now().Add(time.Hour), "")
	helper, release, err := searchkit.MeaningQueueOpenHelperForTest(q, ctx, snapshot)
	if err != nil {
		t.Fatalf("open a helper on a request pool: %v", err)
	}
	defer release()
	viewer := func(tx pgx.Tx) (as string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select concat_ws(' ', current_user, current_setting('dispatch.viewer_person'), current_setting('dispatch.viewer_sees'))`).Scan(&as); err != nil {
			t.Fatal(err)
		}
		return as
	}
	if got, want := viewer(helper), viewer(exporting); got != want || !strings.HasSuffix(got, " alice PHRQ") {
		t.Errorf("the helper reads as %q and the search as %q, want both as alice, who sees PHRQ", got, want)
	}
}

func TestTheHelpersTimeIsTheSumOfTheirHolds(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{Clock: fake}, nil, nil, fake.Now().Add(time.Hour), "")
	first := searchkit.MeaningQueueTimingHoldForTest(q, fake.Now(), func() {})
	fake.Advance(2 * time.Millisecond)
	second := searchkit.MeaningQueueTimingHoldForTest(q, fake.Now(), func() { fake.Advance(time.Millisecond) })
	fake.Advance(3 * time.Millisecond)
	first()
	second()
	trace := searchkit.NewSearchTrace()
	searchkit.MeaningQueueRecordHelpersForTest(q, trace, core.SearchOutcomeOK)
	if got := searchkit.SearchTraceStepsForTest(trace)[0].US; got != 9000 {
		t.Errorf("one helper held its connection 5 ms and another 4 ms with giving it back, and the step's time is %d us, want 9000", got)
	}
}

func TestAJoinedQueuesRoundTimesStartNoEarlierThanTheJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		mergedAfter    time.Duration
		round1, round2 int64
	}{
		{"merged after the join", 11 * time.Millisecond, 11000, 7000},
		{"merged before the join", -time.Millisecond, 0, 18000},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{Clock: fake}, nil, nil, fake.Now().Add(time.Hour), "")
			started := fake.Now()
			fake.Set(started.Add(row.mergedAfter))
			searchkit.MeaningQueueMergeForTest(q)
			fake.Set(started.Add(18 * time.Millisecond))
			trace := searchkit.NewSearchTrace()
			searchkit.MeaningQueueRecordRoundsForTest(q, trace, started, "ok")
			if names := searchStepNames(searchkit.SearchTraceStepsForTest(trace)); !slices.Equal(names, []string{"statement_round_1", "statement_slowest_walk", "statement_slowest_exact", "statement_round_2"}) {
				t.Fatalf("the queue records %v, want both rounds and both maxima", names)
			}
			if searchkit.SearchTraceStepsForTest(trace)[0].US != row.round1 || searchkit.SearchTraceStepsForTest(trace)[3].US != row.round2 || searchkit.SearchTraceStepsForTest(trace)[1].US != 0 || searchkit.SearchTraceStepsForTest(trace)[2].US != 0 {
				t.Errorf("the queue's times are %+v, want %d and %d us with zero maxima", searchkit.SearchTraceStepsForTest(trace), row.round1, row.round2)
			}
		})
	}
}

func TestAKeywordSearchRecordsItsReadCountAndPage(t *testing.T) {
	t.Parallel()
	for _, ranker := range []struct {
		name             string
		builtin, oneList bool
	}{{"BM25", false, false}, {"built in", true, false}, {"BM25 on the one keyword list", false, true}} {
		t.Run(ranker.name, func(t *testing.T) {
			builtin := ranker.builtin
			parts := &statementPartClock{}
			options := testserver.TestServerOptions{Tracer: parts, Clock: clocktest.WithNow(clock.Real(), parts.now)}
			options.SearchOneKeywordList = ranker.oneList
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := apitest.CreateInteractionIssue(t, handler, "KWTIME", "Lighthouse keeper", "The keeper logs the tide.")
			apitest.SearchComment(t, handler, issue.Key, "alice", "The foghorn is loud.")
			apitest.SearchComment(t, handler, issue.Key, "bob", "The foghorn is quiet.")
			if builtin {
				apitest.SeedExec(t, database, "a database without pg_textsearch", `drop extension pg_textsearch cascade`)
				served.SearchReadSettled.Store(nil)
			}
			testserver.EndSearchStatementsAt(t, served, 12*time.Hour)
			parts.armed.Store(true)
			countedApart := []string{"bm25_read", "statement_page", "statement_count", "statement"}
			everyProject := countedApart
			if ranker.oneList {
				everyProject = []string{"bm25_read", "statement_page", "statement"}
			}
			for _, row := range []struct {
				name, filter string
				names        []string
				total        int
			}{
				{"the keyword search", "", everyProject, 2},
				{"the keyword search of one small project", "&project=KWTIME", countedApart, 2},
				{"the keyword search by bob", "&author=bob", []string{"bm25_read", "statement_page", "statement"}, 1},
			} {
				response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=foghorn&keywords_only=true"+row.filter, "alice", ""))
				id := apitest.SearchIDOf(t, row.name, response)
				api.ServerDetachedForTest(served).Wait()
				record := oneSearchRecord(t, database, "id = $1::uuid", id)
				var names []string
				for _, step := range record.Steps {
					if step.Name == "bm25_read" || strings.HasPrefix(step.Name, "statement") {
						names = append(names, step.Name)
					}
					if step.Name == "bm25_read" && builtin && step.Path != "builtin" {
						t.Errorf("%s: the keyword read's path is %q, want builtin", row.name, step.Path)
					}
				}
				if !slices.Equal(names, row.names) {
					t.Fatalf("%s records %v, want %v", row.name, names, row.names)
				}
				if record.Total == nil {
					t.Fatalf("%s records no total", row.name)
				}
				if *record.Total != row.total {
					t.Errorf("%s totals %d, want %d", row.name, *record.Total, row.total)
				}
				for name, want := range map[string]time.Duration{"statement_count": countMoves, "statement_page": pageMoves} {
					if !slices.Contains(row.names, name) {
						continue
					}
					got := time.Duration(stepUS(t, row.name, record, name)) * time.Microsecond
					if got < want || got >= want+time.Minute {
						t.Errorf("%s: %s took %s, want %s and less than a minute more", row.name, name, got, want)
					}
				}
			}
		})
	}
}
