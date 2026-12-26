package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadWorkersJoinTheirReplayThroughNestedCleanup(t *testing.T) {
	t.Parallel()
	for _, tracked := range []bool{false, true} {
		name := "production"
		if tracked {
			name = "counted_by_test"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				served := &server{}
				if tracked {
					served.readWorkers = &duty.Work{}
				}
				replay := statementsReplay{recorder: &store.StatementRecorder{}, followUps: &duty.Work{}}
				ctx, cancel := context.WithCancel(replay.context(t.Context()))
				defer cancel()
				backgroundEnd := make(chan struct{})
				endBackground := sync.OnceFunc(func() { close(backgroundEnd) })
				defer endBackground()
				backgroundDone := make(chan struct{})
				served.goReadWorker(context.Background(), func() {
					defer close(backgroundDone)
					<-backgroundEnd
				})
				spawn := make(chan struct{})
				allowSpawn := sync.OnceFunc(func() { close(spawn) })
				defer allowSpawn()
				cleanup := make(chan struct{})
				endCleanup := sync.OnceFunc(func() { close(cleanup) })
				defer endCleanup()
				parentDone := make(chan struct{})
				served.goReadWorker(ctx, func() {
					defer close(parentDone)
					<-spawn
					served.goReadWorker(detachedFrom(ctx), func() { <-cleanup })
				})
				if !workRunning(replay.followUps) {
					t.Fatal("the replay has no worker registered when its launch returns")
				}
				joined := make(chan struct{})
				go func() {
					replay.followUps.Wait()
					close(joined)
				}()
				synctest.Wait()
				cancel()
				allowSpawn()
				synctest.Wait()
				select {
				case <-parentDone:
				default:
					t.Fatal("the cancelled parent did not hand off its cleanup")
				}
				select {
				case <-joined:
					t.Fatal("the replay joined before its cancelled worker's nested cleanup ended")
				default:
				}
				endCleanup()
				synctest.Wait()
				select {
				case <-joined:
				default:
					t.Fatal("unrelated server work held the replay after its own cleanup ended")
				}
				if tracked && !workRunning(served.readWorkers) {
					t.Fatal("the test's read-worker counter lost the unrelated server worker")
				}
				endBackground()
				synctest.Wait()
				<-backgroundDone
				if workRunning(served.readWorkers) {
					t.Fatal("the test's read-worker counter stayed busy after every worker ended")
				}
			})
		})
	}
}

type replayRollbackKey struct{}

type relatedReplayCleanup struct {
	mu           sync.Mutex
	meaning      *pgx.Conn
	started      chan context.Context
	rollingBack  chan context.Context
	allowCleanup chan struct{}
	cleaned      chan error
}

func (g *relatedReplayCleanup) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if followUps, _ := ctx.Value(replayFollowUpsKey{}).(*duty.Work); followUps != nil && strings.Contains(data.SQL, "hnsw.ef_search") {
		g.mu.Lock()
		g.meaning = conn
		g.mu.Unlock()
		g.started <- ctx
		<-ctx.Done()
	}
	if data.SQL == "rollback" {
		g.mu.Lock()
		meaning := conn == g.meaning
		if meaning {
			g.meaning = nil
		}
		g.mu.Unlock()
		if meaning {
			g.rollingBack <- ctx
			<-g.allowCleanup
			return context.WithValue(ctx, replayRollbackKey{}, true)
		}
	}
	return ctx
}

func (g *relatedReplayCleanup) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if rollingBack, _ := ctx.Value(replayRollbackKey{}).(bool); rollingBack {
		g.cleaned <- data.Err
	}
}

func TestTheStatementsHookWaitsForRelatedSearchRollback(t *testing.T) {
	t.Parallel()
	gate := &relatedReplayCleanup{
		started: make(chan context.Context, 1), rollingBack: make(chan context.Context, 1),
		allowCleanup: make(chan struct{}), cleaned: make(chan error, 1),
	}
	endCleanup := sync.OnceFunc(func() { close(gate.allowCleanup) })
	defer endCleanup()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		tracers := []pgx.QueryTracer{gate}
		if config.ConnConfig.Tracer != nil {
			tracers = append(tracers, config.ConnConfig.Tracer)
		}
		config.ConnConfig.Tracer = multitracer.New(tracers...)
	})
	clk := clocktest.New(time.Now())
	lifetime, endLifetime := context.WithCancel(t.Context())
	defer endLifetime()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, testHooks: true, clock: clk, lifetime: lifetime, embedder: &fakeEmbedder{},
	})
	createSuggestionProject(t, handler, "CAPTURE")
	createSearchIssue(t, handler, "CAPTURE", "Nightly snapshots finish late", "")
	refreshTermStats(t, database, "CAPTURE")

	backgroundEnd := make(chan struct{})
	endBackground := sync.OnceFunc(func() { close(backgroundEnd) })
	defer endBackground()
	backgroundStarted := make(chan struct{})
	backgroundDone := make(chan struct{})
	served.goReadWorker(served.lifetime, func() {
		defer close(backgroundDone)
		close(backgroundStarted)
		<-backgroundEnd
	})
	testwait.Receive(t, "the unrelated server worker to start", backgroundStarted)

	requestReturned := make(chan struct{})
	keywordAnswer := make(chan *httptest.ResponseRecorder, 1)
	served.keepReplayRouter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		keywordAnswer <- response
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
		close(requestReturned)
	}))
	request := newDispatchRequest(t, http.MethodPost, statementsHookPattern, statementsHookInput{
		Method: http.MethodGet, Path: "/api/v1/projects/CAPTURE/related?title=Nightly%20snapshots%20finish%20late",
	}, "alice").WithContext(testwait.Context(t))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	meaning := testwait.Receive(t, "the meaning transaction to reach its scan settings", gate.started)
	clk.Set(clk.Now().Add(relatedMeaningAllowance))
	rollback := testwait.Receive(t, "the cancelled meaning transaction to start rollback", gate.rollingBack)
	if !errors.Is(meaning.Err(), context.DeadlineExceeded) {
		t.Errorf("the meaning worker ended with %v, want its deadline", meaning.Err())
	}
	if rollback.Err() != nil {
		t.Errorf("rollback inherited the worker's cancellation: %v", rollback.Err())
	}
	testwait.Receive(t, "the related request to return its keyword fallback", requestReturned)
	fallback := testwait.Receive(t, "the replayed related response", keywordAnswer)
	if fallback.Code != http.StatusOK {
		t.Fatalf("the related request: status=%d body=%s", fallback.Code, fallback.Body.String())
	}
	suggestions := decodeBody[testSuggestions](t, fallback)
	if suggestions.Outcome != relatedFound || suggestions.Search != relatedKeywordsOnly {
		t.Errorf("the related request answered %+v, want its keyword match after meaning expired", suggestions)
	}
	followUps, _ := meaning.Value(replayFollowUpsKey{}).(*duty.Work)
	if followUps == nil || !workRunning(followUps) {
		t.Error("the replay stopped counting its cancelled meaning worker before rollback completed")
	}
	select {
	case response := <-answered:
		t.Fatalf("the statements hook answered before rollback completed: status=%d body=%s", response.Code, response.Body.String())
	default:
	}
	endCleanup()
	if err := testwait.Receive(t, "the meaning transaction's rollback to complete", gate.cleaned); err != nil {
		t.Fatalf("rollback of the cancelled meaning transaction: %v", err)
	}
	response := testwait.Receive(t, "the hook to answer while unrelated server work remains running", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the statements hook: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := decodeBody[statementsHookAnswer](t, response)
	if answer.Status != http.StatusOK || answer.ErrorCode != "" {
		t.Errorf("the related replay answered %d %q, want 200 with no refusal", answer.Status, answer.ErrorCode)
	}
	if !slices.Contains(answer.Statements, relatedKeywordQuery) {
		t.Errorf("the replay captured no related keyword SELECT; statements:\n%s", strings.Join(answer.Statements, "\n"))
	}
	if !slices.Contains(answer.Relations, "issues") {
		t.Errorf("the related replay reads %v, want issues; reasons=%v", answer.Relations, answer.Reasons)
	}
	rollbacks := 0
	for _, statement := range answer.Statements {
		if statement == "rollback" {
			rollbacks++
		}
	}
	if rollbacks != 2 {
		t.Errorf("the replay captured %d rollbacks, want the keyword and cancelled meaning transactions; statements:\n%s", rollbacks, strings.Join(answer.Statements, "\n"))
	}
	endBackground()
	testwait.Receive(t, "the unrelated server worker to end", backgroundDone)
}
