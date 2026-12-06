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

-- The create opens version 1's asks in its own transaction while that version's index is owed
-- as create debt. That debt's settlement indexes the spec whole, with those asks present, and the
-- new issue holds no other text whose `#id`s they could settle, so an ask opened on a document
-- that holds create debt and only version 1 owes no scope re-index. An ask opened on a later
-- version, an ask moved and every ask of another document owe the scope as before.
create or replace function refs_grammar_owe_ask_scope() returns trigger language plpgsql as $$
begin
  if new.block_artifact_id is not null and not (
    tg_op = 'INSERT'
    and exists (
      select 1 from document_block_versions
      where artifact_id = new.block_artifact_id and create_owed_at is not null
    )
    and not exists (
      select 1 from artifact_versions where artifact_id = new.block_artifact_id and number > 1
    )
  ) then
    insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', new.block_artifact_id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  if tg_op = 'UPDATE' and old.block_artifact_id is not null
     and old.block_artifact_id is distinct from new.block_artifact_id then
    insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', old.block_artifact_id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end;
$$;
