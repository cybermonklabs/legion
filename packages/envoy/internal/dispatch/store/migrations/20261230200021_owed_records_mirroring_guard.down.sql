-- The rollback an operator runs by hand: each owed-record function takes back the body it had
-- before 20261230200021, which owes under the mirroring guard too.
--
-- The last function's body holds a comment line of its own. It is sent as a string the do block
-- executes, so a reader that blanks a body's comments (pgmigrate.Statements, which the down-file test
-- applies statements through) leaves it whole and the function comes back byte for byte.
create or replace function item_blocks_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  if tg_argv[0] = 'comment' then
    insert into comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into message_block_state (message_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$function$;

create or replace function block_grammar_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  insert into block_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

create or replace function refs_forms_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

create or replace function refs_grammar_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

do $restore$
begin
execute $sql$
create or replace function refs_decisions_forms_owe_inserted_comment_block_refs() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'comment', fresh.comment_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
  on conflict (kind, id) do nothing;
  return null;
end;
$function$
$sql$;
end
$restore$;
delete from public.schema_migrations where version = 20261230200021;
