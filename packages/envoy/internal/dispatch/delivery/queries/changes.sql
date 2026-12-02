-- name: ChangesHead :one
select seq, at from delivery_changes order by seq desc limit 1;

-- name: ChangesSince :many
select seq, at, kind, coalesce(run_kind, ''), coalesce(repo, ''), coalesce(ref, ''), t_old, t_new
		from delivery_changes
		where seq > $1
		order by seq
		limit $2;

-- name: OldestChangeSeq :one
select coalesce(min(seq), 0) from delivery_changes;

-- name: DrainOneBatch :one
select delivery_changes_drain($1);
