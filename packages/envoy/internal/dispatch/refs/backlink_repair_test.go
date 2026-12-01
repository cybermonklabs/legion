package refs

//ci:reads packages/envoy/scripts/restore-dispatch-dump.sh TestTheRestoreScriptEndsByMarkingEveryIssue runs it with bash, the path built under ../../../scripts, and a copy of it with its mark of every issue taken out
//ci:reads packages/envoy/scripts/lib/pg-url.sh TestTheRestoreScriptEndsByMarkingEveryIssue's runs of the restore script and of its copy source it

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// The repairs' checks hold R5's "a restore, or a bulk load with the triggers off, ends by marking
// every issue" and "a migration that replaces or rewrites a relation that the count reads ... ends
// by marking every issue that the old or the new relation can name": each writes what the count
// reads with no trigger firing, shows the write left no mark and a stored count off Q, marks every
// issue as the repair does, and holds every stored count to Q once the worker settles, a key the
// write removed from issues holding none.

// backlinkBaseNewestMigration is the newest migration of the base the count kept in the
// background stands on (63ade0de of cybermonklabs/legion): the schema of a dump made before the
// count's own migration, 20261130180342_backlink_counts.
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
func everyIssueAndStoredKey(t *testing.T, q Queryer) []string {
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
func requireStoredOffQ(t *testing.T, q Queryer, issue, definition, when string) {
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
			select issue_key from backlink_issue_marks where definition_id = $1 and mark_id = $2 order by issue_key collate "C"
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
func replaceIssueLinks(t *testing.T, q Queryer, keep string) string {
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
		`select public.backlink_mark_every_issue('migration')`,
		`create table public.issue_links_replacement (like public.issue_links including all)`,
		`insert into public.issue_links_replacement select * from public.issue_links where ` + keep,
		`drop table public.issue_links cascade`,
		`alter table public.issue_links_replacement rename to issue_links`,
	}
	statements = append(statements, views...)
	statements = append(statements, triggers...)
	statements = append(statements, `select public.backlink_mark_every_issue('migration')`)
	return strings.Join(statements, ";\n")
}

// TestAReplacedRelationMarksOldAndNewTargets holds R5's "a migration that replaces or rewrites a
// relation that the count reads ... ends by marking every issue that the old or the new relation
// can name", each over the correctness seed with every count stored, by a migration that calls
// backlink_mark_every_issue before its first change and as its last statement, in its own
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
//     worker settles ACME-7 holds none (decision 17).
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
			execFixture(t, tx, "mark every issue", `select public.backlink_mark_every_issue('migration')`)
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
			execFixture(t, tx, "mark every issue before the first change", `select public.backlink_mark_every_issue('migration')`)
			execFixture(t, tx, "turn every ordinary trigger off for the rewrite (session_replication_role = replica)",
				`set local session_replication_role = replica`)
			execFixture(t, tx, "remove ACME-7", `delete from issues where key = 'ACME-7'`)
			execFixture(t, tx, "mark every issue as the last statement", `select public.backlink_mark_every_issue('migration')`)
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

// requireRestoreTools skips t unless pg_dump, pg_restore and psql are on PATH, pg_dump of the
// server database runs on's PostgreSQL major or newer, which is the only pg_dump that dumps it.
func requireRestoreTools(t *testing.T, database *store.Store) {
	t.Helper()
	for _, tool := range []string{"pg_dump", "pg_restore", "psql"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH: the check runs the restore script, which needs pg_restore and psql, over a dump pg_dump makes", tool)
		}
	}
	version, err := exec.Command("pg_dump", "--version").Output()
	if err != nil {
		t.Fatalf("read pg_dump's version: %v", err)
	}
	match := regexp.MustCompile(`\(PostgreSQL\) (\d+)`).FindSubmatch(version)
	if match == nil {
		t.Fatalf("read pg_dump's version from %q", version)
	}
	client, _ := strconv.Atoi(string(match[1]))
	var server int
	if err := database.Pool.QueryRow(context.Background(), `select current_setting('server_version_num')::int / 10000`).Scan(&server); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	if client < server {
		t.Skipf("pg_dump on PATH is PostgreSQL %d's, which refuses to dump the PostgreSQL %d server the check runs on", client, server)
	}
}

// backlinkServerURL is the URL of database on the server DISPATCH_TEST_DATABASE_URL names.
func backlinkServerURL(t *testing.T, database string) *url.URL {
	t.Helper()
	server, err := url.Parse(os.Getenv(storetest.DatabaseURLEnv))
	if err != nil || server.Scheme == "" {
		t.Fatalf("read %s as a URL: %v", storetest.DatabaseURLEnv, err)
	}
	server.Path = "/" + database
	return server
}

// postgresClient is a command of tool, a PostgreSQL client, over the database at, which it is given
// as its first argument without the URL's password, and the password in PGPASSWORD, as
// lib/pg-url.sh hands a URL to one; args follow.
func postgresClient(at *url.URL, tool string, args ...string) *exec.Cmd {
	withoutPassword := *at
	var environment []string
	if password, ok := at.User.Password(); ok {
		withoutPassword.User = url.User(at.User.Username())
		environment = append(environment, "PGPASSWORD="+password)
	}
	command := exec.Command(tool, append([]string{"--dbname=" + withoutPassword.String()}, args...)...)
	command.Env = append(os.Environ(), environment...)
	return command
}

// dumpBacklinkDatabase dumps the database at with pg_dump -Fc into a file of t's own, and answers
// its path.
func dumpBacklinkDatabase(t *testing.T, at *url.URL) string {
	t.Helper()
	dump := filepath.Join(t.TempDir(), "dispatch.dump")
	if out, err := postgresClient(at, "pg_dump", "--format=custom", "--file="+dump).CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, out)
	}
	return dump
}

// restoreScriptPath is the restore script in packages/envoy/scripts, from this package's directory.
var restoreScriptPath = filepath.Join("..", "..", "..", "scripts", "restore-dispatch-dump.sh")

// restoredCopy is what one run of a restore script did: the database it restored into, its URL,
// with the password the server's carries, and what the script printed.
type restoredCopy struct {
	name   string
	at     *url.URL
	stdout string
}

// restoreBacklinkDump runs script with bash on dump into a database of its own on the test server,
// with DISPATCH_ADMIN_URL naming the server's postgres database, which it drops after t ends,
// failing t where the script fails.
func restoreBacklinkDump(t *testing.T, script, dump string) restoredCopy {
	t.Helper()
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("name the copy: %v", err)
	}
	restored := restoredCopy{name: "dispatch_restore_" + hex.EncodeToString(suffix)}
	restored.at = backlinkServerURL(t, restored.name)
	admin := backlinkServerURL(t, "postgres")
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, admin.String())
		if err != nil {
			t.Errorf("connect to drop %s: %v", restored.name, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `drop database if exists `+pgx.Identifier{restored.name}.Sanitize()+` with (force)`); err != nil {
			t.Errorf("drop %s: %v", restored.name, err)
		}
	})
	var stdout, stderr bytes.Buffer
	command := exec.Command("bash", script, dump, restored.name)
	command.Env = append(os.Environ(), "DISPATCH_ADMIN_URL="+admin.String())
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("bash %s: %v\nstdout:\n%s\nstderr:\n%s", script, err, stdout.String(), stderr.String())
	}
	restored.stdout = stdout.String()
	if !strings.HasPrefix(restored.stdout, "DATABASE_URL=") || !strings.Contains(restored.stdout, "/"+restored.name) {
		t.Fatalf("the restore printed %q, want the DATABASE_URL of %s", restored.stdout, restored.name)
	}
	return restored
}

// openRestoredCopy opens a store on restored, closed after t ends, before the copy's drop.
func openRestoredCopy(t *testing.T, restored restoredCopy) *store.Store {
	t.Helper()
	copied, err := store.Open(context.Background(), restored.at.String())
	if err != nil {
		t.Fatalf("open the restored copy %s: %v", restored.name, err)
	}
	t.Cleanup(copied.Pool.Close)
	return copied
}

// restoreMarks is every raw mark q holds whose op is restore.
func restoreMarks(t *testing.T, q Queryer) []backlinkMark {
	t.Helper()
	var marks []backlinkMark
	for _, mark := range readMarks(t, q, 0) {
		if mark.op == "restore" {
			marks = append(marks, mark)
		}
	}
	return marks
}

// TestTheRestoreScriptEndsByMarkingEveryIssue holds the restore's repair through the script an
// operator runs, packages/envoy/scripts/restore-dispatch-dump.sh, never calling MarkEveryIssue
// itself. Each case runs the script with bash, DISPATCH_ADMIN_URL naming the test server's postgres
// database, into a copy of its own:
//
//   - marks-every-issue: the correctness seed with every count stored, and ACME-4's first part
//     planted one off Q (a stored count no mark names), dumped with pg_dump -Fc. The copy holds
//     one restore mark, which names every issue and every key with a stored part; once a worker
//     of the seed's definition settles over the copy, every stored count is Q(a), ACME-4's too.
//   - dump-before-the-migration: a database migrated only to the base's newest migration, which
//     holds no backlink_mark_every_issue; the script exits 0, prints the copy's URL, and the copy
//     holds no table of the count.
//   - control-without-the-call: a copy of the script, made here, with its mark of every issue
//     taken out, over the same dump: the copy holds no restore mark, and ACME-4's planted count
//     stays off Q once the worker settles, so a script without the call fails marks-every-issue.
//
// It needs pg_dump, pg_restore and psql on PATH, pg_dump of the server's PostgreSQL major or
// newer, and skips without them (database-skips.sh's EXPECTED_SKIPS says where).
func TestTheRestoreScriptEndsByMarkingEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	requireRestoreTools(t, database)
	if _, err := database.Pool.Exec(ctx, `
		update issue_backlink_counts set count = count + 1 where issue_key = 'ACME-4' and definition_id = $1 and part = ''
	`, worker.Definition); err != nil {
		t.Fatalf("plant a stored count of ACME-4 off Q: %v", err)
	}
	requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "with the planted count,")
	seeded := dumpBacklinkDatabase(t, backlinkServerURL(t, database.Pool.Config().ConnConfig.Database))
	// restoredWorker is a worker of the seed's definition over copied, which the restore carried.
	restoredWorker := func(copied *store.Store) *BacklinkWorker {
		return &BacklinkWorker{Pool: copied.Pool, Definition: worker.Definition, Process: "backlink-restored",
			Logger: slog.New(slog.DiscardHandler), build: worker.build}
	}

	t.Run("marks-every-issue", func(t *testing.T) {
		t.Parallel()
		copied := openRestoredCopy(t, restoreBacklinkDump(t, restoreScriptPath, seeded))
		requireMarks(t, restoreMarks(t, copied.Pool), []backlinkMark{newBacklinkMark("", "restore", everyIssueAndStoredKey(t, copied.Pool))})
		requireStoredOffQ(t, copied.Pool, "ACME-4", worker.Definition, "in the restored copy, before its worker settles,")
		settleBacklinks(t, copied, restoredWorker(copied))
		requireBacklinkCountsAreQ(t, copied, worker.Definition, backlinkReaders)
	})
	t.Run("dump-before-the-migration", func(t *testing.T) {
		t.Parallel()
		base, err := url.Parse(storetest.Empty(t))
		if err != nil {
			t.Fatalf("read the empty database's URL: %v", err)
		}
		migrated, err := store.Open(ctx, base.String())
		if err != nil {
			t.Fatalf("open the empty database: %v", err)
		}
		err = migrated.MigrateThrough(ctx, backlinkBaseNewestMigration)
		var function *string
		if err == nil {
			err = migrated.Pool.QueryRow(ctx, `select pg_catalog.to_regprocedure('public.backlink_mark_every_issue(text)')::text`).Scan(&function)
		}
		migrated.Pool.Close()
		if err != nil {
			t.Fatalf("migrate a database through the base's newest migration, %d: %v", backlinkBaseNewestMigration, err)
		}
		if function != nil {
			t.Fatalf("a database migrated through %d holds %s: it is no dump of before the count's migration", backlinkBaseNewestMigration, *function)
		}
		restored := restoreBacklinkDump(t, restoreScriptPath, dumpBacklinkDatabase(t, base))
		copied := openRestoredCopy(t, restored)
		var marks *string
		var newest int64
		if err := copied.Pool.QueryRow(ctx, `
			select pg_catalog.to_regclass('public.backlink_marks')::text, (select max(version) from schema_migrations)
		`).Scan(&marks, &newest); err != nil {
			t.Fatalf("read the restored copy: %v", err)
		}
		if marks != nil || newest != backlinkBaseNewestMigration {
			t.Errorf("the copy of the base's dump holds the table %v and the newest migration %d, want no backlink_marks and %d", marks, newest, backlinkBaseNewestMigration)
		}
	})
	t.Run("control-without-the-call", func(t *testing.T) {
		t.Parallel()
		text, err := os.ReadFile(restoreScriptPath)
		if err != nil {
			t.Fatalf("read the restore script: %v", err)
		}
		helper, err := os.ReadFile(filepath.Join(filepath.Dir(restoreScriptPath), "lib", "pg-url.sh"))
		if err != nil {
			t.Fatalf("read the restore script's URL helper: %v", err)
		}
		var kept []string
		dropped := 0
		for line := range strings.Lines(string(text)) {
			if strings.HasPrefix(line, "pg_url_run ") && strings.Contains(line, "backlink_mark_every_issue") {
				dropped++
				continue
			}
			kept = append(kept, line)
		}
		if dropped != 1 {
			t.Fatalf("the restore script holds %d calls of backlink_mark_every_issue, want the one its control takes out", dropped)
		}
		directory := t.TempDir()
		script := filepath.Join(directory, "restore-dispatch-dump.sh")
		if err := os.MkdirAll(filepath.Join(directory, "lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		// The control's script is a file this test then runs, so it is written under the fork
		// lock (docs/testing.md, "A file a test runs"); the URL helper it sources runs nowhere.
		if err := errors.Join(testexec.WriteFile(script, []byte(strings.Join(kept, "")), 0o755),
			os.WriteFile(filepath.Join(directory, "lib", "pg-url.sh"), helper, 0o644)); err != nil {
			t.Fatalf("write the control's script: %v", err)
		}
		copied := openRestoredCopy(t, restoreBacklinkDump(t, script, seeded))
		if marks := restoreMarks(t, copied.Pool); len(marks) != 0 {
			t.Errorf("the control's copy holds\n%s\nwant no restore mark, since its script makes none", marksText(marks))
		}
		settleBacklinks(t, copied, restoredWorker(copied))
		requireStoredOffQ(t, copied.Pool, "ACME-4", worker.Definition, "in the control's copy, once its worker settled,")
	})
}
