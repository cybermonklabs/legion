-- 20270102140000_check_states_owe_document_roles.up.sql: the functions that mark an issue's check
-- states owed when its Verification document changes without a new version or check block.
--
-- The settler reads an issue's checks from its Verification document: the row whose role is
-- verification, or the issue's verification.md with no role that no retirement holds
-- (inboxsql.DocumentRolePredicate). So a write of a document's role, and a retirement of such a row
-- or its end, change which checks the settler gives the issue's heads. Both functions map a row as
-- check_states_owe_check_block maps it, retirement aside: a mark the settler finds nothing to change
-- for settles as any other.
--
-- Both run as their owner: a writer whose policy hides the artifact row would mark nothing, and no
-- error would say so.
--
-- Locks. This file makes functions alone and locks no table. The triggers that call them come in the
-- migrations after this one, one for each table, since each takes that table's SHARE ROW EXCLUSIVE
-- lock.
--
-- The way back is an image rollback alone: the release before settles these marks as any other. The
-- down file drops both functions, after the trigger migrations' down files.
create function check_states_owe_document_role() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform check_states_owe(owed.issue_key)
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
revoke all on function check_states_owe_document_role() from public;

create function check_states_owe_document_retirement() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform check_states_owe(a.issue_key)
  from artifacts a
  where a.id = coalesce(new.artifact_id, old.artifact_id)
    and (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'));
  return null;
end
$$;
revoke all on function check_states_owe_document_retirement() from public;
