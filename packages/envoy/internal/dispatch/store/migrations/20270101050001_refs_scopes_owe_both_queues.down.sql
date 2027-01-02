-- Run this after a rollback to a release that drains no scope from refs_forms_owed. That release reads the
-- same scopes from refs_grammar_owed, so it misses no link without this file, but at each pass it logs an
-- error for each scope in refs_forms_owed.
--
-- The two versions leave schema_migrations, so the next deploy owes the scopes in both queues again and
-- copies the ones that wait.
create or replace function public.refs_grammar_owe_version() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at)
  select owed.kind, new.artifact_id, now() from unnest(array['artifact', 'scope']) as owed(kind)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_grammar_owe_ask_scope() returns trigger
  language plpgsql
  security definer
  set search_path = pg_catalog, public, pg_temp
  as $$
begin
  if new.block_artifact_id is not null then
    insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', new.block_artifact_id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  if tg_op = 'UPDATE' and old.block_artifact_id is distinct from new.block_artifact_id then
    if old.block_artifact_id is not null then
      insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', old.block_artifact_id, now())
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
    end if;
    with recursive thread(id) as (
      select c.id from comments c where c.ask_id = new.id
      union
      select c.id from thread t join comments c on c.reply_to = t.id
    )
    insert into refs_grammar_owed (kind, id, enqueued_at) select 'comment', id, now() from thread
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end;
$$;

delete from refs_forms_owed where kind = 'scope';
delete from schema_migrations where version in (20270101050001, 20270101050002);
