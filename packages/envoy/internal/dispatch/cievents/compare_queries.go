package cievents

const sinceActivation = `coalesce((select max(recorded_at) from ci_lane_controls where op = 'activate'), '-infinity')`

const CompareReceiptsQuery = `select r.repo, r.head_sha, r.kind || ' ' || coalesce(nullif(r.context, ''), r.object_id::text), r.delivery_guid, clock_timestamp() - r.received_at
	from ci_receipt_debts r
	where r.received_at >= ` + sinceActivation + ` and r.raw_seq > r.answered_through and exists (
		select 1 from ci_receipt_uncovered u
		where u.repo = r.repo and u.head_sha = r.head_sha and u.kind = r.kind and u.object_id = r.object_id and u.context = r.context
			and u.attempt = r.attempt and u.stream_epoch = r.stream_epoch and u.delivery_guid = r.delivery_guid offset 0)
	order by r.received_at`

const CompareGapsQuery = `select stream_epoch, first_seq, last_seq, clock_timestamp() - gap_to from ci_event_gaps
	where closed_at is null and gap_to >= ` + sinceActivation + ` order by gap_to`

const CompareReaderQuery = `select clock_timestamp() - greatest(behind_since, least(last_applied_published_at, oldest_open_published_at))
	from ci_event_positions where durable = $1 and worker = 0`
