-- Definitions remain their requesting person's, within the visible ask or document (class O).
-- The separately writer-authorized reply and keyed replay use owner sections, not this read policy.
-- Catalog-only; one counted ACCESS EXCLUSIVE lock on definitions, no existing row is read or rewritten.
-- The owner and previous release bypass this unforced policy; rollback is an image rollback.
alter table public.definitions enable row level security;
create policy viewer on public.definitions for all to public
  using ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or (person = (select dispatch_viewer_person()) and
      case when ask_id is not null then dispatch_ask_visible(ask_id)
        else dispatch_artifact_visible(artifact_id) end))
  with check ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or (person = (select dispatch_viewer_person()) and
      case when ask_id is not null then dispatch_ask_visible(ask_id)
        else dispatch_artifact_visible(artifact_id) end));
