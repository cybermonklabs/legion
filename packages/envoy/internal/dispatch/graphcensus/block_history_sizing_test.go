package graphcensus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CopyBlockTextsToTheEnd runs docs' copy of document_block_texts into document_block_spans on s,
// the copy arm alone (docs.Service.CopyBlockTextsToTheEndForTest), until it owes nothing.
// block_spans_copy_tick_test.go sets it: that file is an external test of this package, which may
// import docs, where this package's own tests may not, since docs imports graphcensus.
var CopyBlockTextsToTheEnd func(t *testing.T, s *store.Store)

// copyToTheEnd runs CopyBlockTextsToTheEnd, failing t where no file of the test binary set it.
func copyToTheEnd(t *testing.T, s *store.Store) {
	t.Helper()
	if CopyBlockTextsToTheEnd == nil {
		t.Fatal("no copy arm to run: block_spans_copy_tick_test.go, which sets CopyBlockTextsToTheEnd, is not in this test binary")
	}
	CopyBlockTextsToTheEnd(t, s)
}

// windowMargin is how far before the sizing's window opens the inventory's histories set the
// last version of the design document outside it: the window opens later as the test runs, and
// the design document's next version, an hour later, stays inside it for the hour less this.
const windowMargin = 5 * time.Minute

// sizedHistory writes the history every database of the sizing's inventory holds, by the same
// steps: the block-text fixture (blocktexttest.History) and the moving document (writeMoving),
// in main's shape (refstest.AsMainLeavesThem), and a later version of the design document this
// build writes, every version then dated later by shift, which the first call sets (shift zero)
// from its database's clock. The shift opens the sizing's window of sizingWindowDays
// windowMargin after the design document's third version, so that version is the one before the
// window, and every later version, the deletions of the design document and of the typed-blocks
// document, the restore and the move among them, is inside it.
func sizedHistory(t *testing.T, database *store.Store, shift *time.Duration) *blocktexttest.Fixture {
	t.Helper()
	ctx := context.Background()
	fixture := blocktexttest.History(t, database)
	writeMoving(t, database)
	refstest.AsMainLeavesThem(t, database.Pool)
	design := fixture.Documents[0]
	third := design.Versions[2].At
	design.Write(t, design.Versions[len(design.Versions)-1].Markdown+"\nOne more paragraph, written by this build after the history took main's shape.\n")
	if *shift == 0 {
		var now time.Time
		if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		*shift = now.Add(-sizingWindowDays * 24 * time.Hour).Add(-windowMargin).Sub(third)
	}
	shiftVersions(t, database, *shift, "", 0)
	return fixture
}

// movingCreated is when the moving document was made, before the shift; each of its versions is
// dated an hour after the one before it.
var movingCreated = time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

// writeMoving writes the moving document through this build's writer (refs.IndexBlocks):
// seedSizedHistory's three versions, whose second moves a paragraph out of its callout, each block
// under the id renderedBlocks gives it. It is the move the replay counts (replayParents), which
// the fixture's own versions make none of: a parse over the version before gives a block it moves
// a fresh id and a row of its own, which the replay does not match across the two versions.
func writeMoving(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	moving := blocktexttest.NewDocument(t, database, "moving", movingCreated)
	for index, version := range []string{sizedVersion1, sizedVersion2, sizedVersion3} {
		number, at := index+1, movingCreated.Add(time.Duration(index+1)*time.Hour)
		rendered, blocks := renderedBlocks(t, version)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin version %d of the moving document: %v", number, err)
		}
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4)
		`, moving.ID, number, rendered, at); err != nil {
			t.Fatalf("write version %d of the moving document: %v", number, err)
		}
		if _, won, _, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, moving.ID, number, at, rendered, blocks, nil, nil, text.Origins{}, refs.TypedFacts{}); err != nil || !won {
			t.Fatalf("index version %d of the moving document: won %t, %v", number, won, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit version %d of the moving document: %v", number, err)
		}
	}
}

// shiftVersions dates database's versions later by shift: every version, or, where document is
// not empty, its version number alone.
func shiftVersions(t *testing.T, database *store.Store, shift time.Duration, document string, number int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set created_at = created_at + $1::bigint * interval '1 microsecond'
		where $2 = '' or (artifact_id = $2::uuid and number = $3)
	`, shift.Microseconds(), document, number); err != nil {
		t.Fatalf("date the versions of the inventory's history: %v", err)
	}
}

// sizedAnswers is what a sizing read of the block history answers, written out by name: the four
// counts of sized_texts and replayParents' moved, read and unreadable counts, and, where the read
// gives them, each row of the replay's statement.
type sizedAnswers map[string]string

// mainSizing is main's reading of the window on the oracle: its sized_texts arm with its four
// counts (refstest.MainE4cb76f8SizedTexts) and its replayVersionsQuery
// (refstest.MainE4cb76f8ReplayVersions), folded as main's replayParents folds it (mainReplayed),
// in one read-only repeatable-read transaction, as the census reads them.
func mainSizing(t *testing.T, oracle *store.Store) sizedAnswers {
	t.Helper()
	ctx := context.Background()
	tx, err := oracle.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin main's sizing on the oracle: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	answers := sizedAnswers{}
	var block, restored, gone, written int64
	if err := tx.QueryRow(ctx, refstest.MainE4cb76f8SizedTexts).Scan(&block, &restored, &gone, &written); err != nil {
		t.Fatalf("main's sized_texts on the oracle: %v", err)
	}
	answers.counts(block, restored, gone, written)
	if err := installStoreBlockSchema(ctx, tx); err != nil {
		t.Fatalf("install the oracle's block schema: %v", err)
	}
	rows, err := tx.Query(ctx, refstest.MainE4cb76f8ReplayVersions)
	if err != nil {
		t.Fatalf("main's replayVersionsQuery on the oracle: %v", err)
	}
	replayed, err := mainReplayed(rows, answers)
	if err != nil {
		t.Fatalf("main's replayVersionsQuery on the oracle: %v", err)
	}
	answers.replayed(replayed)
	return answers
}

// counts sets the four counts of sized_texts.
func (a sizedAnswers) counts(block, restored, gone, written int64) {
	for name, count := range map[string]int64{"block": block, "block_restored": restored, "block_gone": gone, "block_text": written} {
		a[name] = strconv.FormatInt(count, 10)
	}
}

// replayed sets replayParents' three counts.
func (a sizedAnswers) replayed(replayed replayedParents) {
	a["moved"], a["read"], a["unreadable"] = strconv.FormatInt(replayed.moved, 10), strconv.FormatInt(replayed.read, 10), strconv.FormatInt(replayed.unreadable, 10)
}

// mainReplayed is replayParents' fold at e4cb76f8 (sizing_replay.go) over rows, the replay
// statement's answer, writing each row out into answers beside it. This build's fold also admits
// each version by the schema version it declares before its parse; main's statement answers no
// schema version and main's fold parsed every version, so mainReplayed passes 0, which declares
// none.
func mainReplayed(rows pgx.Rows, answers sizedAnswers) (replayedParents, error) {
	defer rows.Close()
	var done replayedParents
	var document string
	var earlier *placedVersion
	var changes []blockTextChange
	for number := 0; rows.Next(); number++ {
		var artifactID string
		var version, part int
		var refKey, markdown, blockID, text, before *string
		if err := rows.Scan(&artifactID, &version, &part, &refKey, &markdown, &blockID, &text, &before); err != nil {
			return replayedParents{}, err
		}
		answers[fmt.Sprintf("replay row %05d", number)] = writtenReplayRow(artifactID, version, part, refKey, markdown, blockID, text, before)
		if artifactID != document {
			document, earlier, changes = artifactID, nil, changes[:0]
		}
		if part == 0 {
			changes = append(changes, blockTextChange{id: *blockID, text: text, earlier: before})
			continue
		}
		done.read++
		later := placeVersion(*refKey, markdown, 0)
		if later == nil {
			done.unreadable++
		}
		if earlier != nil && later != nil {
			done.moved += movedBlocks(earlier, later, changes)
		}
		earlier, changes = later, changes[:0]
	}
	return done, rows.Err()
}

// writtenReplayRow writes out one row of the replay's statement, its markdown by its digest and
// a text past 160 bytes by its head, its bytes and its digest, so a row stays small however long
// the text it reads.
func writtenReplayRow(artifactID string, version, part int, refKey, markdown, blockID, text, before *string) string {
	shown := func(value *string) string {
		switch {
		case value == nil:
			return "null"
		case len(*value) <= 160:
			return strconv.Quote(*value)
		}
		sum := sha256.Sum256([]byte(*value))
		return fmt.Sprintf("%s… (%d bytes, sha256 %s)", strconv.Quote((*value)[:80]), len(*value), hex.EncodeToString(sum[:8]))
	}
	digest := "null"
	if markdown != nil {
		sum := sha256.Sum256([]byte(*markdown))
		digest = hex.EncodeToString(sum[:8])
	}
	return fmt.Sprintf("%s v%d part %d ref %s markdown %s block %s text %s earlier %s",
		artifactID, version, part, shown(refKey), digest, shown(blockID), shown(text), shown(before))
}

// censusSizing is this build's reading of the window on database: the census's sizing (the
// report's terms block, block_restored, block_gone, block_text and block_parent_moved), and the
// rows of this build's replay statement over the relation the census reads the block history
// from, for the form the census reads (versions.ReadForm), beside them. A row's schema version,
// which main's statement does not answer, is read and not written out.
func censusSizing(t *testing.T, database *store.Store, report *StoreReport) sizedAnswers {
	t.Helper()
	if report == nil {
		var err error
		if report, err = StoreCensus(context.Background(), database.Pool.Config().ConnString(), true, nil); err != nil {
			t.Fatalf("take the store census with its sizing: %v", err)
		}
	}
	answers := sizedAnswers{}
	terms := map[string]StoreKind{}
	for _, kind := range report.Sizing.Kinds {
		terms[kind.Name] = kind
	}
	answers.counts(terms["block"].Writes, terms["block_restored"].Writes, terms["block_gone"].Writes, terms["block_text"].Writes)
	moved := terms[movedParents]
	answers.replayed(replayedParents{moved: moved.Writes, read: moved.Replayed, unreadable: moved.Unreadable})
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the replay's statement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var view bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.document_block_history') is not null`).Scan(&view); err != nil {
		t.Fatalf("look up the block history: %v", err)
	}
	relation := blockTextsTable
	if view {
		relation = blockHistoryView
	}
	form, err := versions.ReadForm(ctx, tx)
	if err != nil {
		t.Fatalf("read the version form: %v", err)
	}
	rows, err := tx.Query(ctx, replayVersionsQuery(form, blockHistoryRows(relation)))
	if err != nil {
		t.Fatalf("this build's replay statement: %v", err)
	}
	for number := 0; rows.Next(); number++ {
		var artifactID string
		var version, part, declared int
		var refKey, markdown, blockID, text, before *string
		if err := rows.Scan(&artifactID, &version, &part, &refKey, &markdown, &declared, &blockID, &text, &before); err != nil {
			t.Fatalf("this build's replay statement: %v", err)
		}
		answers[fmt.Sprintf("replay row %05d", number)] = writtenReplayRow(artifactID, version, part, refKey, markdown, blockID, text, before)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("this build's replay statement: %v", err)
	}
	return answers
}

// requireTheWindowReadsItsCases fails t unless main's reading of the window holds a first text, a
// text after a deletion, a deletion, a move and a version replayed, and reads, of the design
// document, its third version as the one before the window and its second not at all, since
// equal readings that held none of them would hold nothing of them.
func requireTheWindowReadsItsCases(t *testing.T, want sizedAnswers, design string) {
	t.Helper()
	for _, name := range []string{"block", "block_restored", "block_gone", "block_text", "moved", "read"} {
		if want[name] == "0" {
			t.Errorf("main's reading of the window counts no %s, so the sizing's rows would hold nothing of it", name)
		}
	}
	before, second := false, false
	for name, row := range want {
		if strings.HasPrefix(name, "replay row") {
			before = before || strings.HasPrefix(row, design+" v3 part 1 ")
			second = second || strings.HasPrefix(row, design+" v2 ")
		}
	}
	if !before || second {
		t.Errorf("main's replay reads the design document's third version as the one before the window: %t, and its second: %t; want the third alone", before, second)
	}
	if t.Failed() {
		t.FailNow()
	}
}

// requireSameSizing fails t for each name got and want answer otherwise, naming phase and the
// name, the first ten of them and then their count.
func requireSameSizing(t *testing.T, phase string, got, want sizedAnswers) {
	t.Helper()
	names := slices.Sorted(maps.Keys(want))
	for name := range got {
		if _, wanted := want[name]; !wanted {
			names = append(names, name)
		}
	}
	differ := 0
	for _, name := range names {
		answer, answered := got[name]
		expected, expectedHeld := want[name]
		if answered && expectedHeld && answer == expected {
			continue
		}
		if differ++; differ > 10 {
			continue
		}
		if !answered {
			answer = "nothing"
		}
		if !expectedHeld {
			expected = "nothing"
		}
		t.Errorf("%s: the sizing's %s: this build reads %s on the subject, where main's statements read %s on the oracle", phase, name, answer, expected)
	}
	if differ > 10 {
		t.Errorf("%s: the sizing reads otherwise than main in %d places in all", phase, differ)
	}
}

// The sizing of the census's window reads the block history after the block-text rule as main's
// statements read the same history before it, refs'
// TestEachBlockTextReadAnswersAsBeforeTheRule for this package's reads. Two databases are built by
// the same steps, each its own storetest.Open database (sizedHistory), the window opening between
// the design document's third and fourth versions. The oracle stops there and is read through
// main's sized_texts arm and replayVersionsQuery, folded as main folds it; the subject runs the
// copy to its end and takes the contract migrations, C1 and C2, and is read through the census
// (StoreCensus): the four counts of sized_texts, which tell a block's first text from a text
// after a deletion, and replayParents' moved, read and unreadable counts, and beside them each row
// of this build's replay statement against main's. The phases are: after the contract migrations;
// a restore of the subject (storetest.Restore); and a later edit of the typed-blocks document
// written to both, after C2 on the subject. A further row reads the window on a copy of the
// oracle's history on a database migrated through the migration before 20261202155452 alone
// (openBeforeTheBlockSpans), where document_block_texts alone holds the history.
//
// Not parallel: a census with its sizing installs the store's block schema in the process
// (installStoreBlockSchema), so this test must not run beside another test, and a test that does
// not call t.Parallel ends before Go starts the package's parallel tests.
func TestTheSizingOfAWindowReadsTheSameBlockTexts(t *testing.T) {
	var shift time.Duration
	oracle := storetest.Open(t)
	oracleFixture := sizedHistory(t, oracle, &shift)
	subject := storetest.Open(t)
	subjectFixture := sizedHistory(t, subject, &shift)
	copyToTheEnd(t, subject)
	refstest.ApplyContract(t, subject.Pool)
	before := openBeforeTheBlockSpans(t)
	copyTheHistory(t, oracle, before)

	want := mainSizing(t, oracle)
	requireTheWindowReadsItsCases(t, want, oracleFixture.Documents[0].ID)
	requireSameSizing(t, "on a database before the block spans migration", censusSizing(t, before, nil), want)
	for _, phase := range []struct {
		name     string
		database func() *store.Store
	}{
		{"after the contract migrations", func() *store.Store { return subject }},
		{"from a restore of the subject", func() *store.Store { return storetest.Restore(t, subject) }},
		{"after a later edit, written to the spans alone", func() *store.Store {
			for _, side := range []struct {
				database *store.Store
				fixture  *blocktexttest.Fixture
			}{{oracle, oracleFixture}, {subject, subjectFixture}} {
				typed := writeTypedBlocksEdit(t, side.fixture)
				shiftVersions(t, side.database, shift, typed.ID, len(typed.Versions))
			}
			want = mainSizing(t, oracle)
			return subject
		}},
	} {
		requireSameSizing(t, phase.name, censusSizing(t, phase.database(), nil), want)
	}
}

// writeTypedBlocksEdit writes the later edit of fixture's typed-blocks document through this
// build's writer, the callout's last item reworded and the code block deleted, and answers the
// document. After the contract migrations the write names neither dropped table, so it commits.
func writeTypedBlocksEdit(t *testing.T, fixture *blocktexttest.Fixture) *blocktexttest.Document {
	t.Helper()
	typed := fixture.Documents[2]
	markdown := typed.Versions[len(typed.Versions)-1].Markdown
	const item, code = "Serve port auto-assigned similarly (base 13381).", "```bash"
	at := strings.Index(markdown, code)
	if !strings.Contains(markdown, item) || at < 0 {
		t.Fatalf("the typed-blocks document's last version holds no %q or no %q: the fixture moved, so the later edit must be written again", item, code)
	}
	edited := strings.Replace(markdown[:at], item, "Serve port auto-assigned similarly, from base 13381.", 1)
	typed.Write(t, strings.TrimRight(edited, "\n")+"\n")
	return typed
}

// historyTables are the tables the sizing's block terms read, in an order whose foreign keys
// each row's earlier tables meet.
var historyTables = []string{"projects", "issues", "artifacts", "artifact_versions", "document_indexed_versions", "document_block_texts"}

// copyTheHistory copies the rows of historyTables from from into to, a database migrated through
// the migration before the block spans, column by column of to's own, leaving out what to
// generates, through each row's JSON.
func copyTheHistory(t *testing.T, from, to *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, table := range historyTables {
		var columns []string
		if err := to.Pool.QueryRow(ctx, `
			select array_agg(quote_ident(column_name) order by ordinal_position) from information_schema.columns
			where table_schema = 'public' and table_name = $1 and is_generated = 'NEVER'
			  and not (is_identity = 'YES' and identity_generation = 'ALWAYS')
		`, table).Scan(&columns); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		var rows string
		if err := from.Pool.QueryRow(ctx, `select coalesce(json_agg(t)::text, '[]') from `+pgx.Identifier{table}.Sanitize()+` t`).Scan(&rows); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		list := strings.Join(columns, ", ")
		if _, err := to.Pool.Exec(ctx, `insert into `+pgx.Identifier{table}.Sanitize()+` (`+list+`)
			select `+list+` from json_populate_recordset(null::`+pgx.Identifier{table}.Sanitize()+`, $1::json)
			on conflict do nothing`, rows); err != nil {
			t.Fatalf("copy the rows of %s: %v", table, err)
		}
	}
}

// The contract migrations' files.
const (
	contractDrained = "block_texts_contract_1_drained.sql"
	contractDrop    = "block_texts_contract_2_drop.sql"
)

// lateBlock is the block an earlier build writes into the window after the copy has run, which
// the copy's last batch copies.
const lateBlock = "census-late"

// writeLateText writes, at the legion-worker document's last version, a text of lateBlock as a
// build of an earlier release writes it (refstest.MainE4cb76f8BlockTextsUpsert), whose trigger, on
// a database the copy has run on, owes the document a copy: the one span the subject's copy then
// lacks.
func writeLateText(t *testing.T, database *store.Store, fixture *blocktexttest.Fixture) {
	t.Helper()
	worker := fixture.Documents[1]
	if _, err := database.Pool.Exec(context.Background(), refstest.MainE4cb76f8BlockTextsUpsert, worker.ID, len(worker.Versions),
		[]string{lateBlock}, []string{"A text an earlier build wrote after the copy had run, which the copy's last batch copies."}); err != nil {
		t.Fatalf("write the late text as an earlier build writes it: %v", err)
	}
}

// A census whose snapshot is taken across the contract migration that drops document_block_texts
// reads the sizing as main's statements read the same history on an oracle that never drops it:
// its lock of the block history (openCensusSnapshot) holds C2 off while the census runs, and a
// census that starts while C2 runs waits for its commit. The history is sizedHistory's, the
// subject's copy run to its end, and then a text an earlier build writes (writeLateText), the one
// span the subject's copy lacks; the oracle holds the same text. Each row has a subject of its own:
//
//   - the census first: at the census's hook after its first select (afterCensusSnapshot), the
//     copy's last batch commits that span from another connection, C1 commits, and C2 starts on a
//     connection of its own. C2 waits while the census's transaction is open, the census's
//     counts equal the oracle's, and C2 commits once the census ends;
//   - C2 first: after the last batch and C1, C2's statements run in a transaction the test holds
//     open; a census then starts, its lock waits for C2's commit, and its counts, read after C2,
//     equal the oracle's.
//
// TestTheCensusLocksTheBlockHistoryBeforeItsSnapshot holds the lock itself, the relation each
// census holds, and that a drop's lock waits for it, on a database before and after the block
// spans migration; these rows hold what the census reads across the drop.
//
// Negative control: -census-lock-off takes each census without its lock, and the row the census
// first fails: C2 commits during the pause, and the census reads the view over document_block_spans
// at its snapshot, which lacks the late span, so its counts miss that block.
//
// Not parallel: a census with its sizing installs the store's block schema in the process
// (installStoreBlockSchema), so this test must not run beside another test, and a test that does
// not call t.Parallel ends before Go starts the package's parallel tests.
func TestACensusSnapshotAcrossTheDropReadsTheSameBlockTexts(t *testing.T) {
	var shift time.Duration
	oracle := storetest.Open(t)
	oracleFixture := sizedHistory(t, oracle, &shift)
	writeLateText(t, oracle, oracleFixture)
	want := mainSizing(t, oracle)
	if want["block"] == "0" {
		t.Fatal("main's sizing of the oracle counts no first text in the window")
	}
	subjectWithALateText := func(t *testing.T) *store.Store {
		t.Helper()
		subject := storetest.Open(t)
		fixture := sizedHistory(t, subject, &shift)
		copyToTheEnd(t, subject)
		writeLateText(t, subject, fixture)
		var owed int
		if err := subject.Pool.QueryRow(context.Background(), `select count(*) from document_block_spans_owed`).Scan(&owed); err != nil || owed != 1 {
			t.Fatalf("the late text left %d documents owed a copy (%v), want its one", owed, err)
		}
		return subject
	}

	t.Run("the census first", func(t *testing.T) {
		ctx := context.Background()
		subject := subjectWithALateText(t)
		var dropped <-chan error
		var during dropDuringTheCensus
		report, err := storeCensus(ctx, subject.Pool.Config().ConnString(), true, nil, censusHooks{
			lockOff: *censusLockOff,
			afterCensusSnapshot: func(ctx context.Context) error {
				copyToTheEnd(t, subject)
				if err := refstest.ApplyContractFile(t, subject.Pool, contractDrained); err != nil {
					t.Fatalf("apply %s: %v", contractDrained, err)
				}
				var pid uint32
				dropped, pid = startTheDrop(t, subject)
				during = awaitTheDrop(t, subject, pid, dropped)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("take the census across the drop: %v", err)
		}
		if dropped == nil {
			t.Fatal("the census never ran its hook after its snapshot")
		}
		ended := during.err
		if during.ended {
			t.Error("C2 committed while the census's transaction was open, want it to wait for the census's lock")
		} else {
			ended = testwait.Receive(t, "C2 to commit once the census ended", dropped)
		}
		if ended != nil {
			t.Errorf("C2 across the census: %v", ended)
		}
		requireSameSizing(t, "the census first", censusSizing(t, subject, report), want)
	})

	t.Run("C2 first", func(t *testing.T) {
		ctx := context.Background()
		subject := subjectWithALateText(t)
		copyToTheEnd(t, subject)
		if err := refstest.ApplyContractFile(t, subject.Pool, contractDrained); err != nil {
			t.Fatalf("apply %s: %v", contractDrained, err)
		}
		drop, err := subject.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin C2: %v", err)
		}
		defer func() { _ = drop.Rollback(ctx) }()
		if _, err := drop.Exec(ctx, refstest.ContractFile(t, contractDrop)); err != nil {
			t.Fatalf("run C2's statements: %v", err)
		}
		census := make(chan takenCensus, 1)
		go func() {
			report, err := storeCensus(ctx, subject.Pool.Config().ConnString(), true, nil, censusHooks{lockOff: *censusLockOff})
			census <- takenCensus{report, err}
		}()
		awaitTheCensusBehind(t, subject, drop, census)
		if err := drop.Commit(ctx); err != nil {
			t.Fatalf("commit C2: %v", err)
		}
		took := testwait.Receive(t, "the census to end once C2 committed", census)
		if took.err != nil {
			t.Fatalf("take the census after C2: %v", took.err)
		}
		requireSameSizing(t, "C2 first", censusSizing(t, subject, took.report), want)
	})
}

// startTheDrop runs C2 on a connection of its own, in a transaction of its own, and answers its
// end, nil once it commits, and the connection's backend.
func startTheDrop(t *testing.T, subject *store.Store) (<-chan error, uint32) {
	t.Helper()
	ctx := context.Background()
	conn, err := subject.Pool.Dedicated(ctx, "block history drop")
	if err != nil {
		t.Fatalf("open C2's connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	contract := refstest.ContractFile(t, contractDrop)
	ended := make(chan error, 1)
	go func() {
		tx, err := conn.Begin(ctx)
		if err == nil {
			if _, err = tx.Exec(ctx, contract); err == nil {
				err = tx.Commit(ctx)
			} else {
				_ = tx.Rollback(ctx)
			}
		}
		ended <- err
	}()
	return ended, conn.PgConn().PID()
}

// dropDuringTheCensus is what awaitTheDrop saw of C2 while the census paused: whether it ended,
// and its error if it did.
type dropDuringTheCensus struct {
	ended bool
	err   error
}

// awaitTheDrop waits, from the census's hook, until C2's backend pid waits on a lock or C2 ends,
// and answers which.
func awaitTheDrop(t *testing.T, subject *store.Store, pid uint32, dropped <-chan error) dropDuringTheCensus {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("C2's backend %d to wait on a lock, or C2 to end", pid), func() (dropDuringTheCensus, bool) {
		select {
		case err := <-dropped:
			return dropDuringTheCensus{ended: true, err: err}, true
		default:
		}
		var waiting bool
		if err := subject.Pool.QueryRow(context.Background(),
			`select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read C2's locks: %v", err)
		}
		return dropDuringTheCensus{}, waiting
	})
}

// takenCensus is what a census a test runs off its goroutine answered.
type takenCensus struct {
	report *StoreReport
	err    error
}

// awaitTheCensusBehind waits until a session of the census (applicationName) queues behind a lock
// drop, C2's open transaction, holds, or the census ends, which then fails t: a census that never
// waited for C2 read across it.
func awaitTheCensusBehind(t *testing.T, subject *store.Store, drop pgx.Tx, census <-chan takenCensus) {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		sessions []uint32
		ended    *takenCensus
	}
	got := testwait.Until(t, "the census to queue behind C2's locks, or to end", func() (reading, bool) {
		select {
		case answer := <-census:
			return reading{ended: &answer}, true
		default:
		}
		rows, err := subject.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and application_name = $1
		`, applicationName)
		if err != nil {
			t.Fatalf("read the census's sessions: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the census's sessions: %v", err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, drop, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return reading{sessions: pids}, true
			}
		}
		return reading{sessions: pids}, false
	})
	if got.ended != nil {
		t.Fatalf("the census ended (error %v) before C2 committed, so it never waited for C2", got.ended.err)
	}
}
