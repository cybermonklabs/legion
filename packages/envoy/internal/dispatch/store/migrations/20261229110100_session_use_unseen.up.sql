-- The private projects that the writer of a message to a session did not see at the write. A message without a line here
-- takes each project that its receiver used.
set local lock_timeout = '500ms';

create table public.session_use_unseen (
  message_id uuid unique references public.messages(id) on delete cascade deferrable initially deferred,
  definition_id uuid unique references public.definitions(id) on delete cascade deferrable initially deferred,
  session_id text collate "C" not null,
  project_keys text[] not null check (cardinality(project_keys) > 0),
  check (num_nonnulls(message_id, definition_id) = 1)
);

alter table public.session_use_unseen enable row level security;
revoke all on public.session_use_unseen from public, dispatch_app;
create policy dispatch_row_security on public.session_use_unseen to dispatch_app using(false) with check(false);
create policy dispatch_other_roles on public.session_use_unseen using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
