-- One row for each comparison of a new question with the questions that a person already answered,
-- and one for each question that was created past a refusal. dispatch ask starts a comparison, and
-- refuses the question where it finds that a person's own answer already settles it.
--
-- id is made by the command that starts the comparison, and only session reads the row. asked_of is
-- the person that the new question names. outcome is null while the comparison runs, and a reader
-- counts a row that has run for longer than its time as not made, so nothing repairs a row that a
-- stopped server left. The outcomes:
--   refused     a named answer is the person's own. question holds the new question with its
--               credentials masked, since no ask holds it.
--   no_match    no earlier question settles the new one
--   agent_only  one does, and an agent gave its answer
--   not_made    the question was not compared, or its result came too late. reason says why.
--   forced      the question was created with --force. refusal_id is the refusal that the command
--               named, and refusal_unknown is true where it named none of this session.
-- earlier holds the asks that were compared, nearest first, and named those that settle the new
-- question. ask_id is the ask that was created after the comparison.
--
-- issue_key, artifact_id, ask_id and refusal_id have no foreign key: the row outlives what it names.
-- The foreign key on project_key takes SHARE ROW EXCLUSIVE on projects, so a write of a project waits
-- for this short transaction, under the runner's lock_timeout.
create table public.ask_comparisons (
  id uuid primary key,
  created_at timestamptz not null,
  project_key text references public.projects(key) on delete cascade,
  issue_key text,
  artifact_id uuid,
  session text not null,
  asked_of text,
  outcome text,
  reason text,
  earlier uuid[] not null default '{}',
  named uuid[] not null default '{}',
  model text,
  prompt_version text,
  search_ms bigint,
  model_ms bigint,
  finished_at timestamptz,
  build_commit text,
  ask_id uuid,
  refusal_id uuid,
  refusal_unknown boolean not null default false,
  question text,
  constraint ask_comparisons_one_place check ((issue_key is null) <> (artifact_id is null)),
  constraint ask_comparisons_outcome check (outcome in ('refused', 'no_match', 'agent_only', 'not_made', 'forced')),
  constraint ask_comparisons_reason check (reason in ('time', 'unread', 'search', 'model', 'start', 'private', 'off')),
  constraint ask_comparisons_reason_of_not_made check ((outcome is not distinct from 'not_made') = (reason is not null)),
  constraint ask_comparisons_question_of_refused check ((outcome is not distinct from 'refused') = (question is not null)),
  constraint ask_comparisons_finished check ((outcome is null) = (finished_at is null)),
  constraint ask_comparisons_refusal_of_forced check (
    outcome is not distinct from 'forced' or (refusal_id is null and not refusal_unknown)),
  constraint ask_comparisons_one_refusal check (refusal_id is null or not refusal_unknown)
);

create index ask_comparisons_session_created on public.ask_comparisons (session, created_at);
create index ask_comparisons_project_created on public.ask_comparisons (project_key, created_at);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, created_at, project_key, issue_key, artifact_id, session, asked_of, outcome, reason, earlier, named,
        model, prompt_version, search_ms, model_ms, finished_at, build_commit, ask_id, refusal_id, refusal_unknown, question)
      on public.ask_comparisons to dispatch_reader;
  end if;
end
$$;
