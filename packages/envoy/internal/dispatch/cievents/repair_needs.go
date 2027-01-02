package cievents

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const longestWait = 6 * time.Hour

const uncoveredReceipt = `exists (select 1 from ci_receipt_uncovered c where
	(c.repo, c.head_sha, c.kind, c.object_id, c.context, c.attempt, c.stream_epoch, c.delivery_guid) =
	(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid))`

const answerStored = `exists (select 1 from ci_repair_outbox o where o.repo = u.repo and o.head_sha = u.head_sha and o.kind = u.kind
			and o.object_id = u.object_id and o.context = u.context and o.attempt = u.attempt
			and o.stream_epoch = u.stream_epoch and o.raw_stream = u.raw_stream and o.claimed_through >= u.raw_seq)`

func recoveryOwes(wait, answersThrough string) string {
	return `(u.claimed_through >= u.raw_seq and (u.claimed_at is distinct from 'infinity'
		or u.answer_after + ` + wait + `::bigint * interval '1 microsecond' > ` + answersThrough + `::timestamptz
		or ` + answerStored + `)
	or ` + unclaimedReceipt + `
	and (exists (select 1 from ci_loss_recovery l where l.stream_epoch = u.stream_epoch
			and l.phase in ('waiting', 'ready') and u.raw_seq between l.first_seq and l.last_seq)
		or exists (select 1 ` + uncapturedPurgeGaps + ` and g.stream_epoch = u.stream_epoch
			and u.raw_seq between g.first_seq and g.last_seq)))`
}

type owed struct {
	object     lanerepair.Object
	suiteID    int64
	need       int
	origin     time.Time
	due        time.Time
	neverRead  bool
	requests   int
	readStatus int
	whole      *silentRow
	statuses   bool

	leftToThePass bool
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
		if !ok || n.due.Before(held.due) || n.due.Equal(held.due) && n.need < held.need {
			earliest[n.key()] = n
		}
	}
	return slices.SortedFunc(maps.Values(earliest), byTurn)
}

func byTurn(a, b owed) int {
	return cmp.Or(compareBool(b.neverRead, a.neverRead), a.due.Compare(b.due), a.need-b.need, strings.Compare(fmt.Sprint(a.key()), fmt.Sprint(b.key())))
}
