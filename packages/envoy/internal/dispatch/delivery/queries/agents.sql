-- name: ListPopulationSessionIDs :many
select distinct unnest(sessions) from delivery_pull_requests order by 1;
