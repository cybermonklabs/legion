set local lock_timeout = '500ms';
drop function public.workflow_run_reports_row_security_propagate();
create or replace function public.workflow_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['workflow_tuples']) then return null; end if;
  end if;
  perform 1 from public.workflow_nodes held where held.ctid = new.ctid for update;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id or new.kind is distinct from old.kind) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where ((t.to_kind <> 'value' or t.to_kind = 'value') and p.kind = t.from_kind and p.id = t.from_id) or (t.to_kind <> 'value' and p.kind = t.to_kind and p.id = t.to_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_workflow_tuples', (coalesce(nullif(current_setting('dispatch.keys_passed_workflow_tuples', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.workflow_nodes_row_security_propagate() from public;
create or replace function public.pull_request_items_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
  started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null and not (fill.table_name = 'events' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = 'events_source_rule' and own.started_at is not null)));
if tg_op = 'INSERT' then
  perform 1 from public.events t, (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where (((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))))) and ('events' = any(started) or not (((t.subject_project is null and t.owner is null) or t.target_project_keys is null) or t.type in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (t.source_rule_required is null or t.words_unread is null)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from (with recursive t (named, repo, head_sha, base_sha, received_at, ahead) as (
		select g.head_sha, g.repo, g.head_sha, g.base_sha, g.received_at, 0 from (select distinct repo, head_sha from (select t.repo, t.head_sha from public.merge_window_merge_groups t, (select (new).*) p where (substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null))) n) n
			cross join lateral (select g.* from public.merge_window_merge_groups g
				where g.repo = n.repo and g.head_sha = n.head_sha offset 0) g
		union all
		select t.named, t.repo, front.head_sha, front.base_sha, front.received_at, t.ahead + 1 from t
			join public.merge_window_merge_groups front on front.repo = t.repo and front.head_sha = t.base_sha
			where t.ahead < 100 and not (exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and run_row.head_sha = t.base_sha
	and run_row.on_default_branch and not starts_with(run_row.event, 'pull_request'))
	or exists (select from public.branch_commits held where held.sha = t.base_sha and held.repo = lower(t.repo) and held.on_branch
	and (held.on_default_branch or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.default_branch = held.branch)))
	or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.base_sha = nullif(t.base_sha, '')))
	) select distinct on (repo, head_sha) repo, head_sha, array_agg(received_at) over (partition by repo, named order by ahead desc) as place
		from t order by repo, head_sha) c join public.merge_window_merge_groups t using (repo, head_sha) order by c.place, t.repo, t.head_sha for update of t;
end if;
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) and ('merge_window_merge_groups' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_merge_groups', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_merge_groups', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) and ('merge_bot_stagings' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_stagings', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_stagings', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.delivery_runs t, (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null)) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('delivery_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pull_request and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('ci_merged_head_runs' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ci_merged_head_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_ci_merged_head_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and t.kind = 'pull_request' and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) and ('delivery_changes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_changes', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_changes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) and ('merge_bot_merges' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_merges', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_merges', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_bot_outcomes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_outcomes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_outcomes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_bot_pull_request_claims' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_pull_request_claims', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_pull_request_claims', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) and ('merge_bot_run_causes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_run_causes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_run_causes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_cancels' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_cancels', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_cancels', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_bot_staging_left' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_left', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_left', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) and ('merge_bot_staging_pushes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_pushes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_pushes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_bot_tells' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tells', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tells', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', ''))) and ('merge_bot_tree_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tree_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tree_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_window_events' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_events', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_events', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('merge_window_label_writes' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_label_writes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_label_writes', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where ((lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''))) and ('merge_window_stack_lending' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_attribution_moves' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_attribution_moves', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_attribution_moves', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_event_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_event_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_event_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_former_heads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_former_heads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_former_heads', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_reads_owed' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reads_owed', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reads_owed', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_reviews' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reviews', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reviews', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_window_check_first_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_window_check_first_reads' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_check_first_reads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_check_first_reads', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_window_checks' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_window_facts' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_facts', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_facts', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) and ('pull_request_window_files' = any(started) or not ((t.target_project_keys is null) or t.source_rule_required is null or t.words_unread is null));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_files', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_files', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null and not (fill.table_name = 'events' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = 'events_source_rule' and own.started_at is not null)));
    if not (started && array['events', 'pull_request_item_heads', 'merge_window_merge_groups', 'merge_bot_stagings', 'delivery_runs', 'ci_merged_head_runs', 'delivery_changes', 'merge_bot_merges', 'merge_bot_outcomes', 'merge_bot_pull_request_claims', 'merge_bot_run_causes', 'merge_bot_staging_cancels', 'merge_bot_staging_left', 'merge_bot_staging_pushes', 'merge_bot_tells', 'merge_bot_tree_checks', 'merge_window_events', 'merge_window_label_writes', 'merge_window_stack_lending', 'pull_request_attribution_moves', 'pull_request_event_window_checks', 'pull_request_former_heads', 'pull_request_reads_owed', 'pull_request_reviews', 'pull_request_window_check_first_reads', 'pull_request_window_checks', 'pull_request_window_facts', 'pull_request_window_files']) then return null; end if;
  end if;
  perform 1 from public.pull_request_items held where held.ctid = new.ctid for update;
if (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (new).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'events' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.events t, (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by t.id for update of t;
end if;
update public.events t set "subject_project" = t."subject_project" from (select (old).*) p where ((case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end) = p.number::text and t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and p.number::text = t.payload ->> 'number' and p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end) and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '')) or ((jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) @> jsonb_build_array(p.number) and t.type = 'merge_window.stack_lending_changed' and p.repo = regexp_replace(lower(t.payload ->> 'repo'), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number))));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_events', (coalesce(nullif(current_setting('dispatch.keys_passed_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (new).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.number = t.number;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_item_heads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_item_heads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (old).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.number = t.number;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_item_heads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_item_heads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from (with recursive t (named, repo, head_sha, base_sha, received_at, ahead) as (
		select g.head_sha, g.repo, g.head_sha, g.base_sha, g.received_at, 0 from (select distinct repo, head_sha from (select t.repo, t.head_sha from public.merge_window_merge_groups t, (select (new).*) p where substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) n) n
			cross join lateral (select g.* from public.merge_window_merge_groups g
				where g.repo = n.repo and g.head_sha = n.head_sha offset 0) g
		union all
		select t.named, t.repo, front.head_sha, front.base_sha, front.received_at, t.ahead + 1 from t
			join public.merge_window_merge_groups front on front.repo = t.repo and front.head_sha = t.base_sha
			where t.ahead < 100 and not (exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and run_row.head_sha = t.base_sha
	and run_row.on_default_branch and not starts_with(run_row.event, 'pull_request'))
	or exists (select from public.branch_commits held where held.sha = t.base_sha and held.repo = lower(t.repo) and held.on_branch
	and (held.on_default_branch or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.default_branch = held.branch)))
	or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.base_sha = nullif(t.base_sha, '')))
	) select distinct on (repo, head_sha) repo, head_sha, array_agg(received_at) over (partition by repo, named order by ahead desc) as place
		from t order by repo, head_sha) c join public.merge_window_merge_groups t using (repo, head_sha) order by c.place, t.repo, t.head_sha for update of t;
end if;
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_merge_groups', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_merge_groups', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from (with recursive t (named, repo, head_sha, base_sha, received_at, ahead) as (
		select g.head_sha, g.repo, g.head_sha, g.base_sha, g.received_at, 0 from (select distinct repo, head_sha from (select t.repo, t.head_sha from public.merge_window_merge_groups t, (select (old).*) p where substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) n) n
			cross join lateral (select g.* from public.merge_window_merge_groups g
				where g.repo = n.repo and g.head_sha = n.head_sha offset 0) g
		union all
		select t.named, t.repo, front.head_sha, front.base_sha, front.received_at, t.ahead + 1 from t
			join public.merge_window_merge_groups front on front.repo = t.repo and front.head_sha = t.base_sha
			where t.ahead < 100 and not (exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and run_row.head_sha = t.base_sha
	and run_row.on_default_branch and not starts_with(run_row.event, 'pull_request'))
	or exists (select from public.branch_commits held where held.sha = t.base_sha and held.repo = lower(t.repo) and held.on_branch
	and (held.on_default_branch or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.default_branch = held.branch)))
	or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.base_sha = nullif(t.base_sha, '')))
	) select distinct on (repo, head_sha) repo, head_sha, array_agg(received_at) over (partition by repo, named order by ahead desc) as place
		from t order by repo, head_sha) c join public.merge_window_merge_groups t using (repo, head_sha) order by c.place, t.repo, t.head_sha for update of t;
end if;
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_merge_groups', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_merge_groups', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_stagings', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_stagings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_stagings', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_stagings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '') order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '') order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pr_number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pull_request and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ci_merged_head_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_ci_merged_head_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.pull_request and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ci_merged_head_runs', (coalesce(nullif(current_setting('dispatch.keys_passed_ci_merged_head_runs', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and t.kind = 'pull_request' and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_changes', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_changes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and t.kind = 'pull_request' and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number::text = t.ref and p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_delivery_changes', (coalesce(nullif(current_setting('dispatch.keys_passed_delivery_changes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_merges', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_merges', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_merges', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_merges', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_outcomes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_outcomes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_outcomes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_outcomes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_pull_request_claims', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_pull_request_claims', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_pull_request_claims', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_pull_request_claims', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_run_causes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_run_causes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text))) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_run_causes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_run_causes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_cancels', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_cancels', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_cancels', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_cancels', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_left', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_left', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_left', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_left', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_pushes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_pushes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_staging_pushes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_staging_pushes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tells', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tells', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tells', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tells', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tree_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tree_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.repo = regexp_replace(lower(t.repo), '\.git$', '') and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_bot_tree_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_bot_tree_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_events', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_events', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_label_writes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_label_writes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_label_writes', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_label_writes', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lower_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', '')) or (lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.lender_pr and p.repo = regexp_replace(lower(t.repo), '\.git$', ''));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_merge_window_stack_lending', (coalesce(nullif(current_setting('dispatch.keys_passed_merge_window_stack_lending', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_attribution_moves', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_attribution_moves', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_attribution_moves', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_attribution_moves', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_event_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_event_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_event_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_event_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_former_heads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_former_heads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_former_heads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_former_heads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reads_owed', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reads_owed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reads_owed', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reads_owed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reviews', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reviews', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_reviews', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_reviews', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_window_check_first_reads' = any(started)) then
update public.pull_request_window_check_first_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_check_first_reads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_check_first_reads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_check_first_reads' = any(started)) then
update public.pull_request_window_check_first_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_check_first_reads', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_check_first_reads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_checks', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_checks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_facts', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_facts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_facts', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_facts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_files', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_files', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git']) and p.number = t.number and p.repo = regexp_replace(lower(t.repo), '\.git$', '');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_pull_request_window_files', (coalesce(nullif(current_setting('dispatch.keys_passed_pull_request_window_files', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_items_row_security_propagate() from public;
drop function public.workflow_task_waits_row_security_stamp();
drop function public.workflow_task_take_requests_row_security_stamp();
drop function public.workflow_task_slots_row_security_stamp();
drop function public.workflow_task_readiness_repositories_row_security_stamp();
drop function public.workflow_task_pull_requests_row_security_stamp();
drop function public.workflow_task_imports_row_security_stamp();
drop function public.workflow_task_import_continuations_row_security_stamp();
drop function public.workflow_task_failure_rounds_row_security_stamp();
drop function public.workflow_task_defects_row_security_stamp();
drop function public.workflow_task_ci_failures_row_security_stamp();
drop function public.workflow_task_carried_heads_row_security_stamp();
drop function public.workflow_task_attempts_row_security_stamp();
drop function public.workflow_task_attempt_keys_row_security_stamp();
drop function public.workflow_task_attempt_inputs_row_security_stamp();
drop function public.workflow_run_report_refusals_row_security_stamp();
drop function public.workflow_run_report_acceptances_row_security_stamp();
drop function public.workflow_plan_cancellation_answers_row_security_stamp();
drop function public.workflow_people_waits_row_security_stamp();
drop function public.workflow_launch_task_texts_row_security_stamp();
drop function public.repository_default_branches_row_security_stamp();
