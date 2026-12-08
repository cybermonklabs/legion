package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestImpactUnboundedReferenceSettings(t *testing.T) {
	// Not parallel: NewDeps reads the process environment, changed through t.Setenv.
	for _, row := range []struct {
		bound, b, c string
		refused     bool
	}{
		{"unbounded", "", "", false},
		{" unbounded ", "", "", false},
		{"unbounded", "count", "", true},
		{"unbounded", "all", "", true},
		{"unbounded", "", "walk", true},
		{"unbounded", "", "all", true},
		{"Unbounded", "", "", true},
		{"none", "", "", true},
		{"0", "", "", true},
	} {
		values := map[string]string{o5bReferenceBoundVariable: row.bound, o5bChangesVariable: row.b, o5cChangesVariable: row.c}
		got, err := o5bSettingsFrom(func(name string) (string, bool) { value, ok := values[name]; return value, ok })
		if row.refused {
			if err == nil {
				t.Fatalf("accepted conflicting/invalid settings %v: %+v", values, got)
			}
		} else if err != nil || got != (o5bSettings{referenceUnbounded: true}) {
			t.Fatalf("settings %v: %+v, %v", values, got, err)
		}
	}
	if got := fmt.Sprint((o5bSettings{referenceUnbounded: true}).logAttributes()); got != "[o5b_changes none o5b_reference_bound unbounded]" {
		t.Fatalf("unbounded INFO attributes: %s", got)
	}
	if got := fmt.Sprint((o5bSettings{}).logAttributes()); got != "[o5b_changes none]" {
		t.Fatalf("unset is not an unbounded reference: %s", got)
	}
	t.Setenv(o5bReferenceBoundVariable, "unbounded")
	t.Setenv(o5bChangesVariable, "count")
	t.Setenv(o5cChangesVariable, "")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), o5bReferenceBoundVariable) {
		t.Fatalf("O5b change with unbounded reference: %v", err)
	}
	t.Setenv(o5bChangesVariable, "")
	t.Setenv(o5cChangesVariable, "all")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), o5bReferenceBoundVariable) {
		t.Fatalf("O5c change with unbounded reference: %v", err)
	}
	t.Setenv(o5cChangesVariable, "")
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	if !served.o5b.referenceUnbounded || served.o5b.referenceBound != 0 || served.o5b.changes != 0 || served.o5c != 0 {
		t.Fatalf("registered reference settings: %+v, O5c %s", served.o5b, served.o5c)
	}
	for _, changed := range []o5bSettings{
		{referenceUnbounded: true, changes: o5bAll},
		{referenceUnbounded: true, referenceBound: time.Second},
	} {
		s := &server{o5b: changed}
		if _, err := s.runImpactSearch(t.Context(), impactParameters("quillon"), SearchStatementBound, nil); err == nil {
			t.Fatalf("inconsistent unbounded runtime settings accepted: %+v", changed)
		}
	}
	s := &server{o5b: o5bSettings{referenceUnbounded: true}, o5c: o5cAll}
	if _, err := s.runImpactSearch(t.Context(), impactParameters("quillon"), SearchStatementBound, nil); err == nil {
		t.Fatal("unbounded O5c candidate accepted")
	}
}

func TestImpactUnboundedReferenceScanSettingsAreLocal(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	// A nonzero session default makes a missed timeout override observable.
	database := &store.Store{Pool: storetest.Traced(t, db.Pool, &storetest.StatementRecorder{}, map[string]string{"statement_timeout": "1h"})}
	s := directServer(Deps{Store: database})
	before, beforeCheck := showSearchScanSettings(t, database.Pool, "before reference")
	for _, scan := range [][]string{searchKeywordScan, searchMeaningScan} {
		tx, err := s.beginImpactReferenceScan(t.Context(), scan)
		if err != nil {
			t.Fatal(err)
		}
		if timeout, check := showSearchScanSettings(t, tx, "inside reference"); timeout != "0" || check != "1s" {
			t.Errorf("reference statement_timeout=%q connection check=%q, want 0 and 1s", timeout, check)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if after, check := showSearchScanSettings(t, database.Pool, "after reference"); before == "0" || after != before || check != beforeCheck {
		t.Fatalf("reference settings escaped their transaction: before=%q/%q after=%q/%q", before, beforeCheck, after, check)
	}
	if store.StatementTimeout(0) != time.Millisecond {
		t.Fatal("the store's zero-duration clamp changed")
	}
}

func TestImpactUnboundedReferenceCancellationNamesNoNumericBound(t *testing.T) {
	t.Parallel()
	ended := &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"}
	got := impactReferenceError(ended, t.Context())
	if got == nil || searchStatementEnded(got) || !strings.Contains(got.Error(), "unbounded O5 reference") || strings.Contains(got.Error(), "15") {
		t.Fatalf("operator cancellation claimed a numeric statement bound: %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := impactReferenceError(ended, ctx); got != ended {
		t.Fatalf("caller cancellation was replaced: %v", got)
	}
}

type impactReferenceContextKey struct{}

type impactReferenceReadTrace struct {
	mu        sync.Mutex
	settings  []string
	marked    []string
	deadlines []time.Time
}

func (r *impactReferenceReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(impactReferenceContextKey{}) != r {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.HasPrefix(data.SQL, "set local statement_timeout") {
		r.settings = append(r.settings, data.SQL)
	}
	if strings.HasPrefix(data.SQL, "/* seedspeed-impact:") {
		r.marked = append(r.marked, data.SQL)
		deadline, _ := ctx.Deadline()
		r.deadlines = append(r.deadlines, deadline)
	}
	return ctx
}

func (*impactReferenceReadTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestImpactUnboundedReferenceUsesTheSharedPipelineAndCallerContext(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add reference matches", []searchItemsStatement{insertSearchMessage("00000000-0000-4000-8080-000000000001", "quillon")})
	impactRefill(t, db)
	impactO5bBuild(t, db)
	tracer := &impactReferenceReadTrace{}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, tracer: tracer, impactSearch: true})
	ctx := context.WithValue(t.Context(), impactReferenceContextKey{}, tracer)
	p := impactParameters("quillon")
	want, err := served.runImpactSearch(ctx, p, SearchStatementBound, nil)
	if err != nil {
		t.Fatal(err)
	}
	original := slices.Clone(tracer.marked)
	if len(original) == 0 || len(tracer.settings) != 1 || !strings.HasPrefix(tracer.settings[0], "set local statement_timeout = 15000;") {
		t.Fatalf("bounded pipeline not observed: %+v", tracer.settings)
	}
	for _, deadline := range tracer.deadlines {
		if deadline.IsZero() {
			t.Fatal("bounded search lost its request deadline")
		}
	}
	tracer.settings, tracer.marked, tracer.deadlines = nil, nil, nil
	served.o5b = o5bSettings{referenceUnbounded: true}
	// Even an already-expiring supplied bound must not install a reference deadline.
	got, err := served.runImpactSearch(ctx, p, time.Nanosecond, nil)
	if err != nil || !slices.Equal(searchRowsOf(got), searchRowsOf(want)) || counted(got.Total) != counted(want.Total) || counted(got.Reachable) != counted(want.Reachable) || got.TotalCapped != want.TotalCapped {
		t.Fatalf("unbounded reference differs: got=%+v err=%v want=%+v", got, err, want)
	}
	if !slices.Equal(tracer.marked, original) || !slices.Equal(tracer.settings, []string{"set local statement_timeout = 0; " + strings.Join(searchKeywordScan, "; ")}) {
		t.Fatalf("reference changed O5 SQL or scan policy: %v", tracer.settings)
	}
	for _, deadline := range tracer.deadlines {
		if !deadline.IsZero() {
			t.Fatalf("reference added deadline %v", deadline)
		}
	}
	tracer.settings, tracer.marked, tracer.deadlines = nil, nil, nil
	callerEnd := time.Now().Add(time.Hour)
	caller, cancel := context.WithDeadline(ctx, callerEnd)
	defer cancel()
	if _, err := served.runImpactSearch(caller, p, SearchStatementBound, nil); err != nil {
		t.Fatal(err)
	}
	for _, deadline := range tracer.deadlines {
		if !deadline.Equal(callerEnd) {
			t.Fatalf("reference replaced caller deadline: %v, want %v", deadline, callerEnd)
		}
	}
	cancel()
	if answer, err := served.runImpactSearch(caller, p, SearchStatementBound, nil); err == nil || len(answer.Results) != 0 || answer.Total != nil {
		t.Fatalf("cancelled reference returned an answer: %+v %v", answer, err)
	}
}

func TestImpactUnboundedReferenceWaitsWhileTheTimedArmStops(t *testing.T) {
	// Not parallel: endSearchStatementsAt changes the package's timed search bound.
	reference, db, deps, served := newRegisteredTestServer(t, testServerOptions{impactSearch: true})
	issue := createInteractionIssue(t, reference, "NOBD", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
	settleHiddenRowsRig(t, db, deps, nil)
	impactO5bBuild(t, db)
	candidate, _, _ := newTestServer(t, testServerOptions{store: db, impactSearch: true})
	const path, query = "/api/v1/search/results", "q=quillmotor&keywords_only=true"
	served.o5b = o5bSettings{referenceUnbounded: true}
	const bound = 100 * time.Millisecond
	endSearchStatementsAt(t, bound)
	release := holdLock(t, db, "lock table o5_impact_postings in access exclusive mode")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := aliceSearch(ctx, path, query)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		reference.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	awaitLockWaiters(t, db, 1)
	ended := searchBeforeTheBinaryDeadline(t, candidate, aliceSearch(t.Context(), path, query))
	requireSearchTimedOut(t, ended, bound, issue.Key)
	select {
	case answer := <-answered:
		t.Fatalf("reference answered before the lock was released: %d %s", answer.Code, answer.Body.String())
	default:
	}
	release()
	answer := testwait.Receive(t, "the unbounded reference after releasing its lock", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("reference: %d %s", answer.Code, answer.Body.String())
	}
	response := decodeBody[model.SearchResponse](t, answer)
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("reference answer: %+v", response)
	}
	// Caller cancellation must still end a blocked reference without releasing the lock first.
	release = holdLock(t, db, "lock table o5_impact_postings in access exclusive mode")
	p := searchParameters{text: "quillmotor", limit: 20, who: searchItemsAuthor, viewer: model.Viewer{Sees: []string{"NOBD"}}}
	result := make(chan error, 1)
	go func() {
		_, err := served.runImpactSearch(ctx, p, SearchStatementBound, nil)
		result <- err
	}()
	awaitLockWaiters(t, db, 1)
	cancel()
	if err := testwait.Receive(t, "caller cancellation to end the blocked reference", result); err == nil {
		t.Fatal("cancelled reference succeeded")
	}
	release()
}
