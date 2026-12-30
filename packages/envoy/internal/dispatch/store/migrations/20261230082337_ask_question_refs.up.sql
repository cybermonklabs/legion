-- A reference supplied separately from the question is editable independently of its text.
-- A row takes the project of its ask into project_key, as the other rows about an ask do: its stamp sets it, and
-- asks_row_security_propagate passes an ask's project on to it. From the lock on, RowSecurityAskQuestionRefsSQL renders
-- this file (TestContentRowSecurityMigrationMatchesRegistry).
create table public.ask_question_refs (
  ask_id uuid primary key references public.asks(id) on delete cascade,
  target text not null,
  footer_at bigint,
  project_key text
);

grant select (ask_id, target, footer_at, project_key) on public.ask_question_refs to dispatch_reader;

