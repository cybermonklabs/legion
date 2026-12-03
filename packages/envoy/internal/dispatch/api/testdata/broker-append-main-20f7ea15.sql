-- Frozen from git show 20f7ea15e309:packages/envoy/internal/dispatch/events/broker.go
-- (QueueAppendWithLogins, plain payload without logins/ownerLastSeq/ownerClosedAt):
-- the base build's append statement, which updates issues.last_seq, last_event_at,
-- last_event_at_seq and updated_at, and knows nothing of issues.last_event_id.
-- Parameters: $1 issue_key text, $2 artifact_id uuid, $3 project_key text,
-- $4 type text, $5 actor jsonb, $6 payload jsonb, $7 notify boolean.
with appended as (
	insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify)
	values ($1, $2, $3, coalesce(
				(select last_seq from issues where key = $1) + 1,
				(select last_seq from artifacts where id = $2) + 1,
				(select last_seq from projects where key = $3) + 1,
				0), $4, $5, $6, $7)
	returning id, seq, created_at, null::jsonb as thread_logins, null::timestamptz as closed_at
), issue as (
	update issues set last_seq = appended.seq, last_event_at = appended.created_at, last_event_at_seq = appended.seq,
		updated_at = greatest(issues.updated_at, appended.created_at)
	from appended where issues.key = $1
), artifact as (
	update artifacts set last_seq = appended.seq from appended where artifacts.id = $2
), project as (
	update projects set last_seq = appended.seq from appended where projects.key = $3
)
select id, seq, created_at, thread_logins, closed_at from appended
