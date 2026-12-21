package refs

//ci:reads packages/envoy/scripts/corpus-copy.sh TestTheCorpusCopyEndsByMarkingEveryIssue runs the statement of its stage mark_every_issue, the path built under ../../../scripts

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each repair check writes what the count reads with no trigger firing, shows the write left no
// mark and a stored count off Q, marks every
// issue as the repair does, and holds every stored count to Q once the worker settles, a key the
// write removed from issues holding none.

// backlinkBaseNewestMigration is the newest migration of the base the count kept in the
// background stands on (63ade0de of cybermonklabs/legion): the schema of a dump made before the
// count's own migrations, 20261221090000_issue_backlink_counts and the fourteen after it.
const backlinkBaseNewestMigration = 20261129030553

// commitWithTriggersOff commits write in one transaction whose session_replication_role is
// replica, set local as its first statement, as a restore's or a logical-replication apply's
// writes run: no ordinary trigger fires for what write writes, the marks' among them. Only a
// superuser may set it: CI's login and the checks' Job's are one, and a login that is not fails
// here, naming the setting.
func commitWithTriggersOff(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "turn every ordinary trigger off for the transaction (session_replication_role = replica)",
			`set local session_replication_role = replica`)
		write(tx)
	})
}

// everyIssueAndStoredKey is every key of issues and every issue_key any definition stores a part
// of, read through q, in byte order: what a mark of every issue names.
func everyIssueAndStoredKey(t *testing.T, q store.Queryer) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select key from issues union select issue_key from issue_backlink_counts`)
	if err != nil {
		t.Fatalf("read every issue and every key with a stored part: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read every issue and every key with a stored part: %v", err)
	}
	slices.Sort(keys)
	return keys
}

// requireStoredOffQ fails t unless issue's stored parts under definition are not its count now: a
// write left the count to repair.
func requireStoredOffQ(t *testing.T, q store.Queryer, issue, definition, when string) {
	t.Helper()
	if stored, want := storedBacklinkParts(t, q, issue, definition), wantBacklinkParts(t, q, issue); maps.Equal(stored, want) {
		t.Fatalf("%s %s's stored count is its count now, %v: the check would repair nothing", when, issue, stored)
	}
}

// TestRestoreWithTriggersOffThenMarkEveryIssue holds the bulk load's repair: over the correctness
// seed with every count stored, a load under session_replication_role = replica, as a restore and a
// logical-replication apply write, cites ACME-4 from the seed's comment, makes ACME-6 a child of
// ACME-2, removes the link of alice's block into ACME-2 and removes ACME-5, whose count is stored.
// It leaves no raw mark, so ACME-4's stored count is off Q and ACME-5 keeps its parts. Then
// MarkEveryIssue writes one raw mark naming every issue, ACME-6 among them, and ACME-5, which a
// stored part names; once the worker settles every stored count is Q(a) and ACME-5 holds none.
func TestRestoreWithTriggersOffThenMarkEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	tables, err := ItemComment.tables()
	if err != nil {
		t.Fatal(err)
	}
	before := lastMark(t, database.Pool)
	commitWithTriggersOff(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-4 from the seed's comment", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
		`, seed.comment)
		execFixture(t, tx, "make ACME-6 a child of ACME-2", `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ('ACME-6', 'ACME', 6, 'Loaded', 'ACME-2', '{"kind":"user","id":"alice"}', 'U')
		`)
		execFixture(t, tx, "remove the link of alice's block into ACME-2", `
			delete from `+tables.refs+` where `+tables.item+` = $1::uuid and block_id = 'b1' and to_kind = 'issue' and to_id = 'ACME-2'
		`, seed.items[ItemComment][0])
		execFixture(t, tx, "remove ACME-5", `delete from issues where key = 'ACME-5'`)
	})
	if marks := readMarks(t, database.Pool, before); len(marks) != 0 {
		t.Fatalf("the load under session_replication_role = replica left\n%s\nwant no mark: its triggers fired", marksText(marks))
	}
	settleBacklinks(t, database, worker)
	requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "after the load, with the worker settled,")
	if parts := storedBacklinkParts(t, database.Pool, "ACME-5", worker.Definition); len(parts) == 0 {
		t.Fatal("after the load ACME-5 holds no stored part: the check would show no removed key losing its count")
	}

	every := everyIssueAndStoredKey(t, database.Pool)
	if !slices.Contains(every, "ACME-5") || !slices.Contains(every, "ACME-6") {
		t.Fatalf("every issue and stored key is %q, want ACME-5, which a stored part names, and ACME-6, which issues holds", every)
	}
	if err := MarkEveryIssue(ctx, database.Pool, "bulk load"); err != nil {
		t.Fatalf("mark every issue: %v", err)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", "bulk load", every)})
	settleBacklinks(t, database, worker)
	if parts := storedBacklinkParts(t, database.Pool, "ACME-5", worker.Definition); len(parts) != 0 {
		t.Errorf("once the worker settled ACME-5, which the load removed, holds %v, want no part", parts)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestMarkEveryIssueMarksEveryIssue holds MarkEveryIssue, which `envoy-dispatch
// mark-backlink-counts` calls: over the correctness seed, with two definitions registered and
// settled and a stored part planted for ACME-9, a key no issue holds, it writes one raw mark whose
// issues are exactly the union of the keys of issues and the keys with a stored part, ACME-5,
// which no row names, among them; each definition takes it into an issue mark of every one of
// those keys; and each definition counts every one of them again, after which every stored count
// is Q(a) and ACME-9 holds none.
func TestMarkEveryIssueMarksEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	a, b := newBacklinkWorker(t, database, "definition-a"), newBacklinkWorker(t, database, "definition-b")
	settleBacklinks(t, database, a, b)
	if _, err := database.Pool.Exec(ctx, `
		insert into issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
		values ('ACME-9', $1, '', 3, now(), now(), 1)
	`, a.Definition); err != nil {
		t.Fatalf("plant a stored part of ACME-9: %v", err)
	}
	want := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-9"}
	if every := everyIssueAndStoredKey(t, database.Pool); !slices.Equal(every, want) {
		t.Fatalf("the seed's issues and stored keys are %q, want %q", every, want)
	}

	before := lastMark(t, database.Pool)
	if err := MarkEveryIssue(ctx, database.Pool, "check"); err != nil {
		t.Fatalf("mark every issue: %v", err)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", "check", want)})
	mark := markIDsAbove(t, database.Pool, before)[0]

	var mu sync.Mutex
	counted := map[string][]string{}
	for _, worker := range []*BacklinkWorker{a, b} {
		takeBacklinks(t, worker)
		rows, err := database.Pool.Query(ctx, `
			select issue_key from issue_backlink_issue_marks where definition_id = $1 and mark_id = $2 order by issue_key collate "C"
		`, worker.Definition, mark)
		if err != nil {
			t.Fatalf("read definition %s's issue marks of the mark: %v", worker.Definition, err)
		}
		if marked, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(marked, want) {
			t.Errorf("definition %s took the mark into issue marks of %q (%v), want one of each of %q", worker.Definition, marked, err, want)
		}
		definition := worker.Definition
		worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkCountAfterCommit {
				mu.Lock()
				counted[definition] = append(counted[definition], issue)
				mu.Unlock()
			}
			return nil
		}
	}
	settleBacklinks(t, database, a, b)
	for _, worker := range []*BacklinkWorker{a, b} {
		if got := slices.Compact(slices.Sorted(slices.Values(counted[worker.Definition]))); !slices.Equal(got, want) {
			t.Errorf("definition %s counted %q again, want every one of %q", worker.Definition, got, want)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	}
	if parts := storedBacklinkParts(t, database.Pool, "ACME-9", a.Definition); len(parts) != 0 {
		t.Errorf("once counted again ACME-9, which no issue holds, has the parts %v, want none", parts)
	}
}

// replaceIssueLinks is the migration of TestAReplacedRelationMarksOldAndNewTargets/
// issue-links-replaced, read through q from the database it runs on: it marks every issue, copies
// into a new relation the rows of issue_links that keep, a condition over them, selects, drops the
// old relation with every view that reads it, renames the copy, makes those views and the old
// relation's triggers again from the catalog's own text of them, and marks every issue as its
// last statement.
func replaceIssueLinks(t *testing.T, q store.Queryer, keep string) string {
	t.Helper()
	ctx := context.Background()
	rows, err := q.Query(ctx, `
		with recursive dependent (oid, depth) as (
			select r.ev_class, 1
			from pg_catalog.pg_depend d join pg_catalog.pg_rewrite r on r.oid = d.objid
			where d.classid = 'pg_catalog.pg_rewrite'::regclass and d.refobjid = 'public.issue_links'::regclass
				and r.ev_class <> 'public.issue_links'::regclass
			union
			select r.ev_class, dependent.depth + 1
			from dependent join pg_catalog.pg_depend d on d.refobjid = dependent.oid
			join pg_catalog.pg_rewrite r on r.oid = d.objid
			where d.classid = 'pg_catalog.pg_rewrite'::regclass and r.ev_class <> dependent.oid
		)
		select c.oid::regclass::text, c.relkind::text, pg_catalog.pg_get_viewdef(c.oid)
		from (select oid, max(depth) as depth from dependent group by oid) v join pg_catalog.pg_class c on c.oid = v.oid
		order by v.depth, c.relname`)
	if err != nil {
		t.Fatalf("read the views that read issue_links: %v", err)
	}
	var views []string
	var name, kind, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &kind, &definition}, func() error {
		if kind != "v" {
			return fmt.Errorf("%s, which reads issue_links, is of relkind %s, not a view the migration can make again", name, kind)
		}
		views = append(views, "create view "+name+" as "+strings.TrimSuffix(strings.TrimSpace(definition), ";"))
		return nil
	}); err != nil {
		t.Fatalf("read the views that read issue_links: %v", err)
	}
	rows, err = q.Query(ctx, `
		select pg_catalog.pg_get_triggerdef(t.oid) from pg_catalog.pg_trigger t
		where t.tgrelid = 'public.issue_links'::regclass and not t.tgisinternal order by t.tgname`)
	if err != nil {
		t.Fatalf("read issue_links' triggers: %v", err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(triggers) < 4 {
		t.Fatalf("issue_links' triggers are %q (%v), want its four marks among them", triggers, err)
	}
	statements := []string{
		`select public.issue_backlink_mark_every_issue('migration')`,
		`create table public.issue_links_replacement (like public.issue_links including all)`,
		`insert into public.issue_links_replacement select * from public.issue_links where ` + keep,
		`drop table public.issue_links cascade`,
		`alter table public.issue_links_replacement rename to issue_links`,
	}
	statements = append(statements, views...)
	statements = append(statements, triggers...)
	statements = append(statements, `select public.issue_backlink_mark_every_issue('migration')`)
	return strings.Join(statements, ";\n")
}

// Each case uses the correctness seed with every count stored. Its migration calls
// issue_backlink_mark_every_issue before its first change and as its last statement, in its own
// transaction:
//
//   - issue-links-replaced: the migration replaces issue_links by create, copy, drop and rename,
//     with every view that reads it and its triggers made again, and leaves out ACME-4's
//     blocked_by link into ACME-5. It fires no trigger: its marks are its two calls alone, each
//     naming every issue, ACME-5 among them, whose stored count is then off Q; once the worker
//     settles, ACME-5, a target the new relation no longer names, is counted again, and every
//     stored count is Q.
//   - issues-rewrite-removes-a-stored-issue: under session_replication_role = replica, as a
//     rewrite's swap writes with no trigger firing, ACME-4, whose count is stored, is removed from
//     issues with its node; the call after it names ACME-4 by its stored parts, and once the
//     worker settles ACME-4 holds none.
//   - issues-rewrite-removes-an-unfilled-issue: ACME-7 is made and never counted: the worker's
//     count of it stands after its count, in a snapshot that holds it. The migration's first call
//     names it, the migration removes it under replica, and its last call does not name it, since
//     issues no longer holds it and no count of it is stored yet. The standing count then commits
//     and stores parts of a key no issue holds, which the last call alone would leave for good;
//     the first call's mark, taken after the migration committed, counts it again, and once the
//     worker settles ACME-7 holds none.
func TestAReplacedRelationMarksOldAndNewTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("issue-links-replaced", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "block ACME-4 by ACME-5", `insert into issue_links (issue_key, kind, target_key) values ('ACME-4', 'blocked_by', 'ACME-5')`)
		})
		worker := newBacklinkWorker(t, database, "definition")
		settleBacklinks(t, database, worker)
		q5 := baseBacklinkCount(t, database.Pool, "ACME-5", nil)

		before := lastMark(t, database.Pool)
		applyBacklinkTestMigration(t, database, newestMigration(t, database)+1,
			replaceIssueLinks(t, database.Pool, `not (issue_key = 'ACME-4' and target_key = 'ACME-5')`))
		requireBacklinkQChanged(t, database, "ACME-5", nil, q5)
		every := everyIssueAndStoredKey(t, database.Pool)
		requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{
			newBacklinkMark("", "migration", every), newBacklinkMark("", "migration", every),
		})
		requireStoredOffQ(t, database.Pool, "ACME-5", worker.Definition, "once the migration committed,")
		settleBacklinks(t, database, worker)
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("issues-rewrite-removes-a-stored-issue", func(t *testing.T) {
		t.Parallel()
		database, _, worker := backlinkSettledSeed(t, "definition")
		if parts := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition); len(parts) == 0 {
			t.Fatal("ACME-4 holds no stored part before the rewrite: the check would remove no stored issue")
		}
		before := lastMark(t, database.Pool)
		commitWithTriggersOff(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "remove ACME-4's node", `delete from graph_nodes where kind = 'issue' and id = 'ACME-4'`)
			execFixture(t, tx, "remove ACME-4", `delete from issues where key = 'ACME-4'`)
			if marks := readMarks(t, tx, before); len(marks) != 0 {
				t.Fatalf("the removal under session_replication_role = replica left\n%s\nwant no mark: its triggers fired", marksText(marks))
			}
			execFixture(t, tx, "mark every issue", `select public.issue_backlink_mark_every_issue('migration')`)
		})
		marks := readMarks(t, database.Pool, before)
		if len(marks) != 1 || !slices.Contains(marks[0].issues, "ACME-4") {
			t.Fatalf("the rewrite left\n%s\nwant its one mark of every issue, naming ACME-4 by its stored parts", marksText(marks))
		}
		settleBacklinks(t, database, worker)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition); len(parts) != 0 {
			t.Errorf("once the worker settled ACME-4, which the rewrite removed, holds %v, want no part", parts)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("issues-rewrite-removes-an-unfilled-issue", func(t *testing.T) {
		t.Parallel()
		database, _, worker := backlinkSettledSeed(t, "definition")
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "create ACME-7", `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('ACME-7', 'ACME', 7, 'Never counted', '{"kind":"user","id":"alice"}', 'U')
			`)
		})
		hold := newBacklinkHold()
		release := sync.OnceFunc(hold.release)
		worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkCountAfterCount && issue == "ACME-7" {
				hold.stand()
			}
			return nil
		}
		var passErr error
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			_, passErr = worker.Pass(ctx)
		}()
		t.Cleanup(func() {
			release()
			<-finished
		})
		testwait.Receive(t, "the worker's count of ACME-7 to stand after its count", hold.standing)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition); len(parts) != 0 {
			t.Fatalf("ACME-7 holds %v before the migration, want no stored part: the check needs a key never counted", parts)
		}

		before := lastMark(t, database.Pool)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "mark every issue before the first change", `select public.issue_backlink_mark_every_issue('migration')`)
			execFixture(t, tx, "turn every ordinary trigger off for the rewrite (session_replication_role = replica)",
				`set local session_replication_role = replica`)
			execFixture(t, tx, "remove ACME-7", `delete from issues where key = 'ACME-7'`)
			execFixture(t, tx, "mark every issue as the last statement", `select public.issue_backlink_mark_every_issue('migration')`)
		})
		marks := readMarks(t, database.Pool, before)
		if len(marks) != 2 || !slices.Contains(marks[0].issues, "ACME-7") || slices.Contains(marks[1].issues, "ACME-7") {
			t.Fatalf("the migration left\n%s\nwant its first call naming ACME-7 and its last not naming it", marksText(marks))
		}

		release()
		testwait.Receive(t, "the standing count's pass to end", finished)
		if passErr != nil {
			t.Fatalf("the standing count's pass: %v", passErr)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition); len(parts) == 0 {
			t.Fatal("the count that stood across the migration stored no part of ACME-7: the check shows no count the last call alone would leave")
		}
		worker.at = nil
		settleBacklinks(t, database, worker)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition); len(parts) != 0 {
			t.Errorf("once the worker settled ACME-7, which the migration removed, holds %v, want no part", parts)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
}

// corpusCopyPath is the copy run's restore script in packages/envoy/scripts, from this package's
// directory.
var corpusCopyPath = filepath.Join("..", "..", "..", "scripts", "corpus-copy.sh")

// corpusCopyMark is the statement corpus-copy.sh's stage mark_every_issue runs on the database it
// restored: the text of the function's one heredoc. corpus-copy.test.sh holds the script to run
// that stage after the load and the prune of the rows and before the restart.
func corpusCopyMark(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(corpusCopyPath)
	if err != nil {
		t.Fatalf("read the copy run's restore script: %v", err)
	}
	_, stage, found := strings.Cut(string(text), "\nmark_every_issue() {\n  psql_copy >/dev/null <<'SQL'\n")
	if !found {
		t.Fatalf("%s holds no stage mark_every_issue whose psql_copy reads a heredoc", corpusCopyPath)
	}
	statement, _, found := strings.Cut(stage, "\nSQL\n}\n")
	if !found {
		t.Fatalf("%s's stage mark_every_issue ends its heredoc nowhere", corpusCopyPath)
	}
	return statement
}

// TestTheCorpusCopyEndsByMarkingEveryIssue holds the restore's repair through the statement the
// copy run's restore runs, packages/envoy/scripts/corpus-copy.sh, never calling MarkEveryIssue
// itself. The script loads and prunes each table's rows under session_replication_role = replica,
// so no trigger of the count fires for them, and then runs its stage mark_every_issue:
//
//   - marks-every-issue: the correctness seed with every count stored, and ACME-4's first part
//     planted one off Q (a stored count no mark names, as rows loaded with the triggers off leave
//     one). After the stage's statement the database holds one restore mark, which names every
//     issue and every key with a stored part; once the worker settles, every stored count is Q(a),
//     ACME-4's too.
//   - export-before-the-migration: a database migrated only to the base's newest migration, which
//     holds no issue_backlink_mark_every_issue; the statement succeeds and leaves no table of the
//     count.
//   - control-without-the-stage: the same seed and plant with no statement run: no restore mark,
//     and ACME-4's planted count stays off Q once the worker settles, so a script without the stage
//     fails marks-every-issue.
func TestTheCorpusCopyEndsByMarkingEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mark := corpusCopyMark(t)
	plantedSeed := func(t *testing.T) (*store.Store, *BacklinkWorker) {
		t.Helper()
		database, _, worker := backlinkSettledSeed(t, "definition")
		if _, err := database.Pool.Exec(ctx, `
			update issue_backlink_counts set count = count + 1 where issue_key = 'ACME-4' and definition_id = $1 and part = ''
		`, worker.Definition); err != nil {
			t.Fatalf("plant a stored count of ACME-4 off Q: %v", err)
		}
		requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "with the planted count,")
		return database, worker
	}

	t.Run("marks-every-issue", func(t *testing.T) {
		t.Parallel()
		database, worker := plantedSeed(t)
		if _, err := database.Pool.Exec(ctx, mark); err != nil {
			t.Fatalf("run the copy's mark of every issue: %v", err)
		}
		requireMarks(t, restoreMarks(t, database.Pool), []backlinkMark{newBacklinkMark("", "restore", everyIssueAndStoredKey(t, database.Pool))})
		requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "after the copy's mark, before its worker settles,")
		settleBacklinks(t, database, worker)
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("export-before-the-migration", func(t *testing.T) {
		t.Parallel()
		migrated, err := store.Open(ctx, storetest.Empty(t))
		if err != nil {
			t.Fatalf("open the empty database: %v", err)
		}
		defer migrated.Pool.Close()
		if err := migrated.MigrateThrough(ctx, backlinkBaseNewestMigration); err != nil {
			t.Fatalf("migrate a database through the base's newest migration, %d: %v", backlinkBaseNewestMigration, err)
		}
		if _, err := migrated.Pool.Exec(ctx, mark); err != nil {
			t.Fatalf("the copy's mark of every issue over a schema before the count: %v", err)
		}
		var marks *string
		if err := migrated.Pool.QueryRow(ctx, `select pg_catalog.to_regclass('public.issue_backlink_marks')::text`).Scan(&marks); err != nil {
			t.Fatalf("read the database: %v", err)
		}
		if marks != nil {
			t.Errorf("the database migrated through %d holds the table %s, want no issue_backlink_marks", backlinkBaseNewestMigration, *marks)
		}
	})
	t.Run("control-without-the-stage", func(t *testing.T) {
		t.Parallel()
		database, worker := plantedSeed(t)
		if marks := restoreMarks(t, database.Pool); len(marks) != 0 {
			t.Errorf("the control's database holds\n%s\nwant no restore mark, since nothing marked it", marksText(marks))
		}
		settleBacklinks(t, database, worker)
		requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "in the control's database, once its worker settled,")
	})
}

// restoreMarks is every raw mark q holds whose op is restore.
func restoreMarks(t *testing.T, q store.Queryer) []backlinkMark {
	t.Helper()
	var marks []backlinkMark
	for _, mark := range readMarks(t, q, 0) {
		if mark.op == "restore" {
			marks = append(marks, mark)
		}
	}
	return marks
}
