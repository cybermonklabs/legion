package cievents

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	longestWait = 6 * time.Hour
	silentRun   = 9
)

const uncoveredReceipt = `exists (select 1 from ci_receipt_uncovered c where
	(c.repo, c.head_sha, c.kind, c.object_id, c.context, c.attempt, c.stream_epoch, c.delivery_guid) =
	(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid))`

func recoveryOwes(wait, answersThrough string) string {
	return `(u.claimed_through >= u.raw_seq and (u.claimed_at is distinct from 'infinity'
		or u.answer_after + ` + wait + `::bigint * interval '1 microsecond' > ` + answersThrough + `::timestamptz
		or exists (select 1 from ci_repair_outbox o where o.repo = u.repo and o.head_sha = u.head_sha and o.kind = u.kind
			and o.object_id = u.object_id and o.context = u.context and o.attempt = u.attempt
			and o.stream_epoch = u.stream_epoch and o.raw_stream = u.raw_stream and o.claimed_through >= u.raw_seq))
	or ` + unclaimedReceipt + `
	and (exists (select 1 from ci_loss_recovery l where l.stream_epoch = u.stream_epoch
			and l.phase in ('waiting', 'ready') and u.raw_seq between l.first_seq and l.last_seq)
		or exists (select 1 ` + uncapturedPurgeGaps + ` and g.stream_epoch = u.stream_epoch
			and u.raw_seq between g.first_seq and g.last_seq)))`
}

type owed struct {
	object    lanerepair.Object
	suiteID   int64
	need      int
	origin    time.Time
	due       time.Time
	neverRead bool
	canHold   bool
	requests  int
}

func (n owed) key() lanerepair.Object {
	o := n.object
	o.Repo = strings.ToLower(o.Repo)
	return receiptObjectKey(o)
}

func (s *RepairStep) dueNeeds(ctx context.Context, q store.Queryer, cutoff, answersThrough, now time.Time) ([]owed, error) {
	rows, err := q.Query(ctx, `select kind, object_id, object_name, repo, head_sha, suite_id, attempt, need,
			origin, due, never_read, can_hold, requests
		from (
			select n.*, (n.read_at is null or n.read_at < n.origin) as never_read,
				case when n.read_at is null or n.read_at < n.origin then
					n.origin + case n.need
						when 4 then interval '0' when 5 then interval '0' when 12 then interval '0'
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
			and (d.need <> 12 or not `+gapCanGrow+` and not `+receiptsUnmatched+`)
			and (d.need = 12 or not exists (select 1 from ci_receipt_debts u
				where u.repo = lower(d.repo) and u.head_sha = d.head_sha
					and (u.kind <> 'status' or d.kind = 'status' and u.context = d.object_name)
					and u.raw_stream = $7
					and u.stream_epoch = (select stream_epoch from ci_event_positions where durable = $8 and worker = 0)
					and `+uncoveredReceipt+` and `+recoveryOwes("$1", "$9")+`))
		order by d.never_read desc, d.due, d.need`,
		s.Waits.W.Microseconds(), s.Waits.G.Microseconds(), s.Waits.GJob.Microseconds(), cutoff, now,
		longestWait.Microseconds(), s.Publisher.CopyStream(), copyPositionKey(s.Publisher.CopyStream()), answersThrough)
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
		n.requests = min(max(int(requests), 1), suiteRunsMaxPages)
		return n, err
	})
}

func choose(due []owed) []owed {
	earliest := map[lanerepair.Object]owed{}
	for _, n := range due {
		held, ok := earliest[n.key()]
		sooner := n.due.Before(held.due) || n.due.Equal(held.due) && n.need < held.need
		if !ok || silentLast(n, held) < 0 || silentLast(n, held) == 0 && sooner {
			earliest[n.key()] = n
		}
	}
	quiet := map[string]owed{}
	var chosen []owed
	for _, n := range earliest {
		if n.need != silentRun {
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
		case silentLast(a, b) != 0:
			return silentLast(a, b)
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

func silentLast(a, b owed) int {
	switch {
	case a.need == b.need || a.need != silentRun && b.need != silentRun:
		return 0
	case a.need == silentRun:
		return 1
	}
	return -1
}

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
