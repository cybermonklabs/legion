package cievents

// The dueNeeds declaration from 6530bfbe9137344a4e371fb956bb455f69e4c73d,
// packages/envoy/internal/dispatch/cievents/repair.go. Parser input only;
// the benchmark itself reads the pinned checkout, never this fixture.

// dueNeeds are the needs of ci_repair_needs due by cutoff and not given up by now, with their due
// times (plan D7): a need never read after its origin is due at its origin plus G (GJob for need 6;
// nothing for needs 4 and 5; G plus W for need 9); one read after its origin at its read time plus
// the larger of W and the time from origin to that read, at most longestWait. Need 9 is due only at
// a head with no delivery within W of the cutoff.
func (s *RepairStep) dueNeeds(ctx context.Context, cutoff, now time.Time) ([]owed, error) {
	rows, err := s.Pool.Query(ctx, `select kind, object_id, object_name, repo, head_sha, suite_id, attempt, need,
			origin, due, never_read, can_hold, requests
		from (
			select n.*, (n.read_at is null or n.read_at < n.origin) as never_read,
				case when n.read_at is null or n.read_at < n.origin then
					n.origin + case n.need
						when 4 then interval '0' when 5 then interval '0'
						when 6 then $3::bigint * interval '1 microsecond'
						when 9 then ($2::bigint + $1::bigint) * interval '1 microsecond'
						else $2::bigint * interval '1 microsecond' end
				else n.read_at + least(greatest($1::bigint * interval '1 microsecond', n.read_at - n.origin),
					$6::bigint * interval '1 microsecond') end as due
			from ci_repair_needs n
			where n.gave_up_at is null or n.gave_up_at > $5
		) d
		where d.due <= $4
			and (d.need <> 9 or d.head_last_delivery_at is null
				or d.head_last_delivery_at + $1::bigint * interval '1 microsecond' <= $4)
			and not exists (select 1 from ci_receipt_debts r
				where r.repo = lower(d.repo) and r.head_sha = d.head_sha and r.kind = d.kind
					and r.object_id = d.object_id and r.context = d.object_name and r.attempt = d.attempt
					and d.origin <= r.received_at
					and (r.claimed_through >= r.raw_seq or
						r.received_at <= $7 and r.stream_epoch =
							(select stream_epoch from ci_event_positions where durable = 'dispatch-ci' and worker = 0)
						and exists (select 1 from ci_receipt_uncovered u where
							(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
							(r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.stream_epoch, r.delivery_guid))))
		order by d.never_read desc, d.due, d.need`,
		s.Waits.W.Microseconds(), s.Waits.G.Microseconds(), s.Waits.GJob.Microseconds(), cutoff, now,
		longestWait.Microseconds(), cutoff.Add(-contracts.GitHubCICopyTTL))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owed, error) {
		var n owed
		var kind string
		var attempt int32
		var requests int32
		err := row.Scan(&kind, &n.object.ID, &n.object.Name, &n.object.Repo, &n.object.HeadSHA, &n.suiteID, &attempt,
			&n.need, &n.origin, &n.due, &n.neverRead, &n.canHold, &requests)
		n.object.Kind, n.object.Attempt = kind, int(attempt)
		n.requests = min(max(int(requests), 1), maxListingPages)
		return n, err
	})
}
