-- The rollback an operator runs by hand: each owed-record function takes back the body it had
-- before 20261223091101, which owes and relays under the mirroring guard too.
create or replace function item_blocks_owe() returns trigger language plpgsql as $function$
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

create or replace function block_grammar_owe() returns trigger language plpgsql as $function$
begin
  insert into block_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

create or replace function refs_forms_owe() returns trigger language plpgsql as $function$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

create or replace function refs_grammar_owe() returns trigger language plpgsql as $function$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$function$;

-- These two bodies hold a comment line of their own. Each is sent as a string the do block
-- executes, so a reader that blanks a body's comments (pgmigrate.Statements, which the down-file
-- test applies statements through) leaves it whole and the function comes back byte for byte.
do $restore$
begin
execute $sql$
create or replace function refs_decisions_forms_owe_inserted_comment_block_refs() returns trigger language plpgsql as $function$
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
execute $sql$
create or replace function refs_decisions_forms_owe_inserted_message_block_refs() returns trigger language plpgsql as $function$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'message', fresh.message_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
    and exists (select 1 from messages m where m.id = fresh.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$function$
$sql$;
end
$restore$;

create or replace function refs_forms_owe_deleted_comment_block_refs() returns trigger language plpgsql as $function$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'comment', gone.comment_id from gone
  where exists (select 1 from comments c where c.id = gone.comment_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_forms_owe_deleted_message_block_refs() returns trigger language plpgsql as $function$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'message', gone.message_id from gone
  where exists (select 1 from messages m where m.id = gone.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_forms_owe_deleted() returns trigger language plpgsql as $function$
begin
  insert into refs_forms_owed (kind, id)
  select distinct gone.from_kind, gone.from_id::uuid from gone
  where gone.from_kind in ('comment', 'ask', 'message', 'artifact')
    and gone.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_decisions_forms_relay() returns trigger language plpgsql as $function$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_result_forms_relay() returns trigger language plpgsql as $function$
begin
  insert into refs_result_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_store_forms_relay() returns trigger language plpgsql as $function$
begin
  insert into refs_store_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;
