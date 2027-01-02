"""in_turn.py <folder>: no journal lock; each write of an attempt takes the old row first."""
import re
import sys
root = sys.argv[1] + "/packages/envoy/"
P = root + "internal/dispatch/"


def edit(path, pairs):
    text = open(path).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:120]}")
        text = text.replace(old, new)
    open(path, "w").write(text)


def cut(text, start, end, new, path):
    a = text.index(start)
    b = text.index(end, a)
    return text[:a] + new + text[b:]


up = P + "store/migrations/20270101063133_check_run_journal_mirror.up.sql"
text = open(up).read()
text = cut(text, "--   - Order of writes:", "--   - Numbers:", """--   - Order of writes: an attempt has a row in both tables. The release before this one locks the row in
--     merge_window_post_attempts first, and a trigger then locks the one in check_run_post_attempts. So
--     before this release changes or deletes an attempt, it locks the old row too, with
--     check_run_attempts_in_turn, and two builds that write one attempt take turns. In the other order
--     each could hold the row that the other one needs, and PostgreSQL would end one of them. If that were
--     the recovery of a lost post, the window would post again.
--   - Which rows it locks: those of the attempts that the write changes, all of them, in order of id. An
--     attempt that is over an hour old and not unresolved is the one exception to the order: a reservation
--     of the release before deletes it from check_run_post_attempts first. Only another reservation of the
--     same installation deletes such an attempt, and the budget's lock keeps the two apart.
--   - Verdicts need no such order: each build writes the merge window's only on the session that holds the
--     window's lease, so two writes of them never meet. A write of one outside that session would need it.
""", up)
text = cut(text, "--     App that the server signs as.\n--\n", "set local lock_timeout", """--     App that the server signs as.
--
-- All of this ends in the release whose rollback floor is this release, so that no build it runs beside writes
-- the merge_window_* pair. That release compares the two pairs once more, takes "mirrored:" off, and drops the
-- pair with the copies. This release still calls check_run_attempts_in_turn then, so that migration gives it a
-- body that only returns ids, and a later release drops it.
""", up)
text = cut(text, "create function public.check_run_journal_lock()", "create function public.merge_window_post_attempts_number()", """create function public.check_run_attempts_in_turn(ids bigint[]) returns bigint[] language plpgsql as $$
begin
  perform 1 from public.merge_window_post_attempts where id = any(ids) order by id for update;
  return ids;
end
$$;

""", up)
text = cut(text, "create trigger merge_window_post_attempts_journal_lock", "create trigger merge_window_post_attempts_number", "", up)
old = "revoke execute on function public.check_run_journal_lock(), public"
assert text.count(old) == 1
text = text.replace(old, "revoke execute on function public.check_run_attempts_in_turn(bigint[]), public")
assert "journal_lock" not in text
open(up, "w").write(text)

edit(P + "store/migrations/20270101063133_check_run_journal_mirror.down.sql", [
    ("drop trigger merge_window_post_attempts_journal_lock on public.merge_window_post_attempts;\n", ""),
    ("drop trigger check_run_post_attempts_journal_lock on public.check_run_post_attempts;\n", ""),
    ("drop function public.check_run_journal_lock();\n", "drop function public.check_run_attempts_in_turn(bigint[]);\n"),
])
edit(P + "store/sqlfunctions_generated.go", [
    ('\t"check_run_journal_lock":                        {},\n', '\t"check_run_attempts_in_turn":                    {},\n'),
])

edit(P + "mergewindow/publisher.go", [
    ("func (j publicationJournal) window() bool {", """func inTurn(condition string) string {
	return `id = any((select check_run_attempts_in_turn(array(select a.id from check_run_post_attempts a where ` + condition +
		`)))::bigint[]) and (` + condition + `)`
}

func (j publicationJournal) window() bool {"""),
])
edit(P + "mergewindow/check_write_budget.go", [
    ("`delete from check_run_post_attempts where installation=any($1) and attempted_at <= $2 and not unresolved`, made",
     "`delete from check_run_post_attempts where `+inTurn(`installation=any($1) and attempted_at <= $2 and not unresolved`), made"),
])
edit(P + "mergewindow/evaluator.go", [
    ("""`delete from check_run_post_attempts a where a.repo=$1 and a.check_name=$4 and a.unresolved
			and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
			and not exists (select 1 from check_run_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha and v.check_name=a.check_name)`,
""", """`delete from check_run_post_attempts a where `+inTurn(`a.repo=$1 and a.check_name=$4 and a.unresolved
			and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
			and not exists (select 1 from check_run_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha and v.check_name=a.check_name)`),
"""),
])
state = P + "mergewindow/evaluator_state.go"
text = open(state).read()
settle = "`update check_run_post_attempts set unresolved=false where id=$1`, attempt)"
if text.count(settle) != 2:
    sys.exit(f"{text.count(settle)} settling statements")
open(state, "w").write(text.replace(settle, "`update check_run_post_attempts set unresolved=false where `+inTurn(`id=$1 and unresolved`), attempt)"))
edit(state, [
    ("success_held_until=$5, observe_after=$5 where id=$1`, attempt", "success_held_until=$5, observe_after=$5 where `+inTurn(`id=$1`), attempt"),
    ("delete from check_run_post_attempts where id=$1 returning repo, head_sha, check_name)", "delete from check_run_post_attempts where `+inTurn(`id=$1`)+` returning repo, head_sha, check_name)"),
    ("""`update check_run_post_attempts set received_run_id=$2, observe_after=null
		where id=$1 and unresolved`
""", """`update check_run_post_attempts set received_run_id=$2, observe_after=null
		where ` + inTurn(`id=$1 and unresolved`)
"""),
    ("""			else null::timestamptz end
		where repo=$1 and check_name=$4 and unresolved and (
			(head_sha=any($2::text[]) and observe_after='infinity'::timestamptz)
			or (not(head_sha=any($2::text[])) and observe_after is distinct from 'infinity'::timestamptz))`,
""", """			else null::timestamptz end
		where `+inTurn(`repo=$1 and check_name=$4 and unresolved and (
			(head_sha=any($2::text[]) and observe_after='infinity'::timestamptz)
			or (not(head_sha=any($2::text[])) and observe_after is distinct from 'infinity'::timestamptz))`),
"""),
    ("""set observe_after=$3
					where repo=$1 and head_sha=$2 and check_name=$6 and unresolved
						and (received_run_id=0 or id=any($4::bigint[]))
						and (observe_after is null or observe_after<=$5)`,
""", """set observe_after=$3
					where `+inTurn(`repo=$1 and head_sha=$2 and check_name=$6 and unresolved
						and (received_run_id=0 or id=any($4::bigint[]))
						and (observe_after is null or observe_after<=$5)`),
"""),
    ("			where repo=$1 and head_sha=$2 and check_name=$8 and unresolved`, repo", "			where `+inTurn(`repo=$1 and head_sha=$2 and check_name=$8 and unresolved`), repo"),
    ("set received_run_id=$2 where id=$1 and unresolved and received_run_id=0`,", "set received_run_id=$2 where `+inTurn(`id=$1 and unresolved and received_run_id=0`),"),
])
verdicts = P + "mergewindow/post_verdicts.go"
text = open(verdicts).read()
unsent = "`delete from check_run_post_attempts where id=$1`, reservation)"
if text.count(unsent) != 2:
    sys.exit(f"{text.count(unsent)} deletions of an unsent attempt")
open(verdicts, "w").write(text.replace(unsent, "`delete from check_run_post_attempts where `+inTurn(`id=$1`), reservation)"))
edit(verdicts, [
    ("""set success_held_until=$2, observe_after=$2
			where id=$1 and unresolved and received_run_id=0`, reservation""", """set success_held_until=$2, observe_after=$2
			where `+inTurn(`id=$1 and unresolved and received_run_id=0`), reservation"""),
])

edit(P + "mergewindow/mergewindowtest/harness.go", [
    ("	h.Exec(`insert into merge_window_repositories (repo, default_branch", """	h.Exec(`create or replace function attempt_out_of_turn() returns trigger language plpgsql as $$
		begin
			if exists (select from merge_window_post_attempts where id = old.id and xmax is distinct from pg_current_xact_id()::xid) then
				raise exception 'attempt % changes before its row in merge_window_post_attempts is locked', old.id;
			end if;
			if tg_op = 'DELETE' then
				return old;
			end if;
			return new;
		end $$`)
	h.Exec(`create or replace trigger attempt_out_of_turn before update or delete on check_run_post_attempts
		for each row when (pg_trigger_depth() = 0) execute function attempt_out_of_turn()`)
	h.Exec(`insert into merge_window_repositories (repo, default_branch"""),
])

journal = P + "mergewindow/journal_tables_test.go"
text = open(journal).read()
start = text.index("// The journal's own lock, which its triggers take, comes after the budget's")
if text.find("\nfunc ", text.index("func TestAReservationTakesTheBudgetsLockBeforeTheJournals") + 10) != -1:
    sys.exit("another test follows the budget's")
open(journal, "w").write(text[:start] + """func TestTheWindowsTestsRefuseAnAttemptThatChangesOutOfTurn(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := newPair(t).h
	h.Exec(`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:9', now(), 'merge-window')`)
	for _, statement := range []string{`update check_run_post_attempts set observe_after = now() where installation = 'installation:9'`,
		`delete from check_run_post_attempts where installation = 'installation:9'`} {
		if _, err := h.Store.Pool.Exec(t.Context(), statement); err == nil || !strings.Contains(err.Error(), "changes before its row in merge_window_post_attempts is locked") {
			t.Errorf("%s: %v, want it refused", statement, err)
		}
	}
}
""")
edit(journal, [
    ('"the process has to stall for longer than the second after which the journal\'s lock ends a transaction"', '"the process stalls inside a transaction that stores what GitHub answered"'),
    ("""// Each row stalls the window for 1.3 seconds between two statements that store what GitHub answered
// about P. The passes after the stall post nothing that GitHub already shows at P.
""", """// Each row stalls the window for 1.3 seconds between two statements that store what GitHub answered
// about P. The passes after the stall post nothing that GitHub already shows at P, also where GitHub
// refuses the first read after it.
"""),
    ("""		namesNoHead     bool
""", """		namesNoHead     bool
		readRefused     bool
"""),
    ("""received_run_id=$2 where", namesNoHead: true,
""", """received_run_id=$2 where", namesNoHead: true, readRefused: true,
"""),
    ("""				t.Fatalf("the pass never sent %q", row.statement)
			}
""", """				t.Fatalf("the pass never sent %q", row.statement)
			}
			if row.readRefused {
				h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
			}
"""),
])
edit(P + "mergewindow/publication_adoption_test.go", [
    ("observe_after=null where id=%d`, run, rid))", "observe_after=null\n\t\twhere id = any((select check_run_attempts_in_turn(array[%d]))::bigint[])`, run, rid))"),
])
edit(P + "mergewindow/title_patch_test.go", [
    ("""set unresolved = true, observe_after = null
		where repo = $1 and head_sha = $2 and not creates_run`""", """set unresolved = true, observe_after = null
		where id = any((select check_run_attempts_in_turn(array(select id from check_run_post_attempts
			where repo = $1 and head_sha = $2 and not creates_run)))::bigint[])`"""),
])
publisher = P + "mergewindow/publisher_test.go"
text = open(publisher).read()
age = "f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '1 second'`)"
if text.count(age) != 2:
    sys.exit(f"{text.count(age)} statements that age the attempts")
open(publisher, "w").write(text.replace(age, "f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '1 second'\n\t\twhere id = any((select check_run_attempts_in_turn(array(select id from check_run_post_attempts)))::bigint[])`)"))

edit(P + "mergebot/mergebotgithub/land_writes.go", [
    ("""	attempt, _, err := mergewindow.ReserveCheckWrite(call.ctx, w.pool, checksScope)
	if err != nil {
		return 0, err
	}
	if attempt == 0 {
		return 0, mergebot.ErrCheckWriteBudget
	}
""", """	attempt, _, err := mergewindow.ReserveCheckWrite(call.ctx, w.pool, checksScope)
	if err == nil && attempt == 0 {
		err = mergebot.ErrCheckWriteBudget
	}
	if err != nil {
		return 0, &mergebot.CheckPostNotSent{Cause: err}
	}
"""),
])
arch = root + "ARCHITECTURE.md"
text = open(arch).read()
text = cut(text, "  Triggers copy the merge window's rows to and from `merge_window_verdicts`", "  A copied attempt has `mirrored:` before its installation", """  Triggers copy the merge window's rows to and from `merge_window_verdicts` and `merge_window_post_attempts`, which the release before this one writes.
  That release locks an attempt's row in `merge_window_post_attempts` first, so each write that changes or deletes an attempt here takes that row first too, through `check_run_attempts_in_turn` (`mergewindow`'s `inTurn`).
  In the other order PostgreSQL could end one of two writes of an attempt as a deadlock, and a recovery that ends so lets the window post a failure again.
  Each build writes the merge window's verdicts only on the session that holds the window's lease, so they need no such order.
""", arch)
open(arch, "w").write(text)
edit(root + ".changes/unreleased/INFRA-10507-check-journal-Changed-20270101-050000.yaml", [
    ("so a return to the release before needs no step.\n", "so a return to the release before needs no step. Each run is stored with the id of its GitHub App, and a run that an earlier release stored gets it once GitHub shows that run.\n"),
])
print("edited")
