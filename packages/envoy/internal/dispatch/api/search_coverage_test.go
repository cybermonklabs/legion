package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fillCoverageCounts fills the coverage counts as the counts loop's first run does
// (embedqueue.FillCoverage), which no test server runs of its own: until a fill ends, the route
// answers 503 SEARCH_COVERAGE_NOT_FILLED. A test runs it once after its seed, and the triggers of
// every write after it keep the counts.
func fillCoverageCounts(t testing.TB, database *store.Store) {
	t.Helper()
	if err := embedqueue.FillCoverage(context.Background(), database); err != nil {
		t.Fatalf("fill the search coverage counts: %v", err)
	}
}

// searchCoverageResponse reads GET /api/v1/search/coverage as alice and holds its body to
// model.SearchCoverage's own encoding, byte for byte: every field present, null where the model
// says null.
func searchCoverageResponse(t *testing.T, handler http.Handler) model.SearchCoverage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/coverage", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search coverage: status=%d body=%s", response.Code, response.Body.String())
	}
	report := decodeBody[model.SearchCoverage](t, response)
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("encode search coverage: %v", err)
	}
	if body := bytes.TrimSuffix(response.Body.Bytes(), []byte("\n")); !bytes.Equal(body, encoded) {
		t.Fatalf("search coverage body is not model.SearchCoverage's encoding:\nbody  %s\nmodel %s", body, encoded)
	}
	return report
}

// coverageKinds names each kind's counts in a report, for a check that runs over every kind.
func coverageKinds(report model.SearchCoverage) map[string]model.SearchCoverageCounts {
	return map[string]model.SearchCoverageCounts{
		"issue":          report.Kinds.Issue,
		"document_block": report.Kinds.DocumentBlock,
		"comment_block":  report.Kinds.CommentBlock,
		"message_block":  report.Kinds.MessageBlock,
		"ask_part":       report.Kinds.AskPart,
	}
}

// requireEveryKindCovered checks that every kind holds an item of what seedCoverageCorpus wrote -
// the issue, and the windows of its spec's blocks, of the comments', of the moved post's and of
// the ask's parts - and that the total is the kinds' sum. A kind's items are counted rather than
// named: the spec's long paragraph is cut into pieces, so the number of windows is the
// windowing's to decide, not this test's. It returns that total.
func requireEveryKindCovered(t *testing.T, report model.SearchCoverage) int64 {
	t.Helper()
	var total int64
	for kind, counts := range coverageKinds(report) {
		if counts.Items < 1 {
			t.Fatalf("%s items = %d, want at least one: %+v", kind, counts.Items, report)
		}
		total += counts.Items
	}
	if report.Total.Items != total {
		t.Fatalf("total items = %d, want the kinds' %d: %+v", report.Total.Items, total, report)
	}
	return total
}

// seedCoverageCorpus is seedSearchCorpus, whose message this build writes as a comment, with a
// moved post beside it as the base writes one (baseIssueMessage), which corpus.messageID names:
// only a moved post holds message_block windows, each beside its comment twin's comment_block
// window, which the mirror keeps equal to it.
func seedCoverageCorpus(t *testing.T, handler http.Handler, database *store.Store) searchCorpus {
	t.Helper()
	corpus := seedSearchCorpus(t, handler)
	corpus.messageID = baseIssueMessage(t, database, corpus.issueKey, "alice", "Compass calibration logged.")
	return corpus
}

func requireCoverageIdentity(t *testing.T, report model.SearchCoverage, identity, place, name string) {
	t.Helper()
	if report.Identity == nil || *report.Identity != identity || report.Place == nil || *report.Place != place || report.Model == nil || *report.Model != name {
		t.Fatalf("identity, place, model = %v, %v, %v, want %q, %q, %q", deref(report.Identity), deref(report.Place), deref(report.Model), identity, place, name)
	}
}

// An item with no embeddings row at all - an issue restored with its trigger off - is counted
// lacking and aged from when it was written, and so is every window waiting for its first
// vector.
func TestSearchCoverageCountsItemsWithNoRowAsLacking(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	seedCoverageCorpus(t, handler, database)
	// The corpus's writes record their blocks and leave the windows to the block-index tick,
	// which the coverage report counts (INFRA-988).
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)
	if _, err := database.Pool.Exec(context.Background(), "delete from embeddings where kind = 'issue'"); err != nil {
		t.Fatalf("delete the issue's row: %v", err)
	}

	report := searchCoverageResponse(t, handler)
	requireCoverageIdentity(t, report, embed.BedrockModel, "bedrock", embed.BedrockModel)
	items := requireEveryKindCovered(t, report)
	for kind, counts := range coverageKinds(report) {
		if counts.Current != 0 || counts.Failed != 0 || counts.Lacking != counts.Items {
			t.Errorf("%s = %+v, want current 0, failed 0, lacking = items", kind, counts)
		}
		if counts.OldestLackingSeconds == nil || *counts.OldestLackingSeconds < 0 {
			t.Errorf("%s oldest_lacking_seconds = %v, want an age from when the item was written", kind, counts.OldestLackingSeconds)
		}
	}
	if report.Total.Current != 0 || report.Total.Lacking != items || report.Total.OldestLackingSeconds == nil {
		t.Errorf("total = %+v, want current 0, lacking %d and an oldest age", report.Total, items)
	}
}

// Once the queue drains, every item is current and nothing lacks, so no kind has an oldest
// lacking age. A dead row is then counted failed, not lacking; a row embedded at an older text, or
// by another identity, is lacking. The moved post's window at an older text lacks on both sides,
// since the mirror carries its embedded hash to its comment twin.
func TestSearchCoverageCountsCurrentFailedAndLackingRows(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	corpus := seedCoverageCorpus(t, handler, database)
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)
	processAllPending(t, database, embedder)

	drained := searchCoverageResponse(t, handler)
	requireCoverageIdentity(t, drained, embed.BedrockModel, "bedrock", embed.BedrockModel)
	items := requireEveryKindCovered(t, drained)
	for kind, counts := range coverageKinds(drained) {
		if counts.Current != counts.Items || counts.Lacking != 0 || counts.Failed != 0 || counts.OldestLackingSeconds != nil {
			t.Errorf("%s = %+v, want every item current, nothing lacking or failed and no oldest age", kind, counts)
		}
	}
	if drained.Total.Current != items || drained.Total.Lacking != 0 || drained.Total.OldestLackingSeconds != nil {
		t.Errorf("total = %+v, want current %d, lacking 0 and no oldest age", drained.Total, items)
	}

	ctx := context.Background()
	// Each window of the item, which a short comment, moved post or ask has exactly one of.
	for _, statement := range []struct {
		why, sql, owner string
	}{
		{"dead-letter the comment's window", "update embeddings set dead = true, embedding = null, model = null, embedded_hash = null where kind = 'comment_block' and split_part(id, '#', 1) = $1", "comment/" + corpus.commentID},
		{"leave the moved post's window at an older text", "update embeddings set embedded_hash = 'an older text' where kind = 'message_block' and split_part(id, '#', 1) = $1", "message/" + corpus.messageID},
		{"give the ask's parts another identity's vector", "update embeddings set model = 'azure:other.example/embed-v-4-0' where kind = 'ask_part' and split_part(id, '#', 1) = $1", "ask/" + corpus.askID},
	} {
		if tag, err := database.Pool.Exec(ctx, statement.sql, statement.owner); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v (rows %d)", statement.why, err, tag.RowsAffected())
		}
	}

	report := searchCoverageResponse(t, handler)
	if counts := report.Kinds.CommentBlock; counts.Failed != 1 || counts.Lacking != 1 || counts.Current != drained.Kinds.CommentBlock.Items-2 || counts.OldestLackingSeconds == nil {
		t.Errorf("comment_block = %+v, want the dead row failed, the moved post's twin lacking with an oldest age and the corpus message's comment current", counts)
	}
	for kind, counts := range map[string]model.SearchCoverageCounts{"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart} {
		if counts.Lacking != 1 || counts.Current != 0 || counts.Failed != 0 || counts.OldestLackingSeconds == nil {
			t.Errorf("%s = %+v, want lacking 1 with an oldest age", kind, counts)
		}
	}
	if report.Total.Current != items-4 || report.Total.Failed != 1 || report.Total.Lacking != 3 || report.Total.OldestLackingSeconds == nil {
		t.Errorf("total = %+v, want current %d, failed 1, lacking 3 and an oldest age", report.Total, items-4)
	}
}

// With no embedder configured the report names no identity, place or model, and nothing is
// current: the rows the issue's trigger and the block-index tick's window arm wrote are never
// embedded.
func TestSearchCoverageWithNoEmbedderNamesNoIdentity(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedCoverageCorpus(t, handler, database)
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/coverage", nil, "alice")
	if !bytes.HasPrefix(response.Body.Bytes(), []byte(`{"identity":null,"place":null,"model":null,`)) {
		t.Fatalf("coverage with no embedder: status=%d body=%s, want identity, place and model null", response.Code, response.Body.String())
	}
	report := searchCoverageResponse(t, handler)
	items := requireEveryKindCovered(t, report)
	if report.Total.Current != 0 || report.Total.Lacking != items || report.Total.Failed != 0 || report.Total.OldestLackingSeconds == nil {
		t.Errorf("total = %+v, want current 0, lacking %d, failed 0 and an oldest age", report.Total, items)
	}
}

// Coverage admits an agent bearer token and a browser session cookie when each can read every
// project, and refuses a request with no credential.
func TestSearchCoverageAuthentication(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	fillCoverageCounts(t, database)

	if agent := agentRequest(t, handler, http.MethodGet, "/api/v1/search/coverage", nil, "agent-token"); agent.Code != http.StatusOK {
		t.Fatalf("agent coverage: status=%d body=%s", agent.Code, agent.Body.String())
	}

	cookieDatabase := storetest.Open(t)
	fillCoverageCounts(t, cookieDatabase)
	_, _, _, cookieRequest, _ := newCookieServerOn(t, cookieDatabase, 0)
	if cookie := cookieRequest(http.MethodGet, "/api/v1/search/coverage", nil); cookie.Code != http.StatusOK {
		t.Fatalf("cookie coverage: status=%d body=%s", cookie.Code, cookie.Body.String())
	}

	anonymous := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/coverage", nil, "")
	search := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=astrolabe", nil, "")
	if anonymous.Code != http.StatusUnauthorized || anonymous.Code != search.Code || anonymous.Body.String() != search.Body.String() {
		t.Fatalf("anonymous coverage: status=%d body=%s, want what anonymous search answers: status=%d body=%s",
			anonymous.Code, anonymous.Body.String(), search.Code, search.Body.String())
	}

	wrongBearerRequest := httptest.NewRequest(http.MethodGet, "/api/v1/search/coverage", nil)
	wrongBearerRequest.Header.Set("Authorization", "Bearer wrong-token")
	wrongBearer := httptest.NewRecorder()
	handler.ServeHTTP(wrongBearer, wrongBearerRequest)
	if wrongBearer.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer coverage: status=%d body=%s", wrongBearer.Code, wrongBearer.Body.String())
	}
}

// The route answers a coverage read Postgres ended at its bound 503 SEARCH_COVERAGE_TIMEOUT,
// naming that bound, and frees what it held: the pool's connection is back and the statement no
// longer runs in the database. The counts are filled first, so the route reads them; the bound is
// shortened to 100 ms (embedqueue.ShortenCoverageBoundForTest), and search_coverage_counts, the
// base rows the read sums, is locked in another connection, so the read waits however fast it
// would run, and the bound is what ends it: the answer's code, which the route gives a statement
// Postgres ended at its statement_timeout alone, says so.
//
// The pool's trace (backendStatements) shows that the bound the message names is the bound the
// statement ran under: on the connection that ran the coverage statement, the transaction it ran
// in set store.StatementTimeoutSetting of that bound after its begin and before the statement. A
// setting sent on another connection, in a transaction that ended before the statement, or after
// the statement does not bound it, and unboundedBecause reads the trace as the search statement
// tests do.
//
// The freed state is read from pg_stat_activity: the backends of this test's database that
// another backend blocks (pg_blocking_pids), but for the reader's own. The lock's holder, idle in
// its transaction, blocks and is not blocked, and nothing but a reader of search_coverage_counts
// waits on it, so the count is 0 once the bound has ended the coverage read. The control that a
// count of 0 means the statement ended, and not that the read cannot see it, is a statement of the
// test's own: it reads search_coverage_counts behind the same lock, on no bound at all, and the
// read must count it as blocked before the test cancels it. The control has no clock of its own,
// so no wait for it races the product's bound.
//
//nolint:paralleltest // it shortens embedqueue's coverage statement timeout for the whole process (embedqueue.ShortenCoverageBoundForTest).
func TestSearchCoverageRefusesAtItsBound(t *testing.T) {
	statements := &backendStatements{}
	// No outbox beside the server: the last check compares the pool's acquired connections with
	// the count read before the request, and an outbox on the same pool takes and gives back
	// connections of its own (its hold's renewal every second, its scans), so the count read
	// before could hold one of the outbox's, and the check would wait for the outbox to hold the
	// same number again.
	handler, database, _ := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}, tracer: statements})
	ctx := context.Background()
	fillCoverageCounts(t, database)
	// A one-time bound, not a periodic pass, so a rule against a shortened interval does not
	// reach it. The lock the test holds ends the statement only through the bound, however fast the
	// machine runs, so no verdict depends on the bound's length.
	const bound = 100 * time.Millisecond
	testcleanup.Add(t, embedqueue.ShortenCoverageBoundForTest(bound))
	holdLock(t, database, "lock table search_coverage_counts in access exclusive mode")
	blocked := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where pid <> pg_backend_pid() and cardinality(pg_blocking_pids(pid)) > 0
			  and datname = current_database()`).Scan(&count); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		return count
	}
	if count := blocked(); count != 0 {
		t.Fatalf("%d backends of the test's database wait on a lock before the request, want none", count)
	}
	// The pool's acquired connections before the control: the cancelled control's connection is
	// released, or destroyed, after its Exec returns, so a count read after the control can still
	// hold it and would wait for a connection that never comes back.
	acquired := database.Pool.Stat().AcquiredConns()

	// The control: the read counts a statement of the test's own blocked behind the lock, and
	// counts none once that statement is cancelled.
	control, cancelControl := context.WithCancel(ctx)
	controlEnded := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(control, `select count(*) from search_coverage_counts`)
		controlEnded <- err
	}()
	testwait.Until(t, "pg_stat_activity to show the control's own read of search_coverage_counts blocked by the lock (the backends blocked)", func() (int, bool) {
		count := blocked()
		return count, count == 1
	})
	cancelControl()
	if err := testwait.Receive(t, "the cancelled control statement to end", controlEnded); err == nil {
		t.Fatal("control: the read of search_coverage_counts behind the lock answered, want it ended by its cancel")
	}
	testwait.Until(t, "pg_stat_activity to show no backend blocked once the control was cancelled (the backends blocked)", func() (int, bool) {
		count := blocked()
		return count, count == 0
	})

	answered := make(chan *httptest.ResponseRecorder, 1)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search/coverage", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	got := testwait.Receive(t, fmt.Sprintf("the route's answer, with its statement bound to %s", bound), answered)

	if got.Code != http.StatusServiceUnavailable {
		t.Fatalf("coverage past its bound: status=%d body=%s, want 503", got.Code, got.Body.String())
	}
	if want := "did not finish within its " + bound.String() + " bound, so its counts are unknown: this is not a count of zero"; decodeBody[apiErrorBody](t, got).Code != "SEARCH_COVERAGE_TIMEOUT" ||
		!strings.Contains(got.Body.String(), want) {
		t.Errorf("coverage past its bound answered %s, want the code SEARCH_COVERAGE_TIMEOUT and an error naming the %s bound and saying its counts are unknown (%q)",
			got.Body.String(), bound, want)
	}
	// The coverage statement is the one statement of the trace that reads the delta rows up to a
	// limit (embedqueue's coverageReadStatement); the fill names that table with no limit.
	// Embedqueue sends the bound in an Exec of its own, one `set local` statement holding the one
	// setting, so apart is false.
	const coverageMark = "from search_coverage_deltas limit "
	setting := store.StatementTimeoutSetting(bound)
	seen := statements.statements()
	if at := slices.IndexFunc(seen, func(statement backendStatement) bool {
		return strings.Contains(statement.sql, coverageMark)
	}); at < 0 {
		t.Errorf("the pool's trace holds no statement reading %q, want the coverage statement", coverageMark)
	} else if why := unboundedBecause(seen, at, false, setting); why != "" {
		t.Errorf("the coverage statement %.80q did not run under its %s bound: %s", seen[at].sql, bound, why)
	}
	type freed struct {
		conns      int32
		statements int
	}
	testwait.Until(t, fmt.Sprintf("the pool to hold the %d acquired connections it held before the request and no backend to be blocked: the bound frees the coverage statement's backend (acquired connections, blocked backends)", acquired), func() (freed, bool) {
		now := freed{conns: database.Pool.Stat().AcquiredConns(), statements: blocked()}
		return now, now.conns == acquired && now.statements == 0
	})
}
