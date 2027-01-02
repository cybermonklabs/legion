-- Two functions of the owner answer which repositories the source rule closes to a viewer.
create function public.dispatch_viewer_hidden_named_repositories() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((select public.dispatch_viewer_projects())::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), repository_identities as materialized (select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc
		)
			select distinct regexp_replace(coalesce(known.name, given.name), '\.git$', '') from (
				select distinct regexp_replace(repository, '\.git$', '') as name from (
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
				) linked (repository)
			) given left join lateral (
				select other.name from repository_identities asked join repository_identities other on other.repository_id = asked.repository_id
				where asked.name = given.name
			) known on true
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
		), repository_identities as materialized (select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc
		)
			select distinct regexp_replace(coalesce(known.name, given.name), '\.git$', '') from (
				select distinct regexp_replace(repository, '\.git$', '') as name from (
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
				) linked (repository)
			) given left join lateral (
				select other.name from repository_identities asked join repository_identities other on other.repository_id = asked.repository_id
				where asked.name = given.name
			) known on true
		except
			select distinct regexp_replace(coalesce(known.name, given.name), '\.git$', '') from (
				select distinct regexp_replace(repository, '\.git$', '') as name from (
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
				) linked (repository)
			) given left join lateral (
				select other.name from repository_identities asked join repository_identities other on other.repository_id = asked.repository_id
				where asked.name = given.name
			) known on true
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
