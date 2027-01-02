-- 20270101050001_refs_scopes_owe_both_queues.up.sql — a changed scope, and the thread of an ask that
-- moved, are owed in refs_forms_owed, which this build drains, and in refs_grammar_owed, which the
-- release before it drains.
--
-- A new version no longer owes its document in refs_grammar_owed as an `artifact`: the trigger
-- artifact_versions_refs_forms_owed owes it in refs_forms_owed at the same insert.
--
-- The upserts name the key of refs_forms_owed by its constraint, so they hold for any key of that name.
create or replace function public.refs_grammar_owe_version() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  insert into refs_forms_owed (kind, id, enqueued_at) values ('scope', new.artifact_id, now())
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_grammar_owe_ask_scope() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_texts uuid[] := '{}';
  v_scopes uuid[] := array_remove(array[new.block_artifact_id, old.block_artifact_id], null);
begin
  if tg_op = 'UPDATE' and old.block_artifact_id is distinct from new.block_artifact_id then
    v_texts := array(
      with recursive thread(id) as (
        select c.id from comments c where c.ask_id = new.id
        union
        select c.id from thread t join comments c on c.reply_to = t.id
      )
      select id from thread);
  end if;
  insert into refs_grammar_owed (kind, id, enqueued_at)
  select 'scope', id, now() from unnest(v_scopes) id
  union
  select 'comment', id, now() from unnest(v_texts) id
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  insert into refs_forms_owed (kind, id, enqueued_at)
  select 'scope', id, now() from unnest(v_scopes) id
  union
  select 'comment', id, now() from unnest(v_texts) id
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
