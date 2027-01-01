package cievents

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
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
