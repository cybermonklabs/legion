-- 20261218021151_comment_list_scope_marks.up.sql
--
-- A row of a comment list names the document its body and the block it quotes resolve against
-- for the reader (question_document, api's comment_list_rows.go), and that document is decided
-- from rows beyond the comment's own (refs.ScopeColumn, refs.ReplyBlockScopeColumn): each comment
-- up its chain of replies, the ask a comment of the chain replies to, each document named and
-- which document is an issue's spec, the item whose block the comment quotes, and who may see
-- each of those. Until now each read of a list's validator walked all of that for every comment
-- (refs.CommentListScopeEvidence), and each update of a kept list read every comment's documents
-- again: two reads that grow with the list, on every request, a 304 among them. These triggers
-- move that detection to the write: a write of anything a comment's scope is read from marks,
-- through comment_list_mark (20261213074229), every comment whose scope reads it, so the list's
-- watermark rises past every reader's validator and the next update reads those comments again,
-- as it reads a comment written.
--
-- What a comment's scope reads (refs.commentScopeWalk, askScopeFrom, messageScopeFrom), and the
-- trigger that marks a write of it:
--
--   - of each comment up its chain: its anchor's document, artifact_id, ask_id, reply_to and
--     issue_key (comments_scope_marks);
--   - of the ask a comment of the chain replies to: block_artifact_id, its anchor's document,
--     artifact_id and issue_key (asks_scope_marks);
--   - of each document named: its row and its address, ref_key (artifacts_scope_marks), and
--     which document is the spec of each issue, is_primary (the same);
--   - of the item whose block a comment quotes (replies_to_block): that item's own scope, an
--     ask's, a comment's or a message's, whose issue_key names its spec (messages_scope_marks);
--   - whether a reader may see each comment, ask, message and document among them: its graph
--     node's visibility and author (graph_nodes_scope_marks_*), which a reader is refused only
--     where it is not project (refs.visibleWhere).
--
-- A write marks the comments it names, then every reply down their chains and every comment
-- that quotes a block of any of them, to the end (comment_list_mark_scope). It marks more than it
-- must where it cannot tell cheaply - a document made an issue's spec marks every thread root of
-- that issue, not only the roots that name no document of their own - which costs a row built
-- again and never a row left stale. Every trigger is deferred to the commit, as the marking
-- triggers are, so it reads the rows as the transaction leaves them, and fires in every session
-- (ENABLE ALWAYS), so the comment lists' storage names each (api's commentListStorageSQL).
--
-- The migration takes SHARE ROW EXCLUSIVE on comments, asks, messages, artifacts and graph_nodes,
-- each held to its commit; half a second makes it give up, applying nothing, where a write holds
-- them in another order (20261213074229 says why), and the runner tries it again.
set local lock_timeout = '500ms';

-- comment_quoted_item is the id of the item whose block a comment quotes, read from the comment's
-- replies_to_block as refs.replyBlockHolder reads it (`<kind>/<uuid>#<block>`), and null where
-- that part is no uuid, as an id ScopeOf cannot read names no item. A cast that fails is caught
-- rather than tested with pg_input_is_valid, which is stable, so the function is immutable and an
-- index can hold it.
create function public.comment_quoted_item(replies_to_block text) returns uuid
language plpgsql immutable strict as $$
begin
  return pg_catalog.split_part(pg_catalog.split_part(replies_to_block, '/', 2), '#', 1)::uuid;
exception when invalid_text_representation then
  return null;
end $$;

-- The comments quoting a block of one item, as comment_list_mark_scope finds them on each write.
create index comments_quoted_item on comments (public.comment_quoted_item(replies_to_block)) where replies_to_block is not null;

-- comment_list_mark_scope marks each comment of seeds, and each comment whose scope reads one of
-- them: every reply down its chain and every comment that quotes a block of it, and theirs, to
-- the end. A chain that loops ends where it comes back, since a comment is reached once. Each
-- list's marks are taken in one order, by owner and comment, as every caller takes them.
create function public.comment_list_mark_scope(seeds uuid[]) returns void
language plpgsql as $$
declare
  reached record;
begin
  for reached in
    with recursive moved (id) as (
      select c.id from public.comments c where c.id = any(seeds)
      union
      select below.id from moved
      cross join lateral (
        select c.id from public.comments c where c.reply_to = moved.id
        union all
        select c.id from public.comments c
        where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = moved.id
      ) below
    )
    select c.issue_key, c.artifact_id, c.id
    from moved join public.comments c on c.id = moved.id
    order by c.issue_key, c.artifact_id, c.id
  loop
    perform public.comment_list_mark(reached.issue_key, reached.artifact_id, reached.id);
  end loop;
end $$;

-- comment_list_mark_below marks the comments whose scope reads one of items, a comment, an ask or
-- a message each: the replies to a comment among them, the comments that reply to an ask among
-- them, and the comments that quote a block of any of them (comment_list_mark_scope).
create function public.comment_list_mark_below(items uuid[]) returns void
language plpgsql as $$
begin
  perform public.comment_list_mark_scope(array(
    select c.id from public.comments c where c.reply_to = any(items)
    union
    select c.id from public.comments c where c.ask_id = any(items)
    union
    select c.id from public.comments c
    where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = any(items)
  ));
end $$;

-- comment_list_mark_document marks the comments whose scope reads the document whose id is
-- document, the spec of the issue spec_of names, or of none where it is null: the comments
-- anchored to it or owned by it, the thread roots of that issue, and the comments whose scope
-- reads an ask anchored to it, on a block of it or owned by it, any ask of that issue, or any
-- message of it (comment_list_mark_below).
create function public.comment_list_mark_document(document uuid, spec_of text) returns void
language plpgsql as $$
begin
  perform public.comment_list_mark_scope(array(
    select c.id from public.comments c where (c.anchor ->> 'artifact_id')::uuid = document
    union
    select c.id from public.comments c where c.artifact_id = document
    union
    select c.id from public.comments c where c.issue_key = spec_of and c.reply_to is null
  ));
  perform public.comment_list_mark_below(array(
    select k.id from public.asks k where coalesce(k.block_artifact_id, (k.anchor ->> 'artifact_id')::uuid) = document
    union
    select k.id from public.asks k where k.artifact_id = document
    union
    select k.id from public.asks k where k.issue_key = spec_of
    union
    select m.id from public.messages m where m.issue_key = spec_of
  ));
end $$;

-- A comment written past what its own mark covers: the replies to it and the comments quoting a
-- block of it, whose chains read it. Its own mark is comments_watermark's.
create function public.comments_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.reply_to is not distinct from new.reply_to
      and old.ask_id is not distinct from new.ask_id and old.artifact_id is not distinct from new.artifact_id
      and old.issue_key is not distinct from new.issue_key
      and (old.anchor ->> 'artifact_id') is not distinct from (new.anchor ->> 'artifact_id') then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create function public.asks_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.block_artifact_id is not distinct from new.block_artifact_id
      and old.artifact_id is not distinct from new.artifact_id and old.issue_key is not distinct from new.issue_key
      and (old.anchor ->> 'artifact_id') is not distinct from (new.anchor ->> 'artifact_id') then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create function public.messages_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.issue_key is not distinct from new.issue_key then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create function public.artifacts_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.ref_key is not distinct from new.ref_key
      and old.issue_key is not distinct from new.issue_key and old.is_primary is not distinct from new.is_primary then
    return null;
  end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark_document(old.id, case when old.is_primary then old.issue_key end);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark_document(new.id, case when new.is_primary then new.issue_key end);
  end if;
  return null;
end $$;

-- A node whose visibility or author moved, or that came or went reserved: a comment's moves that
-- comment and what reads it, an ask's and a message's what quotes or replies to it, and a
-- document's, keyed by its address, what reads that document. The triggers' conditions keep every
-- other write of the store, which is most of them, off the deferred queue.
create function public.graph_nodes_scope_marks() returns trigger language plpgsql as $$
declare
  node record;
  item uuid;
  document record;
begin
  for node in select v.kind, v.id from (values (old.kind, old.id), (new.kind, new.id)) as v(kind, id) where v.kind is not null loop
    if node.kind = 'artifact' then
      for document in select a.id, a.issue_key, a.is_primary from public.artifacts a where a.ref_key = node.id loop
        perform public.comment_list_mark_document(document.id, case when document.is_primary then document.issue_key end);
      end loop;
      continue;
    end if;
    item := case when pg_catalog.pg_input_is_valid(node.id, 'uuid') then node.id::uuid end;
    if node.kind = 'comment' then
      perform public.comment_list_mark_scope(array[item]);
    else
      perform public.comment_list_mark_below(array[item]);
    end if;
  end loop;
  return null;
end $$;

create constraint trigger comments_scope_marks after insert or update or delete on comments
  deferrable initially deferred for each row execute function public.comments_scope_marks();
create constraint trigger asks_scope_marks after insert or update or delete on asks
  deferrable initially deferred for each row execute function public.asks_scope_marks();
create constraint trigger messages_scope_marks after insert or update or delete on messages
  deferrable initially deferred for each row execute function public.messages_scope_marks();
create constraint trigger artifacts_scope_marks after insert or update or delete on artifacts
  deferrable initially deferred for each row execute function public.artifacts_scope_marks();
create constraint trigger graph_nodes_scope_marks_insert after insert on graph_nodes
  deferrable initially deferred for each row
  when (new.kind in ('artifact', 'ask', 'comment', 'message') and new.visibility <> 'project')
  execute function public.graph_nodes_scope_marks();
create constraint trigger graph_nodes_scope_marks_delete after delete on graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('artifact', 'ask', 'comment', 'message') and old.visibility <> 'project')
  execute function public.graph_nodes_scope_marks();
create constraint trigger graph_nodes_scope_marks_update after update on graph_nodes
  deferrable initially deferred for each row
  when ((old.kind in ('artifact', 'ask', 'comment', 'message') or new.kind in ('artifact', 'ask', 'comment', 'message'))
    and (old.visibility is distinct from new.visibility or old.made_by is distinct from new.made_by
      or old.kind is distinct from new.kind or old.id is distinct from new.id))
  execute function public.graph_nodes_scope_marks();

alter table comments enable always trigger comments_scope_marks;
alter table asks enable always trigger asks_scope_marks;
alter table messages enable always trigger messages_scope_marks;
alter table artifacts enable always trigger artifacts_scope_marks;
alter table graph_nodes enable always trigger graph_nodes_scope_marks_insert;
alter table graph_nodes enable always trigger graph_nodes_scope_marks_delete;
alter table graph_nodes enable always trigger graph_nodes_scope_marks_update;
