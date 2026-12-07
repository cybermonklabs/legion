package docs

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// staleFirstLoad is a document store whose first LoadDocument of document answers stale, a load
// of that document's stored state taken before its latest version was written, and whose every
// other load is the store's own. A cold read (coldRead) renders what the load answers and caches
// it under the stamp the load carries, the older one, so the next cold read of the newer stored
// state misses that entry and loads again.
type staleFirstLoad struct {
	VersionedStore
	document string
	stale    LoadedDocument

	loads atomic.Int64
}

func (s *staleFirstLoad) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if room == s.document && s.loads.Add(1) == 1 {
		return s.stale, nil
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

// documentLoads is how many loads of document the store has answered, the first with stale.
func (s *staleFirstLoad) documentLoads() int {
	return int(s.loads.Load())
}

// heldCut is what a mention row holds, as values: its excerpt's block and text, "" for none, and
// the version it is stamped at, 0 while it is owed.
type heldCut struct {
	block, text string
	version     int
}

// heldCuts is what each mention row of document holds (readStoredRefs).
func heldCuts(t *testing.T, database *store.Store, document string) map[refs.Target]heldCut {
	t.Helper()
	held := map[refs.Target]heldCut{}
	for target, row := range readStoredRefs(t, database, document) {
		var cut heldCut
		if row.ExcerptBlockID != nil {
			cut.block = *row.ExcerptBlockID
		}
		if row.ExcerptText != nil {
			cut.text = *row.ExcerptText
		}
		if row.ExcerptVersion != nil {
			cut.version = *row.ExcerptVersion
		}
		held[target] = cut
	}
	return held
}

// watchStaleCuts records, in the test's own clone, each commit after which a mention row of
// document holds the excerpt text it holds now as the cut of version listed or later: a row
// stamped at listed or above, or a row stamped below it while the document's freshness is at
// listed or above, which says that row holds listed's cut (refs.RecordExcerpts). Deferred
// constraint triggers on refs and on reference_excerpt_freshness read the document's rows at the
// commit of every transaction that writes either table, so a write that a later one undoes is
// recorded all the same. They refuse nothing: a refusal would fail the record, which the
// reconciliation defers and retries, and the retry's good write would hide the bad one.
func watchStaleCuts(t *testing.T, database *store.Store, document string, listed int) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table test_stale_cuts (
			from_id text not null,
			to_kind text not null,
			to_id text not null,
			excerpt_text text not null,
			listed int not null,
			primary key (from_id, to_kind, to_id)
		);
		create table test_stale_cuts_held (
			seq bigserial primary key,
			to_kind text not null,
			to_id text not null,
			excerpt_version int not null,
			freshness int,
			excerpt_text text not null
		);
		create function test_record_stale_cuts_held() returns trigger language plpgsql as $$
		begin
			insert into test_stale_cuts_held (to_kind, to_id, excerpt_version, freshness, excerpt_text)
			select r.to_kind, r.to_id, r.excerpt_version, f.version, r.excerpt_text
			from test_stale_cuts s
			join refs r on r.from_kind = 'artifact' and r.from_id = s.from_id and r.to_kind = s.to_kind and r.to_id = s.to_id
			left join reference_excerpt_freshness f on f.artifact_id = s.from_id::uuid
			where r.excerpt_text = s.excerpt_text
			  and r.excerpt_version is not null
			  and greatest(r.excerpt_version, f.version) >= s.listed;
			return null;
		end $$;
		create constraint trigger test_stale_cuts_refs after insert or update on refs
			deferrable initially deferred for each row execute function test_record_stale_cuts_held();
		create constraint trigger test_stale_cuts_freshness after insert or update on reference_excerpt_freshness
			deferrable initially deferred for each row execute function test_record_stale_cuts_held();
	`); err != nil {
		t.Fatalf("install the record of stale cuts: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into test_stale_cuts (from_id, to_kind, to_id, excerpt_text, listed)
		select from_id, to_kind, to_id, excerpt_text, $2 from refs where from_kind = 'artifact' and from_id = $1
	`, document, listed); err != nil {
		t.Fatalf("record the cuts %s holds before version %d: %v", document, listed, err)
	}
}

// staleCutsHeld is each mention row watchStaleCuts recorded holding an older cut as the listed
// version's, in the order recorded.
func staleCutsHeld(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('%s %s stamped %s, freshness %s: %L', to_kind, to_id, excerpt_version, coalesce(freshness::text, 'none'), excerpt_text)
		from test_stale_cuts_held order by seq
	`)
	if err != nil {
		t.Fatalf("read the record of stale cuts: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the record of stale cuts: %v", err)
	}
	return held
}

// loggedLine matches a line of a service's text log (testLogger) whose message is message and
// which holds each of attrs.
func loggedLine(message string, attrs ...string) func(string) bool {
	return func(line string) bool {
		if !strings.Contains(line, `msg="`+message+`"`) {
			return false
		}
		for _, attr := range attrs {
			if !strings.Contains(line, attr) {
				return false
			}
		}
		return true
	}
}

// The reconciliation lists a document at the version a too-large upload left it owed, and its
// first read of that document is the stored state of the version before, through the real cold
// read of a second document service on the database: a store whose first load answers a load of
// version 1 taken before version 2 existed (staleFirstLoad), and no room or cached rendering of
// the writer's between the two. Every one of the document's three mentions has a cut in version 2
// other than the one version 1 gave it. A live process of the release before the owed row is in
// the fleet when version 2 is uploaded (registerProcessOwingExcerptsByRow), so the upload owes
// each mention row as well as the document whole (refs.ClearExcerpts), each row keeping version
// 1's cut unstamped: a record of version 1's cut at version 2 then writes that cut stamped 2 on
// every row (RecordExcerpts' rule 2), where a row stamped 1 whose cut did not change would be
// left at 1 (rule 4). The loop runs on its own, with no wake, on a fake clock (Deps.Clock),
// which stamps and judges its retries.
//
// Its first pass reads version 1's text and records nothing: once that pass has ended, each
// mention row is still owed, holding version 1's cut unstamped, the freshness is still 1, the
// document is still owed whole at version 2, and a backoff row at version 2 holds it out of the
// drift, while the loop holds a timer for that retry rather than resting. The fake is moved past
// that backoff, and a pass at the loop's own timer, armed on the wall clock for the wait the fake
// judges, reads version 2 and records it. Once that pass has ended and the loop reports that it
// rests with nothing owed and nothing due (excerptSchedule.idle, duty.WokenLoop.Idle), every
// mention holds version 2's cut, its block and text, stamped 2, the freshness is 2, and neither
// the owed row nor the backoff row is left. At no commit in between does any mention hold
// version 1's cut as version 2's (watchStaleCuts).
//
// A pass that records version 1's cut at version 2 fails at the record of stale cuts read once
// the first pass has ended, naming each mention it holds, before any wait for the retry; a
// mismatch that is not deferred leaves the document owed with no backoff row and no wake to
// come, and fails at the backoff check, also before that wait.
func TestAnExcerptReadOfAnOlderVersionIsDeferredAndRetriedUntilItCutsTheListedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const listed, older = 2, 1
	targets := []string{"CORE-101", "CORE-102", "CORE-103"}
	version := func(words, rest string) string {
		var b strings.Builder
		for _, target := range targets {
			fmt.Fprintf(&b, "This paragraph cites dispatch://%s %s.\n\n", target, words)
		}
		return b.String() + rest
	}

	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "older-version-read", version("as version one wrote it", ""))
	settle(t, database, document)
	before := heldCuts(t, database, document)
	if len(before) != len(targets) {
		t.Fatalf("version %d indexed %d mentions, want %d: %+v", older, len(before), len(targets), before)
	}
	for target, cut := range before {
		if cut.version != older || cut.block == "" || cut.text == "" {
			t.Fatalf("version %d's write left the mention of %v holding %+v, want its cut stamped %d", older, target, cut, older)
		}
	}

	// Version 1's stored state, loaded twice before version 2 exists: one load for the
	// reconciliation's first read, and one this test renders to show that it is version 1's text.
	persisted := NewPgVersioned(database)
	stale, err := persisted.LoadDocument(ctx, document)
	if err != nil {
		t.Fatalf("load version %d of the document: %v", older, err)
	}
	probe, err := persisted.LoadDocument(ctx, document)
	if err != nil {
		t.Fatalf("load version %d of the document again: %v", older, err)
	}
	olderText := storedVersionMarkdown(t, database, document, older)
	if rendered, err := foldLoaded(document, probe); err != nil || rendered.read == nil || rendered.read.markdown != olderText {
		t.Fatalf("the captured load renders as %+v (%v), want version %d's stored text %q", rendered.read, err, older, olderText)
	}

	// A process of the release before, live in the fleet, has the upload owe each mention row.
	registerProcessOwingExcerptsByRow(t, database)
	uploadDocumentVersion(t, database, writer, document, version("in the words version two wrote", largeListSuffix(deferBlockIndexBlocks)))
	if index := blockIndexAt(t, database, document); index != nil {
		t.Fatalf("version %d's block index = %d, want nil (deferred past %d blocks)", listed, *index, deferBlockIndexBlocks)
	}
	if owed := owedVersionOfDocument(t, database, document); owed != listed {
		t.Fatalf("the upload of version %d left the document owed at %d, want %d", listed, owed, listed)
	}
	// The rows the first pass must leave as they are: each owed, holding version 1's cut.
	owedRows := heldCuts(t, database, document)
	if len(owedRows) != len(before) {
		t.Fatalf("the upload of version %d left the mention rows %+v, want each owed, holding version %d's cut: %+v", listed, owedRows, older, before)
	}
	for target, cut := range before {
		if held, want := owedRows[target], (heldCut{block: cut.block, text: cut.text}); held != want {
			t.Fatalf("the upload of version %d left the mention rows %+v, want each owed, holding version %d's cut: %+v", listed, owedRows, older, before)
		}
	}
	if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != older {
		t.Fatalf("the upload of version %d left the freshness at %v, want %d", listed, freshness, older)
	}
	if stamp, err := persisted.DocumentStamp(ctx, document); err != nil || stamp == stale.Stamp {
		t.Fatalf("the stored state's stamp after version %d is %+v (%v), want one past the captured load's %+v", listed, stamp, err, stale.Stamp)
	}
	// Version 2's cut, which every row must come to hold: each differs from version 1's, so a row
	// holding version 1's text is one the reconciliation cut from the older read.
	markdown, blocks, err := writer.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read version %d: %v", listed, err)
	}
	record, err := refs.ReadIndexedVersion(ctx, database.Pool, document, listed)
	if err != nil {
		t.Fatalf("read version %d's writer: %v", listed, err)
	}
	reader := refs.NewReader(ctx, database.Pool, record.Writer, "artifact", document, writer.origins)
	cuts := refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), writer.origins)
	for target, cut := range before {
		if cuts[target].Text == cut.text {
			t.Fatalf("version %d cuts the mention of %v as version %d did, %q; want every cut changed", listed, target, older, cut.text)
		}
	}
	watchStaleCuts(t, database, document, listed)

	loads := &staleFirstLoad{VersionedStore: persisted, document: document, stale: stale}
	logs, logger := testLogger(slog.LevelInfo)
	fake := clocktest.New(time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Persistence, deps.Logger, deps.Clock, deps.Settle = loads, logger, fake, time.Hour
	reconciler := newSeamService(t, deps)
	drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, reconciler.excerptMoment())
	if err != nil || len(drifted) != 1 || drifted[0].FromID != document || drifted[0].Version != listed {
		t.Fatalf("the drift lists %+v (%v), want %s at version %d", drifted, err, document, listed)
	}

	// The retry's wait is short because the loop arms its timer on the wall clock for the wait
	// the fake judges (reconcileExcerptPass): until the fake is moved, each pass at that timer
	// finds the document not yet due and arms the same wait again. rested takes the loop's
	// report that it rests without blocking it, so neither the loop nor its cleanup waits on it.
	rested := make(chan struct{}, 1)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		reconciler.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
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
	lines := logs.Stream()
	passEnded := loggedLine("dispatch duty: leased pass ran", "lease="+ReferenceExcerptLease)
	testwait.Next(t, "the reconciliation's first pass to end", lines, passEnded)

	if read := loads.documentLoads(); read != 1 {
		t.Fatalf("the first pass loaded the document %d times, want once, through the captured load of version %d", read, older)
	}
	if held := staleCutsHeld(t, database); len(held) != 0 {
		t.Fatalf("the first pass recorded its read of version %d as version %d's cut, which mentions held at commit:\n%s",
			older, listed, strings.Join(held, "\n"))
	}
	if held := heldCuts(t, database, document); !maps.Equal(held, owedRows) {
		t.Fatalf("the first pass wrote mention rows from its read of version %d: %+v, want them as the upload left them: %+v", older, held, owedRows)
	}
	if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != older {
		t.Fatalf("the first pass moved the freshness to %v on its read of version %d, want it left at %d", freshness, older, older)
	}
	if owed := owedVersionOfDocument(t, database, document); owed != listed {
		t.Fatalf("after the first pass the document is owed at %d, want still %d", owed, listed)
	}
	if backoff, attempts := backoffAttempts(t, database, document); backoff != listed || attempts != 1 {
		t.Fatalf("after the first pass the backoff row holds version %d, %d attempts, want version %d, 1 attempt: a mismatch that is not deferred leaves the document owed with no retry, and with no wake nothing reads it again",
			backoff, attempts, listed)
	}
	var retry time.Time
	if err := database.Pool.QueryRow(ctx,
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the document's retry: %v", err)
	}
	if !retry.After(fake.Now()) {
		t.Fatalf("the document's retry falls due at %v, not after the fake's %v", retry, fake.Now())
	}
	if drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, reconciler.excerptMoment()); err != nil || len(drifted) != 0 {
		t.Fatalf("before its retry is due the drift lists %+v (%v), want nothing", drifted, err)
	}
	select {
	case <-rested:
		t.Fatal("the loop rested after the pass that deferred the document: it holds no timer for the retry, and with no wake nothing reads the document again")
	default:
	}

	fake.Advance(retry.Sub(fake.Now()) + time.Microsecond)
	testwait.Next(t, "a pass of the loop's own retry to record the document", lines,
		loggedLine("dispatch: reconciled reference excerpts", "documents=1"))
	testwait.Next(t, "the pass that recorded the document to end", lines, passEnded)
	testwait.Receive(t, "the loop to rest once the pass that recorded the document has ended", rested)

	if held := staleCutsHeld(t, database); len(held) != 0 {
		t.Fatalf("mentions held version %d's cut as version %d's at a commit:\n%s", older, listed, strings.Join(held, "\n"))
	}
	if read := loads.documentLoads(); read != 2 {
		t.Fatalf("the reconciliation loaded the document %d times, want twice: the captured load, then the store's", read)
	}
	assertStoredExcerptsEqualCut(t, database, writer, document, listed, listed)
	if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != listed {
		t.Fatalf("after the retry the freshness is %v, want %d", freshness, listed)
	}
	if owed := owedVersionOfDocument(t, database, document); owed != 0 {
		t.Fatalf("after the retry the document is owed at %d, want no owed row", owed)
	}
	if backoff, attempts := backoffAttempts(t, database, document); attempts != 0 {
		t.Fatalf("after the retry the backoff row holds version %d, %d attempts, want none", backoff, attempts)
	}
	if drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, reconciler.excerptMoment()); err != nil || len(drifted) != 0 {
		t.Fatalf("after the retry the drift lists %+v (%v), want nothing", drifted, err)
	}
}

// A retired document's typing that a save kept, versioning nothing
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion), leaves its stored state ahead
// of its latest version for ever with no settlement pending, so no read the reconciliation takes
// of it is that version's text. Owed an excerpt then, the document must leave the drift within
// one pass, store no cut of the typing, which no version holds, and change no excerpt recorded at
// any of its versions, and the retry reads must hold no timer for it (R1, c-version-text-ci).
//
// Each case's document cites three issues in version 1, a paragraph each, indexed with each
// mention's excerpt recorded, stamped 1, and its freshness 1. Its debt is (a) a mention row owed,
// set null after the retirement as MarkStaleExcerpts owes a row, its excerpt kept; (b) its owed
// row above its freshness, left by a version 2 too large to cut, uploaded before the retirement
// (refs.OweExcerpts); (c) both; or (d) none yet but the marking's: a version 2 written before the
// retirement with no record, as a build that records no excerpt writes one (createOwedDocument's
// insert), leaves every row stamped 1 and the freshness at 1, below version 2, with no owed row,
// the state refs.MarkStaleExcerpts, which the loop's first pass runs, owes the rows of. The typing
// is kept as TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog keeps it - a
// browser's edit, the retirement, then the settlement that stores the edit - and it rewrites each
// of the three paragraphs, so a cut of it differs from every excerpt recorded. A backoff row at the
// document's latest version stands, already due on the loop's fake clock (Deps.Clock), and the
// loop runs on its own, with no wake.
//
// Once its first pass has ended, the drift lists the document no more, every mention row is as it
// was before the loop ran - its stamp and its excerpt - and none holds the typing, the freshness
// and the owed row are as they were, the backoff row is gone and both retry reads answer none. The
// loop then rests (excerptSchedule.idle), holding no timer, and once the fake is moved past any
// backoff the drift and the retry read still find nothing at its moment: the loop ran one pass in
// all, owed no mention stale and recorded no document.
//
// A drift that lists the retired document reads its typing, defers it, and lists it again once
// the retry read has dropped its backoff row: that fails at the drift after the first pass. A
// retry read that counts the retired document's backoff row keeps the loop at a timer due already,
// so it never rests: that fails at the backoff row after the first pass. A marking that lists the
// retired document owes its rows, which no pass records again: that fails at (d)'s mention rows
// after the first pass.
func TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheExcerptDriftInOnePass(t *testing.T) {
	t.Parallel()
	for _, debt := range []retiredExcerptDebt{
		{name: "a mention row owed", owedRow: true},
		{name: "an owed row above its freshness", owedWhole: true},
		{name: "both", owedRow: true, owedWhole: true},
		{name: "a version written with no record", unrecorded: true},
	} {
		t.Run(debt.name, func(t *testing.T) {
			t.Parallel()
			retiredDocumentLeavesTheExcerptDrift(t, debt)
		})
	}
}

// retiredExcerptDebt is the debt of one case of
// TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheExcerptDriftInOnePass: owedRow owes a
// mention row of the retired document, owedWhole owes the document whole at a version 2 too large
// to cut, and unrecorded writes a version 2 with no record, which leaves the marking's state.
type retiredExcerptDebt struct {
	name                           string
	owedRow, owedWhole, unrecorded bool
}

// retiredDocumentLeavesTheExcerptDrift is one case of
// TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheExcerptDriftInOnePass, its debt debt.
func retiredDocumentLeavesTheExcerptDrift(t *testing.T, debt retiredExcerptDebt) {
	ctx := context.Background()
	const typedWords = "as typed once the document was retired"
	targets := []string{"CORE-101", "CORE-102", "CORE-103"}
	owedTarget := refs.Target{Kind: "issue", ID: "CORE-102"}
	text := func(words, rest string) string {
		var b strings.Builder
		for _, target := range targets {
			fmt.Fprintf(&b, "This paragraph cites dispatch://%s %s.\n\n", target, words)
		}
		return b.String() + rest
	}
	alice := model.Actor{Kind: "user", ID: "alice"}

	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "retired-excerpts", text(olderReadWords, ""))
	settle(t, database, document)
	recorded := heldCuts(t, database, document)
	if len(recorded) != len(targets) {
		t.Fatalf("version 1 indexed %d mentions, want %d: %+v", len(recorded), len(targets), recorded)
	}
	for target, cut := range recorded {
		if cut.version != 1 || cut.block == "" || cut.text == "" {
			t.Fatalf("version 1's write left the mention of %v holding %+v, want its cut stamped 1", target, cut)
		}
	}
	latest, rest := 1, ""
	if debt.owedWhole {
		latest, rest = 2, largeListSuffix(deferBlockIndexBlocks)
		uploadDocumentVersion(t, database, writer, document, text(newerReadWords, rest))
		if owed := owedVersionOfDocument(t, database, document); owed != latest {
			t.Fatalf("the upload of version %d left the document owed at %d, want %d", latest, owed, latest)
		}
	}
	if debt.unrecorded {
		latest = 2
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
		`, document, latest, text(newerReadWords, "")); err != nil {
			t.Fatalf("write version %d with no record: %v", latest, err)
		}
	}

	// The typing the retired document's save keeps, which no version holds.
	browserReplaceText(t, writer, document, text(typedWords, rest), alice)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, document, alice, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	settleCurrentGeneration(t, writer, document)
	var versions, pending int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from doc_settlements_pending where artifact_id = $1)
	`, document).Scan(&versions, &pending); err != nil {
		t.Fatalf("read the document's versions and pending settlement: %v", err)
	}
	live, _, err := writer.TextWithBlocks(ctx, document)
	if err != nil || !strings.Contains(live, typedWords) || versions != latest || pending != 0 {
		t.Fatalf("after the retired save the document holds %d version(s) and %d pending settlement(s) and reads %q (%v); want %d version(s), none pending and the typing kept",
			versions, pending, live, err, latest)
	}
	if debt.owedRow {
		// As MarkStaleExcerpts owes a row: its stamp set null, its excerpt kept.
		if _, err := database.Pool.Exec(ctx, `
			update refs set excerpt_version = null
			where from_kind = 'artifact' and from_id = $1 and to_kind = $2 and to_id = $3
		`, document, owedTarget.Kind, owedTarget.ID); err != nil {
			t.Fatalf("owe the mention of %v: %v", owedTarget, err)
		}
	}
	fake := clocktest.New(time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC))
	failed := fake.Now().Add(-time.Hour)
	if err := refs.DeferExcerptsAt(ctx, database.Pool, document, latest, time.Minute, time.Hour, &failed); err != nil {
		t.Fatalf("defer the document at version %d: %v", latest, err)
	}

	// What the loop must leave as it is, and the debt and the due backoff row it must leave behind.
	stored := readStoredRefs(t, database, document)
	rows := shownMentions(stored)
	freshness := excerptFreshnessOf(t, database, document)
	owed := owedVersionOfDocument(t, database, document)
	owedRows, wantRows := 0, 0
	if debt.owedRow {
		wantRows = 1
	}
	for _, row := range stored {
		if row.ExcerptVersion == nil {
			owedRows++
		}
	}
	if owedRows != wantRows || stored[owedTarget].ExcerptText == nil {
		t.Fatalf("the document's mention rows are %v, want %d of them owed and the mention of %v holding its excerpt: this test proves nothing of the debt",
			rows, wantRows, owedTarget)
	}
	freshAt := 0
	if freshness != nil {
		freshAt = *freshness
	}
	if (owed > freshAt) != debt.owedWhole {
		t.Fatalf("the document's owed row holds %d and its freshness %d, want it owed whole %t: this test proves nothing of the debt", owed, freshAt, debt.owedWhole)
	}
	if debt.unrecorded {
		// The marking's state: every row stamped below the latest version, and the freshness and
		// the owed row both below it too, which a marking that read no retirement would owe.
		for target, row := range stored {
			if row.ExcerptVersion == nil || *row.ExcerptVersion >= latest {
				t.Fatalf("the mention of %v is stamped %v, want it below version %d: this test proves nothing of the marking", target, derefInt(row.ExcerptVersion), latest)
			}
		}
		if max(freshAt, owed) >= latest {
			t.Fatalf("the document's freshness is %d and its owed row %d, want both below version %d: this test proves nothing of the marking", freshAt, owed, latest)
		}
	}
	var retry time.Time
	if err := database.Pool.QueryRow(ctx,
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the document's retry: %v", err)
	}
	if backoff, attempts := backoffAttempts(t, database, document); backoff != latest || attempts != 1 || retry.After(fake.Now()) {
		t.Fatalf("the backoff row holds version %d, %d attempts, due at %v, want version %d, 1 attempt, due by the fake's %v",
			backoff, attempts, retry, latest, fake.Now())
	}

	logs, logger := testLogger(slog.LevelInfo)
	deps := testServiceDeps(database)
	deps.Logger, deps.Clock, deps.Settle = logger, fake, time.Hour
	reconciler := newSeamService(t, deps)
	rested := make(chan struct{}, 1)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		reconciler.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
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
	const passRan, recordedDocuments = `msg="dispatch duty: leased pass ran"`, `msg="dispatch: reconciled reference excerpts"`
	const markedStale = `msg="dispatch: marked stale reference excerpts owed"`
	testwait.Next(t, "the reconciliation's first pass to end", logs.Stream(),
		loggedLine("dispatch duty: leased pass ran", "lease="+ReferenceExcerptLease))

	// leftAsItWas fails unless the loop left every mention row, the freshness and the owed row as
	// they were, with no row holding the typing.
	leftAsItWas := func(when string) {
		t.Helper()
		if held := shownMentions(readStoredRefs(t, database, document)); !maps.Equal(held, rows) {
			t.Fatalf("%s the mention rows are %v, want them as they were before the loop ran: %v", when, held, rows)
		}
		if holding := rowsHolding(t, database, document, typedWords); len(holding) != 0 {
			t.Fatalf("%s these rows hold the typing no version holds: %v", when, holding)
		}
		if after := excerptFreshnessOf(t, database, document); derefInt(after) != derefInt(freshness) {
			t.Fatalf("%s the freshness is %v, want it left at %v", when, derefInt(after), derefInt(freshness))
		}
		if after := owedVersionOfDocument(t, database, document); after != owed {
			t.Fatalf("%s the owed row holds %d, want it left at %d", when, after, owed)
		}
	}
	// nothingDue fails unless the drift at the loop's moment lists nothing and the retry read of a
	// wait from it answers none.
	nothingDue := func(when string) {
		t.Helper()
		moment := reconciler.excerptMoment()
		if drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, moment); err != nil || len(drifted) != 0 {
			t.Fatalf("%s the drift lists %+v (%v), want nothing: no read of a retired document is its latest version's text, so a pass that lists it defers it at each of its due times for ever",
				when, drifted, err)
		}
		if wait, due, err := refs.NextExcerptRetryAt(ctx, database.Pool, moment); err != nil || due {
			t.Fatalf("%s the retry read of a wait from %v answers %v (owed %t), %v; want none", when, moment, wait, due, err)
		}
	}

	// The backoff row is read before any retry read of the test's own, which would delete it too.
	leftAsItWas("after the first pass")
	if version, attempts := backoffAttempts(t, database, document); attempts != 0 {
		t.Fatalf("after the first pass the backoff row holds version %d, %d attempts, want none: a retry read that counts it holds the loop at a timer due already, for ever",
			version, attempts)
	}
	nothingDue("after the first pass")
	if next, err := refs.NextExcerptRetry(ctx, database.Pool); err != nil || !next.IsZero() {
		t.Fatalf("after the first pass the next retry is %v (%v), want the zero time", next, err)
	}
	testwait.Receive(t, "the loop to rest once its first pass has ended", rested)

	// The longest backoff is the ceiling with a fifth again of jitter (refs.DeferExcerptsAt).
	fake.Advance(2 * referenceExcerptRetryCeiling)
	nothingDue("once the fake has moved past any backoff")
	leftAsItWas("once the fake has moved past any backoff")
	select {
	case <-rested:
		t.Fatal("the loop rested a second time: a pass ran after its rest with no wake")
	default:
	}
	if passes := strings.Count(logs.Lines(passRan), "\n"); passes != 1 {
		t.Fatalf("the loop ran %d passes, want 1: it rested after its first and holds no timer\n%s", passes, logs.Lines(passRan))
	}
	if lines := logs.Lines(recordedDocuments); lines != "" {
		t.Fatalf("the loop recorded a document:\n%s", lines)
	}
	if lines := logs.Lines(markedStale); lines != "" {
		t.Fatalf("the loop's marking owed a mention of the retired document:\n%s", lines)
	}
}

// The reconciliation lists a document at version 2, and its first read of that document is the
// stored state of version 1, whose text was empty: a document made empty, then given its text in
// a version too large to cut. An empty document renders no text and no blocks, so that read is
// not version 2's text, and it is held to what any other read of an older version is held to: the
// first pass records no mention row and moves no freshness, and defers the document, so that the
// loop's own retry, with no wake, reads version 2 and records its cuts, stamped 2.
//
// A pass that takes the empty read for version 2's stored text with no blocks stores each mention
// with no excerpt, stamped 2, and moves the freshness to 2, so the block-index pass of version 2
// leaves those rows (RecordExcerpts' rule 4) and the mentions answer the document's name until its
// next version, though version 2 cuts an excerpt for each. That fails at the first pass's rows.
func TestAnEmptyReadOfAnOlderVersionIsDeferredAndRetriedUntilItCutsTheListedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const listed, older = 2, 1
	targets := []string{"CORE-101", "CORE-102", "CORE-103"}
	var text strings.Builder
	for _, target := range targets {
		fmt.Fprintf(&text, "This paragraph cites dispatch://%s in the words version two wrote.\n\n", target)
	}

	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "empty-then-large", "")
	settle(t, database, document)
	persisted := NewPgVersioned(database)
	stale, err := persisted.LoadDocument(ctx, document)
	if err != nil {
		t.Fatalf("load version %d of the document: %v", older, err)
	}
	probe, err := persisted.LoadDocument(ctx, document)
	if err != nil {
		t.Fatalf("load version %d of the document again: %v", older, err)
	}
	if rendered, err := foldLoaded(document, probe); err != nil || rendered.read == nil || rendered.read.markdown != "" || len(rendered.read.blocks) != 0 {
		t.Fatalf("the captured load renders as %+v (%v), want version %d's empty text with no blocks", rendered.read, err, older)
	}

	// A process of the release before, live in the fleet, has the upload owe each mention row.
	registerProcessOwingExcerptsByRow(t, database)
	uploadDocumentVersion(t, database, writer, document, text.String()+largeListSuffix(deferBlockIndexBlocks))
	if owed := owedVersionOfDocument(t, database, document); owed != listed {
		t.Fatalf("the upload of version %d left the document owed at %d, want %d", listed, owed, listed)
	}
	owedRows := heldCuts(t, database, document)
	if len(owedRows) != len(targets) {
		t.Fatalf("version %d wrote %d mention rows, want %d: %+v", listed, len(owedRows), len(targets), owedRows)
	}
	for target, cut := range owedRows {
		if cut != (heldCut{}) {
			t.Fatalf("the upload of version %d left the mention of %v holding %+v, want it owed with no excerpt", listed, target, cut)
		}
	}
	// Version 2 cuts an excerpt for every mention, so a row holding none stamped 2 holds the
	// empty read's cut.
	markdown, blocks, err := writer.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read version %d: %v", listed, err)
	}
	record, err := refs.ReadIndexedVersion(ctx, database.Pool, document, listed)
	if err != nil {
		t.Fatalf("read version %d's writer: %v", listed, err)
	}
	reader := refs.NewReader(ctx, database.Pool, record.Writer, "artifact", document, writer.origins)
	cuts := refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), writer.origins)
	for target := range owedRows {
		if cuts[target].Text == "" {
			t.Fatalf("version %d cuts no excerpt for the mention of %v; want one for every mention", listed, target)
		}
	}

	loads := &staleFirstLoad{VersionedStore: persisted, document: document, stale: stale}
	logs, logger := testLogger(slog.LevelInfo)
	fake := clocktest.New(time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Persistence, deps.Logger, deps.Clock, deps.Settle = loads, logger, fake, time.Hour
	reconciler := newSeamService(t, deps)
	drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, reconciler.excerptMoment())
	if err != nil || len(drifted) != 1 || drifted[0].FromID != document || drifted[0].Version != listed {
		t.Fatalf("the drift lists %+v (%v), want %s at version %d", drifted, err, document, listed)
	}

	rested := make(chan struct{}, 1)
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		reconciler.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{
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
	lines := logs.Stream()
	passEnded := loggedLine("dispatch duty: leased pass ran", "lease="+ReferenceExcerptLease)
	testwait.Next(t, "the reconciliation's first pass to end", lines, passEnded)

	if read := loads.documentLoads(); read != 1 {
		t.Fatalf("the first pass loaded the document %d times, want once, through the captured load of version %d", read, older)
	}
	if held := heldCuts(t, database, document); !maps.Equal(held, owedRows) {
		t.Fatalf("the first pass wrote mention rows from its empty read of version %d: %+v, want them as the upload left them, owed: %+v", older, held, owedRows)
	}
	if freshness := excerptFreshnessOf(t, database, document); freshness != nil && *freshness >= listed {
		t.Fatalf("the first pass moved the freshness to %d on its empty read of version %d, want it below %d", *freshness, older, listed)
	}
	if backoff, attempts := backoffAttempts(t, database, document); backoff != listed || attempts != 1 {
		t.Fatalf("after the first pass the backoff row holds version %d, %d attempts, want version %d, 1 attempt", backoff, attempts, listed)
	}
	var retry time.Time
	if err := database.Pool.QueryRow(ctx,
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the document's retry: %v", err)
	}

	fake.Advance(retry.Sub(fake.Now()) + time.Microsecond)
	testwait.Next(t, "a pass of the loop's own retry to record the document", lines,
		loggedLine("dispatch: reconciled reference excerpts", "documents=1"))
	testwait.Next(t, "the pass that recorded the document to end", lines, passEnded)
	testwait.Receive(t, "the loop to rest once the pass that recorded the document has ended", rested)

	if read := loads.documentLoads(); read != 2 {
		t.Fatalf("the reconciliation loaded the document %d times, want twice: the captured load, then the store's", read)
	}
	assertStoredExcerptsEqualCut(t, database, writer, document, listed, listed)
	if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != listed {
		t.Fatalf("after the retry the freshness is %v, want %d", freshness, listed)
	}
	if owed := owedVersionOfDocument(t, database, document); owed != 0 {
		t.Fatalf("after the retry the document is owed at %d, want no owed row", owed)
	}
}
