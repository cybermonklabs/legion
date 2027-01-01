-- An ask that moves to another document takes its thread along: the comments on it and their replies.
--
-- A `#id` in a comment names a question of the document that the comment belongs to. When an ask moves
-- (block_artifact_id), its comments name the questions of another document, so they are read again. The
-- two documents' own marks do not bring that about: the worker reads a document's comments again only
-- where one of its questions leads elsewhere, and a question can lead to the ask before and after the
-- move, through a copy (docs.Service.settleScope).
--
-- The rest of the function is as before. It runs as its owner, so it finds the comments that a row
-- policy hides from the writer too. The file changes one function and locks no table. A server of the
-- release before writes the same way, and its worker takes the new rows as it takes every comment's.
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

revoke execute on function public.refs_grammar_owe_ask_scope() from public;
