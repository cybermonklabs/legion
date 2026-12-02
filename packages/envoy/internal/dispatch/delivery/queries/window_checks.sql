-- name: RecordWindowObservation :one
select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update;
