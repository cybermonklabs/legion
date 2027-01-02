//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCheckReadKey struct{}

type heldCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolved    chan struct{}
	release     chan struct{}
	reading     chan struct{}
	reread      chan struct{}
	resolveOnce sync.Once
	readingOnce sync.Once
}

func (d *heldCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if resolve {
		close(d.resolved)
		if err := awaitCheckGate(d.release, d.stop); err != nil {
			return "", err
		}
		return d.API.Text(ctx, artifactID)
	}
	reading := false
	d.readingOnce.Do(func() { reading = true })
	if reading {
		close(d.reading)
		if err := awaitCheckGate(d.reread, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

func TestAResultsWriteReadsTheChecksWordsWithBothIssuesOwnerLocksFree(t *testing.T) {
	t.Parallel()
	reads := &heldCheckReads{
		stop:     t.Context().Done(),
		resolved: make(chan struct{}),
		release:  make(chan struct{}),
		reading:  make(chan struct{}),
		reread:   make(chan struct{}),
	}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, service)
		reads.API = service
		return reads
	})
	var releasing, rereading sync.Once
	release := func() { releasing.Do(func() { close(reads.release) }) }
	reread := func() { rereading.Do(func() { close(reads.reread) }) }
	defer release()
	defer reread()

	issue := apitest.CreateInteractionIssue(t, handler, "RESL", "A check reworded under the write", "A spec\n")
	verification := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- testserver.RecordResult(t, marked, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	}()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolved)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecksReworded)
	release()

	testwait.Receive(t, "the results write to read the check's words again", reads.reading)
	if holder := testserver.ReadIssueOwnerLockHolder(t, database, issue.Key); holder != nil {
		t.Fatalf("while the results write reads the check's words again, %s's owner lock is held by %s: the write holds its issues' owner locks across that read",
			issue.Key, holder)
	}
	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key,
			map[string]any{"labels_add": []string{"waited"}}, "alice")
	}()
	patch := testwait.Receive(t, "a PATCH of "+issue.Key+" while the results write's read of the check's words is held", patched)
	reread()
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH the issue beside the results write: status=%d body=%s", patch.Code, patch.Body.String())
	}

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, response)
	if result.Result.CheckVersion != 2 {
		t.Errorf("the result records the check at version %d, want 2: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	if digest := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}

func TestResultRecordedAfterAnOwnerLockWaitHasTheLaterTime(t *testing.T) {
	t.Parallel()
	reads := &heldResultStatements{
		stop: t.Context().Done(), held: make(chan struct{}), release: make(chan struct{}, core.ResolutionAttemptsForTest),
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: reads})
	otherProcess, _ := testserver.OneConnectionHandler(t, deps)
	issue := apitest.CreateInteractionIssue(t, handler, "RESL", "A result that waits to write", "A spec\n")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", ":::check{#k1 when=\"after_merge\"}\nThe gateway returns the expected response.\n:::\n")

	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.ResultPath(issue.Key), apitest.ResultFor(issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recording := apitest.StartResultRequest(handler, request)
	testwait.Receive(t, "the passing request to begin its transaction and reach the owner lock", reads.held)

	failed := testserver.RecordResult(t, otherProcess, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1}))
	if failed.Code != http.StatusCreated {
		t.Fatalf("record the failure before the waiting pass: %d %s", failed.Code, failed.Body.String())
	}
	reads.release <- struct{}{}
	passed := testwait.Receive(t, "the passing result to record after the failure", recording)
	if passed.Code != http.StatusCreated {
		t.Fatalf("record the waiting pass: %d %s", passed.Code, passed.Body.String())
	}
	failure := apitest.DecodeBody[apitest.RecordedResult](t, failed).Result
	recovery := apitest.DecodeBody[apitest.RecordedResult](t, passed).Result
	var failedAt, passedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select first.recorded_at, later.recorded_at
		from check_results first, check_results later where first.id = $1 and later.id = $2`,
		failure.ID, recovery.ID).Scan(&failedAt, &passedAt); err != nil {
		t.Fatal(err)
	}
	if !passedAt.After(failedAt) {
		t.Fatalf("the pass was inserted after the failure, but its insertion time %s does not follow %s", passedAt, failedAt)
	}
}

func TestResultAndItsRecordedEventEnterHistoryTogether(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	id := rig.Record(t, "c9", "tester", "fail", branchNewestC)

	var eventTime time.Time
	err := rig.rig.Database.Pool.QueryRow(t.Context(), `
		select created_at from events where issue_key = $1 and type = 'result.recorded' and payload->>'result_id' = $2`,
		rig.issue, id).Scan(&eventTime)
	if err != nil {
		t.Fatal(err)
	}
	_ = testserver.SettledResultsCut(t, rig.rig.Database, rig.rig.Served)
	response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
		testserver.WithAsOfValue(t, apitest.ResultsPath(rig.issue), eventTime.UTC().Format(time.RFC3339Nano)), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read results at the event's timestamp: status=%d body=%s", response.Code, response.Body.String())
	}
	results := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c9").Results
	if len(results) != 1 || results[0].ID != id || !results[0].CreatedAt.Equal(eventTime) {
		t.Fatalf("result.recorded exists at %s, but the same historical cut returns %+v, want result %s at that time", eventTime, results, id)
	}
}

func TestAPinnedResultCannotMoveToNewWordsDuringAWrite(t *testing.T) {
	t.Parallel()
	t.Run("first attempt", func(t *testing.T) { checkPinAcrossResultWrite(t, false, false) })
	t.Run("last attempt", func(t *testing.T) { checkPinAcrossResultWrite(t, true, false) })
	t.Run("index still owed", func(t *testing.T) { checkPinAcrossResultWrite(t, false, true) })
	t.Run("current pin owes the index after the last attempt", func(t *testing.T) {
		checkPinAcrossResultWrite(t, true, true)
	})
}

func TestAnEditDuringAPreviewMovesOnlyAPin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		owed bool
	}{
		{name: "a pinned check"},
		{name: "a check that the server pins while its index is owed", owed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo, blockBound = "acme/widgets", 20
			held := make(chan struct{})
			release := make(chan struct{})
			stop := t.Context().Done()
			options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				func(_, _ string) (int, string) { return http.StatusOK, "identical" }, apitest.GitHubRoute{
					Pattern: "GET /repos/" + repo + "/commits/" + apitest.HeadCommit,
					Handler: func(w http.ResponseWriter, _ *http.Request) {
						if offerCheckRead(held, struct{}{}, stop) == nil && awaitCheckGate(release, stop) == nil {
							fmt.Fprintf(w, `{"sha":%q}`, apitest.HeadCommit)
						}
					},
				})
			options.DeferBlockIndexBlocks = blockBound
			handler, database, _ := testserver.NewTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "RESP", repo, "Preview during an edit")
			owner := "/api/v1/issues/" + issue.Key
			document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks).Artifact.ID
			body, items := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil), ""
			if row.owed {
				items = "\n" + strings.Repeat("- A list item.\n", blockBound)
				apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks+items)
				if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
					t.Fatalf("the document is indexed at v%d, want its index owed", *indexed)
				}
			} else {
				body = apitest.ResultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1@v1", "pass", apitest.HeadCommit, nil)
				delete(body, "negative_control")
			}
			request := apitest.NewDispatchRequest(t, http.MethodPost, owner+"/results/dry-run", body, "alice").WithContext(t.Context())
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				done <- response
			}()

			testwait.Receive(t, "the preview to look up the commit after resolving the check", held)
			reworded := strings.Replace(siblingChecksReworded, "#k1 ", `#k1 when="after_merge" `, 1)
			apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", reworded+items)
			close(release)
			response := testwait.Receive(t, "the preview to answer", done)
			if row.owed {
				if response.Code != http.StatusOK {
					t.Errorf("preview after a reword: status=%d body=%s, want 200", response.Code, response.Body)
				}
			} else if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
				t.Errorf("preview after a reword: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
			}
			var rows int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
				t.Errorf("preview: %d result rows (%v), want none", rows, err)
			}
		})
	}
}

func TestAPinnedResultDoesNotRetryForIndexedEditsOutsideItsCheck(t *testing.T) {
	t.Parallel()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, core.ResolutionAttemptsForTest),
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: reads})
	otherProcess, _ := testserver.OneConnectionHandler(t, deps)
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Unrelated saves during a pinned result", "A spec\n")
	document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks).Artifact.ID
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.ResultPath(issue.Key), apitest.ResultFor(issue.Key, apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil)), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()

	testwait.Receive(t, "the first result write to reach its owner lock", reads.held)
	apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks+"\nAn unrelated edit.\n")
	apitest.RequireIndexedAt(t, database, document, 2)
	reads.release <- struct{}{}
	var response *httptest.ResponseRecorder
	select {
	case response = <-done:
	case <-reads.held:
		apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks+"\nA second unrelated edit.\n")
		apitest.RequireIndexedAt(t, database, document, 3)
		reads.release <- struct{}{}
		response = testwait.Receive(t, "the result after a second unrelated edit", done)
	case <-testwait.Context(t).Done():
		t.Fatal("the write neither answered nor tried again")
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("write after edits outside the check: status=%d body=%s, want 201", response.Code, response.Body)
	}
	if got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.CheckVersion; got != 1 {
		t.Errorf("write after edits outside the check: check_version=%d, want the unchanged stamp v1", got)
	}
}

func TestAPinnedResultWaitsAtMostOnceAcrossItsWriteAttempts(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, core.ResolutionAttemptsForTest),
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Clock: clock, Tracer: reads, DeferBlockIndexBlocks: blockBound})
	otherProcess, _ := testserver.OneConnectionHandler(t, deps)
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Two edits need their index", "A spec\n")
	document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", large)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v2"
	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.ResultPath(issue.Key), apitest.ResultFor(issue.Key, apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil)), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := apitest.StartResultRequest(handler, request)
	retryAt := clock.awaitWait(t, done)
	testserver.ReconcileBlockIndexPass(t, deps)
	apitest.RequireIndexedAt(t, database, document, 2)
	clock.Set(retryAt)
	testwait.Receive(t, "the write to reach its owner lock after the wait", reads.held)

	apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	apitest.RequireIndexedAt(t, database, document, 3)
	apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", large)
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	reads.release <- struct{}{}

	select {
	case response := <-done:
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" {
			t.Errorf("write after using its index wait: status=%d body=%s, want 409 BLOCK_INDEX_OWED", response.Code, response.Body)
		}
	case delay := <-clock.waits:
		t.Fatalf("the same result request waited a second time (%s)", delay)
	case <-reads.held:
		t.Fatal("the write reached its owner lock again while its index was still owed")
	case <-testwait.Context(t).Done():
		t.Fatal("the write did not answer after exhausting its index wait")
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("a write that used its wait left %d rows (%v), want none", rows, err)
	}
}

func TestAnUnpinnedResultOfAnOwedIndexIsContendedOnceItsCheckIsReworded(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, core.ResolutionAttemptsForTest),
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: reads, DeferBlockIndexBlocks: blockBound})
	otherProcess, _ := testserver.OneConnectionHandler(t, deps)
	issue := apitest.CreateInteractionIssue(t, handler, "RESL", "A check reworded while its index is owed", "A spec\n")
	items := "\n" + strings.Repeat("- A list item.\n", blockBound)
	document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks).Artifact.ID
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks+items)
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("the document is indexed at v%d, want its index owed", *indexed)
	}

	recorded := apitest.StartResultRequest(handler, apitest.NewDispatchRequest(t, http.MethodPost, apitest.ResultPath(issue.Key),
		apitest.ResultFor(issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true)))
	testwait.Receive(t, "the write to reach its owner lock", reads.held)
	apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecksReworded+items)
	reads.release <- struct{}{}
	response := testwait.Receive(t, "the write to answer", recorded)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != apicode.CheckContended.V1Name() ||
		response.Header().Get("Retry-After") != "1" {
		t.Errorf("write after a reword: status=%d, Retry-After=%q, body=%s; want 409 CHECK_CONTENDED after a second",
			response.Code, response.Header().Get("Retry-After"), response.Body)
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Errorf("the refused write left %d results, want none", len(results))
	}
}

func checkPinAcrossResultWrite(t *testing.T, restoreBeforeRetry, deferIndex bool) {
	t.Helper()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, core.ResolutionAttemptsForTest),
	}
	const blockBound = 20
	options := testserver.TestServerOptions{Settle: time.Hour, Tracer: reads, DeferBlockIndexBlocks: blockBound}
	var clock *resultRetryClock
	if restoreBeforeRetry && deferIndex {
		clock = newResultRetryClock()
		options.Clock = clock
	}
	handler, database, deps := testserver.NewTestServer(t, options)
	otherProcess, _ := testserver.OneConnectionHandler(t, deps)
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Pinned result during an edit", "A spec\n")
	document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks).Artifact.ID
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	body := apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil)
	reworded := siblingChecksReworded
	large := "\n" + strings.Repeat("- A list item.\n", blockBound)
	if deferIndex && !restoreBeforeRetry {
		reworded += large
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.ResultPath(issue.Key), apitest.ResultFor(issue.Key, body), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recorded := apitest.StartResultRequest(handler, request)

	testwait.Receive(t, "the result request to resolve the pin before the edit", reads.held)
	apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", reworded)
	if deferIndex && !restoreBeforeRetry && apitest.BlockIndexVersion(t, database, document) != nil {
		t.Fatal("the edited version should still owe its block index")
	}
	if restoreBeforeRetry {
		apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	}
	reads.release <- struct{}{}
	wantStatus, wantCode := http.StatusBadRequest, "UNKNOWN_CHECK"
	if restoreBeforeRetry {
		testwait.Receive(t, "the retry to resolve the restored words", reads.held)
		apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecksReworded)
		if deferIndex {
			apitest.UploadDocument(t, otherProcess, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks+large)
			wantStatus, wantCode = http.StatusConflict, "BLOCK_INDEX_OWED"
		}
		reads.release <- struct{}{}
	}
	if clock != nil {
		clock.Set(clock.awaitWait(t, recorded))
	}
	var response *httptest.ResponseRecorder
	select {
	case response = <-recorded:
	case <-reads.held:
		t.Fatal("the stale pinned write tried to take the owner lock again instead of refusing")
	case <-testwait.Context(t).Done():
		t.Fatal("the pinned result write did not answer")
	}
	results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results
	if code, _ := testserver.RefusalOf(t, response); response.Code != wantStatus || code != wantCode || len(results) != 0 {
		t.Fatalf("write during an edit: status=%d body=%s, stored %d results, want %d %s and no rows",
			response.Code, response.Body, len(results), wantStatus, wantCode)
	}
}

type heldResultStatements struct {
	stop    <-chan struct{}
	held    chan struct{}
	release chan struct{}
}

func (h *heldResultStatements) Hold(ctx context.Context) {
	if ctx.Value(heldCheckReadKey{}) != nil && offerCheckRead(h.held, struct{}{}, h.stop) == nil {
		_ = awaitCheckGate(h.release, h.stop)
	}
}

func (*heldResultStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*heldResultStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *heldResultStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == store.OwnerLockTryStatement {
			h.Hold(ctx)
			break
		}
	}
	return ctx
}

func (*heldResultStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*heldResultStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type contendedCheckReads struct {
	docs.API
	artifactID string
	stop       <-chan struct{}
	held       chan int
	let        chan struct{}
	reads      int
}

func (d *contendedCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	d.reads++
	if d.reads <= core.ResolutionAttemptsForTest {
		if err := offerCheckRead(d.held, d.reads, d.stop); err != nil {
			return "", err
		}
		if err := awaitCheckGate(d.let, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

func TestAResultsWriteRefusesACheckRewordedAtEveryAttempt(t *testing.T) {
	t.Parallel()
	reads := &contendedCheckReads{stop: t.Context().Done(), held: make(chan int), let: make(chan struct{}, core.ResolutionAttemptsForTest)}
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := apitest.CreateInteractionIssue(t, handler, "RESC", "A check reworded at every attempt", "A spec\n")
	verification := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- testserver.RecordResult(t, marked, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	}()

	for _, words := range []string{siblingChecksReworded, siblingChecksRewordedAgain} {
		testwait.Receive(t, "the route to reach its next read of the check's words", reads.held)
		apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", words)
		reads.let <- struct{}{}
	}

	response := testwait.Receive(t, "the contended results write to answer", recorded)
	code, text := testserver.RefusalOf(t, response)
	if response.Code != http.StatusConflict || code != "CHECK_CONTENDED" {
		t.Fatalf("a check reworded at each attempt: status=%d body=%s, want 409 CHECK_CONTENDED",
			response.Code, response.Body.String())
	}
	if !strings.Contains(text, "k1") {
		t.Errorf("the refusal = %q, want the check nothing was recorded against", text)
	}
	if got := response.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1: the caller waits only for the version that moved the check to land", got)
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Errorf("k1 carries %d results, want none: the refusal recorded nothing", len(results))
	}
}

func TestResultRecordedDuringAVerificationDraftUsesTheApprovedCheck(t *testing.T) {
	t.Parallel()
	const (
		check      = "receipt"
		repo       = "acme/widgets"
		firstWords = "The command exits successfully."
		draftWords = "The command exits successfully and prints a receipt."
	)
	handler, database := testserver.ResultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESW", repo, "Record a result during a draft")
	apitest.PublishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
	document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md",
		apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, firstWords)).Artifact.ID
	apitest.ApproveVersion(t, handler, document, "alice", 1)
	apitest.WriteHead(t, database, repo, 7, apitest.HeadCommit, "open", issue.Key)

	approved := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), check)
	if approved.Version != 1 || approved.SHA256 == "" {
		t.Fatalf("check before the edit is at %d with digest %q, want its indexed first version", approved.Version, approved.SHA256)
	}
	apitest.ReviseDocument(t, handler, document, firstWords, draftWords, 2)
	if reviews := apitest.ListReviews(t, handler, document); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("reviews after the edit = %+v, want only the approval of v1", reviews)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			body := apitest.ResultBody(check, "pass", apitest.HeadCommit, nil)
			delete(body, "role")
			path := "/api/" + version + "/issues/" + issue.Key + "/results"
			response := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
			}
			written := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
			kept := apitest.ResultRead(t, apitest.ReadResults(t, handler, issue.Key), check, written.ID)
			if written.CheckVersion != 1 || written.CheckSHA256 != approved.SHA256 ||
				kept.CheckVersion != 1 || kept.CheckSHA256 != approved.SHA256 {
				t.Errorf("POST %s returned check version %d, digest %q, and stored version %d, digest %q; want approved v1, digest %q",
					path, written.CheckVersion, written.CheckSHA256, kept.CheckVersion, kept.CheckSHA256, approved.SHA256)
			}
		})
	}

	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + check
	body := apitest.ResultBody(ref+"@v2", "pass", apitest.HeadCommit, nil)
	draft := testserver.RecordResult(t, handler, issue.Key, body)
	if code, _ := testserver.RefusalOf(t, draft); draft.Code != http.StatusBadRequest || code != apicode.UnknownCheck.V1Name() {
		t.Fatalf("pin to reworded draft: status=%d body=%s, want 400 UNKNOWN_CHECK", draft.Code, draft.Body.String())
	}
	pinned := testserver.RecordStored(t, handler, issue.Key, ref+"@v1", apitest.HeadCommit)
	if pinned.CheckVersion != 1 || pinned.CheckSHA256 != approved.SHA256 {
		t.Errorf("pin to approved version recorded v%d with digest %q, want v1 with digest %q",
			pinned.CheckVersion, pinned.CheckSHA256, approved.SHA256)
	}
}

func TestResultForDraftOnlyCheckIsRecordedBeforeApproval(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project = "RESDA"
	issue := apitest.CreateInteractionIssue(t, handler, project, "Record against a draft-only check", "A spec\n")
	apitest.PublishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := apitest.IssueOwner(issue.Key)
	approved := apitest.CheckStatesBlock("approved", apitest.CiCheckOrdinary, "The command runs.")
	document := apitest.UploadDocument(t, handler, owner, "verification.md", approved).Artifact.ID
	apitest.ApproveVersion(t, handler, document, "alice", 1)
	apitest.UploadDocument(t, handler, owner, "verification.md", approved+"\n"+
		apitest.CheckStatesBlock("draft-only", apitest.CiCheckOrdinary, "The command prints a receipt."))

	recorded := testserver.RecordStored(t, handler, issue.Key, "draft-only", apitest.HeadCommit)
	if recorded.CheckVersion != 2 {
		t.Fatalf("draft-only check recorded at version %d, want 2", recorded.CheckVersion)
	}
	if read := apitest.ReadResults(t, handler, issue.Key); len(read.Checks) != 1 || read.Checks[0].BlockID != "approved" {
		t.Fatalf("checks before approval = %+v, want only the approved check", read.Checks)
	}
	apitest.ApproveVersion(t, handler, document, "alice", 2)
	apitest.ResultRead(t, apitest.ReadResults(t, handler, issue.Key), "draft-only", recorded.ID)
}

func TestResultWriteRetriesAfterTheEffectiveApprovalChanges(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve the draft", "withdraw the only approval"} {
		t.Run(action, func(t *testing.T) {
			const repo = "acme/widgets"
			checked := make(chan struct{}, 1)
			proceed := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(proceed) })
			defer unblock()
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				apitest.GitHubRoute{Pattern: "GET /repos/acme/widgets/commits/{sha}", Handler: func(w http.ResponseWriter, r *http.Request) {
					if offerCheckRead(checked, struct{}{}, t.Context().Done()) == nil &&
						awaitCheckGate(proceed, t.Context().Done()) == nil {
						fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
					}
				}})
			issue := testserver.IssueInRepository(t, handler, "RESRA", repo, action)
			apitest.PublishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
			document := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md",
				apitest.CheckStatesBlock("receipt", apitest.CiCheckOrdinary+` subject="code"`, "The command runs.")).Artifact.ID
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			draft := func() {
				apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md",
					apitest.CheckStatesBlock("receipt", apitest.CiCheckOrdinary+` subject="graph"`, "The command prints a receipt."))
			}
			if action == "approve the draft" {
				draft()
			}
			recorded := make(chan *httptest.ResponseRecorder, 1)
			body := apitest.ResultBody("receipt", "pass", apitest.HeadCommit, nil)
			delete(body, "role")
			go func() {
				recorded <- apitest.DispatchRequest(t, handler, http.MethodPost, apitest.ResultPath(issue.Key), apitest.ResultFor(issue.Key, body), "alice")
			}()
			testwait.Receive(t, "the resolved result write to check the commit before locking the issue", checked)
			switch action {
			case "approve the draft":
				apitest.ApproveVersion(t, handler, document, "alice", 2)
			case "withdraw the only approval":
				response := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(document, "1"),
					map[string]any{"state": "changes_requested", "reason": "Check the printed receipt."}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("withdraw approval of v1: status=%d body=%s", response.Code, response.Body.String())
				}
				draft()
			}
			unblock()
			response := testwait.Receive(t, "the result write to retry and answer", recorded)
			if response.Code != http.StatusCreated {
				t.Fatalf("record after %s: status=%d body=%s, want 201", action, response.Code, response.Body.String())
			}
			got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
			current := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "receipt")
			var subject string
			if err := database.Pool.QueryRow(t.Context(), `select check_subject from check_results where id = $1`, got.ID).Scan(&subject); err != nil {
				t.Fatalf("read the subject of result %s: %v", got.ID, err)
			}
			if got.CheckVersion != 2 || got.CheckSHA256 != current.SHA256 || subject != "graph" {
				t.Errorf("result after %s has version %d, digest %s and subject %q, want v2's digest %s and subject graph",
					action, got.CheckVersion, got.CheckSHA256, subject, current.SHA256)
			}
		})
	}
}

func TestResultsAndSettlementUseApprovedVerificationSkippedByTheBlockIndex(t *testing.T) {
	t.Parallel()
	const (
		bound = 20
		check = "receipt"
		words = "The command exits successfully."
	)
	rig := testserver.NewCheckStatesRigOf(t, "", apitest.CheckStatesRigOptions{DeferBlockIndexBlocks: bound}, apitest.SettlerServerOptions{}, nil)
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	owner := apitest.IssueOwner(rig.Issue)
	padding := "\n" + strings.Repeat("- item\n", bound)
	first := apitest.UploadDocument(t, rig.Handler, owner, "verification.md", apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, words)+padding)
	rig.Verification = first.Artifact.ID
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	draft := apitest.UploadDocument(t, rig.Handler, owner, "verification.md",
		apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` branches="legion/receipt"`, words)+"\n"+
			apitest.CheckStatesBlock("draft-only", apitest.CiCheckOrdinary, "The receipt identifies the command.")+padding)
	if draft.Version.Number != 2 {
		t.Fatalf("the draft is version %d, want 2", draft.Version.Number)
	}
	if indexed := apitest.BlockIndexVersion(t, rig.Database, rig.Verification); indexed != nil {
		t.Fatalf("the draft write indexed the document at version %d, want reconciliation to index it", *indexed)
	}
	testserver.ReconcileBlockIndexPass(t, (*api.ServerDepsForTest(rig.Served)))
	apitest.RequireIndexedAt(t, rig.Database, rig.Verification, 2)
	var approvedIndexed bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, rig.Verification).Scan(&approvedIndexed); err != nil || approvedIndexed {
		t.Fatalf("the approved version was indexed = %t (%v), want only the draft indexed", approvedIndexed, err)
	}
	writeSettlerBranchHead(t, rig, apitest.CiJobRepository, 70, "legion/receipt", "", apitest.EachHeadH1, apitest.FormerSecond(0))

	t.Run("read", func(t *testing.T) {
		read := apitest.ReadResults(t, rig.Handler, rig.Issue)
		if len(read.Checks) != 1 {
			t.Fatalf("results include %d checks, want only the approved check %s", len(read.Checks), check)
		}
		got := apitest.CheckOf(t, read, check)
		if got.Text != words || got.When != docs.CheckWhenBeforeMerge || got.Version != 1 || got.SHA256 == "" {
			t.Errorf("result read = %+v, want the approved words, phase, version and digest", got)
		}
	})
	t.Run("settle", func(t *testing.T) {
		events := settleBy(t, rig, rig.Settler)
		apitest.WantEvents(t, "the approved before-merge check", events, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		if version := events[0].Payload.CheckVersion; version == nil || *version != 1 {
			t.Errorf("settlement published %+v, want version 1", events[0].Payload)
		}
	})
	var fallbackDigest string
	t.Run("record", func(t *testing.T) {
		written := testserver.RecordStored(t, rig.Handler, rig.Issue, check, apitest.EachHeadH1)
		if written.CheckVersion != 1 || written.CheckSHA256 == "" {
			t.Fatalf("recorded result = %+v, want the approved check's version and digest", written)
		}
		fallbackDigest = written.CheckSHA256
		events := settleBy(t, rig, rig.Settler)
		apitest.WantEvents(t, "the result of the approved check", events, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	})
	t.Run("branch-only approval keeps the pass", func(t *testing.T) {
		apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
		current := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check)
		if current.Version != 2 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			*current.Results[0].CheckWordsMoved {
			t.Errorf("v2 check = %+v, want the stored v1 pass with unchanged words", current)
		}
		events := testserver.SettleOwed(t, rig)
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != "yes" {
			t.Errorf("branch-only edit left state %+v (found %t), want yes; events %v", row, held, apitest.EventLines(events))
		}
	})
	t.Run("a different digest cannot borrow the stored words", func(t *testing.T) {
		rig.Exec(t, `update check_results set check_sha256 = repeat('a', 64) where check_artifact_id = $1`, rig.Verification)
		defer func() {
			rig.Exec(t, `update check_results set check_sha256 = $2 where check_artifact_id = $1`, rig.Verification, fallbackDigest)
		}()
		current := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check)
		if len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil || !*current.Results[0].CheckWordsMoved {
			t.Errorf("check = %+v, want a mismatched digest to count as changed words", current)
		}
	})
	t.Run("reworded approval invalidates the pass", func(t *testing.T) {
		apitest.UploadDocument(t, rig.Handler, owner, "verification.md",
			apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` branches="legion/receipt"`, "The command prints a receipt."))
		apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 3)
		current := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check)
		if current.Version != 3 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			!*current.Results[0].CheckWordsMoved {
			t.Fatalf("v3 check = %+v, want the stored v1 pass with changed words", current)
		}
		testserver.SettleOwed(t, rig)
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != "no" || row.Reason != "no_result" {
			t.Errorf("wording edit left state %+v (found %t), want no/no_result", row, held)
		}
	})
}

type restoredCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolving   chan struct{}
	moved       chan struct{}
	read        chan struct{}
	restored    chan struct{}
	resolveOnce sync.Once
}

func (d *restoredCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if !resolve {
		return d.API.Text(ctx, artifactID)
	}
	close(d.resolving)
	if err := awaitCheckGate(d.moved, d.stop); err != nil {
		return "", err
	}
	markdown, err := d.API.Text(ctx, artifactID)
	close(d.read)
	if gate := awaitCheckGate(d.restored, d.stop); gate != nil {
		return "", gate
	}
	return markdown, err
}

func awaitCheckGate(gate, stop <-chan struct{}) error {
	select {
	case <-gate:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it let the held read of the check's words go")
	}
}

func offerCheckRead[T any](to chan<- T, value T, stop <-chan struct{}) error {
	select {
	case to <- value:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it took the handshake of the held read of the check's words")
	}
}

func TestAResultsWriteReadsTheCheckAgainWhenALaterVersionRestoredItsDigest(t *testing.T) {
	t.Parallel()
	reads := &restoredCheckReads{
		stop:      t.Context().Done(),
		resolving: make(chan struct{}),
		moved:     make(chan struct{}),
		read:      make(chan struct{}),
		restored:  make(chan struct{}),
	}
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := apitest.CreateInteractionIssue(t, handler, "RESA", "A check reworded and restored", "A spec\n")
	verification := apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- testserver.RecordResult(t, marked, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	}()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolving)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecksReworded)
	close(reads.moved)

	testwait.Receive(t, "the route to read the reworded check's words", reads.read)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", siblingChecks)
	close(reads.restored)

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, response)
	if result.Result.CheckVersion != 3 {
		t.Errorf("the result records the check at version %d, want 3: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	if digest := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}
