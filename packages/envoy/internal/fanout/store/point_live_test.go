//go:build natslive

package store_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// pointClock is an owner's clock whose time the test sets, and whose waits run on the wall clock.
type pointClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *pointClock) clock() clock.Clock { return clocktest.WithNow(clock.Real(), c.now) }

func (c *pointClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *pointClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// pointKeyOf is the key of partition's recovery point of minute, as the store's package comment
// states it: point.<partition>.<mailboxes>.<source>.<covered>.<minute>, each identity the first 16
// hexadecimal digits of its SHA-256, and minute the minutes since the Unix epoch.
func pointKeyOf(partition uint32, mailboxes, source string, covered uint64, at time.Time) string {
	m, s := sha256.Sum256([]byte(mailboxes)), sha256.Sum256([]byte(source))
	return fmt.Sprintf("point.%s.%s.%s.%d.%d", listenerwire.PartitionToken(partition), hex.EncodeToString(m[:8]), hex.EncodeToString(s[:8]), covered, at.Unix()/60)
}

// storedPoint is a recovery point as envoy_fanout's leader holds it: its Nats-TTL and the sequences
// its value carries.
type storedPoint struct {
	TTL   string
	Start uint64 `json:"source_start"`
	Floor uint64 `json:"open_copy_floor_seq"`
}

// pointSubjects are the subjects of partition's recovery points in envoy_fanout's stream, in
// ascending order, listed at its leader.
func (w *world) pointSubjects(t *testing.T, partition uint32) []string {
	t.Helper()
	status, err := w.ops.Leader(stateStream).StreamStatus(testnats.Context(t), stateStream, stateSubject("point."+listenerwire.PartitionToken(partition)+".>"))
	if err != nil {
		t.Fatalf("list partition %d's recovery points: %v", partition, err)
	}
	return slices.Sorted(maps.Keys(status.Subjects))
}

// points are partition's recovery points, by key, read at envoy_fanout's leader.
func (w *world) points(t *testing.T, partition uint32) map[string]storedPoint {
	t.Helper()
	leader := w.ops.Leader(stateStream)
	status, err := leader.StreamStatus(testnats.Context(t), stateStream, stateSubject("point."+listenerwire.PartitionToken(partition)+".>"))
	if err != nil {
		t.Fatalf("list partition %d's recovery points: %v", partition, err)
	}
	out := map[string]storedPoint{}
	for subject := range status.Subjects {
		msg, err := leader.LastBySubject(testnats.Context(t), stateStream, subject)
		if err != nil {
			t.Fatalf("read the recovery point %s: %v", subject, err)
		}
		var p storedPoint
		if err := json.Unmarshal(msg.Data, &p); err != nil {
			t.Fatalf("decode the recovery point %s, %q: %v", subject, msg.Data, err)
		}
		p.TTL = natsgo.Header(msg.Header).Get("Nats-TTL")
		out[strings.TrimPrefix(subject, stateSubject(""))] = p
	}
	return out
}

// lastOn is the sequence of subject's newest message in stream, read at its leader.
func (w *world) lastOn(t *testing.T, stream, subject string) uint64 {
	t.Helper()
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	if err != nil {
		t.Fatalf("read %s's newest message in %s: %v", subject, stream, err)
	}
	return msg.Sequence
}

// A partition's owner stores one recovery point in each minute of its clock in which it commits:
// in the checkpoint's own state batch, or, where nothing is pending, alone at its checkpoint tick.
// The point names the checkpoint's mailbox identity, its source identity and its covered copy
// sequence in its key, and carries the head the rebuild starts after, the checkpoint's source or an
// open rebuild's progress where that is lower, and the open rebuild's floor. A held session moves no
// point's head. Each point is kept a day, and the first of each hour four days.
func TestEachMinuteOfAnOwnersClockStoresOneRecoveryPointKeptADayAndTheFirstOfEachHourFourDays(t *testing.T) {
	w := startWorld(t)
	at := &pointClock{at: time.Date(2026, 12, 25, 10, 58, 30, 0, time.UTC)}
	cfg := config(0, holderA)
	cfg.Clock = at.clock()
	owner, _, _ := w.acquire(t, 0, cfg)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	seq := func(n uint64) *uint64 { return &n }
	commit := func(c listenerwire.FanoutCheckpoint) {
		t.Helper()
		c.SourceStreamID, c.MailboxStreamID = notifications, mailboxes
		if err := owner.Advance(testnats.Context(t), c, nil); err != nil {
			t.Fatalf("advance to the checkpoint at %d: %v", c.SourceSeq, err)
		}
		if err := owner.Checkpoint(testnats.Context(t)); err != nil {
			t.Fatalf("commit the checkpoint at %d: %v", c.SourceSeq, err)
		}
	}
	quiet := func() {
		t.Helper()
		if err := owner.Checkpoint(testnats.Context(t)); err != nil {
			t.Fatalf("the checkpoint tick of a quiet partition: %v", err)
		}
	}

	first := at.now()
	commit(listenerwire.FanoutCheckpoint{SourceSeq: 5, CoveredCopySeq: seq(40)})
	at.set(time.Date(2026, 12, 25, 10, 58, 50, 0, time.UTC))
	commit(listenerwire.FanoutCheckpoint{SourceSeq: 6, CoveredCopySeq: seq(41)})
	held := time.Date(2026, 12, 25, 10, 59, 10, 0, time.UTC)
	at.set(held)
	commit(listenerwire.FanoutCheckpoint{SourceSeq: 8, CoveredCopySeq: seq(45), LowestHeldStreamID: notifications, LowestHeldSeq: seq(7)})
	hour := time.Date(2026, 12, 25, 11, 0, 5, 0, time.UTC)
	at.set(hour)
	quiet()
	at.set(time.Date(2026, 12, 25, 11, 0, 40, 0, time.UTC))
	commit(listenerwire.FanoutCheckpoint{
		SourceSeq: 9, CoveredCopySeq: seq(50), OpenCopyFloorSeq: seq(20),
		OpenRebuild: &listenerwire.FanoutOpenRebuild{StreamID: notifications, After: 3, Progress: seq(4), RecoveryIDs: []string{"restore-1"}},
	})
	rebuilding := time.Date(2026, 12, 25, 11, 1, 0, 0, time.UTC)
	at.set(rebuilding)
	quiet()

	const day, fourDays = "24h0m0s", "96h0m0s"
	want := map[string]storedPoint{
		pointKeyOf(0, mailboxes, notifications, 40, first):      {TTL: fourDays, Start: 5},
		pointKeyOf(0, mailboxes, notifications, 45, held):       {TTL: day, Start: 8},
		pointKeyOf(0, mailboxes, notifications, 45, hour):       {TTL: fourDays, Start: 8},
		pointKeyOf(0, mailboxes, notifications, 50, rebuilding): {TTL: day, Start: 4, Floor: 20},
	}
	if got := w.points(t, 0); !maps.Equal(got, want) {
		t.Fatalf("partition 0's recovery points are\n  %+v\nwant\n  %+v", got, want)
	}
}

// Each checkpoint of a scanning owner covers the newest write of its partition in ENVOY_MAILBOXES,
// and a held session moves no recovery point's head. Partition 1's routed owner A copies s1 and
// commits: the checkpoint covers s1's copy, the partition's newest write, and the minute's point
// starts after s1. A holds the session at s1+1, decides s2 and commits: the checkpoint names the
// held pair and no open-copy floor, and the point starts after s2. Owner B takes the partition over:
// its first checkpoints cover the mailbox-fence version B installed, newer than any copy.
func TestTheCheckpointCoversThePartitionsNewestWriteAndAHeldSessionMovesNoPointsHead(t *testing.T) {
	w := startWorld(t)
	at := &pointClock{at: time.Date(2026, 12, 25, 10, 58, 30, 0, time.UTC)}
	withClock := func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	}
	o := confirmingOwnerOf(t, w, withClock)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	commit := func(owner *scan.Partition) listenerwire.FanoutCheckpoint {
		t.Helper()
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatalf("commit partition 1: %v", err)
		}
		cp, ok := w.checkpoint(t, 1)
		if !ok {
			t.Fatal("partition 1 holds no checkpoint")
		}
		return cp
	}
	covers := func(cp listenerwire.FanoutCheckpoint, want uint64, what string) {
		t.Helper()
		if cp.CoveredCopySeq == nil {
			t.Fatalf("%s: partition 1's checkpoint covers no sequence, want %s at %d", what, what, want)
		}
		if *cp.CoveredCopySeq != want {
			t.Fatalf("%s: partition 1's checkpoint covers %d, want %s at %d", what, *cp.CoveredCopySeq, what, want)
		}
	}
	point := func(covered uint64, minute time.Time, want storedPoint) {
		t.Helper()
		key := pointKeyOf(1, mailboxes, notifications, covered, minute)
		got, ok := w.points(t, 1)[key]
		if !ok || got != want {
			t.Fatalf("partition 1's point %s is %+v (present %t), want %+v", key, got, ok, want)
		}
	}

	s1 := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	copied := w.lastOn(t, native.MailboxStream, mailbox)
	copiedAt := time.Date(2026, 12, 25, 10, 59, 10, 0, time.UTC)
	at.set(copiedAt)
	covers(commit(o.owner), copied, "s1's copy")
	point(copied, copiedAt, storedPoint{TTL: "24h0m0s", Start: s1})

	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: s1 + 1}, at.now())
	s2 := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s2)
	heldAt := time.Date(2026, 12, 25, 11, 0, 10, 0, time.UTC)
	at.set(heldAt)
	cp := commit(o.owner)
	if cp.LowestHeldSeq == nil || *cp.LowestHeldSeq != s1+1 || cp.OpenCopyFloorSeq != nil {
		t.Fatalf("while the session is held from s1+1 at %d, the checkpoint names the held seq %v and the open-copy floor %v; want %d and none", s1+1, cp.LowestHeldSeq, cp.OpenCopyFloorSeq, s1+1)
	}
	covers(cp, copied, "s1's copy")
	point(copied, heldAt, storedPoint{TTL: "96h0m0s", Start: s2})

	o.owner.Close()
	conn, proxy := w.rig.ConnectFanout(t, 1)
	b, err := scan.ActivateRouted(ctx, conn, withClock(routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL()))), 1)
	if err != nil {
		t.Fatalf("activate partition 1 as %s: %v", holderB, err)
	}
	t.Cleanup(b.Close)
	fence := w.lastOn(t, native.MailboxStream, native.MailboxFenceSubject(1))
	if fence <= copied {
		t.Fatalf("B's mailbox-fence version at %d is not past s1's copy at %d", fence, copied)
	}
	covers(commit(b), fence, "B's mailbox-fence version")
}
