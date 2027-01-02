-- 20270102140000_check_scope_owe_document_roles.up.sql: the functions that mark an issue's check
-- scope owed when which document is its Verification document changes without a new version.
--
-- The settler reads an issue's checks from its Verification document: the row whose role is
-- verification, or the issue's verification.md with no role that no retirement holds
-- (inboxsql.DocumentRolePredicate). So a document that comes or goes, a write of a document's role,
-- issue or slug, and a retirement of such a row or its end can change which checks and which
-- Verification version the settler gives the issue's heads. That is an input of each pull
-- request's scope, as a new Verification version is, so both functions mark through
-- check_scope_owe_issue, as check_scope_owe_document_version does, which leaves the ordinary mark
-- as well. Both map a row as check_scope_owe_document_version maps it, retirement aside, so they
-- also mark where the write changes no choice: a retirement of the row that holds the role, or a
-- write of a verification.md with no role beside that row or under a retirement. The settler finds
-- nothing to change for such a mark and settles it as any other.
--
-- Both run as their owner: check_scope_owe_issue reads the issue row, and the retirement function
-- the artifact row, so a writer whose policy hides either would mark nothing, and no error would say
-- so.
--
-- The retirement function takes the artifact row for share before it reads the row's role, in a
-- statement of its own. A role write of the row that has not committed makes it wait, and the read
-- that follows sees the role that write left; a role write that comes later waits for the
-- retirement's commit. So a retirement and a role write of one row, each in flight, cannot both
-- read the row as it was before the other and leave no mark of the document they together change.
-- The role function needs no lock: it maps the row before and after its own write.
--
-- Locks. This file makes functions alone and locks no table. The triggers that call them come in the
-- migrations after this one, one for each table, since each takes that table's SHARE ROW EXCLUSIVE
-- lock.
--
-- The way back is an image rollback alone: the release before settles these marks as any other. The
-- down file drops both functions, after the trigger migrations' down files.
create function check_scope_owe_document_role() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  -- OLD is null on an insert and NEW on a delete, so each side names no issue there.
  perform check_scope_owe_issue(owed.issue_key)
  from (
    select old.issue_key as issue_key
    where old.role = 'verification' or (old.role is null and old.issue_key is not null and old.slug = 'verification-md')
    union
    select new.issue_key
    where new.role = 'verification' or (new.role is null and new.issue_key is not null and new.slug = 'verification-md')
  ) owed
  where owed.issue_key is not null;
  return null;
end
$$;
revoke all on function check_scope_owe_document_role() from public;

create function check_scope_owe_document_retirement() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform 1 from artifacts a where a.id = coalesce(new.artifact_id, old.artifact_id) for share;
  perform check_scope_owe_issue(a.issue_key)
  from artifacts a
  where a.id = coalesce(new.artifact_id, old.artifact_id)
    and (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'));
  return null;
end
$$;
revoke all on function check_scope_owe_document_retirement() from public;
