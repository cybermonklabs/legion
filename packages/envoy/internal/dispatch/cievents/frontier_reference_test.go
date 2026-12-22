package cievents

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// The unindexed read and ordering remain independent test oracles.
// withinBudget is the first of chosen, in their order, whose requests sum to at most budget: one an
// object, a listing's pages. The first that does not fit ends the pass's reads, so a later, smaller
// read never goes before it.
func withinBudget(chosen []owed, budget int) []owed {
	spent := 0
	for i, n := range chosen {
		if spent+n.requests > budget {
			return chosen[:i]
		}
		spent += n.requests
	}
	return chosen
}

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

// choose orders due (as dueNeeds orders it: never read first, then by due time) into the reads of
// one pass: each object under its earliest due need, and at most one object of need 9 a head,
// those that can hold the listener's settlement first, then those never read, then the earliest due.
func choose(due []owed) []owed {
	earliest := map[lanerepair.Object]owed{}
	for _, n := range due {
		if held, ok := earliest[n.key()]; !ok || n.due.Before(held.due) || n.due.Equal(held.due) && n.need < held.need {
			earliest[n.key()] = n
		}
	}
	quiet := map[string]owed{}
	var chosen []owed
	for _, n := range earliest {
		if n.need != 9 {
			chosen = append(chosen, n)
			continue
		}
		head := strings.ToLower(n.object.Repo) + "@" + n.object.HeadSHA
		if held, ok := quiet[head]; !ok || quietFirst(n, held) {
			quiet[head] = n
		}
	}
	for _, n := range quiet {
		chosen = append(chosen, n)
	}
	slices.SortFunc(chosen, func(a, b owed) int {
		switch {
		case a.neverRead != b.neverRead:
			if a.neverRead {
				return -1
			}
			return 1
		case !a.due.Equal(b.due):
			return a.due.Compare(b.due)
		case a.need != b.need:
			return a.need - b.need
		}
		return strings.Compare(fmt.Sprint(a.key()), fmt.Sprint(b.key()))
	})
	return chosen
}

// quietFirst reports whether a comes before b for the one need-9 read of a head: an object that
// can hold the listener's settlement first, then one never read, then the earliest due.
func quietFirst(a, b owed) bool {
	switch {
	case a.canHold != b.canHold:
		return a.canHold
	case a.neverRead != b.neverRead:
		return a.neverRead
	case !a.due.Equal(b.due):
		return a.due.Before(b.due)
	}
	return fmt.Sprint(a.key()) < fmt.Sprint(b.key())
}

func (s *RepairStep) noteGaveUp(ctx context.Context, now time.Time) error {
	return s.noteGaveUpFrom(ctx, now, `select distinct on (n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt)
			n.kind, n.repo, n.head_sha, n.object_id, n.object_name, n.attempt, n.need, n.origin, n.gave_up_at,
			coalesce(n.read_at, n.gave_up_at), n.can_hold,
			exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(n.repo) and h.head_sha = n.head_sha and h.state = 'open')
		from ci_repair_needs n
		where n.gave_up_at <= $1
		order by n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt, n.gave_up_at`, now)
}
