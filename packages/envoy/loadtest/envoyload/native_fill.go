package envoyload

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fanoutBatchSetting is fan-out's setting of how many deliveries one pull asks for, Batch.
const fanoutBatchSetting = "ENVOY_FANOUT_BATCH"

// fanoutBatch is the Batch the run's replicas run with: the fanoutproto build's setting
// ENVOY_FANOUT_BATCH, which the driver passes to the program with the build's other settings, where
// it sets one, and fanoutproto's own default, scan.DefaultBatch, where it does not.
func fanoutBatch(builds []BuildSpec) (int, error) {
	for _, b := range builds {
		if b.Program != programFanout {
			continue
		}
		value, ok := b.Settings[fanoutBatchSetting]
		if !ok {
			break
		}
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("fanoutproto's %s %q is no count above 0", fanoutBatchSetting, value)
		}
		return n, nil
	}
	return scan.DefaultBatch, nil
}

// FullStoreStreamRead is one of fan-out's streams as the full-store guard reads it, its STREAM.INFO
// with deleted_details, before the phase's lowering edit and after the phase's settle: its first
// and last sequence and the sequences between them it no longer holds.
type FullStoreStreamRead struct {
	Stream   string    `json:"stream"`
	ReadAt   time.Time `json:"read_at"`
	FirstSeq uint64    `json:"first_seq"`
	LastSeq  uint64    `json:"last_seq"`
	Deleted  []uint64  `json:"deleted"`
}

// FullStoreGone is a stream's sequences gone during the full-store phase, and those of them a
// replica's request trace deleted, which the guard excuses on ENVOY_MAILBOXES alone.
type FullStoreGone struct {
	Stream  string   `json:"stream"`
	Gone    []uint64 `json:"gone"`
	Excused []uint64 `json:"excused"`
}

// fullStoreGuard is each stream's sequences gone between before and after: the deleted entries
// after lists and before did not, and every sequence below after's first that before still held,
// since a delete of a stream's oldest message moves its first sequence rather than listing it. It
// refuses, naming each, a gone sequence of ENVOY_MAILBOXES that traced, the sequences the replicas'
// traces deleted there, does not hold, and any gone sequence of ENVOY_NOTIFICATIONS, from which
// nothing may go.
func fullStoreGuard(before, after []FullStoreStreamRead, traced map[uint64]bool) ([]FullStoreGone, error) {
	var errs []error
	gone := make([]FullStoreGone, 0, len(after))
	for _, a := range after {
		i := slices.IndexFunc(before, func(b FullStoreStreamRead) bool { return b.Stream == a.Stream })
		if i < 0 {
			errs = append(errs, fmt.Errorf("the full-store guard read %s after the phase and not before it", a.Stream))
			continue
		}
		b := before[i]
		held := map[uint64]bool{}
		for _, seq := range b.Deleted {
			held[seq] = true
		}
		g := FullStoreGone{Stream: a.Stream, Gone: []uint64{}, Excused: []uint64{}}
		for seq := max(b.FirstSeq, 1); seq < a.FirstSeq; seq++ {
			if !held[seq] {
				g.Gone = append(g.Gone, seq)
			}
		}
		for _, seq := range a.Deleted {
			if !held[seq] {
				g.Gone = append(g.Gone, seq)
			}
		}
		slices.Sort(g.Gone)
		g.Gone = slices.Compact(g.Gone)
		for _, seq := range g.Gone {
			switch {
			case a.Stream == native.MailboxStream && traced[seq]:
				g.Excused = append(g.Excused, seq)
			case a.Stream == native.MailboxStream:
				errs = append(errs, fmt.Errorf("%s lost sequence %d during the full-store phase, which no replica's trace deleted", a.Stream, seq))
			default:
				errs = append(errs, fmt.Errorf("%s lost sequence %d during the full-store phase, and nothing may leave it", a.Stream, seq))
			}
		}
		gone = append(gone, g)
	}
	return gone, errors.Join(errs...)
}

// FullStoreDrain is the full-store phase's drain: when it ended, whether every partition's
// committed checkpoint, and on the read-once arm the router's, passed the last source stored
// before the raise, and the checkpoints read when it ended, the router's nil on the scan arm.
type FullStoreDrain struct {
	EndedAt     time.Time         `json:"ended_at"`
	Finished    bool              `json:"finished"`
	Checkpoints map[uint32]uint64 `json:"checkpoints"`
	Router      *uint64           `json:"router"`
}

// owes reports whether a delivery l that the phase's settle found with no frame is owed rather
// than lost: only where the drain did not finish, and its source is above the committed checkpoint
// of its recipient's partition of partitions, or above the router's, past which a source has no
// partition yet.
func (d FullStoreDrain) owes(l LostDelivery, partitions uint32) bool {
	if d.Finished {
		return false
	}
	if d.Router != nil && l.StreamSeq > *d.Router {
		return true
	}
	sid, _, _ := strings.Cut(l.SessionID, "/")
	return l.StreamSeq > d.Checkpoints[native.FanoutPartition(sid, partitions)]
}

// fullStoreSettleUntil is when the full-store phase's settle ends: the later of its drain's end and
// bound after the phase ended at ended.
func fullStoreSettleUntil(drain FullStoreDrain, ended time.Time, bound time.Duration) time.Time {
	if until := ended.Add(bound); until.After(drain.EndedAt) {
		return until
	}
	return drain.EndedAt
}
