-- 20270102110000_verification_owe_read_inputs.up.sql: the trigger functions that mark an issue owed
-- to the verification writer where an input that its decision reads changes, for the inputs that
-- the triggers of 20270102060001 to 20270102060015 do not watch.
--
-- Each trigger function runs as its owner, so a caller whose reads a policy limits still marks
-- every issue that its write moves, and none is open to PUBLIC. The triggers that call them come
-- in the migrations after this one, one migration for each input table, since each takes that
-- table's SHARE ROW EXCLUSIVE lock.
--
-- Locks. This file makes functions alone and locks no table. The functions read the input tables
-- when they run, not here.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The down file drops the functions, after the trigger migrations' down files.

-- A check result marks the issue whose check it records (check_issue_key), before and after: the
-- writer reads the results of the checks of that issue's Verification document.
create function verification_owe_on_check_results() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.check_issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.check_issue_key is distinct from old.check_issue_key then
    perform verification_owe(new.check_issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_results() from public;

-- A retraction marks the issue whose check the retracted result records.
create function verification_owe_on_check_result_retractions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(r.check_issue_key) from check_results r where r.id = old.result_id;
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.result_id is distinct from old.result_id then
    perform verification_owe(r.check_issue_key) from check_results r where r.id = new.result_id;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_result_retractions() from public;

-- A supersession marks the issue whose check the later result records (the earlier result records
-- the same check).
create function verification_owe_on_check_result_supersessions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(r.check_issue_key) from check_results r where r.id = old.later_result_id;
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.later_result_id is distinct from old.later_result_id then
    perform verification_owe(r.check_issue_key) from check_results r where r.id = new.later_result_id;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_result_supersessions() from public;

-- A document that plays, or played, an issue's Verification role (the role itself, or a document
-- with no role at the slug verification-md: inboxsql.DocumentRolePredicate) marks that issue,
-- before and after: the writer reads that document's checks.
create function verification_owe_on_artifacts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' and old.issue_key is not null
     and (old.role = 'verification' or old.role is null and old.slug = 'verification-md') then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op <> 'DELETE' and new.issue_key is not null
     and (new.role = 'verification' or new.role is null and new.slug = 'verification-md') then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_artifacts() from public;

-- verification_owe_documents marks the issue of each document in p_documents that plays, or played,
-- an issue's Verification role (inboxsql.DocumentRolePredicate), in issue key order.
create function verification_owe_documents(p_documents uuid[]) returns void language sql as $$
  select verification_owe(a.issue_key) from artifacts a
  where a.id = any(p_documents) and a.issue_key is not null
    and (a.role = 'verification' or a.role is null and a.slug = 'verification-md')
  order by a.issue_key
$$;

-- A row of a document (artifact_id) marks the issue whose Verification document it is, before and
-- after: a version, a check block, a review, or a retirement, which ends the role of a document
-- that holds it by its slug alone.
create function verification_owe_on_verification_document() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  documents uuid[] := '{}';
begin
  if tg_op <> 'INSERT' then
    documents := documents || old.artifact_id;
  end if;
  if tg_op <> 'DELETE' then
    documents := documents || new.artifact_id;
  end if;
  perform verification_owe_documents(documents);
  return null;
end
$$;
revoke all on function verification_owe_on_verification_document() from public;

-- verification_owe_linked_pull_requests marks, for each pull request that one of p_issues links
-- (/pull/<n>), the issue that owns it and the issue of each open pull request at its head: a change
-- of a linking issue's repository moves which linked issues hold the pull request
-- (check_states_link_holders), and so which one owns it (verification_pr_issue).
create function verification_owe_linked_pull_requests(p_issues text[]) returns void language plpgsql as $$
declare
  linked record;
begin
  for linked in
    select distinct lower(parts[1] || '/' || parts[2]) as repo, parts[3]::integer as number
    from (select regexp_match(l.url,
            '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as parts
          from issue_external_links l where l.issue_key = any(p_issues)) named
    where parts is not null
    order by 1, 2
  loop
    perform verification_owe(verification_pr_issue(linked.repo, linked.number));
    perform verification_owe_pull_request(linked.repo, linked.number);
  end loop;
end $$;

-- An issue's repository, parent or project marks the issue and each issue below it that takes its
-- repository from it (refs.IssueRepoTerms): the writer reads the issue's repository, and the
-- parent decides whether the Verification document needs an approval. The repository of those
-- issues also decides which of them hold the pull requests they link (check_states_link_holders),
-- so it marks the owner of each such pull request after the write too
-- (verification_owe_linked_pull_requests): the issue that takes it over may be anywhere.
create function verification_owe_on_issues() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  below text[];
begin
  below := array(
    with recursive tree as (
      select new.key as key, p.project_key, 0 as depth
      from (select old.project_key union select new.project_key) p (project_key)
      union all
      select c.key, t.project_key, t.depth + 1
      from tree t join issues c on c.parent_key = t.key and c.project_key = t.project_key
      where c.repo is null and t.depth < 32
    )
    select distinct tree.key from tree order by 1);
  perform verification_owe(marked.key) from unnest(below) marked (key) order by marked.key;
  perform verification_owe_linked_pull_requests(below);
  return null;
end
$$;
revoke all on function verification_owe_on_issues() from public;

-- A project's default repository, gated steps or visibility marks each of its issues that owns an
-- open pull request or links a pull request: the writer reads the repository an issue takes from
-- its project, whether the Verification document needs an approval, and leaves out of the check
-- text what a private project holds. The default repository also decides which of the project's
-- issues hold the pull requests they link, so it marks the owner of each such pull request after
-- the write too (verification_owe_linked_pull_requests). It reads the project's issues through
-- their keys, not every open pull request.
create function verification_owe_on_projects() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  linking text[];
begin
  linking := array(
    select i.key from issues i
    where i.project_key = new.key and exists (
      select from issue_external_links l
      where l.issue_key = i.key
        and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$')
    order by 1);
  perform verification_owe(marked.issue_key)
  from (
    select h.issue_key from issues i join pull_request_heads h on h.issue_key = i.key
    where i.project_key = new.key and h.state = 'open'
    union
    select key from unnest(linking) key
  ) marked
  order by marked.issue_key;
  perform verification_owe_linked_pull_requests(linking);
  return null;
end
$$;
revoke all on function verification_owe_on_projects() from public;

-- An issue's check-state serials or check-scope mark marks the issue, before and after, where the
-- issue holds a set of check states: a decision reads them through its sets alone
-- (workflowstore.TaskWorkflow.readChecks), and a set that comes or goes marks the issue itself.
create function verification_owe_on_check_state_marks() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' and exists (select from check_state_sets s where s.issue_key = old.issue_key) then
    perform verification_owe(old.issue_key);
  end if;
  if (tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key)
     and exists (select from check_state_sets s where s.issue_key = new.issue_key) then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_state_marks() from public;

-- A row that names its issue in issue_key marks that issue, before and after: a task's attempts
-- and failure rounds, and an issue's blocker links.
create function verification_owe_on_issue_row() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_issue_row() from public;

-- A merge inclusion marks the issue of the report that it judges (accepted_report).
create function verification_owe_on_workflow_merge_inclusions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(r.issue_key) from workflow_run_reports r where r.id = old.accepted_report;
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.accepted_report is distinct from old.accepted_report then
    perform verification_owe(r.issue_key) from workflow_run_reports r where r.id = new.accepted_report;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_merge_inclusions() from public;

-- A handoff's body or version marks the issue of each report that names it: a decision reads them
-- through the report (workflowstore.TaskWorkflow.readEvidence).
create function verification_owe_on_handoffs() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe(named.issue_key)
  from (select distinct r.issue_key from workflow_run_reports r where r.handoff_id = new.id) named
  order by named.issue_key;
  return null;
end
$$;
revoke all on function verification_owe_on_handoffs() from public;

-- verification_owe_ci_attested marks each issue whose check holds a CI result that one of the
-- recording issues recorded: whether such a result counts reads the recording issue's steps, plan
-- and role holders (core.annotateCIAttesters), as check_states_owe_ci_attesters does.
create function verification_owe_ci_attested(p_recorders text[]) returns void language sql as $$
  select verification_owe(attested.check_issue_key)
  from (select distinct r.check_issue_key from check_results r
        where r.issue_key = any(p_recorders) and r.ci_absent) attested
  order by attested.check_issue_key
$$;

-- A change of an issue's role holders marks the issues whose CI results it records.
create function verification_owe_on_issue_role_session_holders() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  recorders text[];
begin
  if tg_op = 'INSERT' then
    recorders := array(select distinct issue_key from next_holders);
  elsif tg_op = 'DELETE' then
    recorders := array(select distinct issue_key from previous_holders);
  else
    recorders := array(
      select distinct issue_key
      from next_holders n full join previous_holders p using (issue_key, session)
      where (n.role, n.claim, n.works_step, n.recorded_at, n.daemon_proven)
        is distinct from (p.role, p.claim, p.works_step, p.recorded_at, p.daemon_proven));
  end if;
  if cardinality(recorders) > 0 then
    perform verification_owe_ci_attested(recorders);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_issue_role_session_holders() from public;

-- A step or plan node marks the issues whose CI results its issue records.
create function verification_owe_on_ci_attester_nodes() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  recorders text[] := '{}';
begin
  if tg_op <> 'INSERT' then
    recorders := recorders || (old.attributes ->> 'issue');
  end if;
  if tg_op <> 'DELETE' then
    recorders := recorders || (new.attributes ->> 'issue');
  end if;
  perform verification_owe_ci_attested(recorders);
  return null;
end
$$;
revoke all on function verification_owe_on_ci_attester_nodes() from public;
