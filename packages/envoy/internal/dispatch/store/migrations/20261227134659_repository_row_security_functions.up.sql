-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.
create function public.dispatch_viewer_hidden_named_repositories() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((select public.dispatch_viewer_projects())::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), named (repository) as (
			select distinct regexp_replace(naming.repository, '\.git$', '') from (
		select naming_project.default_repo from public.projects naming_project
		 where naming_project.default_repo is not null and naming_project.key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_source.repo) from public.architecture_sources naming_source
		 where lower(naming_source.repo) is not null and naming_source.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_spec.repo) from public.spec_sources naming_spec
		 where lower(naming_spec.repo) is not null and naming_spec.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null order by lower(naming_issue.repo) limit 1)
				union all
				select (select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) > walked.repository order by lower(naming_issue.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = walked.repository and naming_issue.project_key = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null order by lower(naming_head.repo) limit 1)
				union all
				select (select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) > walked.repository order by lower(naming_head.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null order by lower(naming_head.read_via) limit 1)
				union all
				select (select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) > walked.repository order by lower(naming_head.read_via) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null order by lower(naming_delivery.repo) limit 1)
				union all
				select (select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) > walked.repository order by lower(naming_delivery.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) = walked.repository and split_part(naming_delivery.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_close.repo) from public.pull_request_closes naming_close
		 where naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number)) and lower(naming_close.repo) is not null and split_part(naming_close.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null order by lower(naming_result.commit_repo) limit 1)
				union all
				select (select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) > walked.repository order by lower(naming_result.commit_repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) = walked.repository and split_part(naming_result.check_issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_stack.repo) from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project)
		 where lower(naming_stack.repo) is not null and naming_endpoint.project = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_left.repo) from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key
		 where naming_left.told_at is null and lower(naming_left.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_staging.repo) from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key'
		 where naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members) and lower(naming_staging.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1)
				union all
				select (select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') > walked.repository order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = walked.repository and split_part(naming_link.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
			) naming (repository)
		)
		select named.repository from named
	) else '{}'::text[] end
$$;
revoke all on function public.dispatch_viewer_hidden_named_repositories() from public, dispatch_row_limited;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_viewer_hidden_named_repositories() from dispatch_reader;
  end if;
end
$$;
grant execute on function public.dispatch_viewer_hidden_named_repositories() to dispatch_app;
create function public.dispatch_viewer_closed_repositories() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((select public.dispatch_viewer_projects())::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), named (repository) as (
			select distinct regexp_replace(naming.repository, '\.git$', '') from (
		select naming_project.default_repo from public.projects naming_project
		 where naming_project.default_repo is not null and naming_project.key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_source.repo) from public.architecture_sources naming_source
		 where lower(naming_source.repo) is not null and naming_source.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_spec.repo) from public.spec_sources naming_spec
		 where lower(naming_spec.repo) is not null and naming_spec.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null order by lower(naming_issue.repo) limit 1)
				union all
				select (select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) > walked.repository order by lower(naming_issue.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = walked.repository and naming_issue.project_key = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null order by lower(naming_head.repo) limit 1)
				union all
				select (select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) > walked.repository order by lower(naming_head.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null order by lower(naming_head.read_via) limit 1)
				union all
				select (select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) > walked.repository order by lower(naming_head.read_via) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null order by lower(naming_delivery.repo) limit 1)
				union all
				select (select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) > walked.repository order by lower(naming_delivery.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) = walked.repository and split_part(naming_delivery.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_close.repo) from public.pull_request_closes naming_close
		 where naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number)) and lower(naming_close.repo) is not null and split_part(naming_close.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null order by lower(naming_result.commit_repo) limit 1)
				union all
				select (select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) > walked.repository order by lower(naming_result.commit_repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) = walked.repository and split_part(naming_result.check_issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_stack.repo) from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project)
		 where lower(naming_stack.repo) is not null and naming_endpoint.project = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_left.repo) from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key
		 where naming_left.told_at is null and lower(naming_left.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_staging.repo) from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key'
		 where naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members) and lower(naming_staging.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1)
				union all
				select (select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') > walked.repository order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = walked.repository and split_part(naming_link.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
			) naming (repository)
		)
		select named.repository from named
		except
		select regexp_replace(opening.repository, '\.git$', '') from (
		select naming_project.default_repo from public.projects naming_project
		 where naming_project.default_repo is not null and naming_project.key <> all((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_source.repo) from public.architecture_sources naming_source
		 where lower(naming_source.repo) is not null and naming_source.project_key <> all((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_spec.repo) from public.spec_sources naming_spec
		 where lower(naming_spec.repo) is not null and naming_spec.project_key <> all((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null order by lower(naming_issue.repo) limit 1)
				union all
				select (select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) > walked.repository order by lower(naming_issue.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = walked.repository and naming_issue.project_key <> all((select hidden.keys from hidden)::text[]) order by naming_issue.project_key offset 0)
		) opening (repository)
	) else '{}'::text[] end
$$;
revoke all on function public.dispatch_viewer_closed_repositories() from public, dispatch_row_limited;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_viewer_closed_repositories() from dispatch_reader;
  end if;
end
$$;
grant execute on function public.dispatch_viewer_closed_repositories() to dispatch_app;
create or replace function public.delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text, null, greatest(new.head_commit_at, new.started_at));
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('run', old.kind, old.repo, old.run_id::text, greatest(old.head_commit_at, old.started_at), null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text,
            greatest(old.head_commit_at, old.started_at), greatest(new.head_commit_at, new.started_at));
    end if;
    return null;
end $$;

create or replace function public.delivery_run_jobs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
    r record;
    v_kind text;
    v_t timestamptz;
begin
    if tg_op = 'DELETE' then r := old; else r := new; end if;
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
    perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
    return null;
end $$;
create or replace function public.branch_commits_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.branch_commits%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.sha is distinct from old.sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.branch_commits_row_security_stamp() from public;
create or replace function public.ci_check_map_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_map_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.commit_sha is distinct from old.commit_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.commit_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.commit_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_check_map_heads_row_security_stamp() from public;
create or replace function public.ci_check_maps_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_maps%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.commit_sha is distinct from old.commit_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.commit_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.commit_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_check_maps_row_security_stamp() from public;
create or replace function public.ci_check_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_check_runs_row_security_stamp() from public;
create or replace function public.ci_check_suites_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_check_suites%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_check_suites_row_security_stamp() from public;
create or replace function public.ci_commit_statuses_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_commit_statuses%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_commit_statuses_row_security_stamp() from public;
create or replace function public.ci_merged_head_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_merged_head_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.pull_request)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo)) then
if (t.pull_request) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.pull_request) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.pull_request) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pull_request)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pull_request)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_merged_head_runs_row_security_stamp() from public;
create or replace function public.ci_workflow_jobs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_workflow_jobs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_workflow_jobs_row_security_stamp() from public;
create or replace function public.ci_workflow_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.ci_workflow_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.ci_workflow_runs_row_security_stamp() from public;
create or replace function public.commit_holds_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.commit_holds%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_scalar_0 text;
source_scalar_1 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.commit_sha is distinct from old.commit_sha or new.merge_sha is distinct from old.merge_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.commit_sha, '')), hashtext('pull_request_item_heads ' || nullif(t.merge_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.commit_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
source_scalar_1 := (exists (select from (select t.merge_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_exists, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo)) then
if (t.merge_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.merge_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.merge_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_exists, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_12_exists or source_fact_13_exists) then null::boolean else not (source_fact_6_exists or source_fact_7_exists) or (source_fact_8_exists or source_fact_9_exists) or source_scalar_0::boolean or source_scalar_1::boolean end as key_source_rule_required, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else (source_fact_10_exists or source_fact_11_exists) or source_scalar_0::boolean or source_scalar_1::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.commit_holds_row_security_stamp() from public;
create or replace function public.commit_pull_reads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.commit_pull_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.sha is distinct from old.sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.commit_pull_reads_row_security_stamp() from public;
create or replace function public.delivery_changes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_changes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_18_exists boolean := false;
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_19_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.repo) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.repo) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_3_values, source_fact_7_exists;
end if;
end if;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.ref) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.ref) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_2_values, source_fact_6_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind = 'pull_request') and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists, source_fact_16_exists, source_fact_18_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind in ('run', 'run_job')) and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_runs p where (lower(p.repo) = lower(t.repo)) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists, source_fact_17_exists, source_fact_19_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_16_exists or source_fact_17_exists) then null::boolean else not (source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists) or exists (select from jsonb_array_elements(case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_18_exists or source_fact_19_exists) then null::boolean else (source_fact_14_exists or source_fact_15_exists) or exists (select from jsonb_array_elements(case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.delivery_changes_row_security_stamp() from public;
create or replace function public.delivery_pull_requests_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_pull_requests%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, not (t.item_own_claimed and not t.item_words_unread) as key_source_rule_required, t.item_words_unread as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_stamp() from public;
create or replace function public.delivery_run_jobs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_run_jobs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id)) then
if (t.repo) is not null and (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
    perform 1 from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.delivery_run_jobs_row_security_stamp() from public;
create or replace function public.delivery_run_warnings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_run_warnings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id)) then
if (t.repo) is not null and (t.run_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
    perform 1 from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_runs p where (p.repo = t.repo) and (p.run_id = t.run_id) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.delivery_run_warnings_row_security_stamp() from public;
create or replace function public.delivery_runs_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.delivery_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.pr_number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif((case when t.pr_number is null then t.head_sha end), ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select (case when t.pr_number is null then t.head_sha end) as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.pr_number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.pr_number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_exists, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number is null) and (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_exists, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_12_exists or source_fact_13_exists) then null::boolean else not (source_fact_6_exists or source_fact_7_exists) or (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pr_number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else (source_fact_10_exists or source_fact_11_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pr_number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.delivery_runs_row_security_stamp() from public;
create or replace function public.deploys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.deploys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.commit_sha is distinct from old.commit_sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.commit_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.commit_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.deploys_row_security_stamp() from public;
create or replace function public.merge_bot_merges_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_merges%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.layers is distinct from old.layers or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_exists, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_exists, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_12_exists or source_fact_13_exists) then null::boolean else not (source_fact_6_exists or source_fact_7_exists) or (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else (source_fact_10_exists or source_fact_11_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_merges_row_security_stamp() from public;
create or replace function public.merge_bot_outcomes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_outcomes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_outcomes_row_security_stamp() from public;
create or replace function public.merge_bot_pull_request_claims_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_pull_request_claims%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_9_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if (t.body_issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.body_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists, source_fact_8_exists, source_fact_9_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_8_exists) then null::boolean else not (source_fact_5_exists) or (source_fact_6_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_9_exists) then null::boolean else (source_fact_7_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_pull_request_claims_row_security_stamp() from public;
create or replace function public.merge_bot_run_causes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_run_causes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_29_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_30_exists boolean := false;
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_11_required boolean := false; source_fact_11_parties text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_31_exists boolean := false;
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_28_exists boolean := false;
source_scalar_0 text;
source_scalar_1 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.group_sha, '')), hashtext('pull_request_item_heads ' || nullif(coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))), ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.group_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
source_scalar_1 := (exists (select from (select coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties, source_fact_13_exists, source_fact_17_exists, source_fact_21_exists, source_fact_25_exists, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if (t.group_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.group_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.group_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_6_exists, source_fact_10_required, source_fact_10_parties, source_fact_14_exists, source_fact_18_exists, source_fact_22_exists, source_fact_26_exists, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_3_values, source_fact_7_exists, source_fact_11_required, source_fact_11_parties, source_fact_15_exists, source_fact_19_exists, source_fact_23_exists, source_fact_27_exists, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if (t.repo) is not null and (t.group_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.sha = t.group_sha) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.sha = t.group_sha) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties, source_fact_12_exists, source_fact_16_exists, source_fact_20_exists, source_fact_24_exists, source_fact_28_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) then null::boolean else not (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists) or (source_fact_16_exists or source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or exists (select from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean or source_scalar_1::boolean end as key_source_rule_required, case when (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists) then null::boolean else (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or exists (select from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean or source_scalar_1::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_run_causes_row_security_stamp() from public;
create or replace function public.merge_bot_staging_cancels_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_staging_cancels%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))), ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_staging_cancels_row_security_stamp() from public;
create or replace function public.merge_bot_staging_left_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_staging_left%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_9_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists, source_fact_8_exists, source_fact_9_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_8_exists) then null::boolean else not (source_fact_5_exists) or (source_fact_6_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_9_exists) then null::boolean else (source_fact_7_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_staging_left_row_security_stamp() from public;
create or replace function public.merge_bot_staging_pushes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_staging_pushes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))), ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_staging_pushes_row_security_stamp() from public;
create or replace function public.merge_bot_stagings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_stagings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.members is distinct from old.members or new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_exists, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_exists, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_12_exists or source_fact_13_exists) then null::boolean else not (source_fact_6_exists or source_fact_7_exists) or (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else (source_fact_10_exists or source_fact_11_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_stagings_row_security_stamp() from public;
create or replace function public.merge_bot_tells_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_tells%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_tells_row_security_stamp() from public;
create or replace function public.merge_bot_tree_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_bot_tree_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_sha is distinct from old.head_sha or new.members is distinct from old.members or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_path_query_array(coalesce(t.members, '[]'::jsonb), '$[*].number') || to_jsonb(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(coalesce(t.members, '[]'::jsonb), '$[*].number') || to_jsonb(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(coalesce(t.members, '[]'::jsonb), '$[*].number') || to_jsonb(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_bot_tree_checks_row_security_stamp() from public;
create or replace function public.merge_window_code_owners_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_code_owners%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when false then null::boolean else not false or false end as key_source_rule_required, case when false then null::boolean else false end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_code_owners_row_security_stamp() from public;
create or replace function public.merge_window_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_events_row_security_stamp() from public;
create or replace function public.merge_window_label_writes_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_label_writes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_label_writes_row_security_stamp() from public;
create or replace function public.merge_window_merge_groups_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_merge_groups%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_scalar_0 text;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.head_ref is distinct from old.head_ref or new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number) union all select 1 as place, unnest(array[hashtext('pull_request_item_heads ' || nullif(t.head_sha, ''))]) as key) looked where key is not null order by place, key) named;
end if;
t := new;
source_scalar_0 := (exists (select from (select t.head_sha as sha, lower(t.repo) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number)))::text;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_exists, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_exists, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_12_exists or source_fact_13_exists) then null::boolean else not (source_fact_6_exists or source_fact_7_exists) or (source_fact_8_exists or source_fact_9_exists) or exists (select from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_source_rule_required, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else (source_fact_10_exists or source_fact_11_exists) or exists (select from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or source_scalar_0::boolean end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_merge_groups_row_security_stamp() from public;
create or replace function public.merge_window_repositories_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_repositories%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true)) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when false then null::boolean else not false or false end as key_source_rule_required, case when false then null::boolean else false end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_repositories_row_security_stamp() from public;
create or replace function public.merge_window_stack_lending_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.merge_window_stack_lending%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_10_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_16_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_11_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_17_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.lender_pr is distinct from old.lender_pr or new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.lower_issue, t.lender_issue)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_3_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo)) then
if (t.lower_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_6_required, source_fact_6_parties, source_fact_8_exists, source_fact_10_exists, source_fact_12_exists, source_fact_14_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo)) then
if (t.lender_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_7_required, source_fact_7_parties, source_fact_9_exists, source_fact_11_exists, source_fact_13_exists, source_fact_15_exists, source_fact_17_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_14_exists or source_fact_15_exists) then null::boolean else not (source_fact_8_exists or source_fact_9_exists) or (source_fact_10_exists or source_fact_11_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_16_exists or source_fact_17_exists) then null::boolean else (source_fact_12_exists or source_fact_13_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.merge_window_stack_lending_row_security_stamp() from public;
create or replace function public.pull_request_attribution_moves_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_attribution_moves%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;
source_fact_8_exists boolean := false;
source_fact_9_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.from_key, t.to_key)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_4_required, source_fact_4_parties, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists, source_fact_8_exists, source_fact_9_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_8_exists) then null::boolean else not (source_fact_5_exists) or (source_fact_6_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_9_exists) then null::boolean else (source_fact_7_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_attribution_moves_row_security_stamp() from public;
create or replace function public.pull_request_event_window_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_event_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_event_window_checks_row_security_stamp() from public;
create or replace function public.pull_request_former_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_former_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_former_heads_row_security_stamp() from public;
create or replace function public.pull_request_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, not (t.item_own_claimed and not t.item_words_unread) as key_source_rule_required, t.item_words_unread as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_heads_row_security_stamp() from public;
create or replace function public.pull_request_item_heads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_item_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.repo) is not null and (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = t.repo) and (p.number = t.number) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = t.repo) and (p.number = t.number) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_item_heads_row_security_stamp() from public;
create or replace function public.pull_request_items_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_items%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_1_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '*'::text as project where (t.item_claims_unread is not false) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, not (t.item_own_claimed and not t.item_words_unread) as key_source_rule_required, t.item_words_unread as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_items_row_security_stamp() from public;
create or replace function public.pull_request_link_reads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_link_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_link_reads_row_security_stamp() from public;
create or replace function public.pull_request_reads_owed_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_reads_owed%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_reads_owed_row_security_stamp() from public;
create or replace function public.pull_request_reviews_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_reviews%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_reviews_row_security_stamp() from public;
create or replace function public.pull_request_window_checks_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_window_checks_row_security_stamp() from public;
create or replace function public.pull_request_window_facts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_facts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_window_facts_row_security_stamp() from public;
create or replace function public.pull_request_window_files_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.pull_request_window_files%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_2_required boolean := false; source_fact_2_parties text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_exists boolean := false;
source_fact_7_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
if tg_op = 'INSERT' or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct place, key from (select 0 as place, hashtext('pull_request_items ' || nullif(lower(t.repo) || '#' || named.number, '')) as key from (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end as number from jsonb_array_elements(jsonb_build_array(t.number)) listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = named.number)) looked where key is not null order by place, key) named;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_1_exists, source_fact_2_required, source_fact_2_parties, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_exists, source_fact_7_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_2_parties as parties where source_fact_2_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_6_exists) then null::boolean else not (source_fact_3_exists) or (source_fact_4_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_7_exists) then null::boolean else (source_fact_5_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$$;
revoke all on function public.pull_request_window_files_row_security_stamp() from public;
create or replace function public.ci_workflow_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.ci_workflow_runs held where held.ctid = new.ctid for update;
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
if (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
end if;
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
if (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
end if;
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
if (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and t.head_sha <> '';
end if;
end if;
return null;
end
$$;
revoke all on function public.ci_workflow_runs_row_security_propagate() from public;
create or replace function public.delivery_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id or new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number) then return null; end if;
  perform 1 from public.delivery_runs held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref and p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref and p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_jobs' = any(started)) then
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) and (started is null or 'delivery_run_warnings' = any(started)) then
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
end if;
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
if (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
end if;
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
if (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_staging_cancels p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
end if;
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
if (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.merge_bot_staging_pushes p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.run = t.run_id and lower(p.repo) = lower(t.repo) and coalesce(t.pr_number::text, t.head_sha) <> '';
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_runs_row_security_propagate() from public;
create or replace function public.merge_bot_stagings_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.sha = t.group_sha;
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo or new.sha is distinct from old.sha) then return null; end if;
  perform 1 from public.merge_bot_stagings held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
end if;
if (new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.id = t.staging;
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.repo is distinct from old.repo or new.sha is distinct from old.sha) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.sha = t.group_sha;
end if;
if (new.repo is distinct from old.repo or new.sha is distinct from old.sha) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.sha = t.group_sha;
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
end if;
if (new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.id = t.staging;
end if;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.id = t.staging;
end if;
if (new.id is distinct from old.id or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.id = t.staging;
end if;
end if;
return null;
end
$$;
revoke all on function public.merge_bot_stagings_row_security_propagate() from public;
create or replace function public.merge_window_merge_groups_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.repo = t.repo and p.group_sha = t.head_sha and t.head_ref <> '';
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_ref is distinct from old.head_ref or new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.merge_window_merge_groups held where held.ctid = new.ctid for update;
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.repo = t.repo and p.group_sha = t.head_sha and t.head_ref <> '';
if (new.head_ref is distinct from old.head_ref or new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
update public.merge_bot_run_causes p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.repo = t.repo and p.group_sha = t.head_sha and t.head_ref <> '';
end if;
end if;
return null;
end
$$;
revoke all on function public.merge_window_merge_groups_row_security_propagate() from public;
create or replace function public.pull_request_item_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
if tg_op = 'INSERT' then
  perform 1 from public.delivery_runs t, (select (new).*) p where (t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_workflow_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('branch_commits' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_map_heads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_maps' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_check_suites' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_commit_statuses' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('ci_workflow_jobs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))) and ('commit_holds' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('commit_pull_reads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('deploys' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)))) and ('merge_bot_run_causes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_staging_cancels' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_staging_pushes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) and ('merge_bot_tree_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_item_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) or (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = p.head_sha union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = p.head_sha)) and p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_item_heads_row_security_propagate() from public;
create or replace function public.pull_request_items_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
if tg_op = 'INSERT' then
  perform 1 from public.delivery_runs t, (select (new).*) p where (p.number = t.pr_number and p.repo = lower(t.repo)) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.pr_number and p.repo = lower(t.repo)) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.pull_request and p.repo = lower(t.repo)) and ('ci_merged_head_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) and ('delivery_changes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) and ('merge_bot_merges' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_outcomes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_pull_request_claims' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) and ('merge_bot_run_causes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_cancels' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_staging_left' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_pushes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_bot_tells' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo))) and ('merge_bot_tree_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_window_events' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('merge_window_label_writes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo))) and ('merge_window_stack_lending' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_attribution_moves' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_event_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_former_heads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_link_reads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_reads_owed' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_reviews' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_facts' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.number and p.repo = lower(t.repo)) and ('pull_request_window_files' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_items held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (new).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (old).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = lower(t.repo) and p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.repo = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_items_row_security_propagate() from public;
