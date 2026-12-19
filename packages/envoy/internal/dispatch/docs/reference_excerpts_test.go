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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// excerptVersionOf is the excerpt_version of the mention document writes, or nil while it is owed.
func excerptVersionOf(t *testing.T, database *store.Store, document string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select excerpt_version from refs where from_kind = 'artifact' and from_id = $1`, document).Scan(&version); err != nil {
		t.Fatalf("read the excerpt version of %s: %v", document, err)
	}
	return version
}

// excerptFreshnessOf is the version recorded in reference_excerpt_freshness for document, or nil
// when it has no row.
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

// Two builds serve one database during a release, and the build holding the reference-excerpts
// lease cannot read a document holding an element only the newer build knows. It defers such a
// document and leaves its mentions owed, for a build that reads it, and its batches move past
// it: twenty-five such documents, more than one batch, sort before a document it reads, and that
// document still gets its excerpt.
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
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{minGap: 100 * time.Millisecond, retryBase: time.Hour})
	})

	waitFor(t, 20*time.Second, fmt.Sprintf("the document after %d documents holding newer content to be reconciled", newer),
		func() bool { return !isOwed(t, database, readable) })
	for _, document := range documents[:newer] {
		if version := excerptVersionOf(t, database, document); version != nil {
			t.Fatalf("a document holding newer content got an excerpt at version %d, want its mention owed", *version)
		}
	}
}

// A version a build that stores no excerpt wrote leaves its mentions' excerpts behind, and the
// first pass each process runs marks them owed and cuts them again - both for a document with no
// freshness row and for one whose freshness row is behind its latest version: two builds serve one
// database during every release, and the build that stores none is the one the deploy replaces.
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
	runExcerpts(t, func(ctx context.Context) { service.RunReferenceExcerptReconciliation(ctx, leases, nil) })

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

// unreadableDocumentStore fails every read of the documents in unreadable with an error that is
// neither of the two the reconciliation records as no block (ErrDocumentUnloadable,
// ErrDocOutsideSchema), and counts the attempts to read each of them.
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

// DocumentStamps reads the rooms in order, as PgVersioned.DocumentStamps answers them: the
// stamps before the first unreadable room, and that room's injected failure.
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

// failedReads counts failed stamp reads. A cold read reads the stamp once, and a failing stamp
// ends that attempt before the load.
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

// owedDocuments commits n project documents, each with one mention owed an excerpt, and returns
// them in the id order the reconciliation reads them in.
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

// owedMentions lists, in id order, the documents with a mention still owed an excerpt.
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

// isOwed reports whether the document has a mention still owed an excerpt.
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

// backoffAttempts is how many failures the document's backoff row counts, at which version; zero
// attempts when it has none.
func backoffAttempts(t *testing.T, database *store.Store, document string) (version, attempts int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), coalesce(max(attempts), 0) from reference_excerpt_backoff where artifact_id = $1::uuid
	`, document).Scan(&version, &attempts); err != nil {
		t.Fatal(err)
	}
	return version, attempts
}

// backoffRetryAt is when the document's backoff row falls due (next_attempt_at); the row has to be
// there.
func backoffRetryAt(t *testing.T, database *store.Store, document string) time.Time {
	t.Helper()
	var retry time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the document's retry: %v", err)
	}
	return retry
}

// newExcerptService is a document service on database reading documents through persistence (the
// database's own when nil).
func newExcerptService(t *testing.T, database *store.Store, persistence VersionedStore) *Service {
	t.Helper()
	return newExcerptServiceTo(t, database, persistence, nil)
}

// newExcerptServiceTo is newExcerptService writing its lines to logger (Deps.Logger), its loop's
// lease lines among them; nil writes them where the default logger points as each is written.
func newExcerptServiceTo(t *testing.T, database *store.Store, persistence VersionedStore, logger *slog.Logger) *Service {
	t.Helper()
	service := New(Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service
}

// newExcerptServiceOn is newExcerptService on serviceClock (Deps.Clock), shut down through the
// shared wait (newSeamService).
func newExcerptServiceOn(t *testing.T, database *store.Store, persistence VersionedStore, serviceClock clock.Clock) *Service {
	t.Helper()
	return newSeamService(t, Deps{Store: database, Persistence: persistence, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: serviceClock})
}

// runExcerpts runs the reconciliation loop run until the test ends, and fails the test if it does
// not return promptly once its context ends.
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
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the reconciliation did not return within 10s of its context ending")
		}
	})
}

// excerptWait is one wait excerptWaiting reports: the moment the timer is armed for, if armed.
type excerptWait struct {
	at    time.Time
	armed bool
}

// observeExcerptLoop starts the reconciliation loop on service, checks the loop's immediate boot
// pass and returns each wait after it.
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
		service.RunReferenceExcerptReconciliation(ctx, leases, nil)
	})
	boot := testwait.Receive(t, "the excerpt loop's boot timer", waits)
	if !boot.armed || !boot.at.IsZero() {
		t.Fatalf("the excerpt loop's first wait = %+v, want an immediate boot pass", boot)
	}
	return waits
}

// runRestingExcerpts runs service's reconciliation loop with no wake until the test ends
// (runExcerpts), its passes at least 50 ms apart and its retries based at 200 ms (excerptSchedule),
// and answers a channel that takes the loop's report that it rests (excerptSchedule.idle) without
// blocking it, so neither the loop nor its cleanup waits on it.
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

// One document the reconciliation cannot read for any other reason than the two it records as no
// block is deferred; the other nineteen of its batch still get their excerpts, and the batch
// reports no error, so the document that sorts first never holds the rest back. The next batch
// leaves it alone until its retry is due rather than reading it again.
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
	// These documents have a version row and no stored Yjs state, so the reconciliation reads no
	// blocks and records each mention with no excerpt: recorded is excerpt_version set, owed null.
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

// A document the reconciliation reads but cannot record - here a trigger refuses its refs rows'
// update - is deferred and stays owed; the others of its batch are recorded, the batch reports no
// error, and the next batch does not try it again before its retry is due.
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

// A document that keeps failing is tried again only when the loop's one timer reaches the
// backoff row's due time. The wait doubles after each failure, with up to a fifth more of jitter.
func TestAFailingDocumentsExcerptsAreRetriedAtGrowingIntervals(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	failing := owedDocuments(t, database, 1)[0]
	persistence := newUnreadableDocumentStore(database, failing)
	fake := clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newExcerptServiceOn(t, database, persistence, fake)
	ctx := testwait.Context(t)
	waits := observeExcerptLoop(t, service)

	const attempts = 4 // The boot pass and three retries.
	for attempt := 1; attempt <= attempts; attempt++ {
		what := fmt.Sprintf("after attempt %d", attempt)
		report := testwait.Receive(t, "the excerpt loop's wait "+what, waits)
		var due time.Time
		if err := database.Pool.QueryRow(ctx, `
			select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid
		`, failing).Scan(&due); err != nil {
			t.Fatalf("%s: read the failing document's retry: %v", what, err)
		}
		if !report.armed || !report.at.Equal(due) {
			t.Fatalf("%s: the excerpt loop reports %+v, want a timer at %v", what, report, due)
		}
		if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
			t.Fatalf("%s: the service's clock has timers due at %v, want only %v", what, armed, due)
		}
		// refs.DeferExcerptsAt stamps the deferral from the fake's reading at the time of
		// the deferral (to database microsecond precision), plus wait * (1 + 0.2 * random()).
		// The fake stands still throughout each pass at an exact microsecond.
		wait := referenceExcerptSchedule.retryBase << (attempt - 1)
		now := fake.Now()
		earliest, latest := now.Add(wait), now.Add(wait+wait/5)
		if due.Before(earliest) || due.After(latest) {
			t.Fatalf("%s: the backoff row is due at %v, want a time in [%v, %v]", what, due, earliest, latest)
		}
		if got := persistence.reads.count(failing); got != attempt {
			t.Fatalf("%s: the failing document was read %d times, want %d", what, got, attempt)
		}
		if attempt == attempts {
			break
		}
		requireDueAt(t, fake, "the excerpt retry "+what, due)
		fake.Advance(time.Nanosecond)
	}
	if !isOwed(t, database, failing) {
		t.Fatal("the failing document's mention is no longer owed")
	}
}

// Twenty documents that fail, sorting before a twenty-first, fill one batch; deferring them lets
// the next batch reach the twenty-first at once, and none of the twenty is read again before its
// retry is due.
func TestTwentyFailingDocumentsDoNotHoldBackATwentyFirstsExcerpts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := owedDocuments(t, database, referenceExcerptBatch+1)
	failing, last := documents[:referenceExcerptBatch], documents[referenceExcerptBatch]
	persistence := newUnreadableDocumentStore(database, failing...)
	service := newExcerptService(t, database, persistence)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{minGap: 100 * time.Millisecond, retryBase: time.Hour})
	})

	waitFor(t, 10*time.Second, "the twenty-first document's excerpt", func() bool { return !isOwed(t, database, last) })
	time.Sleep(500 * time.Millisecond)
	for _, document := range failing {
		if attempts := persistence.reads.count(document); attempts != 1 {
			t.Fatalf("failing document %s was read %d times; want once, its retry an hour away", document, attempts)
		}
		if version, attempts := backoffAttempts(t, database, document); version != 1 || attempts != 1 {
			t.Fatalf("failing document %s's backoff = version %d, %d attempts; want version 1, 1 attempt", document, version, attempts)
		}
	}
}

// Once the reconciliation has stored every owed excerpt, it makes no statement at all - no batch
// on a timer, no lease attempt - over a window longer than the two-second step the timer it
// replaced took, and its last pass asked for no timer.
func TestTheExcerptReconciliationMakesNoStatementOnceDrained(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := owedDocuments(t, database, 3)
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	service := newExcerptService(t, counted, nil)
	leases := excerptLeases(t, counted)
	runExcerpts(t, func(ctx context.Context) { service.RunReferenceExcerptReconciliation(ctx, leases, nil) })

	waitFor(t, 15*time.Second, "every owed excerpt stored", func() bool { return len(owedMentions(t, database)) == 0 })
	storetest.AwaitQuiet(t, counter, time.Second, 10*time.Second)
	storetest.RequireNoStatements(t, counter, 3*time.Second, "the reconciliation with nothing owed")
	if next := service.reconcileExcerptPass(context.Background(), referenceExcerptSchedule); !next.IsZero() {
		t.Fatalf("a pass with nothing owed asked to run again at %v; want no timer", next)
	}
	for _, document := range documents {
		if version, attempts := backoffAttempts(t, database, document); attempts != 0 {
			t.Fatalf("recorded document %s holds a backoff row (version %d, %d attempts)", document, version, attempts)
		}
	}
}

// A mention left owed while the reconciliation is idle wakes it through its notification on a
// real pglisten.Hub, and its excerpt is stored within 3 seconds: one ClearExcerpts leaves, and
// one an old-style direct update leaves, as the previous release's code and rebuild-refs write
// them, with no call in Go to announce them.
func TestAMentionOwedAnExcerptWakesTheReconciliation(t *testing.T) {
	// Not parallel: it holds the excerpt each owed mention leaves to being stored within 3 s of the
	// wake, and among the package's parallel tests it was not (envoy-go-docs-finalizers job
	// 137379091221).
	database := storetest.Open(t)
	document := owedDocuments(t, database, 1)[0]
	hub := &pglisten.Hub{Owner: "reference excerpts test", Dial: database.Pool.Listener}
	wake := hub.Wake(ExcerptsOwedChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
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
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	service := newExcerptService(t, counted, nil)
	leases := excerptLeases(t, counted)
	started := time.Now()
	runExcerpts(t, func(ctx context.Context) { service.RunReferenceExcerptReconciliation(ctx, leases, wake) })
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("the hub did not connect within 10s")
	}
	waitFor(t, 10*time.Second, "the boot pass to store the excerpt", func() bool { return !isOwed(t, database, document) })
	// The hub's signal after its LISTEN earns one more pass, no sooner than the gap after the
	// boot pass began; after it the loop is idle.
	time.Sleep(time.Until(started.Add(referenceExcerptSchedule.minGap + time.Second)))
	storetest.AwaitQuiet(t, counter, 500*time.Millisecond, 10*time.Second)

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
