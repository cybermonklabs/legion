-- name: CurrentDeploys :many
select distinct on (program) id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by from deploys
		where repo = $1 order by program, deployed_at desc, id desc;

-- name: RecordDeploy :one
insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		values ($1, $2, $3, $4, 'route', $5, $6) returning id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by;

-- name: RecordProductionDeploysBootstrap :one
select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run');

-- name: RecordProductionDeploysUpsert :one
insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at
			returning id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by;

-- name: CurrentDeploy :one
select id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by from deploys
		where repo = $1 and program = $2 order by deployed_at desc, id desc limit 1;
