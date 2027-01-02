-- 20270101035456_near_copy_checks_of_asks.up.sql
--
-- near_copy_checks also holds the comparison of a new question with the questions that a person already answered. kind says
-- of which check a row is: issue, or ask. One query over outcome counts both.
--
-- A row of an ask uses these columns as a row of an issue does: project_key, actor_kind and actor_id, outcome, reason,
-- force and build_commit. issue_key is the issue that the question is for, and null for a question on a document. outcome
-- is refused, forced, passed or not_made. title and spec_sha256 are empty and both scores 0, because the release before
-- reads them into values that take no null. All else is in detail:
--   artifact    the document that the question is for
--   asked_of    the person that the question names
--   ask         the question that was created after the comparison
--   question    the new question of a refusal, with its credentials masked, since no ask holds it
--   compared    the ids of the questions that were compared, nearest first
--   named       the ids of those that settle the new one and that a refusal shows
--   by_agent    true where only answers that an agent gave settle it, so that the outcome is passed
--   refusal     the refusal that a forced question went past, and refusal_unknown where it names none of its writer's
--   model and prompt, which judged, and how long it waited: embed_ms, search_ms and model_ms
-- detail holds ids and no text of a compared question, since that can stand in another project.
--
-- The release before writes and reads on: its inserts name their columns and get kind issue and an empty detail. Its list
-- shows the rows of asks too, without what detail holds. So a rollback is an image rollback.
--
-- Locks. ACCESS EXCLUSIVE on near_copy_checks until commit. The checks are not valid, so no row is read, and each was true
-- of every row before in a narrower form.
set local lock_timeout = '500ms';

alter table public.near_copy_checks
  add column kind text not null default 'issue',
  add column detail jsonb not null default '{}',
  -- squawk-ignore ban-drop-constraint
  drop constraint near_copy_checks_check1,
  -- squawk-ignore ban-drop-constraint
  drop constraint near_copy_checks_check2,
  -- squawk-ignore ban-drop-constraint
  drop constraint near_copy_checks_reason_check,
  add constraint near_copy_checks_kind check (kind in ('issue', 'ask')) not valid,
  add constraint near_copy_checks_issue check (kind <> 'issue'
    or ((outcome = 'refused') = (spec is not null) and (outcome = 'refused') = (issue_key is null) and detail = '{}')) not valid,
  add constraint near_copy_checks_ask check (kind <> 'ask'
    or (spec is null and outcome <> 'nudged' and (outcome = 'refused') = (detail ? 'question')
      and (issue_key is null) = (detail ? 'artifact'))) not valid,
  add constraint near_copy_checks_reason_check check (reason = 'unrecorded' or case kind
    when 'ask' then reason in ('time', 'unread', 'search', 'model', 'private', 'off')
    else reason in ('bound', 'failed') end) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, detail) on public.near_copy_checks to dispatch_reader;
  end if;
end
$$;
