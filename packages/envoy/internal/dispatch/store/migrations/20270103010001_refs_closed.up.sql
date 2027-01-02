-- 20270103010001_refs_closed.up.sql: refs takes no new value, and no request reads it.
--
-- Its triggers go with it: nothing counts, queues or copies a link from here any more, since text_links holds it. A change
-- of the access columns still passes. Each other login reads the table as before.
set local lock_timeout = '500ms';

drop trigger backlink_mark_refs_insert on public.refs;
drop trigger backlink_mark_refs_update on public.refs;
drop trigger backlink_mark_refs_delete on public.refs;
drop trigger backlink_mark_refs_truncate on public.refs;
drop trigger refs_excerpts_owed_notify on public.refs;
drop trigger refs_forms_owed_delete on public.refs;
drop trigger text_links_changed on public.refs;
drop trigger text_links_follow on public.refs;

create trigger old_links_closed before insert or update of
    from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version
  on public.refs for each row execute function public.old_links_closed();
alter table public.refs enable always trigger old_links_closed;

alter table only "public"."refs" enable row level security;
create policy dispatch_row_security on "public"."refs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs" from dispatch_app;
