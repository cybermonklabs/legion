-- Recorded words follow their source text's project (class P); no-project text is open-viewer only.
-- Catalog-only; one counted ACCESS EXCLUSIVE lock on word_questions, no existing row is read or rewritten.
-- The owner and previous release bypass this unforced policy; rollback is an image rollback.
alter table public.word_questions enable row level security;
create policy viewer on public.word_questions for all to public
  using ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or case when project is null then (select dispatch_viewer_open()) else dispatch_sees_project(project) end)
  with check ((select not dispatch_request_role())
    or (select dispatch_viewer_open() and not dispatch_viewer_private())
    or case when project is null then (select dispatch_viewer_open()) else dispatch_sees_project(project) end);
