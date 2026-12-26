-- 20261226162002_comment_scope_access_marks.up.sql
--
-- A kept comment row can depend on another source's project or conversation owner without
-- a write of that comment. Older writers and replica-role writes must leave durable marks;
-- document selection and access remain the reader's decisions. Viewer and grant changes
-- still require cache evidence independent of these persisted ownership fields.
--
-- Trigger installation and ENABLE ALWAYS take SHARE ROW EXCLUSIVE on artifacts, graph_nodes
-- and issues until commit. The runner first locks its DDL targets in name order. A 500 ms
-- lock timeout lets this transaction roll back before a writer taking those tables in another
-- order closes a deadlock. Deferred marking takes watermark and mark locks after source writes,
-- through the existing owner/comment-ordered traversal; it adds no earlier watermark lock.
--
-- An image rollback retains the extra triggers and safe extra marks: no column, existing
-- function or trigger changes. Do not disable these triggers while a reader relies on their
-- ownership evidence. No schema rollback is needed for an earlier image to read and write.
set local lock_timeout = '500ms';

create function public.artifacts_scope_access_marks() returns trigger language plpgsql as $$
begin
  perform public.comment_list_mark_document(new.id, case when new.is_primary then new.issue_key end);
  return null;
end $$;

create function public.issues_scope_access_marks() returns trigger language plpgsql as $$
declare
  owners text[] := array[old.key, new.key];
begin
  perform public.comment_list_mark_scope(array(
    select c.id from public.comments c where c.issue_key = any(owners)
  ));
  perform public.comment_list_mark_below(array(
    select k.id from public.asks k where k.issue_key = any(owners)
    union
    select m.id from public.messages m where m.issue_key = any(owners)
  ));
  return null;
end $$;

create constraint trigger artifacts_scope_access_marks after update on public.artifacts
  deferrable initially deferred for each row
  when (old.id = new.id and old.ref_key is not distinct from new.ref_key
    and old.issue_key is not distinct from new.issue_key and old.is_primary is not distinct from new.is_primary
    and (old.project_key is distinct from new.project_key or old.session_id is distinct from new.session_id))
  execute function public.artifacts_scope_access_marks();

create constraint trigger graph_nodes_scope_access_marks_insert after insert on public.graph_nodes
  deferrable initially deferred for each row
  when (new.kind in ('artifact', 'ask', 'comment', 'message') and new.visibility = 'project')
  execute function public.graph_nodes_scope_marks();
create constraint trigger graph_nodes_scope_access_marks_delete after delete on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('artifact', 'ask', 'comment', 'message') and old.visibility = 'project')
  execute function public.graph_nodes_scope_marks();
create constraint trigger graph_nodes_scope_access_marks_update after update on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind = new.kind and old.id = new.id and new.kind in ('artifact', 'ask', 'comment', 'message')
    and old.visibility is not distinct from new.visibility and old.made_by is not distinct from new.made_by
    and (old.project_key is distinct from new.project_key or old.parties is distinct from new.parties))
  execute function public.graph_nodes_scope_marks();

create constraint trigger issues_scope_access_marks_insert after insert on public.issues
  deferrable initially deferred for each row execute function public.issues_scope_access_marks();
create constraint trigger issues_scope_access_marks_delete after delete on public.issues
  deferrable initially deferred for each row execute function public.issues_scope_access_marks();
create constraint trigger issues_scope_access_marks_update after update on public.issues
  deferrable initially deferred for each row
  when (old.key is distinct from new.key or old.project_key is distinct from new.project_key)
  execute function public.issues_scope_access_marks();

alter table public.artifacts enable always trigger artifacts_scope_access_marks;
alter table public.graph_nodes enable always trigger graph_nodes_scope_access_marks_insert;
alter table public.graph_nodes enable always trigger graph_nodes_scope_access_marks_delete;
alter table public.graph_nodes enable always trigger graph_nodes_scope_access_marks_update;
alter table public.issues enable always trigger issues_scope_access_marks_insert;
alter table public.issues enable always trigger issues_scope_access_marks_delete;
alter table public.issues enable always trigger issues_scope_access_marks_update;
