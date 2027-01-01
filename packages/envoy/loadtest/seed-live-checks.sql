begin;

create temporary table live_checks on commit drop as
select r.id, r.check_issue_key as issue, r.issue_key = r.check_issue_key as own, i.repo,
	dense_rank() over (order by md5(r.check_issue_key), r.check_issue_key) as place
from public.check_results r join public.issues i on i.key = r.check_issue_key
where r.check_subject in ('production', 'graph') and i.closed_at is null
	and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id);

create temporary table live_programs (program text, first_place int, last_place int) on commit drop;
insert into live_programs values ('seed-worker-a', 1, 17), ('seed-worker-b', 18, 18), ('seed-worker-c', 19, 19), ('seed-worker-d', 20, 20),
	('seed-worker-e', 21, 26), ('seed-worker', 27, 35);

create temporary table day_pairs on commit drop as
select d.pair, d.deploys,
	case when d.pair in (1, 43) or (d.pair not in (2, 8, 12) and d.pair % 9 = 0) then home.repo else home.repo || '-' || (1 + d.pair % 6) end as repo,
	case d.pair when 1 then 'seed-worker-b' when 2 then 'seed-worker-a' when 8 then 'seed-worker-c' when 12 then 'seed-worker-d' when 43 then 'seed-worker-a'
		else 'seed-service-' || d.pair end as program
from unnest(array[53, 42, 39, 38, 38, 35, 35, 31, 26, 25, 23, 23, 23, 21, 20, 20, 18, 18, 17, 17, 16, 15, 15, 15, 15, 14, 14, 14, 13, 13, 12, 11, 11, 10,
	9, 9, 8, 8, 8, 8, 8, 8, 3]) with ordinality d(deploys, pair)
cross join (select min(lower(repo)) as repo from live_checks) home;

do $$
declare
	issues int; repositories int; others int;
begin
	select count(distinct issue), count(distinct lower(repo)), count(*) filter (where repo is null or not own) into issues, repositories, others from live_checks;
	if exists (select 1 from public.deploys where program <> 'seed-worker') then
		raise exception 'seed-live-checks: the copy holds deploys of other programs than seed-worker already, and this step adds them to a seed that holds none';
	end if;
	if issues < 35 or repositories <> 1 or others > 0 then
		raise exception 'seed-live-checks: % open issues have a live check, in % repositories, and % of their results name no repository or another issue''s check; want 35 issues or more, in one repository, and none',
			issues, repositories, others;
	end if;
end $$;

select count(distinct issue) as open_issues_with_a_live_check_before, count(*) as live_results_before from live_checks;

with gone as (delete from public.check_results r using live_checks l where r.id = l.id and l.place > 35 returning 1)
select count(*) as rows_deleted_from_check_results from gone;

with named as (update public.check_results r set check_program = p.program from live_checks l join live_programs p on l.place between p.first_place and p.last_place
	where r.id = l.id returning 1)
select count(*) as rows_changed_in_check_results from named;

with day as (select date_trunc('day', (record->>'snapshot_time')::timestamptz at time zone 'UTC') at time zone 'UTC' - interval '1 day' as start from loadtest_restore.source),
added as (
	insert into public.deploys (repo, program, commit_sha, deployed_at, source, recorded_at, recorded_by, fanned_out_at)
	select p.repo, p.program, left(md5(p.pair || ':' || n) || md5(n || ':' || p.pair), 40), at, 'route', at, '{"kind": "session", "id": "seed-deploys"}', at
	from day, day_pairs p cross join lateral generate_series(1, p.deploys) n
	cross join lateral (select day.start + interval '1 day' * ((n - 0.5) / p.deploys) as at) moment
	order by at, p.pair returning deployed_at)
select count(*) as rows_added_to_deploys, min((deployed_at at time zone 'UTC')::date) as on_day, max((deployed_at at time zone 'UTC')::date) as to_day from added;

create temporary table told on commit drop as
select p.pair, p.deploys, count(distinct i.key) filter (where lower(i.repo) = p.repo) as issues, count(distinct i.key) as issues_in_any_repository
from day_pairs p left join public.check_results r on r.check_program in (p.program, '') and r.check_subject in ('production', 'graph')
	and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id)
left join public.issues i on i.key = r.check_issue_key and i.closed_at is null
group by 1, 2;

select (select count(distinct r.check_issue_key) from public.check_results r join public.issues i on i.key = r.check_issue_key and i.closed_at is null
		where r.check_subject in ('production', 'graph')) as open_issues_with_a_live_check,
	(select string_agg(n::text, ' ' order by n desc) from (select count(distinct r.check_issue_key) as n from public.check_results r
		join public.issues i on i.key = r.check_issue_key and i.closed_at is null where r.check_subject in ('production', 'graph') group by r.check_program) q) as issues_by_program,
	count(*) as deployed_pairs, sum(deploys) as deploys, count(*) filter (where issues_in_any_repository > 0) as pairs_with_a_live_check,
	round(100.0 * sum(deploys) filter (where issues_in_any_repository > 0) / sum(deploys), 1) as their_percent_of_the_deploys, sum(deploys * issues) as events_a_day
from told;

do $$
declare
	live int; rows int; events numeric;
begin
	select count(distinct r.check_issue_key) into live from public.check_results r join public.issues i on i.key = r.check_issue_key and i.closed_at is null
		where r.check_subject in ('production', 'graph');
	select count(*) into rows from public.deploys where program <> 'seed-worker';
	select sum(deploys * issues) into events from told;
	if live <> 35 or rows <> 819 or events not between 82 and 124 then
		raise exception 'seed-live-checks: % open issues with a live check, % deploys and % events a day; want 35, 819 and 103 within 20%%', live, rows, events;
	end if;
end $$;

commit;
