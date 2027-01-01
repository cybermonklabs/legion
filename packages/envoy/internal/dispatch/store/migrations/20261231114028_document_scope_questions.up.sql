-- The questions that the comments, asks and messages of a document's scope were last indexed against.
--
-- Each new version of a document makes the block index owe its scope a look (refs_grammar_owed, kind
-- scope): a comment that names a question of the document by `#id` can point elsewhere now. Most
-- versions leave the questions as they were. With this row the worker finds that out and reads no
-- comment (docs.Service.settleScope, refs.ReadScopeChange).
--
--   version    the document's latest version when the worker read its questions. The worker compares
--              each version after it too: a question can leave and come back between two looks, and a
--              comment written between them points nowhere.
--   questions  the ask that each question's name led to, {"<block id>": "<ask id>"}. The value is empty
--              while a question has no ask: its ask can come and its name leave before the next look.
--
-- A document without a row is indexed whole once, which writes the row. The release before neither reads
-- nor writes the table, so a scope that it settles leaves the row behind, and the next comparison covers
-- the versions since. Only the worker writes here, as the server's own login.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on artifacts until this transaction commits: it waits for
-- the writers in flight and for no read, and no longer than the lock_timeout. No row of artifacts is read
-- or rewritten. A removed document takes its row with it, also where the release before removes it.
set local lock_timeout = '500ms';

create table public.document_scope_questions (
  artifact_id uuid primary key references public.artifacts (id) on delete cascade,
  -- squawk-ignore prefer-bigint-over-int
  version integer not null, -- artifact_versions.number is an integer.
  questions jsonb not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, version, questions) on public.document_scope_questions to dispatch_reader;
  end if;
end
$$;

revoke all on public.document_scope_questions from public, dispatch_app;
alter table public.document_scope_questions enable row level security;
create policy dispatch_row_security on public.document_scope_questions to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.document_scope_questions using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
