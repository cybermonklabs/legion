-- A request has no right on the tables that only the merge bot, the merge window and the intake of deliveries use, and that
-- their pages read with the tables' owner's rights. What a request still needs of them it gets through functions that run as
-- that owner. Two triggers note a change for the merge window. The others answer for one pull request that the caller's
-- statement has read, or for one repository that an item of the caller's names, and each answers no more than its columns say.
-- So a statement takes the repository and the number from a row that its own role has read.
--
-- No table gets row security here, since that locks each of them against the merge bot, which writes them all the time.
alter function public.merge_window_design_gate_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_event_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.pull_request_head_in_repo(text, integer) security definer set search_path = pg_catalog, public, pg_temp;

-- Whether the observation that h holds is of a branch in the pull request's own repository. False is an observation that it
-- is not, and null that there is none of h's head as it stands.
create function public.pull_request_repository_proof(h public.pull_request_heads) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
    select case
        when exists (
            select from pull_request_heads deleted
            where deleted.verified_head_repository = ''
                and deleted.pull_repository_id > 0 and deleted.pull_request_id > 0
                and deleted.verified_repository_pull_repository_id = deleted.pull_repository_id
                and deleted.verified_repository_pull_request_id = deleted.pull_request_id
                and deleted.verified_repository_head_sha = deleted.head_sha
                and deleted.verified_repository_event_at = deleted.event_at
                and (deleted.number, deleted.pull_repository_id, deleted.pull_request_id, deleted.head_sha, deleted.event_at)
                    = (h.number, h.pull_repository_id, h.pull_request_id, h.head_sha, h.event_at)
        ) then false
        when exists (
            select from pull_request_window_facts negative
            where negative.verified_cross_repository is true and negative.number = h.number
                and negative.verified_pull_repository_id = h.pull_repository_id and h.pull_repository_id > 0
                and negative.verified_pull_request_id = h.pull_request_id and h.pull_request_id > 0
                and negative.verified_repository_head_sha = h.head_sha
                and negative.verified_repository_event_at = h.event_at
        ) then false
        when h.verified_head_repository is not null
            and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
            and h.verified_repository_pull_repository_id > 0 and h.verified_repository_pull_request_id > 0
            and h.verified_repository_pull_repository_id = h.pull_repository_id
            and h.verified_repository_pull_request_id = h.pull_request_id
        then lower(h.verified_head_repository) = lower(h.repo)
        when h.checked_at is not null then coalesce((
            select c.head_in_repo from merge_bot_pull_request_claims c
            where c.repo = h.repo and c.number = h.number
                and c.head_sha = h.head_sha and c.updated_at is not distinct from h.event_at
                and c.verified_pull_repository_id > 0 and c.verified_pull_request_id > 0
                and c.verified_pull_repository_id = h.pull_repository_id and c.verified_pull_request_id = h.pull_request_id
        ), (
            select not w.verified_cross_repository from pull_request_window_facts w
            where lower(w.repo) = lower(h.repo) and w.number = h.number
                and w.head_sha = h.head_sha and w.event_at is not distinct from h.event_at
                and w.verified_repository_head_sha = h.head_sha
                and w.verified_repository_event_at is not distinct from h.event_at
                and w.verified_pull_repository_id = h.pull_repository_id and w.verified_pull_request_id = h.pull_request_id
            order by (w.repo = h.repo) desc, w.repo collate "C" limit 1
        ))
    end
$$;

-- What the merge window recorded last of one pull request. Nothing where it reads none of the repository. github_readiness leaves
-- out the branch that the pull request's stack merges into, the merge commit and its checks, which no request reads. rules_current
-- says whether the recorded answer is for the rules of the branch that a head on a base merges into.
create function public.pull_request_window_state(p_repo text, p_number integer, p_base text default null, p_head text default null)
returns table (
    repo text, head_sha text, draft boolean, first_review_at timestamptz, review_seen boolean,
    github_readiness jsonb, github_readiness_invalidated_at timestamptz, rules_current boolean
)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public, pg_temp as $$
    select f.repo, f.head_sha, f.draft, f.first_review_at, f.review_seen,
        (f.github_readiness #- '{rules,ref}') - 'merge_commit' - 'merge_checks', f.github_readiness_invalidated_at,
        coalesce(f.github_readiness#>>'{rules,ref}' =
            workflow_task_readiness_policy_ref(p_base, p_head, f.stack_head, f.stack_base, f.stack_base_ref), false)
    from pull_request_window_facts f where f.repo = p_repo and f.number = p_number
$$;

create function public.pull_request_reviewed(p_repo text, p_number integer) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
    select exists (select from pull_request_reviews r where r.repo = p_repo and r.number = p_number)
$$;

-- The default branch of one repository that the merge window reads, and its newest commit. Nothing for every other repository.
create function public.merge_window_default_branch(p_repo text)
returns table (repo text, default_branch text, base_sha text, read_at timestamptz, base_moved_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public, pg_temp as $$
    select r.repo, r.default_branch, r.base_sha, r.read_at, r.base_moved_at
    from merge_window_repositories r where r.repo = lower(p_repo)
$$;

-- Whether the merge window puts checks that everybody reads on the pull requests of a repository.
create function public.merge_window_checks_publicly(p_repo text) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
    select exists (select from merge_window_repositories r where lower(r.repo) = lower(p_repo) and r.private is not true)
$$;

revoke all on function
  public.merge_window_design_gate_rows(),
  public.merge_window_event_rows(),
  public.pull_request_head_in_repo(text, integer),
  public.pull_request_repository_proof(public.pull_request_heads),
  public.pull_request_window_state(text, integer, text, text),
  public.pull_request_reviewed(text, integer),
  public.merge_window_default_branch(text),
  public.merge_window_checks_publicly(text)
  from public;
grant execute on function
  public.pull_request_head_in_repo(text, integer),
  public.pull_request_repository_proof(public.pull_request_heads),
  public.pull_request_window_state(text, integer, text, text),
  public.pull_request_reviewed(text, integer),
  public.merge_window_default_branch(text),
  public.merge_window_checks_publicly(text)
  to dispatch_app;

revoke select, insert, update, delete on
  public.merge_bot_build_journal,
  public.merge_bot_first_readiness,
  public.merge_bot_groups,
  public.merge_bot_merges,
  public.merge_bot_outcomes,
  public.merge_bot_pull_request_claims,
  public.merge_bot_queue_reads,
  public.merge_bot_run_causes,
  public.merge_bot_staging_cancels,
  public.merge_bot_staging_left,
  public.merge_bot_staging_pushes,
  public.merge_bot_stagings,
  public.merge_bot_target_report_chunks,
  public.merge_bot_tells,
  public.merge_bot_tree_checks,
  public.merge_window_code_owners,
  public.merge_window_current_file_lists,
  public.merge_window_events,
  public.merge_window_label_writes,
  public.merge_window_merge_groups,
  public.merge_window_repositories,
  public.pull_request_event_window_checks,
  public.pull_request_link_reads,
  public.pull_request_reviews,
  public.pull_request_serving_window_checks,
  public.pull_request_window_check_first_reads,
  public.pull_request_window_checks,
  public.pull_request_window_facts,
  public.pull_request_window_files,
  public.repo_projects
  from dispatch_app;
