//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The loop's pass walks the seed before it drains the one-source queue. This batch owes one
// comment, which fits in the same drain pass. The pass removes the older build's edge from a
// key written in a code span with no edit or command. A pass that runs a batch asks for the
// loop's short step; the pass that finds the walk done reads the cursor's one row and asks
// for the loop's interval. The one-source drain logs the current kind and whether it is done.
func TestTheRefsDrainsPassWalksTheSeedAndDrainsWhatItOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := blockIndexService(t)
	logs, logger := testLogger(slog.LevelInfo)
	service := newTestServiceOnTo(t, database, logger)
	comment := createRawComment(t, database, "Blocked on CORE-1. Shown, not written: `CORE-2`.\n")
	if _, err := database.Pool.Exec(ctx,
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-2')`, comment); err != nil {
		t.Fatalf("write the edge an older build wrote from the key in code: %v", err)
	}
	// The comment stands for text stored before this release: neither queue holds a row for it,
	// and the walk's cursor stands at the start of every kind, where a database this release
	// deploys over holds it. The migration records the walk done on the empty database this
	// test's schema is made from, which is why the cursor is put back here.
	if _, err := database.Pool.Exec(ctx, `
		delete from refs_one_source_owed;
		delete from refs_forms_owed;
		update refs_one_source_seed
		   set comment_id = '00000000-0000-0000-0000-000000000000',
		       ask_id = '00000000-0000-0000-0000-000000000000',
		       message_id = '00000000-0000-0000-0000-000000000000',
		       document_id = '00000000-0000-0000-0000-000000000000',
		       done = false`); err != nil {
		t.Fatalf("store the comment as a build before this release left it: %v", err)
	}

	forms, oneSource := newFormsDrain(refs.RefsFormsOwed), newOneSourceDrain()
	drains := []*formsDrain{forms, oneSource}
	if wait := service.refsDrainsPass(ctx, drains); wait != blockIndexStep {
		t.Errorf("a pass that ran a batch of the walk waits %s, want the loop's short step %s", wait, blockIndexStep)
	}

	if owed := oneSourceOwedRows(t, database); len(owed) != 0 {
		t.Fatalf("the pass left %v owed, want the source its walk owed drained by that same pass", owed)
	}
	if citesIssue(t, database, "comment", comment, "CORE-2") {
		t.Errorf("the key written in a code span still holds an edge: %v", refsFrom(t, database, "comment", comment))
	}
	if !citesIssue(t, database, "comment", comment, "CORE-1") {
		t.Errorf("the key written in prose lost its edge: %v", refsFrom(t, database, "comment", comment))
	}
	if lines := linesHolding(logs.String(), "refs one-source index"); !strings.Contains(lines, "seed_kind=comment") ||
		!strings.Contains(lines, "seed_done=false") {
		t.Errorf("the one-source drain logged\n%s\nwant the kind the walk is on and that it is not done", lines)
	}

	// The passes after it walk the kinds left; the one that finds the walk done reads the
	// cursor's one row, and no source table, and asks for the loop's interval.
	for pass := 0; pass < 12 && !oneSource.seed.done; pass++ {
		service.refsDrainsPass(ctx, drains)
	}
	if !oneSource.seed.done {
		t.Fatal("twelve passes over one comment left the walk unfinished")
	}
	if wait := service.refsDrainsPass(ctx, drains); wait != BlockIndexReconcileInterval {
		t.Errorf("a pass that found the walk done waits %s, want the loop's interval %s", wait, BlockIndexReconcileInterval)
	}
	if lines := linesHolding(logs.String(), "refs one-source index"); !strings.Contains(lines, "seed_done=true") {
		t.Errorf("the one-source drain logged\n%s\nwant a line saying the walk is done", lines)
	}
}

// The one-source seed waits for every transaction open in its database when it first looks: a
// writer that loaded the version hook's earlier body before 20261203001004 replaced it holds no
// lock the migration waited for, so the walk must not pass its document while it runs. The open
// transaction holds the document batch back for as long as it is open, and the batch runs once it
// commits. TestTheOneSourceSeedWithoutItsGateRunsBesideAnEarlierTransaction is the control.
func TestTheOneSourceSeedWaitsForATransactionOpenBeforeItsFirstBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document, earlier := oneSourceSeedBehindAnEarlierTransaction(t)
	for pass := range 2 {
		state := &oneSourceSeedState{}
		if wait := service.seedOneSourceTick(ctx, state); wait != BlockIndexReconcileInterval || state.kind != "artifact" {
			t.Fatalf("pass %d beside the earlier transaction waits %s on kind %q, want %s on artifact", pass, wait, state.kind, BlockIndexReconcileInterval)
		}
		if owed := oneSourceOwedRows(t, service.store); len(owed) != 0 {
			t.Fatalf("pass %d owed %v while a transaction from before the walk was open, want nothing", pass, owed)
		}
	}
	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier transaction: %v", err)
	}
	if wait := service.seedOneSourceTick(ctx, &oneSourceSeedState{}); wait != blockIndexStep {
		t.Fatalf("the pass after the earlier transaction committed waits %s, want %s", wait, blockIndexStep)
	}
	if owed := oneSourceOwedRows(t, service.store); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("after the earlier transaction committed the seed owed %v, want the document %s", owed, document)
	}
}

// Switching the observer to a role without statistics privileges hides a still-open writer's
// start without changing that transaction. Losing visibility must not release the seed gate.
func TestTheOneSourceSeedKeepsACapturedTransactionWhoseStartBecomesHidden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, earlier := oneSourceSeedBehindAnEarlierTransaction(t)
	database := service.store
	role := pgx.Identifier{"seed_gate_reader_" + database.Pool.Config().ConnConfig.Database}.Sanitize()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" nologin"); err != nil {
		if sqlstate.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the seed gate's hidden-start test needs CREATEROLE: %v", err)
		}
		t.Fatalf("create the seed gate's observer role: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the seed gate's observer role: %v", err)
		}
	})
	if _, err := database.Pool.Exec(ctx, "grant "+role+" to current_user with set true, inherit false"); err != nil {
		t.Fatalf("allow the observer to switch to the restricted role: %v", err)
	}
	var hidden atomic.Bool
	defer hidden.Store(false)
	observed := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
			statement := "reset role"
			if hidden.Load() {
				statement = "set role " + role
			}
			_, err := conn.Exec(ctx, statement)
			return true, err
		}
	})
	gated := newTestServiceOn(t, observed)
	hidden.Store(true)
	if ready, err := gated.oneSourceSeedMayRun(ctx); err != nil || ready || gated.oneSourceSeedGate.captured {
		t.Fatalf("a hidden transaction before capture leaves ready=%t captured=%t err=%v, want a closed, uncaptured gate",
			ready, gated.oneSourceSeedGate.captured, err)
	}
	hidden.Store(false)
	if ready, err := gated.oneSourceSeedMayRun(ctx); err != nil || ready || !gated.oneSourceSeedGate.captured {
		t.Fatalf("the visible earlier transaction leaves ready=%t captured=%t err=%v, want a closed, captured gate",
			ready, gated.oneSourceSeedGate.captured, err)
	}
	hidden.Store(true)
	if ready, err := gated.oneSourceSeedMayRun(ctx); err != nil || ready {
		t.Fatalf("the still-open captured transaction with a hidden start leaves ready=%t err=%v, want the gate closed", ready, err)
	}
	later, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin an unrelated transaction after capture: %v", err)
	}
	defer func() { _ = later.Rollback(ctx) }()
	if _, err := later.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("start the unrelated later transaction: %v", err)
	}
	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the captured transaction: %v", err)
	}
	if ready, err := gated.oneSourceSeedMayRun(ctx); err != nil || !ready {
		t.Fatalf("the captured transaction ended, with only a new hidden transaction open: ready=%t err=%v, want the gate open", ready, err)
	}
}

// Control for TestTheOneSourceSeedWaitsForATransactionOpenBeforeItsFirstBatch: with the gate
// removed, the same earlier transaction leaves the document batch free to run while it is open.
func TestTheOneSourceSeedWithoutItsGateRunsBesideAnEarlierTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document, earlier := oneSourceSeedBehindAnEarlierTransaction(t)
	defer func() { _ = earlier.Rollback(ctx) }()
	service.oneSourceSeedGate.opened = true
	if wait := service.seedOneSourceTick(ctx, &oneSourceSeedState{}); wait != blockIndexStep {
		t.Fatalf("the ungated pass waits %s, want %s", wait, blockIndexStep)
	}
	if owed := oneSourceOwedRows(t, service.store); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("the ungated pass owed %v beside the earlier transaction, want the document %s", owed, document)
	}
}

// oneSourceSeedBehindAnEarlierTransaction stands the walk at its document kind over one document
// whose latest text holds a code span, with that document's queue row cleared, and opens another
// transaction before any pass looks at the database.
func oneSourceSeedBehindAnEarlierTransaction(t *testing.T) (*Service, string, pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	database, _ := blockIndexService(t)
	_, logger := testLogger(slog.LevelInfo)
	service := newTestServiceOnTo(t, database, logger)
	document := createIssueDocument(t, database, 1, "Shown, not written: `CORE-2`.\n")
	if _, err := database.Pool.Exec(ctx, `
		delete from refs_one_source_owed;
		update refs_one_source_seed
		   set comment_id = null, ask_id = null, message_id = null,
		       document_id = '00000000-0000-0000-0000-000000000000', done = false`); err != nil {
		t.Fatalf("stand the walk at the stored document: %v", err)
	}
	earlier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = earlier.Rollback(context.Background()) })
	if _, err := earlier.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("start the earlier transaction: %v", err)
	}
	return service, document, earlier
}

func TestTheOneSourceDrainDoesNotLogCountsOnFailure(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := blockIndexService(t)
	logs, logger := testLogger(slog.LevelInfo)
	service := newTestServiceOnTo(t, database, logger)
	comment := createRawComment(t, database, "Blocked on CORE-2.\n")

	drain := newOneSourceDrain()
	drain.seed.done = true
	drain.cursor = refs.Owed{Queue: drain.queue, Kind: "comment", ID: comment, EnqueuedAt: refsGrammarWritten}
	cursor, logged, loggedSeed := drain.cursor, drain.logged, drain.loggedSeed
	if _, err := database.Pool.Exec(ctx, `alter table refs_one_source_owed rename to refs_one_source_owed_unavailable`); err != nil {
		t.Fatalf("hide the one-source queue: %v", err)
	}

	if wait := service.refsFormsTick(ctx, drain); wait != BlockIndexReconcileInterval {
		t.Errorf("failed pass waits %s, want %s", wait, BlockIndexReconcileInterval)
	}
	failedLog := logs.String()
	if lines := linesHolding(failedLog, "dispatch: refs one-source reconciliation"); !strings.Contains(lines, "level=ERROR") ||
		!sqlstate.TextNamesSQLState(lines, pgerrcode.UndefinedTable) {
		t.Errorf("failed pass logged\n%s\nwant an error for the missing queue", failedLog)
	}
	if lines := linesHolding(failedLog, "dispatch: refs one-source index"); lines != "" {
		t.Errorf("failed pass logged counts:\n%s", lines)
	}
	if drain.cursor != cursor || drain.logged != logged || drain.loggedSeed != loggedSeed {
		t.Error("the failed pass changed the cursor or last logged state")
	}

	if _, err := database.Pool.Exec(ctx, `alter table refs_one_source_owed_unavailable rename to refs_one_source_owed`); err != nil {
		t.Fatalf("restore the one-source queue: %v", err)
	}
	service.refsFormsTick(ctx, drain)
	lines := linesHolding(logs.String()[len(failedLog):], "dispatch: refs one-source index")
	if !strings.Contains(lines, "texts=1 ") || !strings.Contains(lines, "owed_texts=0") || !strings.Contains(lines, "seed_done=true") {
		t.Errorf("the next pass logged\n%s\nwant one drained text, none still owed and the seed done", lines)
	}
}

// oneSourceOwedRows is every row of the one-source queue as "kind id", sorted.
func oneSourceOwedRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	return queryStrings(t, database, "read refs_one_source_owed",
		`select kind || ' ' || id::text from refs_one_source_owed order by 1`)
}

// queryStrings is the one text column query answers, in the order it answers them.
func queryStrings(t *testing.T, database *store.Store, what, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return read
}

// edgesTo is each source holding an edge to the issue key, as "<table> <source id>", once each
// and sorted: the sources a reader counts as that issue's backlinks, over the four tables an
// indexed source writes. One source's blocks may hold two edges to one issue, so the rows are
// distinct: what this reads is which source points at the issue, through which table.
func edgesTo(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	return queryStrings(t, database, "read the edges to "+key, `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'issue' and to_id = $1
		union
		select 'block_refs ' || artifact_id::text from block_refs where to_kind = 'issue' and to_id = $1
		union
		select 'comment_block_refs ' || comment_id::text from comment_block_refs where to_kind = 'issue' and to_id = $1
		union
		select 'ask_block_refs ' || ask_id::text from ask_block_refs where to_kind = 'issue' and to_id = $1
		order by 1
	`, key)
}

// oneSourceAnswerMarkdown is a document whose ask block's opening line carries the answer's own
// words, as a version written while a build that kept them in the opener served holds them
// (pmdoc/testdata/corpus/ask-answered.md): the question names question, the option names it too,
// and the answer names answered.
func oneSourceAnswerMarkdown(question, answered string) string {
	return "Context for the decision.\n\n" +
		`:::ask{#q1 urgency="med" multiple="false" state="answered" answered_by="alice" ` +
		`answered_at="2026-09-12T13:20:00Z" selected="[]" answer="Take ` + answered + ` instead."}` + "\n" +
		"Which way for " + question + "?\n\n" +
		"* Follow " + question + ": the way it points\n" +
		"* Hold: wait here\n" +
		":::\n"
}

// The drain converges every edge the one-source rule changes, with no edit and no command run.
// Four sources are stored as a build that predates the rule left them, each with the edges that
// build wrote:
//
//   - a comment and a document whose text names one issue in prose and another by its bare key in
//     a code span, with an edge to each from the source and from its block: a bare key written in
//     code is held by no index now, so the code span's edges go and the prose's stay;
//   - a document holding an answered ask block, with an edge to the question's issue and one to
//     the issue the opening line's `answer` value names, from the document and from its block:
//     the ask is its answer's one source, so the answer's edges go and the question's stay, the
//     document being the source of a mention inside an ask block;
//   - the block's ask, with its own edge to the question's issue and the part edges of its
//     question, its option and its answer: this build leaves the question and the options to
//     the document's block, so the ask's own rows and those two part edges go and the answer
//     part's edge, read from the answer's written words, stays.
//
// The passes run until the queue holds nothing but the one document whose live text is ahead of
// its latest version, which stays owed as the forms drain leaves one.
func TestTheOneSourceDrainConvergesWhatAnOlderBuildIndexed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X')
	`); err != nil {
		t.Fatalf("seed the issues the texts name: %v", err)
	}
	edge := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write the edge an older build wrote, %s: %v", what, err)
		}
	}

	// The comment and the document: CORE-1 in prose, CORE-2 in a code span.
	const inCode = "Blocked on CORE-1. Shown, not written: `CORE-2`.\n"
	comment := createRawComment(t, database, inCode)
	notes := createIndexedNotes(t, database, service, inCode)

	// The document holding an answered ask block, and the block's ask: the question names
	// CORE-3, the opening line's answer names CORE-4. This build takes those attributes off every
	// text it writes (withoutUnkeptAskAttributes), so the document is stored here as only a build
	// that kept an answered ask's words in its opener leaves it (createOlderBuildDocument).
	decision := createOlderBuildDocument(t, database, "decision", oneSourceAnswerMarkdown("CORE-3", "CORE-4"))
	var stored string
	if err := database.Pool.QueryRow(ctx,
		`select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, decision).Scan(&stored); err != nil {
		t.Fatalf("read the stored version: %v", err)
	}
	if !strings.Contains(stored, `answer="Take CORE-4 instead."`) {
		t.Fatalf("the stored version does not carry the answer in its opening line, so this row tests nothing:\n%s", stored)
	}
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options, answer, state, block_id, block_artifact_id, created_at)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-3?',
		        '[{"label":"Follow CORE-3"},{"label":"Hold"}]',
		        '{"user":"alice","selected":["Follow CORE-3"],"text":"Take CORE-4 instead.","at":"2026-09-12T13:20:00Z"}',
		        'answered', 'q1', $1::uuid, $2)
		returning id::text
	`, decision, refsGrammarWritten).Scan(&ask); err != nil {
		t.Fatalf("write the block's ask: %v", err)
	}

	// A document whose live text is ahead of its latest version: the drain leaves it owed.
	ahead := createOwedDocument(t, database, service, "CORE-1", "", "ahead", "Blocked on CORE-1.\n", "Old text.\n")

	owed := oneSourceOwedRows(t, database)
	for _, source := range []string{"comment " + comment, "artifact " + notes, "artifact " + decision, "ask " + ask, "artifact " + ahead} {
		if !slices.Contains(owed, source) {
			t.Fatalf("the one-source queue holds %v, want %s among them", owed, source)
		}
	}

	// converged is the edges this build writes for these records: the prose key kept with its
	// block edge, the key in code held by no index, the ask's own rows and its question's and
	// its option's part edges gone - the document's block holds that question - and the answer's
	// words read from the ask alone.
	converged := []struct {
		key   string
		edges []string
	}{
		{"CORE-1", []string{
			"block_refs " + notes,
			"comment_block_refs " + comment,
			"refs artifact " + notes,
			"refs comment " + comment,
		}},
		{"CORE-2", nil},
		{"CORE-3", []string{"block_refs " + decision, "refs artifact " + decision}},
		{"CORE-4", []string{"ask_block_refs " + ask}},
	}
	requireConverged := func(after string) {
		t.Helper()
		for _, want := range converged {
			if got := edgesTo(t, database, want.key); !slices.Equal(got, want.edges) {
				t.Errorf("after %s the edges to %s are\n%s\nwant\n%s", after, want.key,
					strings.Join(got, "\n"), strings.Join(want.edges, "\n"))
			}
		}
	}
	// drain runs passes until the queue holds the one document whose live text is ahead alone: a
	// row a pass leaves owed is read again on the next walk, and the walk starts over once a
	// listing is not full.
	liveAhead := newFormsLiveAhead()
	drain := func(what string) {
		t.Helper()
		cursor := refs.Owed{}
		var tick RefsFormsTick
		for pass := range 6 {
			passed, err := service.ReconcileRefsForms(ctx, refs.RefsOneSourceOwed, cursor, liveAhead)
			if err != nil {
				t.Fatalf("one-source drain pass %d of %s: %v", pass, what, err)
			}
			tick, cursor = passed, passed.Cursor
			if tick.OwedTexts == 1 {
				break
			}
		}
		if got, want := oneSourceOwedRows(t, database), []string{"artifact " + ahead}; !slices.Equal(got, want) {
			t.Fatalf("the one-source queue holds %v after the drain's passes over %s (%#v), want the document whose live text is ahead alone",
				got, what, tick)
		}
	}

	drain("the text an older build stored")
	requireConverged("the drain of the text an older build stored")

	// An older build now re-indexes each of those texts with the rule before this one, writing
	// the edges this rule drops back: its edge from a key in code, the ask's own edge and its
	// question's and option's part edges, and the document's edges from the words its opening
	// line carries. It writes no source row, so the insert into each edge table is all there is
	// to see, and each one owes the queue its source (migrations
	// 20261203001005-20261203001009).
	for _, back := range []struct{ kind, table, column, id, key string }{
		{"comment", "refs", "", comment, "CORE-2"},
		{"artifact", "refs", "", notes, "CORE-2"},
		{"artifact", "refs", "", decision, "CORE-4"},
		{"ask", "refs", "", ask, "CORE-3"},
		{"comment", "comment_block_refs", "comment_id", comment, "CORE-2"},
		{"artifact", "block_refs", "artifact_id", notes, "CORE-2"},
		{"artifact", "block_refs", "artifact_id", decision, "CORE-4"},
		{"ask", "ask_block_refs", "ask_id", ask, "CORE-3"},
	} {
		if back.table == "refs" {
			edge(back.kind+" to "+back.key,
				`insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'issue', $3)`, back.kind, back.id, back.key)
			continue
		}
		// The edge rides on a block the source holds, as an older build's index of the same text
		// writes it: a block id of its own would be one no index of this build reconciles.
		block := queryStrings(t, database, "read a block of the "+back.kind,
			`select distinct block_id from `+back.table+` where `+back.column+` = $1::uuid order by 1 limit 1`, back.id)
		if len(block) != 1 {
			t.Fatalf("the %s holds no block edge after this build's index, so an older build's re-index has no block to write from", back.kind)
		}
		columns, values := back.column+", block_id, from_node, to_kind, to_id", "$1::uuid, $2, 'n-' || $2, 'issue', $3"
		if back.table == "block_refs" {
			columns, values = columns+", created_version", values+", 1"
		}
		edge(back.kind+"'s block to "+back.key,
			`insert into `+back.table+` (`+columns+`) values (`+values+`)`, back.id, block[0], back.key)
	}
	owed = oneSourceOwedRows(t, database)
	for _, source := range []string{"comment " + comment, "artifact " + notes, "artifact " + decision, "ask " + ask} {
		if !slices.Contains(owed, source) {
			t.Fatalf("after an older build wrote its edges back the queue holds %v, want %s among them", owed, source)
		}
	}

	drain("the edges an older build wrote back")
	requireConverged("the drain of the edges an older build wrote back")

	if citesIssue(t, database, "artifact", ahead, "CORE-1") {
		t.Errorf("the document whose live text is ahead was indexed at its latest version: %s",
			fmt.Sprint(refsFrom(t, database, "artifact", ahead)))
	}
}

// olderBuildRenderer is the renderer version the builds that kept an answered ask's words in its
// opening line stamped on each version they wrote: another renderer version than this build's
// (pmdoc.OtherRenderer).
const olderBuildRenderer = 4

// createOlderBuildDocument creates a document of CORE-1 as a build that kept an answered ask's
// words in its ask block's opening line left it: markdown read as stored text is read
// (pmdoc.ParseRendering, which keeps those words) as the document's whole stored history, its
// version 1 holding markdown stamped with that build's renderer version (olderBuildRenderer), no
// settlement pending and its blocks indexed at version 1, as the earlier release indexes them.
// This build reads its live state as that version's text (holdsRendering), so its block index
// runs as it runs for any document whose read holds its latest version.
func createOlderBuildDocument(t *testing.T, database *store.Store, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&document); err != nil {
		t.Fatalf("create %s: %v", slug, err)
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read %s as stored text: %v", slug, err)
	}
	storeFixture(t, database, document, tree)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, renderer_version, created_at, authors)
		values ($1, 1, $2, $3, $4, '[{"kind":"user","id":"alice"}]')
	`, document, markdown, olderBuildRenderer, refsGrammarWritten); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 1 where artifact_id = $1`, document); err != nil {
		t.Fatalf("index the version as the earlier release does: %v", err)
	}
	return document
}
