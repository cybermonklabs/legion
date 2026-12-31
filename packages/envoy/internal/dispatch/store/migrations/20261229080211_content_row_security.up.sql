-- replaces: 20261229080211_content_row_security.up.sql sha256:ee377c2f08641bb80aab030528f1162d2f22ed5c0f46965ce9806572d6e144e5
-- This file makes no trigger that writes the keys of rows. Its first text did, and a database that ran that text loses them
-- with 20261231014500_key_triggers_out.
set local lock_timeout = '500ms';
lock table "public"."agent_sessions"
  in share row exclusive mode nowait;
create or replace function public.comment_watermarks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment list''s watermark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1
            or current_setting('dispatch.key_fill', true) = 'comment_watermarks') then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id then
        raise exception 'a comment list''s watermark only rises, and keeps its list';
    end if;
    return new;
end
$$;
revoke all on function public.comment_watermarks_guard() from public;

create or replace function public.comment_list_marks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment''s mark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and new.comment_id = old.comment_id and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1
            or current_setting('dispatch.key_fill', true) = 'comment_list_marks') then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id
        or new.comment_id <> old.comment_id then
        raise exception 'a comment''s mark only rises, and keeps its list and its comment';
    end if;
    return new;
end
$$;
revoke all on function public.comment_list_marks_guard() from public;
create or replace function public.comments_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and not ((to_jsonb(old) - array['project_key']::text[]) is distinct from (to_jsonb(new) - array['project_key']::text[])) then return null; end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end
$$;
revoke all on function public.comments_watermark() from public;
alter function public.comment_list_mark_below(uuid[]) security definer;
alter function public.comment_list_mark_below(uuid[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_list_mark_below(uuid[]) from public, dispatch_row_limited, dispatch_app;
alter function public.comment_list_mark_document(uuid,text) security definer;
alter function public.comment_list_mark_document(uuid,text) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_list_mark_document(uuid,text) from public, dispatch_row_limited, dispatch_app;
alter function public.comments_scope_marks() security definer;
alter function public.comments_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comments_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.asks_scope_marks() security definer;
alter function public.asks_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.asks_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.messages_scope_marks() security definer;
alter function public.messages_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.messages_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.artifacts_scope_marks() security definer;
alter function public.artifacts_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.artifacts_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.graph_nodes_scope_marks() security definer;
alter function public.graph_nodes_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.graph_nodes_scope_marks() from public, dispatch_row_limited, dispatch_app;
create or replace function public.comment_side_table_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op = 'UPDATE' and ((tg_table_name = 'comment_mentions' and not ((to_jsonb(old) - array['project_key']::text[]) is distinct from (to_jsonb(new) - array['project_key']::text[]))) or (tg_table_name = 'comment_deliveries' and not ((to_jsonb(old) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties']::text[]) is distinct from (to_jsonb(new) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties']::text[])))) then return null; end if;
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select c.issue_key, c.artifact_id from public.comments c where c.id = written_comment loop
      perform public.comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end
$$;
revoke all on function public.comment_side_table_watermark() from public;
create or replace trigger agent_sessions_first_use before insert on public.agent_sessions for each row execute function public.agent_sessions_first_use();
