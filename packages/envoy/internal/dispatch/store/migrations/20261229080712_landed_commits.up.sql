-- A row that knows only a commit counts as unread while Dispatch knows neither a pull request of the commit nor that it is on
-- the default branch. Each way by which a commit gets there leaves a mark, and a worker then stamps the rows of the commit.
set local lock_timeout = '500ms';
alter table public.branch_commits add column on_default_branch boolean not null default false;
create table public.landed_commits (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null
);
create index landed_commits_commit on public.landed_commits (repo, commit_sha);
alter table only public.landed_commits enable row level security;
create policy dispatch_row_security on public.landed_commits to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.landed_commits using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.landed_commits from public, dispatch_app, dispatch_row_limited;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (on_default_branch) on public.branch_commits to dispatch_reader;
    grant select (id, repo, commit_sha) on public.landed_commits to dispatch_reader;
  end if;
end
$$;

create function public.landed_commits_notify() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if exists (select from landed) then
        perform pg_notify('dispatch_item_claim_marks', '');
    end if;
    return null;
end $$;
create trigger landed_commits_notify after insert on public.landed_commits
    referencing new table as landed for each statement execute function public.landed_commits_notify();

create function public.branch_commits_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if (tg_op = 'INSERT' or not old.on_branch or new.on_default_branch and not old.on_default_branch)
            and (new.on_default_branch or exists (select from public.merge_window_repositories known
            where known.repo = new.repo and known.default_branch = new.branch)) then
        insert into public.landed_commits (repo, commit_sha) values (new.repo, new.sha);
    end if;
    return null;
end $$;
create trigger branch_commits_landed after insert or update of on_branch, on_default_branch on public.branch_commits
    for each row when (new.on_branch) execute function public.branch_commits_landed();

create function public.ci_workflow_runs_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- The first run of the branch at a commit has left the mark for all.
    if not exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(new.repo) and run_row.head_sha = new.head_sha
            and run_row.on_default_branch and not starts_with(run_row.event, 'pull_request') and (run_row.run_id, run_row.run_attempt) <> (new.run_id, new.run_attempt)) then
        insert into public.landed_commits (repo, commit_sha) values (lower(new.repo), new.head_sha);
    end if;
    return null;
end $$;
create trigger ci_workflow_runs_landed after insert or update of on_default_branch, head_sha, event on public.ci_workflow_runs
    for each row when (new.on_default_branch and not starts_with(new.event, 'pull_request')) execute function public.ci_workflow_runs_landed();

create function public.merge_window_repositories_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'INSERT' or new.default_branch is distinct from old.default_branch then
        insert into public.landed_commits (repo, commit_sha)
        select held.repo, held.sha from public.branch_commits held
        where held.repo = new.repo and held.branch = new.default_branch and held.on_branch;
    end if;
    return null;
end $$;
create trigger merge_window_repositories_landed after insert or update of default_branch on public.merge_window_repositories
    for each row execute function public.merge_window_repositories_landed();

create function public.settle_landed_commit(p_repo text, p_commit text) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set lock_timeout = '200ms' as $$
declare
    v_landed public.landed_commits%rowtype;
    v_ids bigint[];
begin
    select array_agg(m.id) into v_ids from public.landed_commits m where m.repo = p_repo and m.commit_sha = p_commit;
    if not pg_try_advisory_xact_lock(1397052244, hashtext('pull_request_item_heads ' || nullif(p_commit, ''))) then
        return false;
    end if;
    v_landed.repo := p_repo;
    v_landed.commit_sha := p_commit;
    -- The rollback gives back the rows that are locked already.
    begin
        perform 1 from public.delivery_runs t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.repo, t.run_id for update of t;
        update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.ci_workflow_runs t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.run_id, t.run_attempt for update of t;
        update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.ci_check_runs t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.check_run_id for update of t;
        update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.ci_check_suites t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.check_suite_id for update of t;
        update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.ci_commit_statuses t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.repo, t.head_sha, t.context for update of t;
        update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.ci_workflow_jobs t, (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.job_id for update of t;
        update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.head_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.branch_commits t, (select (v_landed).*) p where (t.sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.repo, t.branch, t.sha for update of t;
        update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        perform 1 from public.deploys t, (select (v_landed).*) p where (t.commit_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread order by t.id for update of t;
        update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.commit_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.commit_sha = p.commit_sha or t.merge_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (v_landed).*) p where (t.group_sha = p.commit_sha) and lower(t.repo) = p.repo and t.words_unread;
        delete from public.landed_commits m where m.id = any(v_ids);
    exception when lock_not_available then
        return false;
    end;
    return true;
end $$;

revoke all on function
    public.landed_commits_notify(),
    public.branch_commits_landed(),
    public.ci_workflow_runs_landed(),
    public.merge_window_repositories_landed(),
    public.settle_landed_commit(text, text)
from public, dispatch_app, dispatch_row_limited;
