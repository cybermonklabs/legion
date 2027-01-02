import re
import sys

root = sys.argv[1]
E = "packages/envoy/internal/dispatch"


def was(path):
    with open(f"{root}/{path}.was", encoding="utf-8") as handle:
        return handle.read()


def put(path, text):
    with open(f"{root}/{path}", "w", encoding="utf-8") as handle:
        handle.write(text)


def once(text, old, new, where):
    if text.count(old) != 1:
        raise SystemExit(f"{where}: {text.count(old)} matches of {old[:90]!r}")
    return text.replace(old, new)


def between(text, start, end, new, where):
    if text.count(start) != 1:
        raise SystemExit(f"{where}: {text.count(start)} matches of {start[:90]!r}")
    at = text.index(start)
    stop = text.index(end, at) if end else len(text)
    return text[:at] + new + text[stop:]


MIGRATIONS = f"{E}/store/migrations"

put(f"{MIGRATIONS}/20270102030000_drop_merge_window_verdicts.up.sql", """\
-- 20270102030000_drop_merge_window_verdicts.up.sql
--
-- check_run_verdicts holds the merge window's posted check runs, and triggers still copied each write to and from
-- merge_window_verdicts, which no release at or above the rollback floor names.
--
-- The migration compares the two tables first. If the old one holds a run that the new one lacks or holds otherwise, it
-- fails and changes nothing.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.merge_window_verdicts, public.check_run_verdicts in access exclusive mode nowait;

do $$
declare
  compared bigint;
  missing bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where kept.repo is null), count(*) filter (where kept.repo is not null
    and (was.check_run_id, was.conclusion, was.title, was.summary_sha256, was.posted_at, was.confirmed)
      is distinct from (kept.check_run_id, kept.conclusion, kept.title, kept.summary_sha256, kept.posted_at, kept.confirmed))
  into compared, missing, differing
  from public.merge_window_verdicts was
  left join public.check_run_verdicts kept
    on kept.repo = was.repo and kept.head_sha = was.head_sha and kept.check_name = 'merge-window';
  if missing + differing > 0 then
    raise exception 'merge_window_verdicts has % rows: check_run_verdicts lacks % and differs in %',
      compared, missing, differing;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of merge_window_verdicts with check_run_verdicts: % missing, % differing',
      compared, missing, differing;
  end if;
end
$$;

drop trigger check_run_verdicts_journal_lock on public.check_run_verdicts;
drop trigger check_run_verdicts_mirror on public.check_run_verdicts;
-- legion-envoy-vX.Y.Z stopped using merge_window_verdicts.
-- squawk-ignore ban-drop-table
drop table public.merge_window_verdicts;
-- squawk-ignore ban-drop-function
drop function public.merge_window_verdicts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_verdicts_mirror();
""")

put(f"{MIGRATIONS}/20270102030001_drop_merge_window_post_attempts.up.sql", """\
-- 20270102030001_drop_merge_window_post_attempts.up.sql
--
-- check_run_post_attempts holds the merge window's attempts to post a check run, and triggers still copied each write to
-- and from merge_window_post_attempts, which no release at or above the rollback floor names.
--
-- The migration compares the two tables first. If the old one holds an attempt that the new one lacks or holds otherwise, it
-- fails and changes nothing. A copied attempt has "mirrored:" before its installation, in whichever table the copy stands.
--
-- The triggers go before the update that takes "mirrored:" off, which would fire them. The journal's lock goes with the last
-- table that takes it, so 20270102030000 comes first.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.merge_window_post_attempts, public.check_run_post_attempts in access exclusive mode nowait;

do $$
declare
  compared bigint;
  missing bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where kept.id is null), count(*) filter (where kept.id is not null
    and (regexp_replace(was.installation, '^mirrored:', ''), was.attempted_at, was.repo, was.head_sha, was.unresolved,
        was.creates_run, was.received_run_id, was.observe_after, was.success_held_until)
      is distinct from (regexp_replace(kept.installation, '^mirrored:', ''), kept.attempted_at, kept.repo, kept.head_sha,
        kept.unresolved, kept.creates_run, kept.received_run_id, kept.observe_after, kept.success_held_until))
  into compared, missing, differing
  from public.merge_window_post_attempts was
  left join public.check_run_post_attempts kept on kept.id = was.id and kept.check_name = 'merge-window';
  if missing + differing > 0 then
    raise exception 'merge_window_post_attempts has % rows: check_run_post_attempts lacks % and differs in %',
      compared, missing, differing;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of merge_window_post_attempts with check_run_post_attempts: % missing, % differing',
      compared, missing, differing;
  end if;
end
$$;

drop trigger check_run_post_attempts_journal_lock on public.check_run_post_attempts;
drop trigger check_run_post_attempts_mirror on public.check_run_post_attempts;
update public.check_run_post_attempts set installation = regexp_replace(installation, '^mirrored:', '')
where installation like 'mirrored:%';
-- legion-envoy-vX.Y.Z stopped using merge_window_post_attempts.
-- squawk-ignore ban-drop-table
drop table public.merge_window_post_attempts;
-- squawk-ignore ban-drop-function
drop function public.merge_window_post_attempts_number();
-- squawk-ignore ban-drop-function
drop function public.merge_window_post_attempts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_post_attempts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_journal_lock();
""")

# The budget of one installation is one name again.
p = f"{E}/mergewindow/check_write_budget.go"
t = was(p)
t = once(t, 'const mirroredInstallation = "mirrored:"\n\n', "", p)
t = once(t, "\tmade := []string{installation, mirroredInstallation + installation}\n", "", p)
t = once(t, "where installation=any($1) and attempted_at <= $2 and not unresolved`, made, now", "where installation=$1 and attempted_at <= $2 and not unresolved`, installation, now", p)
t = once(t, "where installation=any($1) and attempted_at>$2", "where installation=$1 and attempted_at>$2", p)
t = once(t, "\t\tmade, now.Add(-time.Hour), now.Add(-time.Minute)", "\t\tinstallation, now.Add(-time.Hour), now.Add(-time.Minute)", p)
put(p, t)

# The advisory lock.
p = f"{E}/store/advisorystore/rows.go"
t = was(p)
t = once(t, "\tCheckRunJournalKey             int64 = 0x43484b4a524e414c\n", "", p)
t = between(t, "\tCheckRunJournal = Row{\n", "\tGitHubGraphQLSlot = Row{\n", "", p)
t = once(t, "\t&CheckRunJournal,\n", "", p)
t = once(t, '\t"check_run_journal_lock":                {&CheckRunJournal},\n', "", p)
put(p, t)

p = f"{E}/store/advisorystore/order.go"
t = was(p)
t = once(t, "// The check-run journal's lock, which the triggers of a write of the journal take, comes after the\n"
            "// post budget's, which a reservation takes first (mergewindow's reserveCheckWrite).\n", "", p)
t = once(t, "\tCheckRunJournal.Name,\n", "", p)
put(p, t)

p = f"{E}/store/advisorystore/README.md"
t = was(p)
t = once(t, "- `check-run-journal`\n", "", p)
put(p, t)

p = f"{E}/store/advisorystore/keys_test.go"
t = was(p)
t = once(t, "\tcase row == &CheckRunJournal:\n\t\t_, err = q.Exec(ctx, `delete from public.check_run_verdicts where false`)\n\t\tmust(t, err)\n", "", p)
put(p, t)

p = f"{E}/store/advisorystore/testdata/keys_at_base.txt"
t = was(p)
t = between(t, "# captured at e6ba1a27 (source: internal/dispatch/store/migrations/20270101063133", "# captured at 3dbd603c (internal/dispatch/store/migrations/20261203101732", "", p)
put(p, t)

# The lists of tables and functions.
p = f"{E}/store/row_security_classes.go"
t = was(p)
for table in ("merge_window_post_attempts", "merge_window_verdicts"):
    t, n = re.subn(rf'\t"{table}": +\{{Class: RowSecurityServer, [^\n]*\n', "", t)
    if n != 1:
        raise SystemExit(f"{p}: {n} entries of {table}")
put(p, t)

p = f"{E}/store/sqlfunctions_generated.go"
t = was(p)
for function in ("check_run_post_attempts_mirror", "check_run_verdicts_mirror", "merge_window_post_attempts_mirror", "merge_window_verdicts_mirror", "check_run_journal_lock"):
    t, n = re.subn(rf'\t"{function}": +\{{\}},\n', "", t)
    if n != 1:
        raise SystemExit(f"{p}: {n} entries of {function}")
put(p, t)

p = f"{E}/store/table_statements.txt"
t = was(p)
for table in ("merge_window_post_attempts", "merge_window_verdicts"):
    t, n = re.subn(rf"(?m)^{table} [^\n]*\n", "", t)
    if n != 1:
        raise SystemExit(f"{p}: {n} lines of {table}")
put(p, t)

p = f"{E}/store/testdata/lock_form_migrations.txt"
t = was(p)
if not t.endswith("\n") or t.splitlines()[-1] >= "20270102030000":
    raise SystemExit(f"{p}: another last line")
put(p, t + "20270102030000_drop_merge_window_verdicts.up.sql\n20270102030001_drop_merge_window_post_attempts.up.sql\n")

p = "packages/dispatch/e2e/reset.ts"
t = was(p)
t = once(t, '  "merge_window_post_attempts",\n', "", p)
t = once(t, '  "merge_window_verdicts",\n', "", p)
put(p, t)

p = f"{E}/store/row_security_open_role_test.go"
t = was(p)
t = once(t, '\t"merge_window_post_attempts", "merge_window_readiness_check_runs",', '\t"merge_window_readiness_check_runs",', p)
t = once(t, '"merge_window_repairs", "merge_window_verdicts", "pull_request_closes",', '"merge_window_repairs", "pull_request_closes",', p)
t = once(t, "`revoke all on public.merge_window_verdicts from dispatch_app, dispatch_open`", "`revoke all on public.merge_window_repairs from dispatch_app, dispatch_open`", p)
t = once(t, '"merge_window_verdicts is closed by now, and', '"merge_window_repairs is closed by now, and', p)
put(p, t)

p = f"{E}/store/row_security_locks_test.go"
t = was(p)
t = once(t, '"merge_window_verdicts": true', '"merge_window_repairs": true', p)
put(p, t)

# The document.
p = "packages/envoy/ARCHITECTURE.md"
t = was(p)
t = between(t, "  Triggers copy the merge window's rows to and from `merge_window_verdicts`", "\n- The merge-window reconcile lease also covers",
            "  A verdict with `app_id` 0 names no App, and stands for the one that the server signs as.\n", p)
put(p, t)

put("packages/envoy/.changes/unreleased/INFRA-10507-merge-window-journal-Removed-20270102-030000.yaml", """\
kind: Removed
body: |-
  The tables `merge_window_verdicts` and `merge_window_post_attempts` are gone, with the triggers that copied each write to and from them, the advisory lock `check-run-journal` and the name `mirrored:` of a copied attempt. `check_run_verdicts` and `check_run_post_attempts` hold the merge window's rows, as they have since `legion-envoy-vX.Y.Z`. Before you deploy this release, let every serving Dispatch process run that release or a later one.
time: 2027-01-02T03:00:00Z
custom:
  Issue: INFRA-10507
""")

# The merge window's tests.
p = f"{E}/mergewindow/journal_tables_test.go"
t = was(p)
t = once(t, "func TestTheWindowKeepsTheRunThatTheReleaseBeforePosted(", "func TestTheWindowKeepsARunOfNoNamedApp(", p)
t = between(t, "\tpublicationSQL(t, h, `create temp table posted", "\th.Exec(`insert into check_run_verdicts", "\th.Exec(`update check_run_verdicts set app_id = 0`)\n", p)
t = once(t, 't.Fatalf("the release before left run %d of App %d, want run %d of no named App", run, id, first.ID)',
         't.Fatalf("the journal holds run %d of App %d, want run %d of no named App", run, id, first.ID)', p)
t = once(t, "func TestTheWindowPrunesItsRowsOfClosedHeadsInBothJournals(", "func TestTheWindowPrunesItsOwnRowsOfClosedHeads(", p)
t = between(t, '\t\t{"merge_window_verdicts", `select string_agg', "\t} {\n\t\tvar got string\n", "", p)
t = between(t, "\n// The journal's own lock, which its triggers take, comes after the budget's in every transaction.\n", None, "", p)
t = once(t, '\t"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n', "", p)
t = once(t, '\t"github.com/sjawhar/envoy/internal/testwait"\n', "", p)
put(p, t)

p = f"{E}/mergewindow/publisher_test.go"
t = was(p)
t = once(t, "attempts(table string, count int) time.Time {", "attempts(check string, count int) time.Time {", p)
t = once(t, "\tf.Exec(`insert into `+table+` (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`, at, count)\n",
         "\tf.Exec(`insert into check_run_post_attempts (installation, attempted_at, check_name) select 'installation:1', $1, $2 from generate_series(1,$3)`, at, check, count)\n", p)
t = once(t, '\tfor _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts"} {\n\t\tt.Run(table, func(t *testing.T) {\n',
         "\tfor _, check := range []string{\"merge-window\", publisherCheck} {\n\t\tt.Run(check, func(t *testing.T) {\n", p)
t = once(t, "f.attempts(table, 60)", "f.attempts(check, 60)", p)
t = once(t, "f.Exec(`update ` + table + ` set attempted_at=now() - interval '1 second'`)", "f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '1 second'`)", p)
t = once(t, "f.Exec(`delete from ` + table + ` where id = (select min(id) from ` + table + `)`)", "f.Exec(`delete from check_run_post_attempts where id = (select min(id) from check_run_post_attempts)`)", p)
t = once(t, "f.Exec(`update ` + table + ` set attempted_at=now() - interval '2 hours'`)", "f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '2 hours'`)", p)
t = between(t, "\t\t\tif err := f.Store.Pool.QueryRow(t.Context(), `select (select count(*) from merge_window_post_attempts where attempted_at",
            "\t\t\t}\n",
            "\t\t\tif err := f.Store.Pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts where attempted_at < now() - interval '1 hour'`).Scan(&old); err != nil || old != 0 {\n"
            '\t\t\t\tt.Fatalf("%d attempts older than the hour stand in the journal, want none: %v", old, err)\n', p)
t = t.replace('f.attempts("check_run_post_attempts", ', "f.attempts(publisherCheck, ")
t = once(t, "\tf.Exec(`insert into merge_window_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1, $2)`,\n"
            "\t\told, mergewindow.CapWaitPostsPerHour-1)\n",
         "\tf.Exec(`insert into check_run_post_attempts (installation, attempted_at, check_name) select 'installation:1', $1, $2 from generate_series(1, $3)`,\n"
         "\t\told, \"merge-window\", mergewindow.CapWaitPostsPerHour-1)\n", p)
put(p, t)

# The tests of the copying migration: the rows that it moves and its way back stay, and what no build does any more goes.
p = f"{E}/store/check_run_journal_mirror_migration_test.go"
t = was(p)
t = between(t, "func TestEachJournalHoldsWhatABuildWritesToTheOther(", "func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(", "", p)
t = once(t, '\t"github.com/jackc/pgx/v5"\n', "", p)
t = once(t, "const checkRunJournalMirrorVersion = 20270101063133\n",
         "const (\n\tcheckRunJournalMirrorVersion       = 20270101063133\n\tdropMergeWindowPostAttemptsVersion = 20270102030001\n)\n", p)
t = t.rstrip("\n") + """

const journalRows = `
	select string_agg(r, E'\\n' order by r) from (
		select to_jsonb(v)::text r from check_run_verdicts v
		union all select (to_jsonb(a) || jsonb_build_object('installation', regexp_replace(a.installation, '^mirrored:', '')))::text from check_run_post_attempts a
	) journal`

func TestTheMergeWindowsOldJournalGoesAndEachValueStays(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	execFixture(t, t.Context(), store, "an attempt of this release", `
		insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`)
	before := journalText(t, store, journalRows)
	if copied := journalText(t, store, `select count(*) from check_run_post_attempts where installation like 'mirrored:%'`); copied != "4" {
		t.Fatalf("%s attempts carry the name of a copy before the deletion, want the 4 of the release before", copied)
	}
	if err := store.migrate(t.Context(), migrationsThrough(t, dropMergeWindowPostAttemptsVersion)); err != nil {
		t.Fatal(err)
	}
	if after := journalText(t, store, journalRows); after != before {
		t.Errorf("after the deletion the journal holds\\n%s\\nwant\\n%s", after, before)
	}
	if installations := journalText(t, store, `select string_agg(id || ' ' || installation, ', ' order by id) from check_run_post_attempts`); installations !=
		"1 installation:1, 2 installation:1, 3 installation:1, 4 broker:checks, 6 installation:2" {
		t.Errorf("the attempts are %s, want each under its own installation", installations)
	}
	if left := journalText(t, store, `select coalesce(string_agg(name, ', ' order by name), '') from (
		select oid::regprocedure::text name from pg_proc where pronamespace = 'public'::regnamespace
			and prosrc ~ 'merge_window_(verdicts|post_attempts)|check_run_journal_lock|mirrored:'
		union all select tgname from pg_trigger where not tgisinternal and tgrelid in ('check_run_verdicts'::regclass, 'check_run_post_attempts'::regclass)
		union all select relname from pg_class where relname ~ '^merge_window_(verdicts|post_attempts)') asks`); left != "" {
		t.Errorf("after the deletion %s still ask for the old journal", left)
	}
	execScript(t, t.Context(), store, "a post of this release", `
		insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window');
		update check_run_verdicts set confirmed = false where head_sha = 'passes' and check_name = 'merge-window'`)
	if id := journalText(t, store, `select max(id) from check_run_post_attempts`); id != "7" {
		t.Errorf("the next attempt is number %s, want 7", id)
	}
}

func TestTheOldJournalStaysWhereItHoldsAValueThatTheNewOneLacks(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, table, write, refusal string }{
		{"a verdict that was not copied", "merge_window_verdicts", `insert into merge_window_verdicts values ('o/q', 'alone', 31, 'success', 'Ready', '', now(), true)`,
			"merge_window_verdicts has 5 rows: check_run_verdicts lacks 1 and differs in 0"},
		{"a verdict that differs", "merge_window_verdicts", `update merge_window_verdicts set title = 'Later' where head_sha = 'fails'`,
			"merge_window_verdicts has 4 rows: check_run_verdicts lacks 0 and differs in 1"},
		{"an attempt that was not copied", "merge_window_post_attempts", `insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			"merge_window_post_attempts has 5 rows: check_run_post_attempts lacks 1 and differs in 0"},
		{"an attempt that differs", "merge_window_post_attempts", `update merge_window_post_attempts set received_run_id = 99 where id = 2`,
			"merge_window_post_attempts has 4 rows: check_run_post_attempts lacks 0 and differs in 1"},
	} {
		t.Run(held.name, func(t *testing.T) {
			store := oldJournal(t)
			if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
				t.Fatal(err)
			}
			execScript(t, t.Context(), store, held.name, `alter table `+held.table+` disable trigger user; `+held.write+`; alter table `+held.table+` enable trigger user`)
			before := journalText(t, store, `select count(*) from `+held.table)
			err := store.migrate(t.Context(), migrationsThrough(t, dropMergeWindowPostAttemptsVersion))
			if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), held.refusal) {
				t.Fatalf("the deletion answered %v, want the refusal %q", err, held.refusal)
			}
			if after := journalText(t, store, `select count(*) from `+held.table); after != before {
				t.Errorf("%s holds %s rows after the refusal, want %s", held.table, after, before)
			}
		})
	}
}
"""
put(p, t)
print("written")
