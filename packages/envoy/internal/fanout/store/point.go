package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
)

const (
	pointTTL       = 24 * time.Hour
	hourlyPointTTL = 96 * time.Hour
)

// PointKey is the key of envoy_fanout that holds partition's recovery point of minute, a count of
// minutes since the Unix epoch on its owner's clock: point.<partition>.<mailboxes>.<source>.
// <covered>.<minute>, mailboxes the identity of ENVOY_MAILBOXES the point's checkpoint names, source
// the identity of ENVOY_NOTIFICATIONS its head is a sequence of, each written as the first 16
// hexadecimal digits of its SHA-256, and covered its covered copy sequence, 0 for none (Recovery
// points in the package comment).
func PointKey(partition uint32, mailboxes, source string, covered uint64, minute int64) string {
	return pointPrefix(partition, mailboxes) + identityToken(source) + "." + strconv.FormatUint(covered, 10) + "." + strconv.FormatInt(minute, 10)
}

func pointPrefix(partition uint32, mailboxes string) string {
	return "point." + listenerwire.PartitionToken(partition) + "." + identityToken(mailboxes) + "."
}

func identityToken(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:8])
}

type recoveryPoint struct {
	SourceStart      uint64 `json:"source_start"`
	OpenCopyFloorSeq uint64 `json:"open_copy_floor_seq,omitempty"`
}

func encodePoint(p recoveryPoint) []byte {
	out := strconv.AppendUint([]byte(`{"source_start":`), p.SourceStart, 10)
	if p.OpenCopyFloorSeq != 0 {
		out = strconv.AppendUint(append(out, `,"open_copy_floor_seq":`...), p.OpenCopyFloorSeq, 10)
	}
	return append(out, '}')
}

type pointHead struct {
	mailboxes, source string
	covered           uint64
	value             recoveryPoint
}

func headOf(c listenerwire.FanoutCheckpoint) (pointHead, bool) {
	if c.MailboxStreamID == "" {
		return pointHead{}, false
	}
	head := pointHead{mailboxes: c.MailboxStreamID, source: c.SourceStreamID, value: recoveryPoint{SourceStart: c.SourceSeq}}
	if c.CoveredCopySeq != nil {
		head.covered = *c.CoveredCopySeq
	}
	if open := c.OpenRebuild; open != nil {
		start := open.After
		if open.Progress != nil && *open.Progress > start {
			start = *open.Progress
		}
		if open.StreamID != head.source || start < head.value.SourceStart {
			head.source, head.value.SourceStart = open.StreamID, start
		}
		if c.OpenCopyFloorSeq != nil {
			head.value.OpenCopyFloorSeq = *c.OpenCopyFloorSeq
		}
	}
	return head, true
}

func (o *Owner) pointLocked(head *pointHead, now time.Time) (batchEntry, bool) {
	minute := now.Unix() / 60
	if head == nil || o.pointed && minute == o.pointMinute {
		return batchEntry{}, false
	}
	ttl := pointTTL
	if !o.pointed || minute/60 != o.pointMinute/60 {
		ttl = hourlyPointTTL
	}
	return batchEntry{
		key:    PointKey(o.cfg.Partition, head.mailboxes, head.source, head.covered, minute),
		value:  encodePoint(head.value),
		header: map[string][]string{jetstream.MsgTTLHeader: {ttl.String()}},
	}, true
}

func (o *Owner) notePointLocked(now time.Time) {
	o.pointed, o.pointMinute = true, now.Unix()/60
}

func (o *Owner) storePointLocked(ctx context.Context) error {
	now := o.clock.Now()
	entry, due := o.pointLocked(o.head, now)
	if !due {
		return nil
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return err
	}
	if err := o.commitOwnedLocked(ctx, "store the recovery point", []batchEntry{entry}); err != nil {
		return err
	}
	o.notePointLocked(now)
	return nil
}
