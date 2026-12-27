-- 20261227033408_comment_list_mark_own_issue_spec.up.sql
--
-- A reply whose reply_to comment or ask a reader may not read only through project or
-- conversation access resolves, for that reader, from its own remaining inputs and last from its
-- own issue's spec (refs.ScopeColumn). So a write of an issue's spec, or of its visibility, marks
-- each comment of that issue whose reply_to names no comment of the same issue, and every reply
-- down from it (comment_list_mark_scope), beside the thread roots it marked before. It marks more
-- than a reader needs where every reader may read the intermediary, which costs a row built again
-- and never a row left stale.
--
-- Only the body of comment_list_mark_document changes: no table, column or trigger. The comment
-- lists' storage identity names the function (api's commentListStorageSQL), so a list kept
-- before the change is built again. An image rollback keeps this body and its extra marks, which
-- an earlier build reads as any other mark; no schema rollback is needed.
set local lock_timeout = '500ms';

create or replace function public.comment_list_mark_document(document uuid, spec_of text) returns void
language plpgsql as $$
begin
  perform public.comment_list_mark_scope(array(
    select c.id from public.comments c where (c.anchor ->> 'artifact_id')::uuid = document
    union
    select c.id from public.comments c where c.artifact_id = document
    union
    select c.id from public.comments c where c.issue_key = spec_of
      and not exists (select 1 from public.comments parent where parent.id = c.reply_to and parent.issue_key = spec_of)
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
