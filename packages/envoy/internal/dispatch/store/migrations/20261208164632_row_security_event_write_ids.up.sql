-- A marked-write reservation follows its event (class EC).
-- The primary key still reserves UUIDs globally, including a hidden event's UUID; no key is rewritten.
-- Catalog-only; one counted ACCESS EXCLUSIVE lock on event_write_ids, no existing row is read or rewritten.
-- The owner and previous release bypass this unforced policy; rollback is an image rollback.
alter table public.event_write_ids enable row level security;
create policy viewer on public.event_write_ids for all to public
  using ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or dispatch_event_visible(event_write_ids.event_id))
  with check ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or dispatch_event_visible(event_write_ids.event_id));
