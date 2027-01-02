import subprocess, sys
D = "internal/dispatch/"; M = D + "store/migrations/"
SN, PI, FI = M + "20270102061500_snoozes_stand_in_user_threads.up.sql", M + "20270102061502_pins_stand_alone.up.sql", M + "20270102061503_ask_snoozes_leave_the_key_fill.up.sql"
MUTANTS = {
    "a snooze on a document names no document": (D + "marks/snoozes.go", "select null, id, project_key from artifacts", "select null, null::uuid, project_key from artifacts"),
    "a snooze raises the version": (D + "marks/snoozes.go", "do update set snoozed_until = excluded.snoozed_until\n\t\treturning", "do update set snoozed_until = excluded.snoozed_until, version = user_threads.version + 1\n\t\treturning"),
    "a snooze gives a part": (D + "marks/snoozes.go", "artifact_id, snoozed_until)\n\t\tselect $1, $2::uuid, 'ask', project_key, issue_key, artifact_id, $5::timestamptz from place", "artifact_id, snoozed_until, read_through)\n\t\tselect $1, $2::uuid, 'ask', project_key, issue_key, artifact_id, $5::timestamptz, now() from place"),
    "the end of a snooze leaves the row without a part": (D + "marks/snoozes.go", "[]string{takeBackAlone, takeBack}", "[]string{takeBack, takeBackAlone}[:1]"),
    "the end of a snooze removes a part": (D + "marks/snoozes.go", "thread_id = $2 and read_through is null`", "thread_id = $2`"),
    "the end of a snooze in the other order": (D + "marks/snoozes.go", "[]string{takeBackAlone, takeBack}", "[]string{takeBack, takeBackAlone}"),
    "a snooze needs no lock": (D + "marks/snoozes.go", "if err := lock.Covers(tx, store.ProjectOwner(project)); err != nil {", "if err := lock.Covers(tx, store.ProjectOwner(project)); err != nil && false {"),
    "a mention takes the part of each person again": (D + "marks/threads.go", "\n\t\t  where user_threads.read_through is null`", "`"),
    "a mention leaves a snooze without a part": (D + "marks/threads.go", "do update\n\t\t  set read_through = excluded.read_through, replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id\n\t\t  where user_threads.read_through is null`", "do nothing`"),
    "the state of an issue loses what was read": (D + "marks/issues.go", "pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,", "pinned = excluded.pinned,"),
    "the state of an issue loses its seq": (D + "marks/issues.go", "pinned_items = excluded.pinned_items, seq = excluded.seq", "pinned_items = excluded.pinned_items"),
    "a list of snoozes with rows of no snooze": (D + "asks/rows/select.go", "from user_threads where snoozed_until is not null)", "from user_threads)"),
    "an ask mark takes no lock of its issue or document": (D + "api/inbox/mark_writes.go", "if issue != nil {\n\t\t\tplaces.issues", "if false {\n\t\t\tplaces.issues"),
    "an ask mark takes no lock of its document": (D + "api/inbox/mark_writes.go", "if document != nil {\n\t\t\tplaces.documents", "if false {\n\t\t\tplaces.documents"),
    "an ask mark takes no lock of its project first": (D + "api/inbox/mark_writes.go", "places.projects = append(places.projects, project)", "_ = project"),
    "no grant of the snoozes to the reader": (SN, "grant select (snoozed_until) on public.user_threads to dispatch_reader;", "null;"),
    "no grant of the pins to the reader": (PI, "grant select (pinned_items) on public.user_issue_state to dispatch_reader;", "null;"),
    "the move copies no snooze of a person with a part": (SN, "on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until;\n\ndo $$", "on conflict (login, thread_id) do nothing;\n\ndo $$"),
    "the move has no comparison": (SN, "where new.snoozed_until is distinct from old.snoozed_until\n  ) then", "where false\n  ) then"),
    "each change of a thread runs the trigger": (SN, "after insert or update of snoozed_until on user_threads", "after insert or update on user_threads"),
    "the old delete leaves the row without a part": (SN, "delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;", ""),
    "the old end leaves the snooze of a part": (SN, "update user_threads set snoozed_until = null\n    where login = old.login and thread_id = old.ask_id and snoozed_until is not null;", ""),
    "a removed thread keeps the old snooze": (SN, "create trigger user_threads_snooze_states_old_removed\n  after delete on user_threads\n  for each row when (old.snoozed_until is not null)\n  execute function user_threads_snooze_states_old();", ""),
    "the triggers run as the caller": (SN, "language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$\nbegin\n  if tg_op = 'DELETE' then\n    delete from user_ask_snooze", "language plpgsql set search_path = pg_catalog, public, pg_temp as $$\nbegin\n  if tg_op = 'DELETE' then\n    delete from user_ask_snooze"),
    "the old build's snooze on a document names no document": (SN, "  select new.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,\n         case when a.issue_key is null then a.artifact_id end,", "  select new.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,\n         null::uuid,"),
    "the copied snooze on a document names no document": (SN, "select s.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,\n       case when a.issue_key is null then a.artifact_id end,", "select s.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,\n       null::uuid,"),
    "the last pin of the older build stays": (PI, "  else\n    new.pinned_items := new.dismissed;\n  end if;\n  return new;", "  elsif new.dismissed <> '[]' then\n    new.pinned_items := new.dismissed;\n  end if;\n  return new;"),
    "the pins are not copied": (PI, "update user_issue_state set pinned_items = dismissed where dismissed <> '[]';", ""),
    "the older step of the fill stays open": (FI, "values ('user_ask_snooze', now(), now(), 0)\n\t\ton conflict (table_name) do update set started_at = coalesce(fill.started_at, now()), done_at = coalesce(fill.done_at, now()),", "values ('user_ask_snooze', now(), null, 0)\n\t\ton conflict (table_name) do update set started_at = coalesce(fill.started_at, now()),"),
    "x the older end of a snooze clears the dismissal": (SN, "update user_threads set snoozed_until = null\n    where", "update user_threads set snoozed_until = null, dismissed_at = null\n    where"),
    "x the older snooze clears the dismissal": (SN, "do update set snoozed_until = excluded.snoozed_until\n    where held.snoozed_until is distinct from excluded.snoozed_until;\n  return null;", "do update set snoozed_until = excluded.snoozed_until, dismissed_at = null\n    where held.snoozed_until is distinct from excluded.snoozed_until;\n  return null;"),
    "x the copy clears the dismissal": (SN, "on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until;\n\ndo $$", "on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until, dismissed_at = null;\n\ndo $$"),
    "x the older end of a snooze looks only once": (SN, "    delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;\n", "    if exists (select from user_threads where login = old.login and thread_id = old.ask_id and read_through is null) then\n      delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;\n      return null;\n    end if;\n"),
    "x the head reads the old pins": (D + "api/inbox/state.go", "select issue_key, pinned, last_read_seq, pinned_items, seq", "select issue_key, pinned, last_read_seq, dismissed, seq"),
    "x the head writes the old pins": (D + "marks/issues.go", "(login, issue_key, pinned, last_read_seq, pinned_items, seq)", "(login, issue_key, pinned, last_read_seq, dismissed, seq)"),
}
if sys.argv[1] == "list": print("\n".join(MUTANTS)); sys.exit()
path, old, new = MUTANTS[sys.argv[2]]
if sys.argv[1] == "undo": subprocess.run(["git", "checkout", "--quiet", "--", path], check=True); sys.exit()
text = open(path).read()
if text.count(old) != 1: print(f"{sys.argv[2]}: the text stands {text.count(old)} times in {path}"); sys.exit(1)
open(path, "w").write(text.replace(old, new))
