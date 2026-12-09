package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A document's mentions are owed an excerpt until one is recorded at its latest version; once
// recorded, the reconciliation's drift query finds nothing, and the document's freshness is that
// version. A version written with no record - which no writer of either build writes, and a binary
// predating the excerpts did - leaves the freshness behind the latest version, and
// MarkStaleExcerpts makes the rows stamped below it owed again without dropping the excerpt the
// route still serves, and leaves the freshness behind while they are owed, for the recorder of the
// latest version; a second marking owes nothing. No backoff row stands, so the drift is read at the
// database's now(), as the reconciliation reads it. That the query reads refs only through the
// partial index that holds the owed rows and a probe of refs_pkey per document owed whole, never
// every document's mentions, is TestTheDriftQueryAtAMomentReadsRefsThroughItsIndexesAlone's to
// hold.
func TestOwedExcerptsAreFoundThroughTheDriftIndexAndRecordedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]')`, document); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Extract("see dispatch://CORE-1 and dispatch://CORE-2", text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil)
	if err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 1}) {
		t.Fatalf("drift before recording = %#v, %v; want the document at version 1", drifted, err)
	}
	excerpt := model.GraphExcerpt{BlockID: "b1", Text: "see dispatch://CORE-1"}
	moved, err := RecordExcerpts(ctx, database.Pool, document, 1, map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: excerpt})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	// CORE-1 was answered with the document's name and now shows its block; CORE-2 lies in no
	// block, so it is answered with the document's name still and did not move.
	if want := []Target{{Kind: "issue", ID: "CORE-1"}}; !slices.Equal(moved, want) {
		t.Fatalf("moved by the first record = %#v, want %#v", moved, want)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil); err != nil || len(drifted) != 0 {
		t.Fatalf("drift after recording = %#v, %v; want none", drifted, err)
	}
	if stored, err := StoredExcerpts(ctx, database.Pool, model.Actor{}, "issue", "CORE-1"); err != nil || stored[document] != excerpt {
		t.Fatalf("stored = %#v, %v; want %#v", stored, err, excerpt)
	}
	if stored, _ := StoredExcerpts(ctx, database.Pool, model.Actor{}, "issue", "CORE-2"); len(stored) != 0 {
		t.Fatalf("a mention in no block stored %#v; want none", stored)
	}
	requireFreshness(t, database.Pool, "the record of version 1", document, 1)

	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2 with no record, as an older binary would: %v", err)
	}
	if marked, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 2 {
		t.Fatalf("marked stale = %d, %v; want both mentions", marked, err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil); err != nil || len(drifted) != 1 || drifted[0].Version != 2 {
		t.Fatalf("drift after an older binary's version = %#v, %v; want the document at version 2", drifted, err)
	}
	if stored, _ := StoredExcerpts(ctx, database.Pool, model.Actor{}, "issue", "CORE-1"); len(stored) != 0 {
		t.Fatalf("a mention owed an excerpt serves %#v; want no stored excerpt", stored)
	}
	requireFreshness(t, database.Pool, "the marking", document, 1)
	if marked, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 0 {
		t.Fatalf("marking again = %d, %v; want none, owed rows being not stale", marked, err)
	}
}

// owedDocument commits a document at version 1 whose one mention, of CORE-1, is owed an excerpt.
func owedDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'CORE project', 'alice') on conflict (key) do nothing`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	document, _ := createReferenceArtifact(t, tx, "", "CORE", slug)
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]')`, document); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Extract("see dispatch://CORE-1", text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return document
}

// backoffOf reads the document's backoff row: its version, its attempts, and how far after at,
// the moment it was deferred at, its next attempt falls.
func backoffOf(t *testing.T, database *store.Store, document string, at time.Time) (version, attempts int, wait time.Duration) {
	t.Helper()
	var seconds float64
	if err := database.Pool.QueryRow(context.Background(), `
		select version, attempts, extract(epoch from next_attempt_at - $2::timestamptz)::float8
		from reference_excerpt_backoff where artifact_id = $1::uuid
	`, document, at).Scan(&version, &attempts, &seconds); err != nil {
		t.Fatalf("read the backoff of %s: %v", document, err)
	}
	return version, attempts, time.Duration(seconds * float64(time.Second))
}

// A document the reconciliation defers is left out of the drift until its next attempt falls
// due, and each failure at one version waits twice as long as the one before, plus at most a
// fifth again, up to the ceiling; the attempt count is held where the doubling would leave double
// precision. The earliest due time is the reconciliation's next retry. A deferral at a version
// the document has since replaced holds nothing back, and the next failure counts from one.
//
// Every statement is handed one fixed moment in place of the database's now(), so each wait is
// read exactly from the moment it counts from and the test waits out no backoff. That moment is
// months off the database's clock, so a statement that read now() in place of the moment it is
// handed would hold the document back, list it, or measure its wait wrongly.
func TestADeferredDocumentWaitsOutAGrowingBackoffKeyedByItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	at := time.Date(2026, 3, 2, 14, 0, 0, 0, time.UTC)
	const base, ceiling = time.Hour, 6 * time.Hour
	for attempt, want := range []time.Duration{base, 2 * base, 4 * base, ceiling} {
		if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &at); err != nil {
			t.Fatalf("defer %d: %v", attempt+1, err)
		}
		version, attempts, wait := backoffOf(t, database, document, at)
		if version != 1 || attempts != attempt+1 || wait < want || wait > want+want/5 {
			t.Fatalf("after failure %d: version %d, attempts %d, next in %v; want version 1, attempts %d, next in [%v, %v]",
				attempt+1, version, attempts, wait, attempt+1, want, want+want/5)
		}
		if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 0 {
			t.Fatalf("drift while deferred = %#v, %v; want none", drifted, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set attempts = 5000`); err != nil {
		t.Fatal(err)
	}
	if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &at); err != nil {
		t.Fatalf("defer after many failures: %v", err)
	}
	if _, attempts, wait := backoffOf(t, database, document, at); attempts != 5001 || wait < ceiling || wait > ceiling+ceiling/5 {
		t.Fatalf("after many failures: attempts %d, next in %v; want 5001 and the ceiling", attempts, wait)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || !owed || wait != due.Sub(at) {
		t.Fatalf("next retry from %v = %v (owed %t), %v; want owed, %v, the wait to the deferred document's %v",
			at, wait, owed, err, due.Sub(at), due)
	}

	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = $1::timestamptz - interval '1 second'`, at); err != nil {
		t.Fatal(err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 1, BackedOff: true}) {
		t.Fatalf("drift once due = %#v, %v; want the document, backed off", drifted, err)
	}

	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = $1::timestamptz + interval '1 hour'`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 2, BackedOff: true}) {
		t.Fatalf("drift after a new version = %#v, %v; want the document at version 2, its old row no hold", drifted, err)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || owed || wait != 0 {
		t.Fatalf("next retry with only an older version's row = %v (owed %t), %v; want none", wait, owed, err)
	}
	if err := DeferExcerptsAt(ctx, database.Pool, document, 2, base, ceiling, &at); err != nil {
		t.Fatalf("defer version 2: %v", err)
	}
	if version, attempts, wait := backoffOf(t, database, document, at); version != 2 || attempts != 1 || wait < base || wait > base+base/5 {
		t.Fatalf("after version 2's first failure: version %d, attempts %d, next in %v; want version 2, attempts 1, the base", version, attempts, wait)
	}
	if err := ClearExcerptBackoff(ctx, database.Pool, document); err != nil {
		t.Fatalf("clear: %v", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from reference_excerpt_backoff`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("backoff rows after clearing = %d, %v; want none", rows, err)
	}
}

// A backoff row outlives its failure when a later version write cuts the document's excerpts
// itself; reading the next retry drops it, and a document that owes nothing sets no retry.
func TestTheNextRetryDropsTheBackoffOfADocumentThatOwesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	settled, owed := owedDocument(t, database, "settled"), owedDocument(t, database, "owed")
	for _, document := range []string{settled, owed} {
		if err := DeferExcerptsAt(ctx, database.Pool, document, 1, time.Hour, 6*time.Hour, nil); err != nil {
			t.Fatalf("defer %s: %v", document, err)
		}
	}
	if _, err := RecordExcerpts(ctx, database.Pool, settled, 1, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, owed).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.Equal(due) {
		t.Fatalf("next retry = %v, %v; want the owed document's %v", next, err, due)
	}
	var left []string
	rows, err := database.Pool.Query(ctx, `select artifact_id::text from reference_excerpt_backoff`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	rows.Close()
	if len(left) != 1 || left[0] != owed {
		t.Fatalf("backoff rows left = %v; want only the owed document %s", left, owed)
	}
	if _, err := RecordExcerpts(ctx, database.Pool, owed, 1, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.IsZero() {
		t.Fatalf("next retry with nothing owed = %v, %v; want none", next, err)
	}
}

// NextExcerptRetry, the form the reconciliation reads in production (docs'
// reconcileExcerptPass), counts no backoff row of a version older than the document's
// latest: that document is listed now, so it sets no retry. NextExcerptRetryAt holds the same
// rule in a copy of the query of its own, so each form is held to it. No clock decides the
// verdict: the row is the document's own until version 2 is written, and an older version's after.
func TestTheNextRetryCountsNoBackoffOfAnOlderVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	if err := DeferExcerptsAt(ctx, database.Pool, document, 1, time.Hour, 6*time.Hour, nil); err != nil {
		t.Fatalf("defer version 1: %v", err)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&due); err != nil {
		t.Fatalf("read the deferral's next attempt: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.Equal(due) {
		t.Fatalf("next retry with version 1's own backoff = %v, %v; want its %v", next, err, due)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.IsZero() {
		t.Fatalf("next retry with only an older version's row = %v, %v; want none", next, err)
	}
}

// owedChannel is the channel a mention left owed an excerpt announces itself on, written out here
// rather than read from internal/dispatch/docs's ExcerptsOwedChannel: the name is the contract
// between migration 0153's trigger and every reader of it, and a test that took it from one reader
// would still pass if the trigger and that reader moved together. probeChannel is this test's own,
// which no migration and no production reader knows.
const (
	owedChannel  = "dispatch_excerpts_owed"
	probeChannel = "refs_excerpt_probe"
)

// Every artifact mention left owed an excerpt announces itself on dispatch_excerpts_owed at
// commit, however it got there - inserted with none, or cleared by ClearExcerpts or a direct
// update as the previous release's code does - and nothing else does: recording an excerpt, or a
// mention another kind of node writes, which holds no excerpt.
func TestAMentionLeftOwedAnExcerptNotifies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	for _, channel := range []string{owedChannel, probeChannel} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	// next is the channel of the next notification this session is sent. Postgres hands a
	// listening session its notifications in the order the transactions that queued them
	// committed, so a write that must announce nothing is proved by the probe committed after it
	// arriving next (silent): the test waits for an event rather than for a stretch of clock in
	// which no event came, which a loaded machine stretches past any bound.
	waited := testwait.Context(t)
	next := func() string {
		t.Helper()
		notification, err := listener.WaitForNotification(waited)
		if err != nil {
			t.Fatalf("wait for the next notification: %v", err)
		}
		return notification.Channel
	}
	silent := func(name string, write func() error) {
		t.Helper()
		if err := write(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, probeChannel); err != nil {
			t.Fatalf("send the probe after %s: %v", name, err)
		}
		if channel := next(); channel != probeChannel {
			t.Fatalf("%s announced itself on %s; want nothing before the probe", name, channel)
		}
	}
	document := owedDocument(t, database, "design")
	record := func() error { _, err := RecordExcerpts(ctx, database.Pool, document, 1, nil); return err }
	if channel := next(); channel != owedChannel {
		t.Fatalf("an inserted mention owed an excerpt announced itself on %s, want %s", channel, owedChannel)
	}
	silent("recording its excerpt", record)
	silent("a comment's mention", func() error {
		_, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', gen_random_uuid()::text, 'issue', 'CORE-1')`)
		return err
	})
	for name, clear := range map[string]func() error{
		"ClearExcerpts": func() error { return clearExcerptsOnPool(ctx, database.Pool, document) },
		"a direct update": func() error {
			_, err := database.Pool.Exec(ctx, `update refs set excerpt_version = null where from_id = $1`, document)
			return err
		},
	} {
		silent("recording its excerpt before "+name, record)
		if err := clear(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if channel := next(); channel != owedChannel {
			t.Fatalf("%s left a mention owed and announced itself on %s, want %s", name, channel, owedChannel)
		}
	}
}

// A version write names the targets whose excerpt it moved (RecordExcerpts): a version
// that rewrites the block a kept mention sits in moves that mention's excerpt and no other's, and
// one that writes the same excerpts again moves nothing. Each version is written before it is
// recorded, as a version write records the latest version, and a row is written only where its
// cut moved, so each keeps the stamp of the version that last moved it.
func TestRecordExcerptsReportsTheMentionsWhoseExcerptMoved(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Extract("see dispatch://CORE-1, later dispatch://CORE-2", text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	core1, core2 := Target{Kind: "issue", ID: "CORE-1"}, Target{Kind: "issue", ID: "CORE-2"}
	record := func(version int, excerpts map[Target]model.GraphExcerpt) []Target {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'a version', '[]')`, document, version); err != nil {
			t.Fatalf("write version %d: %v", version, err)
		}
		moved, err := RecordExcerpts(ctx, database.Pool, document, version, excerpts)
		if err != nil {
			t.Fatalf("record version %d: %v", version, err)
		}
		return moved
	}
	first := map[Target]model.GraphExcerpt{
		core1: {BlockID: "b1", Text: "see dispatch://CORE-1"},
		core2: {BlockID: "b2", Text: "later dispatch://CORE-2"},
	}
	if moved := record(1, first); !slices.Equal(moved, []Target{core1, core2}) {
		t.Fatalf("moved by the first record = %#v, want both mentions", moved)
	}
	rewritten := map[Target]model.GraphExcerpt{
		core1: {BlockID: "b1", Text: "now see dispatch://CORE-1"},
		core2: first[core2],
	}
	if moved := record(2, rewritten); !slices.Equal(moved, []Target{core1}) {
		t.Fatalf("moved by a rewritten block = %#v, want CORE-1 alone", moved)
	}
	if moved := record(3, rewritten); len(moved) != 0 {
		t.Fatalf("moved by unchanged blocks = %#v, want none", moved)
	}
	// A mention moved into another block keeps its text but jumps elsewhere, which moves it too.
	reblocked := map[Target]model.GraphExcerpt{
		core1: rewritten[core1],
		core2: {BlockID: "b3", Text: first[core2].Text},
	}
	if moved := record(4, reblocked); !slices.Equal(moved, []Target{core2}) {
		t.Fatalf("moved by a mention's new block = %#v, want CORE-2 alone", moved)
	}
	rows := documentRows(t, database.Pool, document)
	if got, want := rows["CORE-1"].excerpt, stamped(2, rewritten[core1]); got != want {
		t.Errorf("after version 4 the mention of CORE-1 holds %+v; want version 2's cut, unchanged since, %+v", got, want)
	}
	if got, want := rows["CORE-2"].excerpt, stamped(4, reblocked[core2]); got != want {
		t.Errorf("after version 4 the mention of CORE-2 holds %+v; want version 4's new block, %+v", got, want)
	}
	requireFreshness(t, database.Pool, "version 4", document, 4)
}

// A mention's excerpt is written when it is owed (excerpt_version null), or stamped below the
// version recorded with a cut that differs from the version's where the document's freshness is
// behind that version, and kept otherwise: a row stamped below the version whose cut is unchanged
// keeps its stamp, since it holds the version's cut already, and a row that already holds this
// version's excerpt keeps it, since a re-index of a version already indexed - the block index of
// a document owed one, the forms drain - reads the same text, and the excerpt that version's write
// stored was cut as the block's own row was, so a cut that moved since never rewrites the
// mention's excerpt and leaves the block's as it was. The record moves the freshness to the
// version.
func TestRecordExcerptsKeepsAnExcerptOfTheSameVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]')
	`, document); err != nil {
		t.Fatalf("write the document's versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'CORE-1', null, null, null),
			('artifact', $1, 'issue', 'CORE-2', 1, 'b2', 'the cut of version 1'),
			('artifact', $1, 'issue', 'CORE-3', 2, 'b3', 'the cut version 2 stored'),
			('artifact', $1, 'issue', 'CORE-4', 1, 'b4', 'a cut version 2 keeps')
	`, document); err != nil {
		t.Fatalf("write the document's mentions: %v", err)
	}

	moved, err := RecordExcerpts(ctx, tx, document, 2, map[Target]model.GraphExcerpt{
		{Kind: "issue", ID: "CORE-1"}: {BlockID: "b1", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-2"}: {BlockID: "b2", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-3"}: {BlockID: "b3", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-4"}: {BlockID: "b4", Text: "a cut version 2 keeps"},
	})
	if err != nil {
		t.Fatalf("record version 2: %v", err)
	}

	if want := []Target{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}}; !slices.Equal(moved, want) {
		t.Fatalf("moved = %#v, want the owed mention and the older one, %#v", moved, want)
	}
	rows, err := tx.Query(ctx, `
		select to_id || ' v' || excerpt_version || ' ' || excerpt_text from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, document)
	if err != nil {
		t.Fatalf("read the excerpts: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the excerpts: %v", err)
	}
	if want := []string{"CORE-1 v2 a new cut", "CORE-2 v2 a new cut", "CORE-3 v2 the cut version 2 stored", "CORE-4 v1 a cut version 2 keeps"}; !slices.Equal(stored, want) {
		t.Fatalf("the excerpts are %q, want %q", stored, want)
	}
	requireFreshness(t, tx, "the record of version 2", document, 2)
}

// The write phase's two halves of RecordExcerpts keep its rule: ExcerptsMoved names the owed
// mention and the older one whose cut changed, and the update QueueRecordExcerpts queues writes
// those two, keeps the one already holding this version's excerpt, and keeps the older one whose
// cut is unchanged at its stamp.
func TestQueuedExcerptsKeepAnExcerptOfTheSameVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]')
	`, document); err != nil {
		t.Fatalf("write the document's versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'CORE-1', null, null, null),
			('artifact', $1, 'issue', 'CORE-2', 1, 'b2', 'the cut of version 1'),
			('artifact', $1, 'issue', 'CORE-3', 2, 'b3', 'the cut version 2 stored'),
			('artifact', $1, 'issue', 'CORE-4', 1, 'b4', 'a cut version 2 keeps')
	`, document); err != nil {
		t.Fatalf("write the document's mentions: %v", err)
	}
	held := []Target{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}, {Kind: "issue", ID: "CORE-3"}, {Kind: "issue", ID: "CORE-4"}}
	excerpts := map[Target]model.GraphExcerpt{
		held[0]: {BlockID: "b1", Text: "a new cut"},
		held[1]: {BlockID: "b2", Text: "a new cut"},
		held[2]: {BlockID: "b3", Text: "a new cut"},
		held[3]: {BlockID: "b4", Text: "a cut version 2 keeps"},
	}

	moved, err := ExcerptsMoved(ctx, tx, document, 2, held, excerpts)
	if err != nil {
		t.Fatalf("work out what version 2 moves: %v", err)
	}
	if want := held[:2]; !slices.Equal(moved, want) {
		t.Fatalf("moved = %#v, want the owed mention and the older one, %#v", moved, want)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueRecordExcerpts(b, document, 2, excerpts)
		return nil
	}); err != nil {
		t.Fatalf("record version 2: %v", err)
	}
	rows, err := tx.Query(ctx, `
		select to_id || ' v' || excerpt_version || ' ' || excerpt_text from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, document)
	if err != nil {
		t.Fatalf("read the excerpts: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the excerpts: %v", err)
	}
	if want := []string{"CORE-1 v2 a new cut", "CORE-2 v2 a new cut", "CORE-3 v2 the cut version 2 stored", "CORE-4 v1 a cut version 2 keeps"}; !slices.Equal(stored, want) {
		t.Fatalf("the excerpts are %q, want %q", stored, want)
	}
	requireFreshness(t, tx, "the queued record of version 2", document, 2)
}

// ClearExcerpts runs as the owner inside the write's transaction, as QueueRecordExcerpts does, so
// a version with no rendering clears the excerpt of a document's reference whose far end the
// writer does not see.
func TestClearExcerptsClearsAReferenceWhoseFarEndTheWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "OPEN")
	createReferenceProject(t, tx, "HUSH")
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'HUSH'`); err != nil {
		t.Fatalf("make HUSH private: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('OPEN-1', 'OPEN', 1, 'Open', '{"kind":"user","id":"alice"}', 'U1'),
			('HUSH-1', 'HUSH', 1, 'Hush', '{"kind":"user","id":"alice"}', 'U1')
	`); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	document, _ := createReferenceArtifact(t, tx, "OPEN-1", "OPEN", "spec")
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'OPEN-1', 1, 'b1', 'open cut'),
			('artifact', $1, 'issue', 'HUSH-1', 1, 'b2', 'hush cut')
	`, document); err != nil {
		t.Fatalf("seed refs with excerpts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Bob sees OPEN alone while HUSH is private: under the request role, refs' policy hides the
	// row to HUSH-1, so ClearExcerpts must clear it as the owner.
	bobCtx := store.WithViewer(ctx, model.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}, AnyPrivate: true})
	request := storetest.Request(t, database)
	reqTx, err := request.Pool.Begin(bobCtx)
	if err != nil {
		t.Fatalf("begin as bob: %v", err)
	}
	defer reqTx.Rollback(bobCtx)
	// The premise: bob's transaction reads the row to OPEN-1 alone, so the clear below reaches
	// the row to HUSH-1 only as the owner.
	var seen int
	if err := reqTx.QueryRow(bobCtx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, document).Scan(&seen); err != nil || seen != 1 {
		t.Fatalf("bob reads %d of the document's refs under the request role (%v), want 1, OPEN-1's alone", seen, err)
	}
	if err := store.RunWrite(bobCtx, reqTx, func(b *store.WriteBatch) error {
		ClearExcerpts(b, document)
		return nil
	}); err != nil {
		t.Fatalf("clear excerpts as bob: %v", err)
	}
	if err := reqTx.Commit(bobCtx); err != nil {
		t.Fatalf("commit bob's clear: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		select to_id, excerpt_version from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, document)
	if err != nil {
		t.Fatalf("read refs: %v", err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var toID string
		var version *int
		if err := rows.Scan(&toID, &version); err != nil {
			t.Fatalf("scan ref: %v", err)
		}
		if version != nil {
			left = append(left, toID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("ClearExcerpts left excerpt_version set on %v, want every mention of the document cleared", left)
	}
}

// OweExcerpts runs as the owner inside the write's transaction, as ClearExcerpts does, so a
// version that owes a document whose one mention's far end the writer does not see stores the
// document's owed row and wakes the reconciliation on dispatch_excerpts_owed at its commit: the
// statement's probe of the document's mention rows (documentHoldsMention) finds the row that refs'
// policy hides from the writer. The probe sent after that commit arrives after the owe's
// notification, so the row waits for an event and not for a stretch of clock.
func TestOweExcerptsWakesTheReconciliationForAMentionWhoseFarEndTheWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "OPEN")
	createReferenceProject(t, tx, "HUSH")
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'HUSH'`); err != nil {
		t.Fatalf("make HUSH private: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('OPEN-1', 'OPEN', 1, 'Open', '{"kind":"user","id":"alice"}', 'U1'),
			('HUSH-1', 'HUSH', 1, 'Hush', '{"kind":"user","id":"alice"}', 'U1')
	`); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	document, _ := createReferenceArtifact(t, tx, "OPEN-1", "OPEN", "spec")
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'HUSH-1', 1, 'b1', 'hush cut')
	`, document); err != nil {
		t.Fatalf("seed the document's one mention, of HUSH-1: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	for _, channel := range []string{owedChannel, probeChannel} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}

	// Bob sees OPEN alone while HUSH is private: under the request role, refs' policy hides the
	// document's one row, to HUSH-1.
	bobCtx := store.WithViewer(ctx, model.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}, AnyPrivate: true})
	request := storetest.Request(t, database)
	reqTx, err := request.Pool.Begin(bobCtx)
	if err != nil {
		t.Fatalf("begin as bob: %v", err)
	}
	defer reqTx.Rollback(bobCtx)
	var seen int
	if err := reqTx.QueryRow(bobCtx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, document).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("bob reads %d of the document's refs under the request role (%v), want 0", seen, err)
	}
	if err := store.RunWrite(bobCtx, reqTx, func(b *store.WriteBatch) error {
		OweExcerpts(b, document, 2)
		return nil
	}); err != nil {
		t.Fatalf("owe the document's excerpts as bob: %v", err)
	}
	if err := reqTx.Commit(bobCtx); err != nil {
		t.Fatalf("commit bob's owe: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, probeChannel); err != nil {
		t.Fatalf("send the probe after bob's owe: %v", err)
	}
	notification, err := listener.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the next notification: %v", err)
	}
	if notification.Channel != owedChannel {
		t.Errorf("after bob's owe the next notification is on %s, want %s: the owe found no mention row of the document", notification.Channel, owedChannel)
	}
	if owed := owedVersionOf(t, database.Pool, document); owed != 2 {
		t.Errorf("after bob's owe the document's owed row holds version %d, want 2", owed)
	}
}

// StoredExcerpts, read under the request role by a viewer who sees a document, leaves out every
// mention of that document while it is owed whole, as it does on the system pool, and as it left
// out the mention rows a version too large to cut set null (ClearExcerpts) before the owed row
// (reference_excerpt_owed) held that owe: the owed row's policy (class D) passes the row of each
// document whose mention rows the viewer reads, so no mention the viewer reads is served from a
// document whose owed row is hidden from that viewer. OPEN's two documents and the private HUSH's
// one each cite OPEN-2 with an excerpt recorded at version 1, and OPEN's "owed" document is owed
// whole at version 2. bob, who sees OPEN alone, is served the "recorded" document's excerpt; the
// owner is served that one and the hidden document's; neither is served the owed document's.
func TestStoredExcerptsUnderTheRequestRoleLeaveOutADocumentOwedWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "OPEN")
	createReferenceProject(t, tx, "HUSH")
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'HUSH'`); err != nil {
		t.Fatalf("make HUSH private: %v", err)
	}
	createReferenceIssue(t, tx, "OPEN-2", "OPEN")
	documents := map[string]string{}
	for _, document := range []struct{ name, project string }{{"owed", "OPEN"}, {"recorded", "OPEN"}, {"hidden", "HUSH"}} {
		documents[document.name], _ = createReferenceArtifact(t, tx, "", document.project, document.name)
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text)
			values ('artifact', $1, 'issue', 'OPEN-2', 1, 'b1', $2)
		`, documents[document.name], document.name+" cut"); err != nil {
			t.Fatalf("seed the %s document's mention of OPEN-2: %v", document.name, err)
		}
		if _, err := tx.Exec(ctx, `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1)`, documents[document.name]); err != nil {
			t.Fatalf("seed the %s document's freshness: %v", document.name, err)
		}
	}
	writeOwedRow(t, tx, documents["owed"], 2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	served := func(ctx context.Context, q store.Queryer, reader string) []string {
		t.Helper()
		stored, err := StoredExcerpts(ctx, q, model.Actor{}, "issue", "OPEN-2")
		if err != nil {
			t.Fatalf("read OPEN-2's stored excerpts as %s: %v", reader, err)
		}
		texts := []string{}
		for _, excerpt := range stored {
			texts = append(texts, excerpt.Text)
		}
		slices.Sort(texts)
		return texts
	}
	if got, want := served(ctx, database.Pool, "the owner"), []string{"hidden cut", "recorded cut"}; !slices.Equal(got, want) {
		t.Errorf("the owner is served %q of OPEN-2's mentions, want %q", got, want)
	}

	bobCtx := store.WithViewer(ctx, model.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}, AnyPrivate: true})
	request := storetest.Request(t, database)
	if got, want := served(bobCtx, request.Pool, "bob"), []string{"recorded cut"}; !slices.Equal(got, want) {
		t.Errorf("bob is served %q of OPEN-2's mentions under the request role, want %q", got, want)
	}
	for _, read := range []struct {
		what, sql string
		want      int
	}{
		{"the owed document's mention rows", `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, 1},
		{"the owed document's owed row", `select count(*) from reference_excerpt_owed where artifact_id = $1::uuid`, 1},
	} {
		var found int
		if err := request.Pool.QueryRow(bobCtx, read.sql, documents["owed"]).Scan(&found); err != nil || found != read.want {
			t.Errorf("bob reads %d of %s under the request role (%v), want %d", found, read.what, err, read.want)
		}
	}
}

// A version recorded under the request role by a writer who sees the document records as the
// owner does: ExcerptsMoved reads the document's freshness through reference_excerpt_freshness'
// policy, which passes it through the document, and QueueRecordExcerpts writes, as the owner, every
// mention row the rule writes, the one whose far end the writer does not see included, and moves
// the freshness. A viewer who does not see a document reads no freshness of it, and one who sees it
// does.
func TestAVersionRecordedUnderTheRequestRoleMovesTheFreshnessOnlyItsViewersRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "OPEN")
	createReferenceProject(t, tx, "HUSH")
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'HUSH'`); err != nil {
		t.Fatalf("make HUSH private: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('OPEN-1', 'OPEN', 1, 'Open', '{"kind":"user","id":"alice"}', 'U1'),
			('HUSH-1', 'HUSH', 1, 'Hush', '{"kind":"user","id":"alice"}', 'U1')
	`); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	open, _ := createReferenceArtifact(t, tx, "OPEN-1", "OPEN", "spec")
	hush, _ := createReferenceArtifact(t, tx, "HUSH-1", "HUSH", "spec")
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values
			($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]'), ($2, 1, 'v1', '[]')
	`, open, hush); err != nil {
		t.Fatalf("write the documents' versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'OPEN-1', 1, 'b1', 'open cut 1'),
			('artifact', $1, 'issue', 'HUSH-1', 1, 'b2', 'hush cut 1')
	`, open); err != nil {
		t.Fatalf("seed the open document's mentions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1), ($2, 1)
	`, open, hush); err != nil {
		t.Fatalf("seed the documents' freshness: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)

	// Bob sees OPEN alone while HUSH is private: he writes version 2 of OPEN-1's spec, which
	// cites HUSH-1, whose row refs' policy hides from him.
	bobCtx := store.WithViewer(ctx, model.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}, AnyPrivate: true})
	held := []Target{{Kind: "issue", ID: "HUSH-1"}, {Kind: "issue", ID: "OPEN-1"}}
	excerpts := map[Target]model.GraphExcerpt{
		held[0]: {BlockID: "b2", Text: "hush cut 2"},
		held[1]: {BlockID: "b1", Text: "open cut 2"},
	}
	bobTx, err := request.Pool.Begin(bobCtx)
	if err != nil {
		t.Fatalf("begin as bob: %v", err)
	}
	defer bobTx.Rollback(bobCtx)
	moved, err := ExcerptsMoved(bobCtx, bobTx, open, 2, held, excerpts)
	if err != nil {
		t.Fatalf("work out what bob's version 2 moves: %v", err)
	}
	if !slices.Equal(moved, held) {
		t.Errorf("bob's version 2 moves %#v, want both mentions, whose cuts changed, %#v", moved, held)
	}
	if err := store.RunWrite(bobCtx, bobTx, func(b *store.WriteBatch) error {
		QueueRecordExcerpts(b, open, 2, excerpts)
		return nil
	}); err != nil {
		t.Fatalf("record bob's version 2: %v", err)
	}
	if err := bobTx.Commit(bobCtx); err != nil {
		t.Fatalf("commit bob's version 2: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select to_id || ' v' || excerpt_version || ' ' || excerpt_text from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, open)
	if err != nil {
		t.Fatalf("read the excerpts: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the excerpts: %v", err)
	}
	if want := []string{"HUSH-1 v2 hush cut 2", "OPEN-1 v2 open cut 2"}; !slices.Equal(stored, want) {
		t.Errorf("after bob's version 2 the excerpts are %q, want %q, every mention recorded as the owner records it", stored, want)
	}
	requireFreshness(t, database.Pool, "bob's version 2", open, 2)

	// What each viewer reads of the two documents' freshness under the request role.
	carolCtx := store.WithViewer(ctx, model.Viewer{Person: "carol", Open: true, Sees: []string{"OPEN", "HUSH"}, AnyPrivate: true})
	for _, read := range []struct {
		viewer   string
		ctx      context.Context
		document string
		want     int
	}{
		{"bob", bobCtx, open, 1},
		{"bob", bobCtx, hush, 0},
		{"carol", carolCtx, open, 1},
		{"carol", carolCtx, hush, 1},
	} {
		var found int
		if err := request.Pool.QueryRow(read.ctx, `
			select count(*) from reference_excerpt_freshness where artifact_id = $1::uuid
		`, read.document).Scan(&found); err != nil {
			t.Fatalf("read the freshness of %s as %s: %v", read.document, read.viewer, err)
		}
		if found != read.want {
			t.Errorf("%s reads %d freshness rows of %s under the request role, want %d", read.viewer, found, read.document, read.want)
		}
	}
}

// clearExcerptsOnPool marks fromID's excerpts owed from a transaction of its own, as a caller
// holding no write phase would: ClearExcerpts puts its statement on a batch, which a transaction
// sends.
func clearExcerptsOnPool(ctx context.Context, pool *store.Pool, fromID string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		ClearExcerpts(b, fromID)
		return nil
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
