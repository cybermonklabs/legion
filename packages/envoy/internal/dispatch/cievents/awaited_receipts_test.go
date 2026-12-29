//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	awaitedStream = 700
	awaitedRead   = 100
)

type awaitedRig struct {
	t    *testing.T
	pool *store.Pool
}

// newAwaitedRig opens a database whose event-fed CI serves and whose copy intake has read to
// awaitedRead.
func newAwaitedRig(t *testing.T) awaitedRig {
	t.Helper()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', $1, 0, 'lane-control:1:event-fed', '{}', true, now())`, awaitedStream)
	rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, now(), now())`, bus.DispatchCICopiesPosition, awaitedStream, awaitedRead)
	return rig
}

func (r awaitedRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), statement, args...); err != nil {
		r.t.Fatalf("%s: %v", statement, err)
	}
}

func (r awaitedRig) store(guid string, object, epoch, seq int64, stream string, age time.Duration) {
	r.t.Helper()
	r.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
		values ('octo-org/octo-repo', 1, $1, 'check_run', $2, '', 0, $3, $4, $5, $6, now() - $7::interval)`,
		readerSHA, object, guid, epoch, seq, stream, age)
}

func (r awaitedRig) lose(phase, reason string) {
	r.t.Helper()
	r.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
		values ($1, 40, 60, $2, now() - interval '1 day', now(), $3, $4)`, awaitedStream, awaitedRead, phase, reason)
}

func (r awaitedRig) park(guid string, reason string) {
	r.t.Helper()
	r.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 50, 'check_run', 'test', $2, $3, '{}', now())`, awaitedStream, guid, reason)
}

// Each uncovered receipt is either in the oldest unread head's age or in the count of those set
// aside. Each one that the repair's own claim (claimExpiredReceipt) takes is in the age, and the
// claim takes none of those in the count.
func TestEachUncoveredReceiptIsAwaitedOrSetAside(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	step := &RepairStep{Pool: rig.pool, Publisher: &lanerepair.Publisher{RawStream: cievidence.CopiesStream}}
	const guid = "receipt"
	copyAt := func(epoch, seq int64, age time.Duration) {
		rig.store(guid, 91, epoch, seq, cievidence.CopiesStream, age)
	}
	for _, row := range []struct {
		name             string
		setUp            func()
		epoch, seq       int64
		awaited, claimed bool
	}{
		{"queued", func() { copyAt(awaitedStream, 150, 2*time.Hour) }, awaitedStream, 150, true, false},
		{"queued for longer than the stream keeps its message", func() { copyAt(awaitedStream, 150, 13*time.Hour) }, awaitedStream, 150, true, false},
		{"read past, its message still in the stream", func() { copyAt(awaitedStream, 50, 2*time.Hour) }, awaitedStream, 50, true, false},
		{"lost, and the repair may read it", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
		}, awaitedStream, 50, true, true},
		{"lost, and the repair waits for the receipts", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("waiting", "")
		}, awaitedStream, 50, true, false},
		{"from before a lost range, and the repair may read it", func() {
			copyAt(awaitedStream, 30, 13*time.Hour)
			rig.lose("ready", "")
		}, awaitedStream, 30, true, true},
		{"lost, its message parked as poison", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.park(guid, ParkedPoison)
		}, awaitedStream, 50, true, true},
		{"parked for a lock conflict, for the intake to replay", func() {
			copyAt(awaitedStream, 50, 13*time.Hour)
			rig.park(guid, ParkedLockConflict)
		}, awaitedStream, 50, true, false},
		{"lost, its message parked for a lock conflict", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.park(guid, ParkedLockConflict)
		}, awaitedStream, 50, true, false},
		{"from an older stream, parked for a lock conflict", func() {
			copyAt(awaitedStream-1, 150, 2*time.Hour)
			rig.park(guid, ParkedLockConflict)
		}, awaitedStream - 1, 150, true, false},

		{"parked with no handler", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.park(guid, ParkedNoHandler)
		}, awaitedStream, 50, false, false},
		{"claimed, and no usable answer came", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.exec(`update ci_receipt_debts set claimed_through = 1000`)
		}, awaitedStream, 50, false, false},
		{"stored after its object was claimed", func() {
			rig.store("earlier", 91, awaitedStream, 45, cievidence.CopiesStream, 2*time.Hour)
			rig.exec(`update ci_receipt_debts set claimed_through = 1000, answered_through = 45`)
			copyAt(awaitedStream, 50, time.Hour)
			rig.lose("ready", "")
		}, awaitedStream, 50, false, false},
		{"from an older stream", func() { copyAt(awaitedStream-1, 150, 2*time.Hour) }, awaitedStream - 1, 150, false, false},
		{"lost in a range that nothing proves", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("unknown", CIReceiptWindowIncomplete)
		}, awaitedStream, 50, false, false},
		{"from before a range that nothing proves", func() {
			copyAt(awaitedStream, 30, 2*time.Hour)
			rig.lose("unknown", CIReceiptWindowIncomplete)
		}, awaitedStream, 30, false, false},
		{"read past, its message gone from the stream", func() { copyAt(awaitedStream, 50, 13*time.Hour) }, awaitedStream, 50, false, false},
		{"parked, its message not lost", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.park(guid, ParkedPoison)
		}, awaitedStream, 50, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			rig.exec(`delete from ci_receipt_debts`)
			rig.exec(`delete from ci_loss_recovery`)
			rig.exec(`delete from ci_event_parked`)
			row.setUp()
			read, err := ReadCIReceipts(t.Context(), rig.pool)
			if err != nil {
				t.Fatal(err)
			}
			setAside := int64(1)
			if row.awaited {
				setAside = 0
			}
			if !read.Serving || (read.Oldest != nil) != row.awaited || read.SetAside != setAside {
				t.Errorf("the read is serving %t, oldest %v, %d set aside; want the receipt awaited %t and %d set aside",
					read.Serving, read.Oldest, read.SetAside, row.awaited, setAside)
			}
			claimed, err := step.claimExpiredReceipt(t.Context(), receiptDebt{
				object: lanerepair.Object{Kind: "check_run", Repo: "octo-org/octo-repo", HeadSHA: readerSHA, ID: 91},
				epoch:  row.epoch, rawSeq: row.seq, delivery: guid,
			}, 1000, false)
			if err != nil || claimed != row.claimed {
				t.Errorf("the repair's claim took the receipt: %t (%v), want %t", claimed, err, row.claimed)
			}
		})
	}
}

// A claim is of one version of a commit status, so a receipt that names a newer one is still awaited.
func TestAReceiptOfANewerStatusVersionIsAwaited(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	step := &RepairStep{Pool: rig.pool, Publisher: &lanerepair.Publisher{RawStream: cievidence.CopiesStream}}
	rig.lose("ready", "")
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	debt := func(guid string, seq int64, created time.Time) receiptDebt {
		rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at, status_created_at)
			values ('octo-org/octo-repo', 1, $1, 'status', 0, 'build', 0, $2, $3, $4, $5, now() - interval '2 hours', $6)`,
			readerSHA, guid, awaitedStream, seq, cievidence.CopiesStream, created)
		return receiptDebt{object: lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: "octo-org/octo-repo", HeadSHA: readerSHA, Name: "build"},
			epoch: awaitedStream, rawSeq: seq, delivery: guid, statusCreated: &created}
	}
	for _, status := range []struct {
		name     string
		debt     receiptDebt
		setAside int64
	}{
		{"the first status", debt("first", 45, created), 1},
		{"a newer status", debt("newer", 50, created.Add(time.Minute)), 2},
	} {
		if read, err := ReadCIReceipts(t.Context(), rig.pool); err != nil || read.Oldest == nil {
			t.Fatalf("before the repair claims %s, the read awaits no receipt: %+v, %v", status.name, read, err)
		}
		if claimed, err := step.claimExpiredReceipt(t.Context(), status.debt, 1000, false); err != nil || !claimed {
			t.Fatalf("the repair's claim took %s: %t, %v; want true", status.name, claimed, err)
		}
		if read, err := ReadCIReceipts(t.Context(), rig.pool); err != nil || read.SetAside != status.setAside || (read.Oldest == nil) != (status.setAside == 2) {
			t.Fatalf("once the repair claimed %s, the read is %+v, %v; want %d set aside", status.name, read, err, status.setAside)
		}
	}
}

// While event-fed CI serves, with no reconcile pass, the oldest unread head on /metrics is the age of
// the oldest awaited receipt, and it falls as each is covered: by its message applied, by the
// repair's answer or by the lane's activation.
func TestTheOldestUnreadHeadFollowsTheReceiptsWhileEventFedCIServes(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	registry := metrics.New()
	sampler := store.NewDBSampler(rig.pool, registry, 20*time.Millisecond)
	sampler.CIReceipts = ReadCIReceipts
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); sampler.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	serves := func(what string, from, to int64) (served int64) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			text := string(registry.Text(store.CIOldestUnreadHeadMetric))
			for line := range strings.Lines(text) {
				if n, _ := fmt.Sscanf(line, store.CIOldestUnreadHeadMetric+" %d", &served); n == 1 {
					return text, served >= from && served <= to
				}
			}
			return text, false
		})
		return served
	}
	const hour = 3600

	rig.store("oldest", 91, awaitedStream, 50, cievidence.CopiesStream, 5*time.Hour)
	rig.lose("ready", "")
	rig.store("applied", 92, awaitedStream, 150, cievidence.CopiesStream, 3*time.Hour)
	first := serves("the age of the oldest of two receipts", 5*hour, 5*hour+600)
	serves("that age to rise", first+1, 5*hour+600)

	rig.exec(`update ci_receipt_debts set claimed_through = 60 where delivery_guid = 'oldest'`)
	if err := pgx.BeginFunc(t.Context(), rig.pool, func(tx pgx.Tx) error {
		return finishReceipt(t.Context(), tx, Message{StreamEpoch: 1, StreamSeq: 1, Repair: &contracts.CIRepair{
			Reason: contracts.RepairOverdue, Need: receiptNeed, Kind: "check_run", Repo: "octo-org/octo-repo", HeadSHA: readerSHA,
			ObjectID: 91, Status: 200, BoundaryEpoch: awaitedStream, Boundary: 60,
			Body: fmt.Appendf(nil, `{"id":91,"head_sha":%q,"status":"completed"}`, readerSHA),
		}}, []Applied{{Repo: "octo-org/octo-repo", SHA: readerSHA}})
	}); err != nil {
		t.Fatal(err)
	}
	serves("the other receipt's age once the repair answers the oldest", 3*hour, 3*hour+600)

	handler := Handler{Kind: "check_run", Effect: "ci_check_run", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) { return Applied{}, nil }}
	applyCommitted(t, rig.pool, NewRegistry(handler), deliveryRaw(t, "check_run", awaitedStream, 150, "applied", `{}`))
	serves("0 once the other's message is applied", 0, 0)

	rig.store("before-the-lane", 93, awaitedStream, 7, bus.Stream, time.Hour)
	serves("the age of a receipt stored before the lane", hour, hour+600)
	rig.exec(`update ci_lane_controls set stream_seq = 8`)
	rig.exec(`insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery) values (1, 'octo-org/octo-repo', $1, now(), 'covers')`, readerSHA)
	serves("0 once the lane's activation covers its head", 0, 0)
}
