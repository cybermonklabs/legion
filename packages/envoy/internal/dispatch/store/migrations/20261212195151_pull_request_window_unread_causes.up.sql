-- 20261212195151_pull_request_window_unread_causes.up.sql
-- replaces: 20261212195151_pull_request_window_unread_causes.up.sql sha256:c0ed34a516a04775b25578a3dce4e68c0d360d5d8d5fb314a872f427db78a8a0
-- replaces: 20261212195151_pull_request_window_unread_causes.up.sql sha256:cd2ad202c1d3e6e34b5b9acbc350d53367b519d1fc47c3656a1f63bc0a358d2a
-- Why the merge window's last read of a pull request's fact left it unread.
--
-- The window reconcile marks a fact of a pull request unread (pull_request_window_facts.unread)
-- when its read of GitHub could not give it, and a head's checks unread
-- (pull_request_window_checks.unread) when its read of the listener's CI record could not. The
-- column keeps the answer that left a fact so, which each status that waits on the fact names
-- (mergewindow.Readiness.Cause), beside the fact:
--   unread_causes  a jsonb object: for each fact of unread that a read left unread with an answer,
--                  the fact's name and that answer, and under checks@<head> the reason the last
--                  read of that head's CI record failed or found no record. Each statement that
--                  edits unread edits it too (delivery.unreadSet): a mark puts in the answer it
--                  was given for each fact it adds, and an edit that clears a fact takes that
--                  fact's answer out. A successful CI record read takes every checks@<head>
--                  reason out, whatever its head, in the transaction that answers the checks
--                  row (delivery's clearChecksReasons). A read of the row (delivery's
--                  readWindowPullRequests) takes an answer only beside its fact's own mark.
-- A null is no answer recorded.
--
-- The column is nullable with no default and no check, so the ALTER writes only the catalog.
-- It reads and rewrites no rows. The migration holds the table lock through commit.
-- The runner's lock_timeout (pgmigrate.LockTimeout) bounds the wait for the lock.
--
-- The release before this one names its own columns in every write, so it serves on this schema,
-- and it edits unread without unread_causes. The trigger pull_request_window_unread_causes makes
-- the edit that release leaves out. When an update of unread leaves unread_causes as it was, the
-- trigger takes out the answer of each fact the update adds to unread or takes out of it. It keeps
-- the answer of each fact the update leaves as it was, every checks@<head> reason, and a null.
-- So once that release answers a fact, a later mark of the fact by that release shows no answer
-- an earlier read gave, at the same head or after a head move.
-- A write of this release edits both columns (delivery.unreadSet), and an answer stands only
-- beside its fact's mark. So where its edit leaves unread_causes as it was, it gave no fact a new
-- answer, and the trigger takes out nothing that the edit kept.
-- That release answers a head's checks without a write of this table:
-- 20261213070000_pull_request_window_checks_cause takes that head's reason out.
alter table pull_request_window_facts
    add column unread_causes jsonb;

create function pull_request_window_unread_causes() returns trigger language plpgsql as $$
begin
    if new.unread_causes is not null
       and new.unread_causes is not distinct from old.unread_causes then
        new.unread_causes := old.unread_causes - array(
            select k from jsonb_object_keys(old.unread_causes) k
            where (k = any(old.unread)) <> (k = any(new.unread))
        );
    end if;
    return new;
end;
$$;

create trigger pull_request_window_unread_causes before update of unread on pull_request_window_facts
    for each row execute function pull_request_window_unread_causes();
