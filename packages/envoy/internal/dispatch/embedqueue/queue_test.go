package embedqueue

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

const embedqueueTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(embedqueueTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Main(m))
}

type bedrockShaped struct{}

func (bedrockShaped) Identity() string     { return embed.BedrockModel }
func (bedrockShaped) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type fakeEmbedder struct {
	bedrockShaped
	vector func(text string) []float32
	err    error
	calls  [][]string
}

func (f *fakeEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	f.calls = append(f.calls, append([]string(nil), texts...))
	if f.err != nil {
		return nil, f.err
	}
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		if f.vector != nil {
			vectors[i] = f.vector(text)
		} else {
			vectors[i] = oneVector()
		}
	}
	return vectors, nil
}

func oneVector() []float32 {
	v := make([]float32, embed.Dimension)
	for i := range v {
		v[i] = 1
	}
	return v
}

func fakeVectors(n int) [][]float32 {
	vectors := make([][]float32, n)
	for i := range vectors {
		vectors[i] = oneVector()
	}
	return vectors
}

type throttleThenSucceedEmbedder struct {
	bedrockShaped
	inner       embed.Embedder
	throttleFor int
	calls       int
}

func (e *throttleThenSucceedEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	e.calls++
	if e.calls <= e.throttleFor {
		return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
	}
	return e.inner.Embed(ctx, texts, inputType)
}

func seedIssue(t *testing.T, database *store.Store, projectKey, issueKey, title string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice') on conflict (key) do nothing
	`, projectKey); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, coalesce((select max(number) + 1 from issues where project_key = $2), 1), $3, '{"kind":"user","id":"alice"}', 'A')
	`, issueKey, projectKey, title); err != nil {
		t.Fatalf("seed issue %s: %v", issueKey, err)
	}
}

func contentHashOf(t *testing.T, database *store.Store, kind, id string) string {
	t.Helper()
	var hash string
	if err := database.Pool.QueryRow(context.Background(),
		`select content_hash from embeddings where kind = $1 and id = $2`, kind, id,
	).Scan(&hash); err != nil {
		t.Fatalf("read content_hash for %s %s: %v", kind, id, err)
	}
	return hash
}

func pendingCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select case when (select activated_at is not null from search_upkeep_state where id)
			then (select count(*) from embedding_queue)
			else (select count(*) from embeddings where embedded_hash is distinct from content_hash)
		end
	`).Scan(&count); err != nil {
		t.Fatalf("count pending embeddings: %v", err)
	}
	return count
}

func forceEligible(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update embedding_queue set next_attempt_at = now() - interval '1 second' where kind = $1 and id = $2
	`, kind, id); err != nil {
		t.Fatalf("force %s/%s eligible: %v", kind, id, err)
	}
}

func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func newQueueClock(t *testing.T, database *store.Store) *clocktest.Fake {
	t.Helper()
	return clocktest.New(databaseNow(t, database))
}

const stagedAhead = 24 * time.Hour

const (
	dueSoonIn  = 5 * time.Second
	dueLaterIn = time.Hour
)

type dueRows struct {
	soon, later dueRow
}

type dueRow struct {
	id     string
	lapses time.Time
}

func stageDueRows(t *testing.T, database *store.Store) dueRows {
	t.Helper()
	return dueRows{
		soon:  stageDueRow(t, database, "due-soon", dueSoonIn),
		later: stageDueRow(t, database, "due-later", dueLaterIn),
	}
}

func stageDueRow(t *testing.T, database *store.Store, id string, in time.Duration) dueRow {
	t.Helper()
	row := dueRow{id: id}
	if err := database.Pool.QueryRow(context.Background(), `
		insert into embedding_queue (kind, id, text_snapshot, content_hash, next_attempt_at)
		values ('comment', $1, $2::text, `+contentHash("$2::text")+`, now() + make_interval(secs => $3))
		returning next_attempt_at`, id, " ", in.Seconds()).Scan(&row.lapses); err != nil {
		t.Fatalf("stage the row %s: %v", id, err)
	}
	return row
}

func (r dueRows) requireNotTakenEarly(t *testing.T, database *store.Store) (taken int) {
	t.Helper()
	soonTaken, _ := r.soon.requireNotTakenEarly(t, database)
	laterTaken, laterPending := r.later.requireNotTakenEarly(t, database)
	if laterTaken || !laterPending {
		t.Errorf("the row %s, due at %v, %v after it was written, is taken %v and pending %v at the check, want untaken and pending: no run reaches its lapse",
			r.later.id, r.later.lapses, dueLaterIn, laterTaken, laterPending)
	}
	if soonTaken {
		taken++
	}
	if laterTaken {
		taken++
	}
	return taken
}

func (r dueRow) requireNotTakenEarly(t *testing.T, database *store.Store) (taken, pending bool) {
	t.Helper()
	var embeddedAt *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select exists(select from embedding_queue where kind='comment' and id=$1),
		       (select embedded_at from embeddings where kind='comment' and id=$1)`, r.id,
	).Scan(&pending, &embeddedAt); err != nil {
		t.Fatalf("read the row %s: %v", r.id, err)
	}
	if embeddedAt == nil {
		return false, pending
	}
	at := *embeddedAt
	if at.Before(r.lapses) {
		t.Errorf("a scan took the row %s at %v, %v before it fell due at %v: a scan takes only a row whose next_attempt_at the database's now() has reached",
			r.id, at, r.lapses.Sub(at), r.lapses)
	}
	return true, pending
}

func TestProcessBatchEmbedsAPendingRowTheWriteTimeTriggerEnqueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "EMBQ", "EMBQ-1", "A title to embed")
	if got := pendingCount(t, database); got != 1 {
		t.Fatalf("pending after insert = %d, want 1 (the trigger's own enqueue)", got)
	}

	embedder := &fakeEmbedder{}
	succeeded, failed, blocked, throttled, err := testBatch(t, context.Background(), Deps{Store: database, Embedder: embedder})
	if err != nil || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v", succeeded, failed, blocked, throttled, err)
	}
	if succeeded != 1 || failed != 0 {
		t.Fatalf("ProcessBatch succeeded, failed = %d, %d, want 1, 0", succeeded, failed)
	}
	if len(embedder.calls) != 1 || embedder.calls[0][0] != "A title to embed" {
		t.Fatalf("embedder calls = %v, want one call embedding the issue's title", embedder.calls)
	}
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending after ProcessBatch = %d, want 0", got)
	}
	var model string
	var embeddedAt *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select model, embedded_at from embeddings where kind = 'issue' and id = 'EMBQ-1'
	`).Scan(&model, &embeddedAt); err != nil {
		t.Fatalf("read embedded row: %v", err)
	}
	if model != embedder.Identity() || embeddedAt == nil {
		t.Errorf("model=%q embeddedAt=%v, want model=%q (the embedder's Identity) and a timestamp", model, embeddedAt, embedder.Identity())
	}
}

func TestProcessBatchRetriesWithBackoffOnEmbedFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "RETR", "RETR-1", "A title")
	embedder := &fakeEmbedder{err: errors.New("bedrock: simulated outage")}
	fake := clocktest.New(databaseNow(t, database).Add(stagedAhead))
	deps := Deps{Store: database, Embedder: embedder, Clock: fake}
	succeeded, failed, blocked, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 0 || failed != 1 || blocked || throttled {
		t.Fatalf("ProcessBatch succeeded, failed, blocked, throttled = %d, %d, %v, %v, want 0, 1, false, false", succeeded, failed, blocked, throttled)
	}
	if got := pendingCount(t, database); got != 1 {
		t.Fatalf("pending after a failed attempt = %d, want 1 (still pending, not lost)", got)
	}
	var attempts int
	var nextAttemptAt time.Time
	var backedOff bool
	if err := database.Pool.QueryRow(context.Background(), `
		select attempt_count, next_attempt_at, next_attempt_at > now() from embedding_queue where kind = 'issue' and id = 'RETR-1'
	`).Scan(&attempts, &nextAttemptAt, &backedOff); err != nil {
		t.Fatalf("read retry state: %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempt_count = %d, want 1", attempts)
	}
	if want := fake.Now().Add(retry.Delay(1)); !nextAttemptAt.Equal(want) {
		t.Errorf("next_attempt_at = %v, want %v: retry.Delay(1) (%v) past the queue's clock as the batch read it", nextAttemptAt, want, retry.Delay(1))
	}
	if !backedOff {
		t.Errorf("next_attempt_at = %v is not past the database's now(), want it backed off into the future", nextAttemptAt)
	}
	staged := stageDueRows(t, database)
	succeeded, failed, _, _, err = testBatch(t, context.Background(), deps)
	settled := staged.requireNotTakenEarly(t, database)
	if err != nil || succeeded != settled || failed != 0 {
		t.Fatalf("ProcessBatch immediately after backoff = %d, %d, %v, want %d, 0, nil: RETR-1 backed off, and each staged row the batch took settled by it", succeeded, failed, err, settled)
	}
}

func TestProcessBatchNeverDeadLettersAThrottledBatchHoweverManyTimesItRecurs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "THRO", "THRO-1", "A title")
	embedder := &fakeEmbedder{err: embedtest.FakeThrottleError{Code: "ThrottlingException"}}
	deps := Deps{Store: database, Embedder: embedder}
	ctx := context.Background()

	for i := range retry.DeadLetterAttempts + 5 {
		forceEligible(t, database, "issue", "THRO-1")
		succeeded, failed, blocked, throttled, err := testBatch(t, ctx, deps)
		if err != nil || blocked {
			t.Fatalf("ProcessBatch attempt %d = %d, %d, %v, %v", i, succeeded, failed, blocked, err)
		}
		if !throttled {
			t.Fatalf("ProcessBatch attempt %d: throttled = false, want true", i)
		}
	}

	var dead bool
	var attempts int
	if err := database.Pool.QueryRow(ctx, `select dead, attempt_count from embedding_queue where kind = 'issue' and id = 'THRO-1'`).Scan(&dead, &attempts); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if dead {
		t.Errorf("dead = true after %d throttled attempts (more than retry.DeadLetterAttempts=%d), want false: throttling is never permanent", attempts, retry.DeadLetterAttempts)
	}

	embedder.err = nil
	forceEligible(t, database, "issue", "THRO-1")
	succeeded, failed, blocked, throttled, err := testBatch(t, ctx, deps)
	if err != nil || blocked || throttled || succeeded != 1 || failed != 0 {
		t.Fatalf("ProcessBatch after recovery = %d, %d, %v, %v, %v, want 1, 0, false, false, nil", succeeded, failed, blocked, throttled, err)
	}
}

func TestProcessBatchRefusesToMarkStaleContentEmbedded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "STAL", "STAL-1", "Original title")
	ctx := context.Background()
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: &fakeEmbedder{}}))
	rows, err := scanPending(ctx, deps, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("scanPending = %v, %v, want one row", rows, err)
	}
	stale := rows[0]
	if _, err := database.Pool.Exec(ctx, `update issues set title = $1 where key = 'STAL-1'`, "Changed title"); err != nil {
		t.Fatalf("update title: %v", err)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, []pendingRow{stale}, [][]float32{oneVector()})
	if err != nil {
		t.Fatalf("commitEmbeddings: %v", err)
	}
	if succeeded != 0 || len(permanent) != 0 {
		t.Fatalf("commitEmbeddings = %d succeeded, %d permanent, want 0, 0 (silently skipped, not retried)", succeeded, len(permanent))
	}
	if got := pendingCount(t, database); got != 1 {
		t.Errorf("pending after a stale commit = %d, want 1 (the new text is still unembedded)", got)
	}
	var snapshot string
	if err := database.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind = 'issue' and id = 'STAL-1'`).Scan(&snapshot); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if snapshot != "Changed title" {
		t.Errorf("text_snapshot = %q, want the newer title", snapshot)
	}
}

func TestRetryRowsMarksARowDeadAfterRepeatedPermanentFailuresAndStopsRetrying(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "DEAD", "DEAD-1", "A title")
	ctx := context.Background()
	embedder := &fakeEmbedder{}
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: embedder}))
	row := pendingRow{kind: "issue", id: "DEAD-1"}
	if err := database.Pool.QueryRow(ctx, `select content_hash from embeddings where kind = 'issue' and id = 'DEAD-1'`).Scan(&row.contentHash); err != nil {
		t.Fatalf("read content_hash: %v", err)
	}
	for row.attempts, row.confirmedFailures = 0, 0; row.confirmedFailures < retry.DeadLetterAttempts; row.attempts, row.confirmedFailures = row.attempts+1, row.confirmedFailures+1 {
		retryRows(ctx, deps, []pendingRow{row}, true)
	}

	var dead bool
	var attempts int
	var deadModel *string
	if err := database.Pool.QueryRow(ctx, `select dead, attempt_count, dead_model from embedding_queue where kind = 'issue' and id = 'DEAD-1'`).Scan(&dead, &attempts, &deadModel); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if !dead {
		t.Fatalf("dead = false after %d permanent attempts (retry.DeadLetterAttempts=%d), want true", attempts, retry.DeadLetterAttempts)
	}
	if deadModel == nil || *deadModel != embedder.Identity() {
		t.Errorf("dead_model = %v, want the embedder's Identity %q", deadModel, embedder.Identity())
	}

	rows, err := scanPending(ctx, deps, nil)
	if err != nil {
		t.Fatalf("scanPending: %v", err)
	}
	for _, r := range rows {
		if r.kind == "issue" && r.id == "DEAD-1" {
			t.Error("scanPending returned a dead row; dead rows must not be retried automatically")
		}
	}

	if _, err := database.Pool.Exec(ctx, `update issues set title = $1 where key = 'DEAD-1'`, "Recovered title"); err != nil {
		t.Fatalf("update title: %v", err)
	}
	enqueueLegacyFixtures(t, database)
	if err := database.Pool.QueryRow(ctx, `select dead, dead_model from embedding_queue where kind = 'issue' and id = 'DEAD-1'`).Scan(&dead, &deadModel); err != nil {
		t.Fatalf("read dead after recovery write: %v", err)
	}
	if dead || deadModel != nil {
		t.Errorf("dead = %t, dead_model = %v after the row's own text changed; embeddings_enqueue should have cleared both", dead, deadModel)
	}
}

type poisonTextEmbedder struct {
	bedrockShaped
	poison string
	calls  [][]string
}

func (p *poisonTextEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	p.calls = append(p.calls, append([]string(nil), texts...))
	for _, text := range texts {
		if text == p.poison {
			return nil, errors.New("ValidationException: the model refuses this input")
		}
	}
	return fakeVectors(len(texts)), nil
}

func TestProcessBatchBisectsANonThrottledFailureToIsolateTheOffendingRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "BSCT", "BSCT-1", "A good title one")
	seedIssue(t, database, "BSCT", "BSCT-2", "The poisoned title")
	seedIssue(t, database, "BSCT", "BSCT-3", "A good title two")
	embedder := &poisonTextEmbedder{poison: "The poisoned title"}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, blocked, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if blocked {
		t.Error("blocked = true, want false")
	}
	if throttled {
		t.Error("throttled = true, want false - a ValidationException is not a throttle")
	}
	if succeeded != 2 {
		t.Errorf("succeeded = %d, want 2 (the two good rows, embedded despite sharing a batch with the poisoned one)", succeeded)
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1 (only the poisoned row)", failed)
	}

	for _, id := range []string{"BSCT-1", "BSCT-3"} {
		var embeddedHash, contentHash string
		if err := database.Pool.QueryRow(context.Background(),
			`select coalesce(embedded_hash, ''), content_hash from embeddings where kind = 'issue' and id = $1`, id,
		).Scan(&embeddedHash, &contentHash); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if embeddedHash != contentHash {
			t.Errorf("%s: embedded_hash = %q, content_hash = %q, want them equal - it should have embedded despite its sibling's poison", id, embeddedHash, contentHash)
		}
	}

	var attempts int
	var dead bool
	if err := database.Pool.QueryRow(context.Background(),
		`select attempt_count, dead from embedding_queue where kind = 'issue' and id = 'BSCT-2'`,
	).Scan(&attempts, &dead); err != nil {
		t.Fatalf("read BSCT-2: %v", err)
	}
	if attempts != 1 {
		t.Errorf("BSCT-2 attempt_count = %d, want 1 after a single ProcessBatch call", attempts)
	}
	if dead {
		t.Error("BSCT-2 dead = true after only 1 attempt, want false - dead-lettering still takes retry.DeadLetterAttempts")
	}

	if len(embedder.calls) < 2 {
		t.Fatalf("embedder was called %d time(s), want more than 1 - bisection should have split the batch", len(embedder.calls))
	}
	isolated := false
	for _, call := range embedder.calls[1:] {
		if len(call) == 1 && call[0] == embedder.poison {
			isolated = true
		}
	}
	if !isolated {
		t.Errorf("no call after the first embedded the poisoned row alone - bisection never isolated it down to size 1: %v", embedder.calls)
	}
}

func TestProcessBatchBisectionAbortsOnAThrottleMidway(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "BSCA", "BSCA-1", "A good title one")
	seedIssue(t, database, "BSCA", "BSCA-2", "The poisoned title")
	poison := &poisonTextEmbedder{poison: "The poisoned title"}
	embedder := &throttleThenSucceedEmbedder{inner: poison, throttleFor: 1}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if !throttled {
		t.Error("throttled = false, want true - the top-level call was throttled")
	}
	if succeeded != 0 || failed != 2 {
		t.Errorf("succeeded, failed = %d, %d, want 0, 2 - a top-level throttle retries the whole batch, never bisects", succeeded, failed)
	}
	var dead bool
	if err := database.Pool.QueryRow(context.Background(),
		`select dead from embedding_queue where kind = 'issue' and id = 'BSCA-2'`,
	).Scan(&dead); err != nil {
		t.Fatalf("read BSCA-2: %v", err)
	}
	if dead {
		t.Error("BSCA-2 dead = true after a throttled batch, want false - a throttle is never evidence about any row")
	}
}

func TestProcessBatchNeverDeadLettersAUniformNonThrottledFailureHoweverManyTimesItRecurs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := []string{"UNIF-1", "UNIF-2", "UNIF-3", "UNIF-4", "UNIF-5", "UNIF-6", "UNIF-7", "UNIF-8"}
	for _, id := range ids {
		seedIssue(t, database, "UNIF", id, "Title for "+id)
	}
	embedder := &fakeEmbedder{err: errors.New("embed: expired credentials (simulated systemic outage)")}
	deps := Deps{Store: database, Embedder: embedder}

	for i := range retry.DeadLetterAttempts + 5 {
		for _, id := range ids {
			forceEligible(t, database, "issue", id)
		}
		succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
		if err != nil {
			t.Fatalf("ProcessBatch cycle %d: %v", i, err)
		}
		if succeeded != 0 {
			t.Errorf("cycle %d: succeeded = %d, want 0 - the embedder never succeeds", i, succeeded)
		}
		if failed != len(ids) {
			t.Errorf("cycle %d: failed = %d, want %d", i, failed, len(ids))
		}
		if throttled {
			t.Errorf("cycle %d: throttled = true, want false - this error is not one of IsThrottled's codes", i)
		}
	}
	for _, id := range ids {
		var dead bool
		if err := database.Pool.QueryRow(context.Background(),
			`select dead from embedding_queue where kind = 'issue' and id = $1`, id,
		).Scan(&dead); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if dead {
			t.Errorf("%s dead = true after %d uniform-failure cycles, want false - nothing in the batch ever embedded, so this is never evidence about any row's content", id, retry.DeadLetterAttempts+5)
		}
	}
}

type cancelAfterNCallsEmbedder struct {
	bedrockShaped
	cancelOn int
	cancel   context.CancelFunc
	calls    int
}

func (e *cancelAfterNCallsEmbedder) Embed(_ context.Context, _ []string, _ embed.InputType) ([][]float32, error) {
	e.calls++
	if e.calls == e.cancelOn {
		e.cancel()
	}
	return nil, errors.New("simulated: a non-throttled embed failure")
}

func TestProcessBatchNeverMarksARowPermanentWhenItsContextEndsMidBisection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := []string{"CNCL-1", "CNCL-2", "CNCL-3", "CNCL-4"}
	for i, id := range ids {
		seedIssue(t, database, "CNCL", id, fmt.Sprintf("A title %d", i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	embedder := &cancelAfterNCallsEmbedder{cancelOn: 2, cancel: cancel}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, throttled, err := testBatch(t, ctx, deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 0 {
		t.Errorf("succeeded = %d, want 0", succeeded)
	}
	if failed != len(ids) {
		t.Errorf("failed = %d, want %d", failed, len(ids))
	}
	if throttled {
		t.Error("throttled = true, want false - this is a cancellation, not a throttle")
	}
	for _, id := range ids {
		var dead bool
		if err := database.Pool.QueryRow(context.Background(),
			`select coalesce((select dead from embedding_queue where kind = 'issue' and id = $1), false)`, id,
		).Scan(&dead); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if dead {
			t.Errorf("%s dead = true after a context cancellation mid-bisection, want false - a cancellation is never evidence about any row's content", id)
		}
	}
}

func TestReserveTokensSharesItsBudgetAcrossConnections(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const ceiling = 120

	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seeding transaction: %v", err)
	}
	defer func() { _ = seed.Rollback(ctx) }()
	if _, err := seed.Exec(ctx, `update embeddings_rate_limit set tokens_available = -2`); err != nil {
		t.Fatalf("seed an existing deficit: %v", err)
	}

	fake := newQueueClock(t, database)
	start := fake.Now()
	reserved := make(chan struct{})
	go func() {
		defer close(reserved)
		reserveTokens(ctx, Deps{Store: database, Clock: fake}, 2, ceiling)
	}()
	storetest.WaitForLockWaiters(t, seed, 1)
	var seeded time.Time
	if err := seed.QueryRow(ctx, `update embeddings_rate_limit set last_refill_at = clock_timestamp() returning last_refill_at`).Scan(&seeded); err != nil {
		t.Fatalf("stamp the deficit's refill time: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the deficit: %v", err)
	}
	armed := fake.AwaitArmed(t, "the wait the reservation owes the shared budget", 1)
	var available, refilled float64
	if err := database.Pool.QueryRow(ctx, `
		select tokens_available, extract(epoch from last_refill_at - $1::timestamptz) * ($2::double precision / 60.0)
		from embeddings_rate_limit`, seeded, float64(ceiling)).Scan(&available, &refilled); err != nil {
		t.Fatalf("read the shared budget the reservation wrote: %v", err)
	}
	if want := -2 + refilled - 2; math.Abs(available-want) > 1e-6 {
		t.Errorf("the reservation left the shared budget at %.4f tokens, want %.4f: the seeded 2-token deficit, refilled by %.4f since, less its own 2 - it should have read the shared row's existing debt from a separate writer, not started fresh",
			available, want, refilled)
	}
	if owed, want := armed[0].Sub(start), time.Duration(-available/(float64(ceiling)/60.0)*float64(time.Second)); owed != want {
		t.Errorf("the reservation waits %v out, want %v: the %.4f-token deficit it left, at %d tokens a minute", owed, want, -available, ceiling)
	}
	select {
	case <-reserved:
		t.Fatal("the reservation returned before its wait was out")
	default:
	}
	fake.Set(armed[0])
	testwait.Receive(t, "the reservation to return once its wait is out", reserved)
}

func seedManyIssues(t *testing.T, database *store.Store, projectKey string, count int, titleFor func(i int) string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice') on conflict (key) do nothing
	`, projectKey); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	var base int
	if err := database.Pool.QueryRow(ctx,
		`select coalesce(max(number), 0) from issues where project_key = $1`, projectKey,
	).Scan(&base); err != nil {
		t.Fatalf("read current max issue number: %v", err)
	}
	keys := make([]string, count)
	numbers := make([]int, count)
	titles := make([]string, count)
	for i := range count {
		numbers[i] = base + i + 1
		keys[i] = fmt.Sprintf("%s-%d", projectKey, numbers[i])
		titles[i] = titleFor(i)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select k, $1, n, t, '{"kind":"user","id":"alice"}', 'A'
		from unnest($2::text[], $3::int[], $4::text[]) as v(k, n, t)
	`, projectKey, keys, numbers, titles); err != nil {
		t.Fatalf("bulk seed issues: %v", err)
	}
}

type countingGroupEmbedder struct {
	bedrockShaped
	poison   string
	calls    int
	rowsSent int
}

func (*countingGroupEmbedder) Limits() embed.Limits {
	limits := new(embed.BedrockClient).Limits()
	limits.MaxBatchBytes = 0
	return limits
}

func (e *countingGroupEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.calls++
	e.rowsSent += len(texts)
	for _, text := range texts {
		if text == e.poison {
			return nil, errors.New("simulated: a non-throttled embed failure")
		}
	}
	return fakeVectors(len(texts)), nil
}

func TestChunkForBudgetSplitsAnOverCeilingBatchAndEmbedRowsCommitsEachGroupOnlyOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const healthyCount = 25
	healthyTitle := strings.Repeat("h", 32000)
	poisonTitle := "poisoned"
	seedManyIssues(t, database, "CHNK", healthyCount, func(int) string { return healthyTitle })
	seedIssue(t, database, "CHNK", "CHNK-26", poisonTitle)
	embedder := &countingGroupEmbedder{poison: poisonTitle}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != healthyCount {
		t.Errorf("succeeded = %d, want %d", succeeded, healthyCount)
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	if throttled {
		t.Error("throttled = true, want false - this is a non-throttled failure")
	}
	if embedder.calls != 3 {
		t.Errorf("Embed was called %d times, want exactly 3 - chunkForBudget should produce exactly two groups (the 25 healthy rows filling one 200,000-token group, the poisoned row starting a second) plus confirmSoloFailure's one canary probe, and the healthy group's success must never trigger a re-embed of it", embedder.calls)
	}
	if embedder.rowsSent != healthyCount+2 {
		t.Errorf("rows sent across all Embed calls = %d, want %d (26 real rows, no row re-sent, plus the one-row canary probe)", embedder.rowsSent, healthyCount+2)
	}
}

type canaryAwareEmbedder struct {
	bedrockShaped
	rowOK    func(texts []string) bool
	canaryOK func() bool
	calls    int
}

func (e *canaryAwareEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.calls++
	ok := true
	if len(texts) == 1 && texts[0] == embedCanary {
		if e.canaryOK != nil {
			ok = e.canaryOK()
		}
	} else if e.rowOK != nil {
		ok = e.rowOK(texts)
	}
	if !ok {
		return nil, errors.New("simulated: a non-throttled embed failure")
	}
	return fakeVectors(len(texts)), nil
}

type sequencedEmbedder struct {
	bedrockShaped
	results   []bool
	afterward bool
	calls     int
}

func (e *sequencedEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	idx := e.calls
	e.calls++
	ok := e.afterward
	if idx < len(e.results) {
		ok = e.results[idx]
	}
	if !ok {
		return nil, errors.New("simulated: a non-throttled embed failure")
	}
	return fakeVectors(len(texts)), nil
}

func TestProcessBatchANewOutageAfterAnEarlierSuccessNeverConfirmsAnything(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	healthyIDs := []string{"FLAP-1", "FLAP-2", "FLAP-3", "FLAP-4"}
	outageIDs := []string{"FLAP-5", "FLAP-6", "FLAP-7", "FLAP-8"}
	for i, id := range healthyIDs {
		seedIssue(t, database, "FLAP", id, fmt.Sprintf("Healthy title %d", i))
	}
	for i, id := range outageIDs {
		seedIssue(t, database, "FLAP", id, fmt.Sprintf("Outage title %d", i))
	}
	embedder := &canaryAwareEmbedder{
		rowOK: func(texts []string) bool {
			for _, text := range texts {
				if strings.HasPrefix(text, "Outage title") {
					return false
				}
			}
			return true
		},
		canaryOK: func() bool { return false },
	}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, _, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 4 {
		t.Errorf("succeeded = %d, want 4", succeeded)
	}
	if failed != 4 {
		t.Errorf("failed = %d, want 4", failed)
	}
	rows, qErr := database.Pool.Query(context.Background(),
		`select id, dead from embedding_queue where kind = 'issue' and id = any($1::text[])`, outageIDs)
	if qErr != nil {
		t.Fatalf("read embeddings: %v", qErr)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var dead bool
		if err := rows.Scan(&id, &dead); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if dead {
			t.Errorf("%s dead = true, want false - every failure against it was the new outage, never its own content, and its own canary also failed every time", id)
		}
	}
}

func TestProcessBatchRevRound6ProbeStillGreen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := []string{"REV6-1", "REV6-2", "REV6-3", "REV6-4", "REV6-5", "REV6-6", "REV6-7", "REV6-8"}
	for i, id := range ids {
		seedIssue(t, database, "REV6", id, fmt.Sprintf("Title %d", i))
	}
	realCalls := 0
	embedder := &canaryAwareEmbedder{
		rowOK: func(_ []string) bool {
			realCalls++
			return realCalls > 4
		},
		canaryOK: func() bool { return realCalls > 4 },
	}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 7 {
		t.Errorf("succeeded = %d, want 7", succeeded)
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	if throttled {
		t.Error("throttled = true, want false")
	}
	rows, qErr := database.Pool.Query(context.Background(),
		`select id, dead from embedding_queue where kind = 'issue' and id = any($1::text[])`, ids)
	if qErr != nil {
		t.Fatalf("read embeddings: %v", qErr)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var dead bool
		if err := rows.Scan(&id, &dead); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if dead {
			t.Errorf("%s dead = true, want false", id)
		}
	}
}

func TestProcessBatchDeepsFlappingProbeNeverWronglyConfirms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := []string{"DEEP-1", "DEEP-2"}
	for i, id := range ids {
		seedIssue(t, database, "DEEP", id, fmt.Sprintf("Title %d", i))
	}
	embedder := &sequencedEmbedder{results: []bool{false, true, false}, afterward: false}
	deps := Deps{Store: database, Embedder: embedder}

	if _, _, _, _, err := testBatch(t, context.Background(), deps); err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	rows, qErr := database.Pool.Query(context.Background(),
		`select id, dead from embedding_queue where kind = 'issue' and id = any($1::text[])`, ids)
	if qErr != nil {
		t.Fatalf("read embeddings: %v", qErr)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var dead bool
		if err := rows.Scan(&id, &dead); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if dead {
			t.Errorf("%s dead = true, want false - a flapping embedder is never evidence against any row's own content", id)
		}
	}
}

func TestProcessBatchQualsFlappingProbeNeverWronglyConfirms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := []string{"QUAL-1", "QUAL-2"}
	for i, id := range ids {
		seedIssue(t, database, "QUAL", id, fmt.Sprintf("Title %d", i))
	}
	embedder := &sequencedEmbedder{results: []bool{false, true}, afterward: false}
	deps := Deps{Store: database, Embedder: embedder}

	if _, _, _, _, err := testBatch(t, context.Background(), deps); err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	rows, qErr := database.Pool.Query(context.Background(),
		`select id, dead from embedding_queue where kind = 'issue' and id = any($1::text[])`, ids)
	if qErr != nil {
		t.Fatalf("read embeddings: %v", qErr)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var dead bool
		if err := rows.Scan(&id, &dead); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if dead {
			t.Errorf("%s dead = true, want false - a flapping embedder is never evidence against any row's own content", id)
		}
	}
}

func TestProcessBatchACanaryThatFailsMarksNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "CNRY", "CNRY-1", "A title")
	embedder := &canaryAwareEmbedder{
		rowOK:    func(_ []string) bool { return false },
		canaryOK: func() bool { return false },
	}
	deps := Deps{Store: database, Embedder: embedder}

	succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 0 || failed != 1 || throttled {
		t.Errorf("succeeded, failed, throttled = %d, %d, %v, want 0, 1, false", succeeded, failed, throttled)
	}
	var dead bool
	var confirmedFailures int
	if err := database.Pool.QueryRow(context.Background(),
		`select dead, confirmed_failures from embedding_queue where kind = 'issue' and id = 'CNRY-1'`,
	).Scan(&dead, &confirmedFailures); err != nil {
		t.Fatalf("read CNRY-1: %v", err)
	}
	if dead {
		t.Error("CNRY-1 dead = true, want false - its canary also failed, so nothing about it was confirmed")
	}
	if confirmedFailures != 0 {
		t.Errorf("CNRY-1 confirmed_failures = %d, want 0", confirmedFailures)
	}
}

func TestProcessBatchStillDeadLettersAGenuinelyPoisonedRowAmongHealthyOnes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	healthyIDs := []string{"POIS-1", "POIS-2", "POIS-3"}
	for i, id := range healthyIDs {
		seedIssue(t, database, "POIS", id, fmt.Sprintf("Healthy title %d", i))
	}
	seedIssue(t, database, "POIS", "POIS-4", "the poisoned title")
	embedder := &canaryAwareEmbedder{
		rowOK: func(texts []string) bool {
			for _, text := range texts {
				if text == "the poisoned title" {
					return false
				}
			}
			return true
		},
		canaryOK: func() bool { return true },
	}
	deps, hold := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: embedder}))
	defer releaseTestQueue(t, hold)
	mustExec(t, database.Pool,
		`update embedding_queue set confirmed_failures = $1 where kind = 'issue' and id = 'POIS-4'`, retry.DeadLetterAttempts-1)

	succeeded, failed, _, throttled, err := ProcessBatch(context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 3 {
		t.Errorf("succeeded = %d, want 3", succeeded)
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	if throttled {
		t.Error("throttled = true, want false")
	}
	var dead bool
	if err := database.Pool.QueryRow(context.Background(),
		`select dead from embeddings where kind = 'issue' and id = 'POIS-4'`,
	).Scan(&dead); err != nil {
		t.Fatalf("read POIS-4: %v", err)
	}
	if !dead {
		t.Error("POIS-4 dead = false, want true - its canary succeeded every time, proving the service works, so its own repeated failure should cross the dead-letter threshold")
	}
}

func TestProcessBatchALonePoisonedRowWithNoBatchSiblingsStillDeadLetters(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "LONE", "LONE-1", "the poisoned title")
	embedder := &canaryAwareEmbedder{
		rowOK:    func(_ []string) bool { return false },
		canaryOK: func() bool { return true },
	}
	deps := Deps{Store: database, Embedder: embedder}

	for i := 0; i < retry.DeadLetterAttempts; i++ {
		succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
		if err != nil {
			t.Fatalf("cycle %d: ProcessBatch: %v", i, err)
		}
		if succeeded != 0 || failed != 1 || throttled {
			t.Fatalf("cycle %d: succeeded, failed, throttled = %d, %d, %v, want 0, 1, false", i, succeeded, failed, throttled)
		}
		forceEligible(t, database, "issue", "LONE-1")
	}
	var dead bool
	var confirmedFailures int
	if err := database.Pool.QueryRow(context.Background(),
		`select dead, confirmed_failures from embedding_queue where kind = 'issue' and id = 'LONE-1'`,
	).Scan(&dead, &confirmedFailures); err != nil {
		t.Fatalf("read LONE-1: %v", err)
	}
	if !dead {
		t.Error("LONE-1 dead = false, want true - its canary succeeded every cycle, proving the service works, and it was never bisected (it is the whole batch every time)")
	}
	if confirmedFailures != retry.DeadLetterAttempts {
		t.Errorf("LONE-1 confirmed_failures = %d, want %d", confirmedFailures, retry.DeadLetterAttempts)
	}
}

func TestProcessBatchALoneHealthyRowDuringAnOutageNeverDeadLetters(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "LONE", "LONE-2", "a perfectly good title")
	embedder := &canaryAwareEmbedder{
		rowOK:    func(_ []string) bool { return false },
		canaryOK: func() bool { return false },
	}
	deps := Deps{Store: database, Embedder: embedder}

	for i := 0; i < retry.DeadLetterAttempts+5; i++ {
		succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
		if err != nil {
			t.Fatalf("cycle %d: ProcessBatch: %v", i, err)
		}
		if succeeded != 0 || failed != 1 || throttled {
			t.Fatalf("cycle %d: succeeded, failed, throttled = %d, %d, %v, want 0, 1, false", i, succeeded, failed, throttled)
		}
		forceEligible(t, database, "issue", "LONE-2")
	}
	var dead bool
	var confirmedFailures int
	if err := database.Pool.QueryRow(context.Background(),
		`select dead, confirmed_failures from embedding_queue where kind = 'issue' and id = 'LONE-2'`,
	).Scan(&dead, &confirmedFailures); err != nil {
		t.Fatalf("read LONE-2: %v", err)
	}
	if dead {
		t.Error("LONE-2 dead = true, want false - its canary failed every cycle too, so nothing about its own content was ever confirmed")
	}
	if confirmedFailures != 0 {
		t.Errorf("LONE-2 confirmed_failures = %d, want 0", confirmedFailures)
	}
}

func TestProcessBatchACanaryThatIsItselfThrottledNeverConfirmsAndPropagatesThrottled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "CNRY", "CNRY-2", "a title")
	deps := Deps{Store: database, Embedder: canaryThrottledEmbedder{}}

	succeeded, failed, _, throttled, err := testBatch(t, context.Background(), deps)
	if err != nil {
		t.Fatalf("ProcessBatch: %v", err)
	}
	if succeeded != 0 || failed != 1 {
		t.Errorf("succeeded, failed = %d, %d, want 0, 1", succeeded, failed)
	}
	if !throttled {
		t.Error("throttled = false, want true - the canary itself was throttled, so the caller should back off exactly as an outright-throttled call would")
	}
	var dead bool
	var confirmedFailures int
	if err := database.Pool.QueryRow(context.Background(),
		`select dead, confirmed_failures from embedding_queue where kind = 'issue' and id = 'CNRY-2'`,
	).Scan(&dead, &confirmedFailures); err != nil {
		t.Fatalf("read CNRY-2: %v", err)
	}
	if dead {
		t.Error("CNRY-2 dead = true, want false - a throttled canary confirms nothing")
	}
	if confirmedFailures != 0 {
		t.Errorf("CNRY-2 confirmed_failures = %d, want 0", confirmedFailures)
	}
}

type canaryThrottledEmbedder struct{ bedrockShaped }

func (canaryThrottledEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	if len(texts) == 1 && texts[0] == embedCanary {
		return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
	}
	return nil, errors.New("simulated: a non-throttled embed failure")
}

func TestProcessBatchReservesTokens(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "WIRE", "WIRE-1", "Enough text to draw from the token budget")
	if n, _, _, _, err := testBatch(t, t.Context(), Deps{Store: db, Embedder: &fakeEmbedder{}}); err != nil || n != 1 {
		t.Fatalf("embed one item: %d, %v", n, err)
	}
	var consumed bool
	if err := db.Pool.QueryRow(t.Context(), `select tokens_available < $1 from embeddings_rate_limit`,
		float64(new(embed.BedrockClient).Limits().BackgroundTokensPerMinute)).Scan(&consumed); err != nil || !consumed {
		t.Fatalf("the model call did not draw from the budget: %v, %v", consumed, err)
	}
}

func TestMergeBisectResultsCopiesIntoFreshSlicesNotTheSharedBackingArray(t *testing.T) {
	t.Parallel()
	backing := make([]pendingRow, 4, 8)
	for i := range backing {
		backing[i] = pendingRow{kind: "issue", id: fmt.Sprintf("ALIAS-%d", i)}
	}
	left := bisectResult{permanent: backing[0:1]}
	right := bisectResult{permanent: backing[2:3]}

	merged := mergeBisectResults(left, right)

	if got := backing[1].id; got != "ALIAS-1" {
		t.Fatalf("backing[1].id = %q after merge, want unchanged %q - the merge wrote into memory that belongs to a row neither result named", got, "ALIAS-1")
	}
	gotIDs := make([]string, len(merged.permanent))
	for i, row := range merged.permanent {
		gotIDs[i] = row.id
	}
	wantIDs := []string{"ALIAS-0", "ALIAS-2"}
	if len(gotIDs) != len(wantIDs) || gotIDs[0] != wantIDs[0] || gotIDs[1] != wantIDs[1] {
		t.Errorf("merged.permanent ids = %v, want %v", gotIDs, wantIDs)
	}
}

type syncEmbedder struct {
	identity string
	mu       sync.Mutex
	err      error
	canaries int
}

func newSyncEmbedder(identity string) *syncEmbedder { return &syncEmbedder{identity: identity} }

func (e *syncEmbedder) Identity() string     { return e.identity }
func (e *syncEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func (e *syncEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, text := range texts {
		if text == embedCanary {
			e.canaries++
		}
	}
	if e.err != nil {
		return nil, e.err
	}
	return fakeVectors(len(texts)), nil
}

func (e *syncEmbedder) setErr(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

func (e *syncEmbedder) canaryCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.canaries
}

func runQueue(t *testing.T, deps Deps) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return runQueueUntil(t, ctx, cancel, deps)
}

func runQueueUntil(t *testing.T, ctx context.Context, cancel context.CancelFunc, deps Deps) (stop func()) {
	t.Helper()
	if deps.Embedder != nil {
		deps = legacyQueueDeps(t, deps)
		clearFixtureIssueMarks(t, deps.Store)
		if deps.Leases == nil {
			deps.Leases = storetest.RawLeases(t, deps.Store.Pool)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, deps)
	}()
	stop = func() {
		t.Helper()
		cancel()
		testwait.Receive(t, "Run to return once its context ended", done)
	}
	t.Cleanup(stop)
	return stop
}

type scanLoop struct {
	fake     *clocktest.Fake
	enqueued chan struct{}
	waits    chan scanWait
	resume   chan struct{}
	ended    <-chan struct{}
	calls    atomic.Int64
}

type scanWait struct {
	at    time.Time
	armed bool
}

func (w scanWait) String() string {
	if !w.armed {
		return "a rest"
	}
	return "its timer armed for " + w.at.String()
}

func newScanLoop(fake *clocktest.Fake) *scanLoop {
	return &scanLoop{fake: fake, enqueued: make(chan struct{}, 1), waits: make(chan scanWait), resume: make(chan struct{}, 1)}
}

func (l *scanLoop) start(t *testing.T, ctx context.Context, deps Deps) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	l.ended = ctx.Done()
	deps.Clock, deps.scanWaiting, deps.enqueued = l.fake, l.waiting, l.enqueued
	return runQueueUntil(t, ctx, cancel, deps)
}

func (l *scanLoop) waiting(at time.Time, armed bool) {
	l.calls.Add(1)
	if armed && !at.After(l.fake.Now()) {
		return
	}
	select {
	case l.waits <- scanWait{at: at, armed: armed}:
	case <-l.ended:
		return
	}
	select {
	case <-l.resume:
	case <-l.ended:
	}
}

func (l *scanLoop) next(t *testing.T, what string) scanWait {
	t.Helper()
	return testwait.Receive(t, what, l.waits)
}

func (l *scanLoop) release() { l.resume <- struct{}{} }

func (l *scanLoop) fire(wait scanWait) {
	l.fake.Set(wait.at)
	l.release()
}

func (l *scanLoop) letOn(wait scanWait) {
	if wait.armed {
		l.fire(wait)
		return
	}
	l.release()
}

func (l *scanLoop) wake() {
	select {
	case l.enqueued <- struct{}{}:
	default:
	}
}

func (l *scanLoop) rest(t *testing.T, what string) {
	t.Helper()
	for {
		wait := l.next(t, what)
		if wait.armed {
			l.fire(wait)
			continue
		}
		owed := len(l.enqueued) > 0
		l.release()
		if !owed {
			return
		}
	}
}

func (l *scanLoop) until(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		select {
		case wait := <-l.waits:
			l.letOn(wait)
		default:
		}
		return read()
	})
}

func requireRecheck(t *testing.T, at, began time.Time) {
	t.Helper()
	low, high := began.Add(identityRecheckInterval), began.Add(identityRecheckInterval+identityRecheckInterval/10)
	if at.Before(low) || !at.Before(high) {
		t.Fatalf("the coverage loop's recheck is armed for %v, want from %v to before %v: identityRecheckInterval (%v) after its pass began at %v, plus less than a tenth again",
			at, low, high, identityRecheckInterval, began)
	}
}

func armedRecheck(t *testing.T, fake *clocktest.Fake, began time.Time) time.Time {
	t.Helper()
	armed := fake.Armed()
	if len(armed) != 1 {
		t.Fatalf("the queue's clock holds %d timers (%v), want the coverage loop's next recheck alone: the scan loop rests and no call is in flight", len(armed), armed)
	}
	requireRecheck(t, armed[0], began)
	return armed[0]
}

func requireNoTimer(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("Run returned with %d timers still armed on its clock (%v), want none: each loop stops its own as it returns", len(armed), armed)
	}
}

func TestRunReturnsWithinItsBoundOnceItsContextEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "STOP", "STOP-1", "Embedded at boot")
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	stop := loop.start(t, context.Background(), Deps{
		Store:          database,
		Embedder:       newSyncEmbedder(configuredIdentity),
		coverageParked: closeOnceSettled(parked),
	})
	testwait.Receive(t, "Run's coverage loop to report itself parked", parked)
	loop.rest(t, "Run's scan loop to rest once its boot drain is done")
	if got := pendingCount(t, database); got != 0 {
		t.Fatalf("pending once Run's scan loop rests = %d, want STOP-1 embedded at boot", got)
	}
	armedRecheck(t, fake, booted)

	stop()
	requireNoTimer(t, fake)
}

type blockingEmbedder struct {
	bedrockShaped
	entered chan struct{}
}

func (e *blockingEmbedder) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	if len(texts) == 1 && texts[0] == embedCanary {
		return fakeVectors(1), nil
	}
	select {
	case e.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRunReturnsWithinItsBoundWhenItsContextEndsDuringAnEmbed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "HOLD", "HOLD-1", "Embedded by a model service that does not answer")
	embedder := &blockingEmbedder{entered: make(chan struct{}, 1)}
	fake := newQueueClock(t, database)
	booted := fake.Now()
	stop := runQueue(t, Deps{Store: database, Embedder: embedder, Clock: fake})
	testwait.Receive(t, "a scan pass to hold inside its embed", embedder.entered)
	fake.AwaitArmedAt(t, "the bound of the call the scan pass holds inside", booted.Add(callBound))

	stop()
	requireNoTimer(t, fake)
}

func TestRunReturnsWhenItsContextEndsDuringAStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "LOCK", "LOCK-1", "Embedded at boot")
	fake := newQueueClock(t, database)
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	stop := loop.start(t, ctx, Deps{
		Store:          database,
		Embedder:       newSyncEmbedder(configuredIdentity),
		coverageParked: closeOnceSettled(parked),
	})
	testwait.Receive(t, "Run's coverage loop to report itself parked", parked)
	loop.rest(t, "Run's scan loop to rest once its boot drain is done")

	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the queue: %v", err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `lock table embedding_queue in access exclusive mode`); err != nil {
		t.Fatalf("lock the queue: %v", err)
	}
	loop.wake()
	wait := loop.next(t, "the scan loop's wait for the scan the test's signal earns")
	if !wait.armed {
		t.Fatalf("the scan loop rests after the test's signal, want the scan the signal earns armed")
	}
	loop.fire(wait)
	storetest.WaitForLockWaiters(t, hold, 1)

	stop()
	requireNoTimer(t, fake)
	if _, err := hold.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("the transaction that holds the queue ended before Run returned: %v", err)
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the queue lock: %v", err)
	}
}

func closeOnceSettled(parked chan struct{}) func(awaitingAnswer bool) {
	settled := sync.OnceFunc(func() { close(parked) })
	return func(awaitingAnswer bool) {
		if !awaitingAnswer {
			settled()
		}
	}
}

func runHub(t *testing.T, hub *pglisten.Hub) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the pglisten hub's Run to return once its context ended", done)
	})
}

func insertCommentWithWindow(t *testing.T, q querier, issueKey, body string) {
	t.Helper()
	var comment string
	if err := q.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, issueKey, body).Scan(&comment); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	mustExec(t, q, `select embedding_windows_enqueue('comment_block', $1,
		jsonb_build_array(jsonb_build_object('suffix', 'b1', 'text', $2::text, 'covers', array['b1'])))`, "comment/"+comment, body)
}

//nolint:paralleltest // it holds a span of real time, 7 s in which Run must make no statement (storetest.RequireNoStatementsBecause below, which says what no state or later action reaches).
func TestRunMakesNoStatementOnceItsBootDrainAndPassAreDone(t *testing.T) {
	database := storetest.Open(t)
	seedIssue(t, database, "IDLE", "IDLE-1", "Enqueued by its trigger")
	insertCommentWithWindow(t, database.Pool, "IDLE-1", "A comment its indexer windowed")
	fillCounts(t, database)
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	settle := closeOnceSettled(parked)
	var idleReports, parkReports atomic.Int64
	var asking atomic.Bool
	idles := make(chan chan struct{})
	answered := make(chan struct{})
	answer := sync.OnceFunc(func() { close(answered) })
	loop.start(t, context.Background(), Deps{
		Store:    counted,
		Embedder: newSyncEmbedder(configuredIdentity),
		Leases:   storetest.RawLeases(t, database.Pool),
		coverageParked: func(awaitingAnswer bool) {
			parkReports.Add(1)
			settle(awaitingAnswer)
		},
		idle: func() {
			idleReports.Add(1)
			if !asking.Load() {
				return
			}
			release := make(chan struct{})
			select {
			case idles <- release:
				<-release
			case <-answered:
			}
		},
	})
	t.Cleanup(answer)
	testwait.Receive(t, "Run's coverage loop to report itself parked", parked)
	asking.Store(true)
	loop.wake()
	settled := false
	testwait.Until(t, "Run's scan loop to report itself idle with the test's signal taken (the signals waiting in its wake channel)", func() (int, bool) {
		select {
		case release := <-idles:
			if settled = len(loop.enqueued) == 0; settled {
				answer()
			}
			close(release)
		case wait := <-loop.waits:
			if wait.armed {
				armed := fake.Armed()
				if len(armed) != 2 || !armed[0].Equal(wait.at) {
					t.Fatalf("the queue's clock holds %d timers (%v) while Run's scan loop waits with %v, want that timer and the coverage loop's next recheck after it, and no other: the coverage loop is parked and the scan loop holds in its report, so no pass or call of Run's is in flight to arm one", len(armed), armed, wait)
				}
				requireRecheck(t, armed[1], booted)
			}
			loop.letOn(wait)
		default:
		}
		return len(loop.enqueued), settled
	})
	if rest := loop.next(t, "Run's scan loop to rest after its idle report"); rest.armed {
		t.Fatalf("after its idle report Run's scan loop armed its timer for %v, want a rest", rest.at)
	}
	loop.release()
	items, current, _, _, _ := coverage(t, database, configuredIdentity)
	if items != 2 || current != 2 {
		t.Fatalf("coverage = %d items, %d current; want both items embedded once Run is idle", items, current)
	}
	recheck := armedRecheck(t, fake, booted)

	reports := func() [3]int64 { return [3]int64{loop.calls.Load(), idleReports.Load(), parkReports.Load()} }
	statements, reported := counter.Count(), reports()
	fake.Set(recheck.Add(-time.Nanosecond))
	storetest.RequireNoStatementsBecause(t, counter, 7*time.Second, "Run with nothing pending and nothing changing",
		"the reports and the queue's clock account for every timer of Run's on Deps.Clock: the coverage loop parked, the scan loop at rest with no wake waiting, the recheck the one timer armed, and that clock moved to just before it. Neither that state nor that later action reaches a statement from code on no clock of the test, a timer of Run's on the wall clock rather than Deps.Clock or work no state reports, and synctest.Wait cannot hold Run's real Postgres connections; 7 s is retryInterval and 2 s more, so a scan held to the loop's gap on the wall clock falls inside it")
	if made := counter.Count() - statements; made != 0 {
		t.Errorf("Run made %d statements once its clock moved to just before the recheck (%v), want none", made, recheck)
	}
	if now := reports(); now != reported {
		t.Errorf("Run's loops reported again once its clock moved to just before the recheck: the scan loop's waits, its idle reports and the coverage loop's parks went from %v to %v, want no new report", reported, now)
	}
}

func TestAWriteIsEmbeddedOnItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "NTFY", "NTFY-1", "Written before the queue started")
	hub := &pglisten.Hub{Owner: "embedqueue test", Dial: database.Pool.Listener}
	wake := hub.Wake(WakeChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	fake := newQueueClock(t, database)
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, context.Background(), Deps{
		Store:          database,
		Embedder:       newSyncEmbedder(configuredIdentity),
		Wake:           wake,
		coverageParked: closeOnceSettled(parked),
	})
	testwait.Receive(t, "Run's coverage loop to report itself parked", parked)
	loop.rest(t, "Run's scan loop to rest once its boot drain is done")
	if got := pendingCount(t, database); got != 0 {
		t.Fatalf("pending once the scan loop rests = %d, want NTFY-1 embedded at boot", got)
	}

	lastPass := fake.Now()
	runHub(t, hub)
	testwait.Receive(t, "the hub to connect and listen", connected)
	catchUp := loop.next(t, "the scan loop's wait for the scan the hub's catch-up signal earns")
	if want := lastPass.Add(retryInterval); !catchUp.armed || !catchUp.at.Equal(want) {
		t.Fatalf("after the hub's catch-up signal the scan loop reports %v, want its timer armed for %v, retryInterval after its last pass began", catchUp, want)
	}
	loop.fire(catchUp)
	loop.rest(t, "Run's scan loop to rest once the scan the catch-up signal earned has run")
	lastPass = fake.Now()

	insertCommentWithWindow(t, database.Pool, "NTFY-1", "Written while the queue is idle")
	if got := pendingCount(t, database); got != 1 {
		t.Fatalf("pending after the comment = %d, want 1", got)
	}
	written := fake.Now()
	notified := loop.next(t, "the scan loop's wait for the scan the comment's notification earns")
	want := lastPass.Add(retryInterval)
	if written.After(want) {
		want = written
	}
	if !notified.armed || !notified.at.Equal(want) {
		t.Fatalf("after the comment's notification the scan loop reports %v, want its timer armed for %v: the later of the write's moment (%v) and retryInterval after its last pass began (%v)",
			notified, want, written, lastPass)
	}
	if got := pendingCount(t, database); got != 1 {
		t.Fatalf("pending while the scan the notification earned waits for its moment = %d, want the comment still pending: nothing else scans for it", got)
	}
	loop.fire(notified)
	loop.next(t, "the scan loop's next wait, once the scan the notification earned has run")
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending once the scan the comment's notification earned has run = %d, want the comment embedded by it", got)
	}
	loop.release()
}

func TestARetryIsTakenAtItsDueTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	staged := stageDueRow(t, database, "retry", stagedAhead)
	fake := clocktest.New(staged.lapses.Add(-retryInterval - time.Second))
	loop := newScanLoop(fake)
	loop.start(t, t.Context(), Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity)})
	due := loop.next(t, "the retry timer")
	if !due.armed || !due.at.Equal(staged.lapses) || pendingCount(t, database) != 1 {
		t.Fatalf("the retry timer is %v, want %v with one pending item", due, staged.lapses)
	}
	forceEligible(t, database, "comment", staged.id)
	loop.fire(due)
	if rest := loop.next(t, "the next idle wait"); rest.armed || pendingCount(t, database) != 0 {
		t.Fatalf("after retry: wait %v, pending %d", rest, pendingCount(t, database))
	}
}

func TestScanPassReturnsWhenThePendingRowsFallDue(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	fake := newQueueClock(t, db)
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: db, Embedder: newPlaceEmbedder(configuredIdentity), Clock: fake}))
	if next := scanPass(t.Context(), deps); !next.IsZero() {
		t.Fatalf("empty queue: due %v, want none", next)
	}
	retry := stageDueRow(t, db, "retry", stagedAhead)
	if next := scanPass(t.Context(), deps); !next.Equal(retry.lapses) {
		t.Fatalf("pending retry: due %v, want %v", next, retry.lapses)
	}
	fake.Set(retry.lapses.Add(-time.Second))
	if next, want := scanPass(t.Context(), deps), fake.Now().Add(retryInterval); !next.Equal(want) {
		t.Fatalf("retry within the gap: due %v, want %v", next, want)
	}
}

func TestAThrottledScanWaitsAtLeastRetryIntervalBeforeItsNextBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "THSC", "THSC-1", "A title")
	embedder := &fakeEmbedder{err: embedtest.FakeThrottleError{Code: "ThrottlingException"}}
	fake := newQueueClock(t, database)
	start := fake.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: embedder, Clock: fake}))
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		_ = scan(ctx, deps)
	}()
	isPause := func(at time.Time) bool { return !at.Equal(start.Add(callBound)) }
	paused := testwait.Until(t, "the scan's pause after its throttled batch, armed on the queue's clock", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, isPause)
	})
	pause := paused[slices.IndexFunc(paused, isPause)].Sub(start)
	if low, high := retryInterval+retry.Delay(1), retryInterval+retry.Delay(1)+retry.Delay(1)/2; pause < low || pause > high {
		t.Errorf("the scan pauses %v after its first throttled batch, want retryInterval (%v) plus its backoff, %v to %v", pause, retryInterval, low, high)
	}
	cancel()
	testwait.Receive(t, "the scan to return once its context ended", scanned)
	if len(embedder.calls) != 1 {
		t.Errorf("%d embed calls while the scan held its pause, want 1", len(embedder.calls))
	}
}

func TestEnqueueNotifiesOnlyWhenItWritesARow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listening connection: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "listen "+WakeChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	nextPayload := func() string {
		t.Helper()
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for a notification: %v", err)
		}
		if notification.Channel != WakeChannel {
			t.Fatalf("notification on %q, want %q", notification.Channel, WakeChannel)
		}
		return notification.Payload
	}

	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'NOTE-1', $1)`, "First text")
	if payload := nextPayload(); payload != "" {
		t.Errorf("the first write's notification carries %q, want the enqueue's own empty payload", payload)
	}
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'NOTE-1', $1)`, "First text")
	mustExec(t, database.Pool, `select pg_notify($1, 'marker')`, WakeChannel)
	if payload := nextPayload(); payload != "marker" {
		t.Errorf("the notification read after the repeat write carries %q, want the test's marker: a write of the text the row already holds writes no row and announces nothing", payload)
	}
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'NOTE-1', $1)`, "Changed text")
	if payload := nextPayload(); payload != "" {
		t.Errorf("the changed text's notification carries %q, want the enqueue's own empty payload", payload)
	}
}
