-- The latest rewrite follows the visible ask it names (class K).
-- Catalog-only; one counted ACCESS EXCLUSIVE lock on ask_rewrites, no row read or rewritten.
-- The owner and the previous release bypass this unforced policy; rollback is an image rollback.
alter table public.ask_rewrites enable row level security;
create policy viewer on public.ask_rewrites for all to public
  using ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or dispatch_ask_visible(ask_rewrites.ask_id))
  with check ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or dispatch_ask_visible(ask_rewrites.ask_id));
