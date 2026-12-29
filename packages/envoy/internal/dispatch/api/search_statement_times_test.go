package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	countMoves      = time.Minute
	walkMoves       = 2 * time.Minute
	exactMoves      = 3 * time.Minute
	firstExactMoves = 4 * time.Minute
	candidatesMoves = 5 * time.Minute
	pageMoves       = 7 * time.Minute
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
		clock: clocktest.WithNow(clock.Real(), parts.now)}, NewMeaningVectorResidency())
	w.growProject(t, large, 25)
	graphs(t, w.database)
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	if resident := residentProjects(t, w.database); !slices.Contains(resident, large) {
		t.Fatalf("the prewarm records %v resident, want %s among them, so its comment arm walks", resident, large)
	}
	endSearchStatementsAt(t, w.served, 12*time.Hour)
	wantNames := []string{"statement_count", "statement_round_1", "statement_slowest_walk", "statement_slowest_exact",
		"statement_round_2", "statement_page", "statement"}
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
		w.served.deps.MeaningVectors = nil
		wantNames = []string{"statement_count", "statement_page", "statement"}
		search(t)
	})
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
				seedExec(t, database, "the recorded built-in ranking", `insert into search_builtin_ranking default values`)
				for _, index := range store.SearchIndexes() {
					if strings.Contains(index.Statement, "USING bm25") {
						dropSearchIndex(t, database, index.Name)
					}
				}
				if _, err := database.SettleSearchRanking(t.Context()); err != nil {
					t.Fatal(err)
				}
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
