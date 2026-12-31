package cievents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const (
	awaitedStream = 700
	awaitedRead   = 100
)

type awaitedRig struct {
	t    *testing.T
	pool *store.Pool
}

func newAwaitedRig(t *testing.T) awaitedRig {
	t.Helper()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', $1, 0, 'lane-control:1:event-fed', '{}', true, now())`, awaitedStream)
	rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, now(), now())`, envoybustest.DispatchCICopiesPosition, awaitedStream, awaitedRead)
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

func (r awaitedRig) storeStatus(guid, sha string, seq int64, age time.Duration) {
	r.t.Helper()
	r.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
		values ('octo-org/octo-repo', 1, $1, 'status', 91, 'ci/test', 0, $2, $3, $4, $5, now() - $6::interval)`,
		sha, guid, awaitedStream, seq, cievidence.CopiesStream, age)
}

func (r awaitedRig) debt(guid string) (d receiptDebt, passedOver bool) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_seq,
			coalesce(ci_receipt_exact_copy_seq(copy_seq, raw_seq), 0), delivery_guid, recovery_checked
		from ci_receipt_debts where delivery_guid = $1`, guid).Scan(&d.object.Repo, &d.object.HeadSHA, &d.object.Kind, &d.object.ID, &d.object.Name, &d.object.Attempt,
		&d.epoch, &d.rawSeq, &d.copySeq, &d.delivery, &passedOver); err != nil {
		r.t.Fatal(err)
	}
	return d, passedOver
}

func (r awaitedRig) lose(phase, reason string) {
	r.t.Helper()
	r.loseOf(awaitedStream, phase, reason)
}

func (r awaitedRig) loseOf(epoch int64, phase, reason string) {
	r.t.Helper()
	r.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason,
		request_retained_through, request_earliest_at, request_receipt_covered_at, request_receipt_covered_epoch, request_phase)
		values ($1, 40, 60, $2, now() - interval '1 day', now(), $3, $4, $2, now() - interval '1 day',
			case when $3 = 'ready' then now() end, case when $3 = 'ready' then $1::bigint + 1000 else 0 end, $3)`,
		epoch, awaitedRead, phase, reason)
}

func (r awaitedRig) park(guid string, reason string) {
	r.t.Helper()
	r.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 50, 'check_run', 'test', $2, $3, '{}', now())`, awaitedStream, guid, reason)
}

// Each uncovered receipt is either in the oldest unread head's age or in the count of those set
// aside, and one set aside hides no newer one that waits. Each one that the repair lists
// (receiptPage) and claims (claimExpiredReceipt) is in the age, and it takes none of those in the
// count. The claim by itself refuses each of those too, except one that the repair passed over, which
// only the list leaves out. A receipt stored before its copy stands at the copy that the stream
// accepted, and in no loss range while the stream accepted none.
func TestEachUncoveredReceiptIsAwaitedOrSetAside(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	step := &RepairStep{Pool: rig.pool, Publisher: &lanerepair.Publisher{RawStream: cievidence.CopiesStream}}
	const guid = "receipt"
	copyAt := func(epoch, seq int64, age time.Duration) {
		rig.store(guid, 91, epoch, seq, cievidence.CopiesStream, age)
	}
	receiptFirst := func(copySeq int64) {
		rig.exec(`update ci_receipt_debts set copy_seq = $1 where delivery_guid = $2`, copySeq, guid)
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
		{"lost, with a ready request window and incomplete proof", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.exec(`update ci_loss_recovery set phase='unknown', unknown_reason=$1`, CIReceiptWindowIncomplete)
		}, awaitedStream, 50, true, true},
		{"a proof-only range cannot recover an expired receipt", func() {
			copyAt(awaitedStream, 50, 13*time.Hour)
			rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
				values ($1,40,60,60,now() - interval '1 day',now(),'ready')`, awaitedStream)
		}, awaitedStream, 50, false, false},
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
		{"lost, a commit status whose object was claimed at another head", func() {
			rig.storeStatus("earlier", strings.Repeat("a", 40), 45, 2*time.Hour)
			rig.exec(`update ci_receipt_debts set claimed_through = 1000, answered_through = 45`)
			rig.storeStatus(guid, readerSHA, 50, 2*time.Hour)
			rig.lose("ready", "")
		}, awaitedStream, 50, true, true},
		{"lost at its accepted copy, its receipt stored before the range", func() {
			copyAt(awaitedStream, 30, 13*time.Hour)
			receiptFirst(50)
			rig.lose("ready", "")
		}, awaitedStream, 50, true, true},
		{"queued at its accepted copy, its receipt stored before the intake's position", func() {
			copyAt(awaitedStream, 50, 13*time.Hour)
			receiptFirst(150)
		}, awaitedStream, 150, true, false},
		{"queued at its accepted copy, another delivery's message parked at its receipt's sequence", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			receiptFirst(150)
			rig.park("another", ParkedPoison)
		}, awaitedStream, 150, true, false},

		{"lost, a commit status whose object was claimed at its head", func() {
			rig.storeStatus("earlier", readerSHA, 45, 2*time.Hour)
			rig.exec(`update ci_receipt_debts set claimed_through = 1000, answered_through = 45`)
			rig.storeStatus(guid, readerSHA, 50, time.Hour)
			rig.lose("ready", "")
		}, awaitedStream, 50, false, false},
		{"lost, a versioned status after an older release claimed its unversioned sibling", func() {
			rig.storeStatus("earlier", readerSHA, 45, 2*time.Hour)
			rig.exec(`update ci_receipt_debts set claimed_through = 1000, answered_through = 45`)
			rig.storeStatus(guid, readerSHA, 50, time.Hour)
			rig.exec(`update ci_receipt_debts set status_created_at = $1, status_id = 701 where delivery_guid = $2`, stamp(80), guid)
			rig.lose("ready", "")
		}, awaitedStream, 50, true, true},
		{"lost, and passed over by the repair", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("ready", "")
			rig.exec(`update ci_receipt_debts set recovery_checked = true`)
		}, awaitedStream, 50, false, false},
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
		{"lost, from an older stream", func() {
			copyAt(awaitedStream-1, 50, 2*time.Hour)
			rig.loseOf(awaitedStream-1, "ready", "")
		}, awaitedStream - 1, 50, false, false},
		{"lost in a range that nothing proves", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.lose("unknown", CIReceiptWindowIncomplete)
		}, awaitedStream, 50, false, false},
		{"lost, its receipt stored before its copy and no copy accepted", func() {
			copyAt(awaitedStream, 50, 13*time.Hour)
			receiptFirst(0)
			rig.lose("ready", "")
		}, awaitedStream, 50, false, false},
		{"read past, its message gone from the stream", func() { copyAt(awaitedStream, 50, 13*time.Hour) }, awaitedStream, 50, false, false},
		{"parked, its message not lost", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			rig.park(guid, ParkedPoison)
		}, awaitedStream, 50, false, false},
		{"read past, its message no valid JSON", func() {
			copyAt(awaitedStream, 50, 2*time.Hour)
			raw := deliveryRaw(t, "check_run", awaitedStream, 50, guid, `{}`)
			raw.Data = raw.Data[:len(raw.Data)-1]
			if results := applyCommitted(t, rig.pool, NewRegistry(), raw); results[0].Parked != ParkedUndecodable {
				t.Fatalf("the intake made %+v of a message that does not decode, want it parked", results[0])
			}
		}, awaitedStream, 50, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			rig.exec(`delete from ci_receipt_debts`)
			rig.exec(`delete from ci_loss_recovery`)
			rig.exec(`delete from ci_event_parked`)
			row.setUp()
			rig.store("newer", 99, awaitedStream, 160, cievidence.CopiesStream, 10*time.Minute)
			read, err := ReadCIReceipts(t.Context(), rig.pool)
			if err != nil {
				t.Fatal(err)
			}
			if !read.Serving || read.Oldest == nil {
				t.Fatalf("the read is serving %t with the oldest receipt %v, want the newer one at least", read.Serving, read.Oldest)
			}
			setAside := int64(1)
			if row.awaited {
				setAside = 0
			}
			if age := read.ReadAt.Sub(*read.Oldest); age > 30*time.Minute != row.awaited || read.SetAside != setAside {
				t.Errorf("the oldest awaited receipt is %v old and %d are set aside; want the receipt itself awaited %t, else the newer one of 10 minutes, and %d set aside",
					age, read.SetAside, row.awaited, setAside)
			}
			listed, err := step.receiptPage(t.Context(), row.epoch, row.seq, row.seq, lossPosition{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			// Let the claim itself judge whether the fixture range is ready.
			var authority lossAuthority
			if err := rig.pool.QueryRow(t.Context(), `select id, earliest_at, request_earliest_at from ci_loss_recovery
				where stream_epoch = $1`, row.epoch).Scan(&authority.id, &authority.earliest, &authority.requestEarliest); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			claimed := false
			if len(listed) == 1 && !listed[0].skippable {
				if claimed, err = step.claimExpiredReceipt(t.Context(), listed[0].receiptDebt, 1000, false, authority); err != nil {
					t.Fatal(err)
				}
			}
			if claimed != row.claimed {
				t.Errorf("the repair claims the receipt: %t, want %t", claimed, row.claimed)
			}
			if debt, passedOver := rig.debt(guid); !row.claimed && !passedOver {
				if claimed, err := step.claimExpiredReceipt(t.Context(), debt, 1000, false, authority); err != nil || claimed {
					t.Errorf("the claim by itself takes the receipt: %t, %v; want false", claimed, err)
				}
			}
		})
	}
}

func TestAReceiptIsAwaitedForAsLongAsTheStreamKeepsItsMessage(t *testing.T) {
	t.Parallel()
	for _, declared := range topology.Declared() {
		if declared.Stream != nil && declared.Stream.Name == cievidence.CopiesStream {
			if declared.Stream.MaxAge != copyRetention {
				t.Errorf("a receipt counts as awaited for %v, and the stream keeps its message for %v", copyRetention, declared.Stream.MaxAge)
			}
			return
		}
	}
	t.Fatalf("the topology declares no stream %s", cievidence.CopiesStream)
}

// While event-fed CI serves, with no reconcile pass, the oldest unread head on /metrics is the age of
// the oldest awaited receipt, and it falls as each is covered: by its message applied, by the
// repair's answer or by the lane's activation. An older receipt that nothing will cover is in the
// count beside it throughout.
func TestTheOldestUnreadHeadFollowsTheReceiptsWhileEventFedCIServes(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	registry := metrics.New()
	sampler := store.NewDBSampler(rig.pool, registry, 20*time.Millisecond, ReadCIReceipts)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); sampler.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	serves := func(what string, from, to, setAside int64) (served int64) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			scrape := httptest.NewRecorder()
			registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			aside, found := int64(0), 0
			for line := range strings.Lines(scrape.Body.String()) {
				aged, _ := fmt.Sscanf(line, store.CIOldestUnreadHeadMetric+" %d", &served)
				counted, _ := fmt.Sscanf(line, store.CIReceiptsSetAsideMetric+" %d", &aside)
				found += aged + counted
			}
			return fmt.Sprintf("%d samples: age %d, %d set aside", found, served, aside),
				found == 2 && served >= from && served <= to && aside == setAside
		})
		return served
	}
	const hour = 3600

	rig.store("of-an-older-stream", 94, awaitedStream-1, 5, cievidence.CopiesStream, 20*time.Hour)
	rig.store("oldest", 91, awaitedStream, 50, cievidence.CopiesStream, 5*time.Hour)
	rig.lose("ready", "")
	rig.store("applied", 92, awaitedStream, 150, cievidence.CopiesStream, 3*time.Hour)
	first := serves("the age of the oldest of two receipts", 5*hour, 5*hour+600, 1)
	serves("that age to rise", first+1, 5*hour+600, 1)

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
	serves("the other receipt's age once the repair answers the oldest", 3*hour, 3*hour+600, 1)

	handler := Handler{Kind: "check_run", Effect: "ci_check_run", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) { return Applied{}, nil }}
	applyCommitted(t, rig.pool, NewRegistry(handler), deliveryRaw(t, "check_run", awaitedStream, 150, "applied", `{}`))
	serves("0 once the other's message is applied", 0, 0, 1)

	rig.store("before-the-lane", 93, awaitedStream, 7, testnatsstream.NotificationsStream, time.Hour)
	serves("the age of a receipt stored before the lane", hour, hour+600, 1)
	rig.exec(`update ci_lane_controls set stream_seq = 8`)
	rig.exec(`insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery) values (1, 'octo-org/octo-repo', $1, now(), 'covers')`, readerSHA)
	serves("0 once the lane's activation covers its head", 0, 0, 1)
}
