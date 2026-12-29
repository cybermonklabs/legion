package api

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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const (
	countMoves      = time.Minute
	walkMoves       = 2 * time.Minute
	exactMoves      = 3 * time.Minute
	firstExactMoves = 4 * time.Minute
	candidatesMoves = 5 * time.Minute
	pageMoves       = 7 * time.Minute
	importMoves     = 11 * time.Minute
)

type statementPartClock struct {
	armed atomic.Bool
	ahead atomic.Int64
}

func (p *statementPartClock) now() time.Time {
	return time.Now().Add(time.Duration(p.ahead.Load()))
}

func (p *statementPartClock) move(by time.Duration) {
	if p.armed.Load() {
		p.ahead.Add(int64(by))
	}
}

func (p *statementPartClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchHeadlineSelectSQL) {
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
	w := newArmsWorld(t, small, testServerOptions{meaningVectorExactWindows: 20, embedBudget: pastTheRun, tracer: parts,
		clock: clocktest.WithNow(clock.Real(), parts.now)})
	w.growProject(t, large, 25)
	graphs(t, w.database)
	NewMeaningVectorResidency().Prewarm(context.Background(), w.database, time.Minute)
	if resident := residentProjects(t, w.database); !slices.Contains(resident, large) {
		t.Fatalf("the prewarm records %v resident, want %s among them, so its comment arm walks", resident, large)
	}
	endSearchStatementsAt(t, w.served, 12*time.Hour)
	wantNames := []string{"statement_count", "statement_round_1", "statement_slowest_walk", "statement_slowest_exact",
		"statement_round_2", "statement_page", "statement_helpers", "statement"}
	search := func(t *testing.T) map[string]time.Duration {
		t.Helper()
		target := armsTarget("/api/v1/search", url.Values{"q": {searchAtCutQuery}})
		response := serveSearch(w.handler, searchAs(target, "alice", "dispatch/1.4.0 (statement-parts)"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
		}
		id := searchIDOf(t, target, response)
		w.served.detached.Wait()
		var stored string
		if err := w.database.Pool.QueryRow(t.Context(), `
			select jsonb_pretty(jsonb_build_object('searched_at', searched_at, 'source', source, 'shape', shape, 'status', status,
				'fallback_reason', fallback_reason, 'total_us', total_us, 'embed_us', embed_us, 'steps', steps))
			from search_records where id = $1::uuid`, id).Scan(&stored); err != nil {
			t.Fatalf("read the stored record: %v", err)
		}
		t.Logf("the stored record: %s", stored)
		took, names := map[string]time.Duration{}, []string{}
		for _, step := range searchRecordThroughAPI(t, w.handler, id).Steps {
			if !strings.HasPrefix(step.Name, "statement") {
				continue
			}
			names = append(names, step.Name)
			took[step.Name] = time.Duration(step.US) * time.Microsecond
			if step.Outcome != "ok" || step.Path != "" || step.Calls != nil || step.Dropped != nil {
				t.Errorf("the step %+v holds more than its name, its time and ok", step)
			}
		}
		if !slices.Equal(names, wantNames) {
			t.Fatalf("the statement and its parts are %v, want %v", names, wantNames)
		}
		return took
	}

	t.Run("within the statement", func(t *testing.T) {
		w.warmPool(t)
		took := search(t)
		sum := took["statement_count"] + took["statement_round_1"] + took["statement_round_2"] + took["statement_page"]
		if sum > took["statement"] {
			t.Errorf("the count, the rounds and the page took %s, past the statement's %s", sum, took["statement"])
		}
	})

	t.Run("each on its own", func(t *testing.T) {
		var walks, exacts, candidates int
		w.served.meaningArmsInline = true
		w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
			switch seen.kind {
			case meaningWalkItem:
				walks++
				parts.move(walkMoves)
			case meaningExactItem:
				if exacts++; exacts == 1 {
					parts.move(firstExactMoves)
				} else {
					parts.move(exactMoves)
				}
			case meaningCandidatesItem:
				candidates++
				parts.move(candidatesMoves)
			default:
				t.Errorf("the search ran an item of the kind %s, whose time this test does not set", meaningItemMarker[seen.kind])
			}
			return nil
		}
		parts.armed.Store(true)
		took := search(t)
		if walks < 1 || exacts < 2 || candidates < 1 {
			t.Fatalf("the search ran %d walks, %d exact reads and %d candidate statements, want at least 1, 2 and 1", walks, exacts, candidates)
		}
		for name, want := range map[string]time.Duration{
			"statement_count":         countMoves,
			"statement_round_1":       time.Duration(walks)*walkMoves + firstExactMoves + time.Duration(exacts-1)*exactMoves,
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
		w.served.deps.MeaningVectorArms = false
		wantNames = []string{"statement_count", "statement_page", "statement"}
		search(t)
	})
}

func helpersStepOf(t *testing.T, w *armsWorld, client string) searchStep {
	t.Helper()
	w.served.detached.Wait()
	record := searchRecordThroughAPI(t, w.handler, oneSearchRecord(t, w.database, "client = $1", client).ID)
	at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == "statement_helpers" })
	if at < 0 || record.Steps[at].Helpers == nil {
		t.Fatalf("the search records the steps %v, want one that says what its helpers did", searchStepNames(record.Steps))
	}
	return record.Steps[at]
}

func TestASearchWhoseHelpersGetNoConnectionRecordsThatNoneOpened(t *testing.T) {
	t.Parallel()
	const client = "dispatch/1.4.0 (no-helper-connection)"
	w := newArmsWorld(t, "PHNO", testServerOptions{})
	w.served.detached.Wait()
	release := w.holdPool(t)
	w.served.meaningArmsAcquire = 0
	response := serveSearch(w.handler, searchAs(armsTarget("/api/v1/search", url.Values{"q": {searchAtCutQuery}}), "alice", client))
	release()
	if response.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s, want 200", response.Code, response.Body)
	}
	step := helpersStepOf(t, w, client)
	if want := (searchHelpers{Asked: 4}); *step.Helpers != want || step.US != 0 || step.Outcome != searchOutcomeOK {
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
		{"a search that answers", searchOutcomeOK, false},
		{"a search whose client leaves", searchOutcomeCanceled, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := "dispatch/1.4.0 (" + row.name + ")"
			ahead := &statementPartClock{}
			ahead.armed.Store(true)
			w := newArmsWorld(t, "PHHE", testServerOptions{embedBudget: pastTheRun, meaningQueueHelpers: 1,
				clock: clocktest.WithNow(clock.Real(), ahead.now)})
			w.served.detached.Wait()
			endSearchStatementsAt(t, w.served, 12*time.Hour)
			request, leave := context.WithCancel(t.Context())
			defer leave()
			var once sync.Once
			w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
				if seen.role != meaningConn0 {
					once.Do(func() {
						ahead.move(held)
						if row.leaves {
							leave()
						}
					})
				}
				return nil
			}
			w.served.meaningConn0OffShared = true
			w.warmPool(t)
			serveSearch(w.handler, searchAs(armsTarget("/api/v1/search", url.Values{"q": {searchAtCutQuery}}), "alice", client).WithContext(request))
			step := helpersStepOf(t, w, client)
			if want := (searchHelpers{Asked: 1, Opened: 1}); *step.Helpers != want || step.Outcome != row.outcome {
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
	w := newArmsWorld(t, "PHIM", testServerOptions{tracer: parts, clock: ahead})
	for _, row := range []struct {
		name string
		ctx  context.Context
	}{
		{"at the present", t.Context()},
		{"at a past time", asof.WithCut(t.Context(), w.cut(t))},
	} {
		t.Run(row.name, func(t *testing.T) {
			exporting, err := w.database.Pool.BeginTx(t.Context(), presentSearchTx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = exporting.Rollback(context.Background()) }()
			var snapshot string
			if err := exporting.QueryRow(t.Context(), meaningArmsExportSQL).Scan(&snapshot); err != nil {
				t.Fatal(err)
			}
			q := w.served.newMeaningQueue(searchParameters{clock: ahead}, nil, nil, ahead.Now().Add(time.Hour), "", nil)
			parts.armed.Store(true)
			_, release, err := q.openHelper(row.ctx, snapshot)
			parts.armed.Store(false)
			if err != nil {
				t.Fatalf("open a helper: %v", err)
			}
			release()
			if held := time.Duration(q.helpersHeld.Load()); held < importMoves || held >= importMoves+time.Minute {
				t.Errorf("the helper held its connection %s, want the %s of its snapshot's import and less than a minute more", held, importMoves)
			}
		})
	}
}

func TestTheHelpersTimeIsTheSumOfTheirHolds(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	q := (&server{}).newMeaningQueue(searchParameters{clock: fake}, nil, nil, fake.Now().Add(time.Hour), "", nil)
	first := q.timingHold(fake.Now(), func() {})
	fake.Advance(2 * time.Millisecond)
	second := q.timingHold(fake.Now(), func() { fake.Advance(time.Millisecond) })
	fake.Advance(3 * time.Millisecond)
	first()
	second()
	trace := newSearchTrace()
	q.recordHelpers(trace, searchOutcomeOK)
	if got := trace.steps[0].US; got != 9000 {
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
			q := (&server{}).newMeaningQueue(searchParameters{clock: fake}, nil, nil, fake.Now().Add(time.Hour), "", nil)
			started := fake.Now()
			fake.Set(started.Add(row.mergedAfter))
			q.merge()
			fake.Set(started.Add(18 * time.Millisecond))
			trace := newSearchTrace()
			q.recordRounds(trace, started, "ok")
			if names := searchStepNames(trace.steps); !slices.Equal(names, []string{"statement_round_1", "statement_slowest_walk", "statement_slowest_exact", "statement_round_2"}) {
				t.Fatalf("the queue records %v, want both rounds and both maxima", names)
			}
			if trace.steps[0].US != row.round1 || trace.steps[3].US != row.round2 || trace.steps[1].US != 0 || trace.steps[2].US != 0 {
				t.Errorf("the queue's times are %+v, want %d and %d us with zero maxima", trace.steps, row.round1, row.round2)
			}
		})
	}
}

func TestAKeywordSearchRecordsItsReadCountAndPage(t *testing.T) {
	t.Parallel()
	for _, builtin := range []bool{false, true} {
		t.Run(map[bool]string{false: "BM25", true: "built in"}[builtin], func(t *testing.T) {
			parts := &statementPartClock{}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: parts,
				clock: clocktest.WithNow(clock.Real(), parts.now)})
			createInteractionIssue(t, handler, "KWTIME", "Lighthouse keeper", "The keeper logs the tide.")
			if builtin {
				seedExec(t, database, "a database without pg_textsearch", `drop extension pg_textsearch cascade`)
				served.searchReadSettled.Store(nil)
			}
			endSearchStatementsAt(t, served, 12*time.Hour)
			parts.armed.Store(true)
			response := serveSearch(handler, searchAs("/api/v1/search?q=lighthouse&keywords_only=true", "alice", ""))
			id := searchIDOf(t, "the keyword search", response)
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			var names []string
			for _, step := range record.Steps {
				if step.Name == "bm25_read" || strings.HasPrefix(step.Name, "statement") {
					names = append(names, step.Name)
				}
				if step.Name == "bm25_read" && builtin && step.Path != "builtin" {
					t.Errorf("the keyword read's path is %q, want builtin", step.Path)
				}
			}
			if !slices.Equal(names, []string{"bm25_read", "statement_count", "statement_page", "statement"}) {
				t.Fatalf("the keyword search records %v, want read, count, page and statement without rounds", names)
			}
			for name, want := range map[string]time.Duration{"statement_count": countMoves, "statement_page": pageMoves} {
				got := time.Duration(stepUS(t, "the keyword search", record, name)) * time.Microsecond
				if got < want || got >= want+time.Minute {
					t.Errorf("%s took %s, want %s and less than a minute more", name, got, want)
				}
			}
		})
	}
}
