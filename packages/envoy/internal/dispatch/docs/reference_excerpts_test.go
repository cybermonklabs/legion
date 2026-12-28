package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func excerptVersionOf(t *testing.T, database *store.Store, document string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select excerpt_version from refs where from_kind = 'artifact' and from_id = $1`, document).Scan(&version); err != nil {
		t.Fatalf("read the excerpt version of %s: %v", document, err)
	}
	return version
}

func excerptFreshnessOf(t *testing.T, database *store.Store, document string) *int {
	t.Helper()
	var version int
	err := database.Pool.QueryRow(context.Background(),
		`select version from reference_excerpt_freshness where artifact_id = $1::uuid`, document).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the excerpt freshness of %s: %v", document, err)
	}
	return &version
}

func TestTheExcerptLeaseHolderPassesOverDocumentsHoldingNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const newer = 25
	documents := make([]string, newer+1)
	for index := range documents {
		documents[index] = createProjectDocument(t, database, fmt.Sprintf("# Document %d\n\nSee dispatch://CORE-%d here.\n", index, index+1))
		if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`,
			documents[index], fmt.Sprintf("CORE-%d", index+1)); err != nil {
			t.Fatalf("index document %d: %v", index, err)
		}
	}
	slices.Sort(documents)
	readable := documents[newer]
	service := newExcerptService(t, database, nil)
	for _, document := range documents[:newer] {
		if err := service.InjectUnknownElementForTest(ctx, document); err != nil {
			t.Fatalf("write an element this build does not know into %s: %v", document, err)
		}
		if err := service.Evict(ctx, document); err != nil {
			t.Fatalf("evict %s: %v", document, err)
		}
		if _, _, err := service.TextWithBlocks(ctx, document); !errors.Is(err, ErrDocNewerContent) {
			t.Fatalf("read %s: %v, want ErrDocNewerContent", document, err)
		}
	}
	for pass, want := range []int{0, 1} {
		if reconciled, full, _, err := service.reconcileReferenceExcerpts(ctx, time.Hour); err != nil || reconciled != want || full != (pass == 0) {
			t.Fatalf("batch %d reconciled %d documents, full %v, err %v; want %d, and only the first batch full", pass+1, reconciled, full, err, want)
		}
	}
	if isOwed(t, database, readable) {
		t.Fatalf("the document after %d documents holding newer content is still owed", newer)
	}
	for _, document := range documents[:newer] {
		if version := excerptVersionOf(t, database, document); version != nil {
			t.Fatalf("a document holding newer content got an excerpt at version %d, want its mention owed", *version)
		}
	}
}

func TestAStaleExcerptLeftByABuildThatStoresNoneIsMarkedAndCutAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	withoutFreshness := createProjectDocument(t, database, "# Document\n\nSee dispatch://CORE-1 here.\n")
	freshnessBehind := createProjectDocument(t, database, "# Document\n\nSee dispatch://CORE-2 here.\n")
	for target, document := range map[string]string{
		"CORE-1": withoutFreshness,
		"CORE-2": freshnessBehind,
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version) values ('artifact', $1, 'issue', $2, 1)
		`, document, target); err != nil {
			t.Fatalf("index %s's mention at version 1: %v", document, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')
		`, document, fmt.Sprintf("# Document\n\nSee dispatch://%s again.\n", target)); err != nil {
			t.Fatalf("write version 2 of %s as a build that stores no excerpt: %v", document, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into reference_excerpt_freshness (artifact_id, version) values ($1::uuid, 1)
	`, freshnessBehind); err != nil {
		t.Fatalf("seed freshness behind latest version: %v", err)
	}
	service := newExcerptService(t, database, nil)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) { service.RunReferenceExcerptReconciliation(ctx, leases, nil, 0) })

	for name, document := range map[string]string{
		"no freshness row": withoutFreshness,
		"freshness behind": freshnessBehind,
	} {
		waitFor(t, 20*time.Second, name+": the excerpt version 1 left behind to be marked owed and cut again at version 2", func() bool {
			version := excerptVersionOf(t, database, document)
			return version != nil && *version == 2
		})
		if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != 2 {
			t.Fatalf("%s: freshness = %v; want 2", name, freshness)
		}
	}
}

type unreadableDocumentStore struct {
	VersionedStore
	unreadable map[string]bool
	reads      *failedReads
}

func newUnreadableDocumentStore(database *store.Store, unreadable ...string) unreadableDocumentStore {
	documents := make(map[string]bool, len(unreadable))
	for _, document := range unreadable {
		documents[document] = true
	}
	return unreadableDocumentStore{VersionedStore: NewPgVersioned(database), unreadable: documents, reads: &failedReads{}}
}

func (s unreadableDocumentStore) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	if s.unreadable[room] {
		s.reads.recordAttempt(room)
		return DocumentStamp{}, errors.New("injected: the store cannot read this document")
	}
	return s.VersionedStore.DocumentStamp(ctx, room)
}

func (s unreadableDocumentStore) DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error) {
	for index, room := range rooms {
		if s.unreadable[room] {
			stamps, err := s.VersionedStore.DocumentStamps(ctx, rooms[:index])
			if err != nil {
				return stamps, err
			}
			s.reads.recordAttempt(room)
			return stamps, errors.New("injected: the store cannot read this document")
		}
	}
	return s.VersionedStore.DocumentStamps(ctx, rooms)
}

func (s unreadableDocumentStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if s.unreadable[room] {
		return LoadedDocument{}, errors.New("injected: the store cannot read this document")
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

type failedReads struct {
	mu       sync.Mutex
	attempts map[string]int
}

func (r *failedReads) recordAttempt(room string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attempts == nil {
		r.attempts = make(map[string]int)
	}
	r.attempts[room]++
}

func (r *failedReads) count(room string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts[room]
}

func owedDocuments(t *testing.T, database *store.Store, n int) []string {
	t.Helper()
	documents := make([]string, n)
	for index := range documents {
		documents[index] = createProjectDocument(t, database, fmt.Sprintf("# Document %d\n\nSee dispatch://CORE-%d here.\n", index, index+1))
		if _, err := database.Pool.Exec(context.Background(), `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`,
			documents[index], fmt.Sprintf("CORE-%d", index+1)); err != nil {
			t.Fatalf("index document %d: %v", index, err)
		}
	}
	sort.Strings(documents)
	return documents
}

func owedMentions(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct from_id from refs where excerpt_version is null order by from_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var owed []string
	for rows.Next() {
		var fromID string
		if err := rows.Scan(&fromID); err != nil {
			t.Fatal(err)
		}
		owed = append(owed, fromID)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return owed
}

func isOwed(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists(select 1 from refs where from_kind = 'artifact' and from_id = $1 and excerpt_version is null)
	`, document).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

func backoffAttempts(t *testing.T, database *store.Store, document string) (version, attempts int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), coalesce(max(attempts), 0) from reference_excerpt_backoff where artifact_id = $1::uuid
	`, document).Scan(&version, &attempts); err != nil {
		t.Fatal(err)
	}
	return version, attempts
}

func backoffRetryAt(t *testing.T, database *store.Store, document string) time.Time {
	t.Helper()
	var retry time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the document's retry: %v", err)
	}
	return retry
}

func newExcerptService(t *testing.T, database *store.Store, persistence VersionedStore) *Service {
	t.Helper()
	return newExcerptServiceTo(t, database, persistence, nil)
}

func newExcerptServiceTo(t *testing.T, database *store.Store, persistence VersionedStore, logger *slog.Logger) *Service {
	t.Helper()
	service := New(Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service
}

func runExcerpts(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the reconciliation to return once its context ended", done)
	})
}

type excerptWait struct {
	at    time.Time
	armed bool
}

func observeExcerptLoop(t *testing.T, service *Service) <-chan excerptWait {
	t.Helper()
	leases := excerptLeases(t, service.store)
	waits := make(chan excerptWait)
	runExcerpts(t, func(ctx context.Context) {
		service.excerptWaiting = func(at time.Time, ok bool) {
			select {
			case waits <- excerptWait{at: at, armed: ok}:
			case <-ctx.Done():
			}
		}
		service.RunReferenceExcerptReconciliation(ctx, leases, nil, 0)
	})
	boot := testwait.Receive(t, "the excerpt loop's boot timer", waits)
	if !boot.armed || !boot.at.IsZero() {
		t.Fatalf("the excerpt loop's first wait = %+v, want an immediate boot pass", boot)
	}
	return waits
}

func runRestingExcerpts(t *testing.T, database *store.Store, service *Service) <-chan struct{} {
	t.Helper()
	rested := make(chan struct{}, 1)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
			minGap:    50 * time.Millisecond,
			retryBase: 200 * time.Millisecond,
			idle: func() {
				select {
				case rested <- struct{}{}:
				default:
				}
			},
		})
	})
	return rested
}

func TestAnUnreadableDocumentIsDeferredAndDoesNotHoldBackItsExcerptBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	documents := owedDocuments(t, database, referenceExcerptBatch)
	first := documents[0]
	persistence := newUnreadableDocumentStore(database, first)
	service := newExcerptService(t, database, persistence)

	reconciled, full, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil {
		t.Fatalf("a batch with one unreadable document failed: %v", err)
	}
	if reconciled != referenceExcerptBatch-1 || !full {
		t.Fatalf("reconciled %d documents, full %v; want the %d the store can read, and a full batch that moved", reconciled, full, referenceExcerptBatch-1)
	}
	if owed := owedMentions(t, database); len(owed) != 1 || owed[0] != first {
		t.Fatalf("owed mentions = %v; want only the unreadable document %q's", owed, first)
	}
	if version, attempts := backoffAttempts(t, database, first); version != 1 || attempts != 1 {
		t.Fatalf("the unreadable document's backoff = version %d, %d attempts; want version 1, 1 attempt", version, attempts)
	}

	reconciled, full, err = service.ReconcileReferenceExcerpts(ctx)
	if err != nil || reconciled != 0 || full {
		t.Fatalf("the next batch = %d documents, full %v, err %v; want nothing to do", reconciled, full, err)
	}
	if attempts := persistence.reads.count(first); attempts != 1 {
		t.Fatalf("the unreadable document was read %d times; want once, its retry not yet due", attempts)
	}
}

func TestADocumentTheExcerptReconciliationCannotRecordIsDeferredAndStaysOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	documents := owedDocuments(t, database, 3)
	refused := documents[1]
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_excerpt_record() returns trigger language plpgsql as $$
		begin
			raise exception 'injected: refs refuses this document''s excerpts';
		end $$`); err != nil {
		t.Fatalf("create the refusing function: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create trigger refuse_excerpt_record before update on refs for each row
		when (old.from_id = '%s') execute function refuse_excerpt_record()`, refused)); err != nil {
		t.Fatalf("create the refusing trigger: %v", err)
	}
	service := newExcerptService(t, database, nil)

	reconciled, _, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil {
		t.Fatalf("a batch with one document it cannot record failed: %v", err)
	}
	if reconciled != len(documents)-1 {
		t.Fatalf("reconciled %d documents; want the %d it could record", reconciled, len(documents)-1)
	}
	if owed := owedMentions(t, database); len(owed) != 1 || owed[0] != refused {
		t.Fatalf("owed mentions = %v; want only the refused document %q's", owed, refused)
	}
	if freshness := excerptFreshnessOf(t, database, refused); freshness != nil {
		t.Fatalf("refused document %q recorded freshness %d; want no freshness row", refused, *freshness)
	}
	for _, document := range documents {
		if document == refused {
			continue
		}
		if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != 1 {
			t.Fatalf("recorded document %q freshness = %v; want 1", document, freshness)
		}
	}
	if version, attempts := backoffAttempts(t, database, refused); version != 1 || attempts != 1 {
		t.Fatalf("the refused document's backoff = version %d, %d attempts; want version 1, 1 attempt", version, attempts)
	}
	if reconciled, full, err := service.ReconcileReferenceExcerpts(ctx); err != nil || reconciled != 0 || full {
		t.Fatalf("the next batch = %d documents, full %v, err %v; want nothing to do", reconciled, full, err)
	}
	if _, attempts := backoffAttempts(t, database, refused); attempts != 1 {
		t.Fatalf("the refused document was tried again before its retry was due: %d attempts", attempts)
	}
}

func TestADocumentTheExcerptReconciliationCannotDeferIsTriedAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	document := owedDocuments(t, database, 1)[0]
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_excerpt_write() returns trigger language plpgsql as $$
		begin
			raise exception 'injected: the database refuses this write';
		end $$;
		create trigger refuse_excerpt_record before update on refs
		for each row execute function refuse_excerpt_write();
		create trigger refuse_excerpt_deferral before insert on reference_excerpt_backoff
		for each row execute function refuse_excerpt_write()`); err != nil {
		t.Fatalf("refuse the document's record and its deferral: %v", err)
	}
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newSeamService(t, Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake})
	waits := observeExcerptLoop(t, service)

	retry := fake.Now().Add(time.Minute)
	if report := testwait.Receive(t, "the pass that could neither record nor defer the document to end", waits); !report.armed || !report.at.Equal(retry) {
		t.Fatalf("after a pass that could neither record nor defer the document the loop reports %+v, want a timer at %v", report, retry)
	}
	if version, attempts := backoffAttempts(t, database, document); attempts != 0 || !isOwed(t, database, document) {
		t.Fatalf("the document's backoff = version %d, %d attempts, or it is not owed; want no row and the mention owed", version, attempts)
	}

	if _, err := database.Pool.Exec(ctx, `drop function refuse_excerpt_write() cascade`); err != nil {
		t.Fatalf("let the database take the writes again: %v", err)
	}
	requireDueAt(t, fake, "the retry of the document with no backoff row", retry)
	fake.Advance(time.Nanosecond)
	if report := testwait.Receive(t, "the retry to end", waits); report.armed {
		t.Errorf("after the retry the loop reports %+v, want it at rest with nothing owed", report)
	}
	if isOwed(t, database, document) {
		t.Error("the document's mention is still owed after the retry")
	}
}

func TestAnUndeferredDocumentIsTriedAgainByTheSoonerOfTheRetryBaseAndTheNextBackoff(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	documents := owedDocuments(t, database, 2)
	undeferred, deferred := documents[0], documents[1]
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	now := fake.Now()
	if err := refs.DeferExcerptsAt(ctx, database.Pool, deferred, 1, time.Minute, time.Hour, &now); err != nil {
		t.Fatalf("defer %s: %v", deferred, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_excerpt_deferral() returns trigger language plpgsql as $$
		begin
			raise exception 'injected: the database refuses this deferral';
		end $$;
		create trigger refuse_excerpt_deferral before insert on reference_excerpt_backoff
		for each row execute function refuse_excerpt_deferral()`); err != nil {
		t.Fatalf("refuse the deferral: %v", err)
	}
	service := newSeamService(t, Deps{Store: database, Persistence: newUnreadableDocumentStore(database, undeferred),
		Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake})

	for _, row := range []struct{ backoff, want time.Duration }{
		{30 * time.Second, 30 * time.Second},
		{2 * time.Hour, time.Minute},
	} {
		if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = $1`, now.Add(row.backoff)); err != nil {
			t.Fatalf("set the next backoff %v away: %v", row.backoff, err)
		}
		if next := service.reconcileExcerptPass(ctx, referenceExcerptSchedule); !next.Equal(now.Add(row.want)) {
			t.Errorf("with another document's backoff %v away the pass asks for its next run at %v, want %v, %v away", row.backoff, next, now.Add(row.want), row.want)
		}
	}
}

func TestAFailingDocumentsExcerptsAreRetriedAtGrowingIntervals(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	failing := owedDocuments(t, database, 1)[0]
	persistence := newUnreadableDocumentStore(database, failing)
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newSeamService(t, Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: fake})
	ctx := testwait.Context(t)
	waits := observeExcerptLoop(t, service)

	const attempts = 4
	for attempt := 1; attempt <= attempts; attempt++ {
		what := fmt.Sprintf("after attempt %d", attempt)
		report := testwait.Receive(t, "the excerpt loop's wait "+what, waits)
		due := backoffRetryAt(t, database, failing)
		if !report.armed || !report.at.Equal(due) {
			t.Fatalf("%s: the excerpt loop reports %+v, want a timer at %v", what, report, due)
		}
		if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
			t.Fatalf("%s: the service's clock has timers due at %v, want only %v", what, armed, due)
		}
		wait := referenceExcerptSchedule.retryBase << (attempt - 1)
		now := fake.Now()
		earliest, latest := now.Add(wait), now.Add(wait+wait/5)
		if due.Before(earliest) || due.After(latest) {
			t.Fatalf("%s: the backoff row is due at %v, want a time in [%v, %v]", what, due, earliest, latest)
		}
		if got := persistence.reads.count(failing); got != attempt {
			t.Fatalf("%s: the failing document was read %d times, want %d", what, got, attempt)
		}
		requireDueAt(t, fake, "the excerpt retry "+what, due)
		service.reconcileExcerptPass(ctx, referenceExcerptSchedule)
		reads := persistence.reads.count(failing)
		_, tried := backoffAttempts(t, database, failing)
		if reads != attempt || tried != attempt {
			t.Fatalf("%s: a pass a nanosecond before the retry was due left the failing document read %d times with %d backoff attempts, want %d and %d", what, reads, tried, attempt, attempt)
		}
		if attempt == attempts {
			break
		}
		fake.Advance(time.Nanosecond)
	}
	if !isOwed(t, database, failing) {
		t.Fatal("the failing document's mention is no longer owed")
	}
}

func TestTwentyFailingDocumentsDoNotHoldBackATwentyFirstsExcerpts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := owedDocuments(t, database, referenceExcerptBatch+1)
	failing, last := documents[:referenceExcerptBatch], documents[referenceExcerptBatch]
	persistence := newUnreadableDocumentStore(database, failing...)
	service := newExcerptService(t, database, persistence)
	for pass, want := range []int{0, 1, 0} {
		if reconciled, full, _, err := service.reconcileReferenceExcerpts(context.Background(), time.Hour); err != nil || reconciled != want || full != (pass == 0) {
			t.Fatalf("batch %d reconciled %d documents, full %v, err %v; want %d, and only the first batch full", pass+1, reconciled, full, err, want)
		}
	}
	if isOwed(t, database, last) {
		t.Fatal("the twenty-first document's mention is still owed")
	}
	for _, document := range failing {
		if attempts := persistence.reads.count(document); attempts != 1 {
			t.Fatalf("failing document %s was read %d times; want once, its retry an hour away", document, attempts)
		}
		if version, attempts := backoffAttempts(t, database, document); version != 1 || attempts != 1 {
			t.Fatalf("failing document %s's backoff = version %d, %d attempts; want version 1, 1 attempt", document, version, attempts)
		}
	}
}

//nolint:paralleltest // it holds the excerpt each owed mention leaves to being stored within 3 s of the wake, and among the package's parallel tests it was not (envoy-go-docs-finalizers job 137379091221).
func TestAMentionOwedAnExcerptWakesTheReconciliation(t *testing.T) {
	database := storetest.Open(t)
	document := owedDocuments(t, database, 1)[0]
	hub := &pglisten.Hub{Owner: "reference excerpts test", Dial: database.Pool.Listener}
	wake := hub.Wake(ExcerptsOwedChannel)
	hubCtx, stopHub := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		hub.Run(hubCtx)
	}()
	testcleanup.Add(t, func() {
		stopHub()
		<-hubDone
	})
	testwait.Receive(t, "the hub to listen", wake)
	service := newExcerptService(t, database, nil)
	leases := excerptLeases(t, database)
	rested := make(chan struct{})
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, wake, excerptSchedule{minGap: 50 * time.Millisecond, retryBase: time.Minute, idle: sync.OnceFunc(func() { close(rested) })})
	})
	testwait.Receive(t, "the reconciliation to rest once its boot pass has ended", rested)
	waitFor(t, 10*time.Second, "the boot pass to store the excerpt", func() bool { return !isOwed(t, database, document) })

	ctx := context.Background()
	for name, leaveOwed := range map[string]func() error{
		"ClearExcerpts": func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				refs.ClearExcerpts(b, document)
				return nil
			}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		},
		"a direct update": func() error {
			_, err := database.Pool.Exec(ctx, `update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`, document)
			return err
		},
	} {
		if err := leaveOwed(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !isOwed(t, database, document) {
			t.Fatalf("%s left nothing owed", name)
		}
		waitFor(t, 3*time.Second, "the excerpt "+name+" left owed to be stored", func() bool { return !isOwed(t, database, document) })
	}
}
