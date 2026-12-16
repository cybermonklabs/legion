package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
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

	moved, err := ExcerptsMoved(ctx, tx, document, 2, baseGrammar, held, excerpts)
	if err != nil {
		t.Fatalf("work out what version 2 moves: %v", err)
	}
	if want := held[:2]; !slices.Equal(moved, want) {
		t.Fatalf("moved = %#v, want the owed mention and the older one, %#v", moved, want)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueRecordExcerpts(b, document, 2, baseGrammar, excerpts)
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

// StoredExcerpts reads the renderer stamp of a mention's excerpt version only where the cut holds a
// `$`, the word math or a `}`, by one probe of artifact_versions' (artifact_id, number) key, and
// serves every other cut in the base grammar with no probe, since such a cut draws alike in either
// grammar. Six documents of 30 versions each cite CORE-1, every version stamped in the math
// grammar: two cuts hold a `$`, one the word math, one a footnote call whose label holds a `}` as
// the math grammar spells it, and two none of them. Each read of artifact_versions is keyed by
// both columns, it runs once for each of the four cuts that may read math and never for a plain
// one, and it reads one row a run; those four cuts are served in the math grammar and the two
// plain ones in the base grammar. Sequential scans are off, since a fixture this small is read
// fastest whole.
func TestStoredExcerptsReadTheStampOnlyOfACutThatMayReadMath(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })
	cuts := []string{"Costs $x$; see CORE-1.", "Pays $5 for CORE-1.", "A math fence beside CORE-1.", "A note[^b\\}c] beside CORE-1.",
		"Plain cites CORE-1.", "Another plain cut of CORE-1."}
	wantMath := make(map[string]bool, len(cuts))
	mayReadMath := 0
	for index, cut := range cuts {
		document := writeState(t, database, fmt.Sprintf("versions-%d", index),
			excerptState{latest: 30, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 10 + index, block: "b1", text: cut}}}})
		wantMath[document] = !pmdoc.ReadsAlikeInEitherGrammar(cut) || strings.Contains(cut, "math") || strings.Contains(cut, "}")
		if wantMath[document] {
			mayReadMath++
		}
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set renderer_version = $1`, pmdoc.MathRendererVersion); err != nil {
		t.Fatalf("stamp every version in the math grammar: %v", err)
	}
	recorder := &statementRecorder{Queryer: database.Pool}
	served, err := StoredExcerpts(ctx, recorder, model.Actor{}, "issue", "CORE-1")
	if err != nil {
		t.Fatalf("read the stored excerpts of CORE-1: %v", err)
	}
	if len(served) != len(cuts) || len(recorder.statements) != 1 {
		t.Fatalf("StoredExcerpts served %d excerpts in %d statements; want %d in one", len(served), len(recorder.statements), len(cuts))
	}
	for document, math := range wantMath {
		if excerpt := served[document]; excerpt.TextMath != math {
			t.Errorf("StoredExcerpts serves %q, stamped in the math grammar, in the math grammar %t; want %t", excerpt.Text, excerpt.TextMath, math)
		}
	}
	read := recorder.statements[0]
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, read.sql, []string{"set local enable_seqscan = off"}, read.args...)
	probes := 0.0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "artifact_versions" {
			continue
		}
		probes += node.Loops
		if !strings.Contains(node.IndexCond, "artifact_id") || !strings.Contains(node.IndexCond, "number") {
			t.Errorf("StoredExcerpts reads artifact_versions by %s with index condition %q, not by its (artifact_id, number) key:\n%s",
				node, node.IndexCond, explaintest.Outline(t, plan))
		}
		if rows := node.Rows * node.Loops; rows > float64(mayReadMath) {
			t.Errorf("StoredExcerpts reads %.0f rows of artifact_versions for %d cuts that may read math; want one a cut at most:\n%s",
				rows, mayReadMath, explaintest.Outline(t, plan))
		}
	}
	if probes != float64(mayReadMath) {
		t.Errorf("StoredExcerpts probes artifact_versions %.0f times for %d cuts that may read math among %d; want once for each of them and never for a plain cut:\n%s",
			probes, mayReadMath, len(cuts), explaintest.Outline(t, plan))
	}
}

// The three statements below read a version's renderer stamp beside the rows main's statements
// read: RecordExcerpts' (the record rule's written guard and final select, and the version
// recorded, its document CTE), QueueRecordExcerpts' (the guard and the final select) and
// ExcerptsMoved's read (the stamp of each mention's version whose excerpt holds a `$`). Each test
// holds the statement its function sent to reading artifact_versions only by an index scan of its
// (artifact_id, number) key keyed by the document, one row a read at most, and to running a probe
// keyed by both columns only for a row that needs the stamp (requireVersionProbes). The database is
// loaded in bulk (seedExcerptStampFixture): 400 documents of 10 to 40 versions each, 10,000 in all,
// citing ten issues each, and a subject document of 28 versions citing 300. The subject goes
// through the four states of excerptStampScenarios, each written over the one before and
// committed, and in each the statement is explained, run and measured under both plan-cache modes
// with the planner's own settings (explaintest.ExplainBuffered), in a transaction rolled back. A
// copy of the statement that compares number through an expression, so that artifact_id alone
// keys each read, is the control the check must fail.

// RecordExcerpts' statement reads the recorded version's stamp by one probe, and a mention's
// version's stamp by one probe for each row that reaches the written guard's grammar test (a row
// stamped below the version, under rule 3, whose cut is unchanged and holds a `$`) and one for each
// written row whose unchanged text holds a `$` in its final select.
func TestTheRecordStatementProbesAVersionStampOnlyForARowThatNeedsIt(t *testing.T) {
	t.Parallel()
	walkExcerptStampScenarios(t, func(state excerptStampState) {
		moved, statement := recordedExcerptRecord(t, state)
		state.requireMoved(t, "RecordExcerpts", moved)
		want := versionProbes{"document": {1, 1}, "written": {state.written, state.written}, "": {state.served, state.served}}
		requireExcerptStatementProbes(t, state.database, "RecordExcerpts' statement, "+state.name, statement, want)
		if state.dollar && !state.math {
			requireUnkeyedNumberFails(t, state.database, "RecordExcerpts' statement, "+state.name, statement, want)
		}
	})
}

// QueueRecordExcerpts' statement, which takes the recorded version's grammar from its caller,
// probes a mention's version's stamp as RecordExcerpts' does.
func TestTheQueuedRecordStatementProbesAVersionStampOnlyForARowThatNeedsIt(t *testing.T) {
	t.Parallel()
	walkExcerptStampScenarios(t, func(state excerptStampState) {
		queued := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
			return store.RunWrite(context.Background(), tx, func(b *store.WriteBatch) error {
				QueueRecordExcerpts(b, state.subject, excerptStampVersions, state.math, state.excerpts)
				return nil
			})
		})
		if len(queued) != 1 {
			t.Fatalf("QueueRecordExcerpts queued %d statements, want one", len(queued))
		}
		want := versionProbes{"written": {state.written, state.written}, "": {state.served, state.served}}
		requireExcerptStatementProbes(t, state.database, "QueueRecordExcerpts' statement, "+state.name, queued[0], want)
		if state.dollar && !state.math {
			requireUnkeyedNumberFails(t, state.database, "QueueRecordExcerpts' statement, "+state.name, queued[0], want)
		}
	})
}

// ExcerptsMoved's read probes the stamp of a mention's version once for each mention whose stored
// excerpt holds a `$`, the one text whose grammar can move its served answer, and never for
// another.
func TestTheExcerptsMovedReadProbesAVersionStampOnlyForAnExcerptHoldingADollar(t *testing.T) {
	t.Parallel()
	walkExcerptStampScenarios(t, func(state excerptStampState) {
		recorder := &statementRecorder{Queryer: state.database.Pool}
		moved, err := ExcerptsMoved(context.Background(), recorder, state.subject, excerptStampVersions, state.math, state.targets, state.excerpts)
		if err != nil {
			t.Fatalf("work out what the record of version %d moves in %s: %v", excerptStampVersions, state.name, err)
		}
		state.requireMoved(t, "ExcerptsMoved", moved)
		if len(recorder.statements) != 1 {
			t.Fatalf("ExcerptsMoved sent %d statements, want one", len(recorder.statements))
		}
		statement := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
		probes := 0.0
		if state.dollar {
			probes = excerptStampMentions
		}
		want := versionProbes{"": {probes, probes}}
		requireExcerptStatementProbes(t, state.database, "ExcerptsMoved's read, "+state.name, statement, want)
		if state.dollar && !state.math {
			requireUnkeyedNumberFails(t, state.database, "ExcerptsMoved's read, "+state.name, statement, want)
		}
	})
}

// excerptStampVersions is how many versions the subject document of the excerpt statements' plan
// tests holds, the newest of which each records, and excerptStampMentions how many issues it cites.
const (
	excerptStampVersions = 28
	excerptStampMentions = 300
)

// excerptStampScenario is one state of the subject document: the statements over the subject ($1)
// that write it over the state before, whether every cut holds a `$`, whether the version recorded
// is stamped in the math grammar, how often the record rule's written guard and its final select
// each probe a mention's version, and whether the record moves every mention or none.
type excerptStampScenario struct {
	name            string
	setup           []string
	dollar, math    bool
	written, served float64
	moved           bool
}

// excerptStampScenarios are the subject's states in the order they are written. The first three
// hold main's data, every version stamped as main's renderer stamps it; the last stamps the version
// recorded in the math grammar, which main never writes.
var excerptStampScenarios = []excerptStampScenario{
	{name: "main's data with every mention stamped at the version recorded"},
	{name: "main's data under rule 3, the mentions stamped at versions 1 to 27 and their cuts unchanged, holding no $",
		setup: []string{
			`update refs set excerpt_version = 1 + split_part(to_id, '-', 2)::int % 27 where from_kind = 'artifact' and from_id = $1`,
			`delete from reference_excerpt_freshness where artifact_id = $1::uuid`,
		}},
	{name: "main's data under rule 3 with every unchanged cut holding a $",
		setup:  []string{`update refs set excerpt_text = excerpt_text || ' costs $5' where from_kind = 'artifact' and from_id = $1`},
		dollar: true, written: excerptStampMentions},
	{name: "math-stamped data, the version recorded stamped in the math grammar over cuts holding a $",
		setup: []string{`update artifact_versions set renderer_version = ` + strconv.Itoa(pmdoc.MathRendererVersion) +
			` where artifact_id = $1::uuid and number = ` + strconv.Itoa(excerptStampVersions)},
		dollar: true, math: true, written: excerptStampMentions, served: excerptStampMentions, moved: true},
}

// excerptStampState is a scenario as a test reads it: the database, the subject, the targets it
// cites in the order a record names them, and the excerpts of the version recorded, each cut as
// the subject's rows store it.
type excerptStampState struct {
	excerptStampScenario
	database *store.Store
	subject  string
	targets  []Target
	excerpts map[Target]model.GraphExcerpt
}

// requireMoved fails t unless moved, what reader names as moved by the record, is every target the
// subject cites where the scenario's record moves them and none where it does not.
func (state excerptStampState) requireMoved(t *testing.T, reader string, moved []Target) {
	t.Helper()
	want := []Target{}
	if state.moved {
		want = state.targets
	}
	if !slices.Equal(moved, want) {
		t.Errorf("%s with %s names %d targets moved, want %d", reader, state.name, len(moved), len(want))
	}
}

// walkExcerptStampScenarios loads the fixture into a database of its own, then writes each of
// excerptStampScenarios over it in turn, commits it and runs check on it. A vacuum after each
// state's writes leaves the subject's rows with no dead version, as a state written long ago
// holds, so each plan reads the rows the state holds alone.
func walkExcerptStampScenarios(t *testing.T, check func(excerptStampState)) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	subject, stored := seedExcerptStampFixture(t, database)
	targets := slices.SortedFunc(maps.Keys(stored), func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	dollared := make(map[Target]model.GraphExcerpt, len(stored))
	for target, cut := range stored {
		cut.Text += " costs $5"
		dollared[target] = cut
	}
	for _, scenario := range excerptStampScenarios {
		for _, statement := range scenario.setup {
			if _, err := database.Pool.Exec(ctx, statement, subject); err != nil {
				t.Fatalf("write %s: %v", scenario.name, err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `vacuum analyze refs, reference_excerpt_freshness, artifact_versions`); err != nil {
			t.Fatalf("vacuum after %s: %v", scenario.name, err)
		}
		excerpts := stored
		if scenario.dollar {
			excerpts = dollared
		}
		check(excerptStampState{excerptStampScenario: scenario, database: database, subject: subject, targets: targets, excerpts: excerpts})
	}
}

// seedExcerptStampFixture loads project CORE's 400 documents, document n holding versions 1 to 10 +
// n mod 31 and citing ten of 2,000 issues, and the subject, holding excerptStampVersions versions
// and citing excerptStampMentions issues of its own (loadFixture). Every version is stamped as
// main's renderer stamps it (pmdoc.RendererVersion), and every mention, and each document's
// freshness, is stamped at its document's newest version. It answers the subject and the excerpts
// its rows store.
func seedExcerptStampFixture(t *testing.T, database *store.Store) (string, map[Target]model.GraphExcerpt) {
	t.Helper()
	rows := map[string][][]any{"projects": {{"CORE", "CORE project", "alice"}}}
	document := func(slug string, versions int, cuts map[Target]model.GraphExcerpt) string {
		id := uuid.NewString()
		rows["artifacts"] = append(rows["artifacts"], []any{id, "CORE", slug, slug, "doc", `{"kind":"user","id":"alice"}`, "CORE/" + slug})
		for number := 1; number <= versions; number++ {
			rows["artifact_versions"] = append(rows["artifact_versions"],
				[]any{id, number, fmt.Sprintf("Version %d of %s. %s", number, slug, strings.Repeat("Its words. ", 20)), "[]", pmdoc.RendererVersion})
		}
		for target, cut := range cuts {
			rows["refs"] = append(rows["refs"], []any{"artifact", id, target.Kind, target.ID, versions, cut.BlockID, cut.Text})
		}
		rows["reference_excerpt_freshness"] = append(rows["reference_excerpt_freshness"], []any{id, versions})
		return id
	}
	cut := func(issue string, block int) model.GraphExcerpt {
		return model.GraphExcerpt{BlockID: fmt.Sprintf("b%d", block), Text: "Cites dispatch://" + issue + " among other words of its block."}
	}
	for n := 1; n <= 400; n++ {
		cited := make(map[Target]model.GraphExcerpt, 10)
		for index := range 10 {
			issue := fmt.Sprintf("BULK-%d", (n*13+index*7)%2000)
			cited[Target{Kind: "issue", ID: issue}] = cut(issue, index)
		}
		document(fmt.Sprintf("document-%d", n), 10+n%31, cited)
	}
	stored := make(map[Target]model.GraphExcerpt, excerptStampMentions)
	for k := 1; k <= excerptStampMentions; k++ {
		issue := fmt.Sprintf("SUBJ-%d", k)
		stored[Target{Kind: "issue", ID: issue}] = cut(issue, k%40)
	}
	subject := document("subject", excerptStampVersions, stored)
	loadFixture(t, database.Pool, []copyTable{
		{"projects", []string{"key", "name", "default_assignee"}},
		{"artifacts", []string{"id", "project_key", "slug", "name", "kind", "created_by", "ref_key"}},
		{"artifact_versions", []string{"artifact_id", "number", "markdown", "authors", "renderer_version"}},
		{"refs", []string{"from_kind", "from_id", "to_kind", "to_id", "excerpt_version", "excerpt_block_id", "excerpt_text"}},
		{"reference_excerpt_freshness", []string{"artifact_id", "version"}},
	}, rows)
	return subject, stored
}

// recordedExcerptRecord runs RecordExcerpts of the subject's version excerptStampVersions in a
// transaction it rolls back before it returns, so no lock the record took outlives it into the
// plans read after it, and answers what the record moved and the statement it sent.
func recordedExcerptRecord(t *testing.T, state excerptStampState) ([]Target, explaintest.Statement) {
	t.Helper()
	ctx := context.Background()
	tx, err := state.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the record: %v", err)
	}
	defer tx.Rollback(ctx)
	recorder := &statementRecorder{Queryer: tx}
	moved, err := RecordExcerpts(ctx, recorder, state.subject, excerptStampVersions, state.excerpts)
	if err != nil {
		t.Fatalf("record version %d with %s: %v", excerptStampVersions, state.name, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("RecordExcerpts sent %d statements, want one", len(recorder.statements))
	}
	return moved, explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
}

// versionKeyIndex is artifact_versions' unique (artifact_id, number) index.
const versionKeyIndex = "artifact_versions_artifact_id_number_key"

// versionProbes is, for each part of a statement's plan, the CTE that holds it ("" for the
// statement's own query), the fewest and the most times its reads of artifact_versions keyed by
// both of versionKeyIndex's columns run.
type versionProbes map[string][2]float64

// requireExcerptStatementProbes explains statement, as its function sent it, run and measured
// under each plan-cache mode with the planner's own settings, logs each plan and holds it to want
// (requireVersionProbes).
func requireExcerptStatementProbes(t *testing.T, database *store.Store, subject string, statement explaintest.Statement, want versionProbes) {
	t.Helper()
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, context.Background(), database.Pool, statement, mode, "json")
		explaintest.LogPlan(t, subject+", "+mode, plan)
		requireVersionProbes(t, subject+", "+mode, plan, want)
	}
}

// requireUnkeyedNumberFails holds a copy of statement whose reads of artifact_versions compare
// number through an expression, so that artifact_id alone keys each, to failing
// requireVersionProbes: each such read then reads every version of the document.
func requireUnkeyedNumberFails(t *testing.T, database *store.Store, subject string, statement explaintest.Statement, want versionProbes) {
	t.Helper()
	if !strings.Contains(statement.SQL, "v.number = ") {
		t.Fatalf("%s compares no v.number, which its control rewrites:\n%s", subject, statement.SQL)
	}
	control := explaintest.Statement{SQL: strings.ReplaceAll(statement.SQL, "v.number = ", "v.number + 0 = "), Args: statement.Args}
	subject = "a copy of " + subject + " that compares number through an expression"
	plan := explaintest.ExplainBuffered(t, context.Background(), database.Pool, control, "force_custom_plan", "json")
	explaintest.RequireControlFails(t, subject, "a control", "a probe of one version from a read of the document's every version", plan,
		func(t testing.TB) { requireVersionProbes(t, subject, plan, want) })
}

// requireVersionProbes fails t unless every read of artifact_versions in plan, an analyzed plan, is
// an index scan of versionKeyIndex keyed by the document's artifact_id that reads one row a run at
// most, and the reads keyed by number too run, in each part of the plan, as often as want says,
// and never in a part it does not name.
func requireVersionProbes(t testing.TB, subject string, plan json.RawMessage, want versionProbes) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	ran := map[string]float64{}
	for at, node := range nodes {
		if node.Relation != "artifact_versions" {
			continue
		}
		read := node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		switch {
		case (node.Type != "Index Scan" && node.Type != "Index Only Scan") || node.Index != versionKeyIndex:
			t.Errorf("%s reads artifact_versions by %s, not by an index scan of %s:\n%s", subject, node, versionKeyIndex, explaintest.Outline(t, plan))
		case !strings.Contains(node.IndexCond, "artifact_id = "):
			t.Errorf("%s reads artifact_versions by %s with index condition %q, not keyed by the document:\n%s",
				subject, node, node.IndexCond, explaintest.Outline(t, plan))
		case read > node.Loops:
			t.Errorf("%s reads %.0f rows of artifact_versions by %s in %.0f runs, under index condition %q; want one a run at most:\n%s",
				subject, read, node, node.Loops, node.IndexCond, explaintest.Outline(t, plan))
		}
		if strings.Contains(node.IndexCond, "number = ") {
			ran[cteOf(nodes, at)] += node.Loops
		}
	}
	for _, part := range slices.Sorted(maps.Keys(want)) {
		if got, bounds := ran[part], want[part]; got < bounds[0] || got > bounds[1] {
			t.Errorf("%s probes artifact_versions by both key columns %.0f times in %s; want %.0f to %.0f:\n%s",
				subject, got, planPart(part), bounds[0], bounds[1], explaintest.Outline(t, plan))
		}
	}
	for _, part := range slices.Sorted(maps.Keys(ran)) {
		if _, named := want[part]; !named && ran[part] > 0 {
			t.Errorf("%s probes artifact_versions by both key columns %.0f times in %s; want none:\n%s",
				subject, ran[part], planPart(part), explaintest.Outline(t, plan))
		}
	}
}

// cteOf is the CTE whose plan holds the node at position at of nodes, Nodes' answer, and "" for a
// node of the statement's own query.
func cteOf(nodes []explaintest.Node, at int) string {
	for ; at >= 0; at = nodes[at].Parent {
		if name, found := strings.CutPrefix(nodes[at].SubplanName, "CTE "); found {
			return name
		}
	}
	return ""
}

// planPart names a part of versionProbes as a failure cites it.
func planPart(part string) string {
	if part == "" {
		return "the statement's own query"
	}
	return "CTE " + part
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
