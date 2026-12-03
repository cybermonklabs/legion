-- Date an issue create's unpaid first-version index separately from ordinary re-indexing.
-- The previous release leaves this column alone. No existing row is rewritten.
alter table document_block_versions add column create_owed_at timestamptz;

-- The create records whole-index debt before inserting version 1. Do not enqueue a second
-- way to find that debt. Every version from the previous build and every later version
-- continues to use the ordinary reference queues.
create or replace function refs_grammar_owe_version() returns trigger language plpgsql as $$
begin
  if new.number = 1 and exists (
    select 1 from document_block_versions where artifact_id = new.artifact_id and create_owed_at is not null
  ) then
    return null;
  end if;
  insert into refs_grammar_owed (kind, id, enqueued_at)
  select owed.kind, new.artifact_id, now() from unnest(array['artifact', 'scope']) as owed(kind)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_forms_owe_version() returns trigger language plpgsql as $$
begin
  if new.number = 1 and exists (
    select 1 from document_block_versions where artifact_id = new.artifact_id and create_owed_at is not null
  ) then
    return null;
  end if;
  insert into refs_forms_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
