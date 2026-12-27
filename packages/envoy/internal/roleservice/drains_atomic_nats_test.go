//go:build unix

package roleservice

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type pendingAtomicNATSAttempt struct {
	batch  rolelease.Batch
	cancel context.CancelFunc
}

type pendingAtomicNATSGateStore struct {
	rolelease.Bucket
	t       *testing.T
	ready   chan<- pendingAtomicNATSAttempt
	release <-chan struct{}
}

func (s pendingAtomicNATSGateStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if !pendingAtomicClearBatch(s.t, batch) {
		return s.Bucket.Apply(ctx, batch)
	}
	writeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case s.ready <- pendingAtomicNATSAttempt{batch: batch, cancel: cancel}:
	case <-ctx.Done():
		return rolelease.Applied{}, ctx.Err()
	}
	select {
	case <-s.release:
		return s.Bucket.Apply(writeCtx, batch)
	case <-ctx.Done():
		return rolelease.Applied{}, ctx.Err()
	}
}

func TestPendingDrainAtomicNATSReplicasLostClearAcknowledgement(t *testing.T) {
	r := newPendingNATSRig(t, native.DeadLetterReason{Kind: "unsupported_input"}, true)
	entry, original := r.record(t)
	original.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{
		Session: "ses_holder", Process: "holder-process", State: rolelease.HolderLive,
	}}
	body, err := rolelease.EncodeAdmissionRecord(r.key, rolelease.AdmissionRecord{Send: &original})
	if err != nil {
		t.Fatal(err)
	}
	r.apply(t, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition},
		rolelease.UpdateOp(r.key, body, entry.Revision)))
	_, r.original = r.record(t)
	payload := r.raw(t, 1, 1)
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatal(err)
	}
	leaseBefore, lease := r.lease(t)
	recordBefore, record := r.record(t)
	wantRecord := r.original
	wantRecord.WakePending, wantRecord.WakeID = false, ""
	state := lease.Active.Projects["INFRA"]
	if state.Handled != 1 || !reflect.DeepEqual(state.Pending, r.installed.Active.Projects["INFRA"].Pending) ||
		!reflect.DeepEqual(record, wantRecord) || record.Answer == nil || record.AnsweredAt.IsZero() || r.tails(t)[2] != 2 {
		t.Fatalf("wake-before-notice setup changed the pending decision or selected answer: lease=%+v record=%+v", lease, record)
	}
	deadLetter, wake := r.letter(t, 1), r.raw(t, 2, 2)
	if wake.Subject != bus.LegionWakeTopic || wake.Header.Get(native.HeaderNatsMsgID) != r.original.WakeID {
		t.Fatalf("original wake identity changed: %+v", wake)
	}

	first, firstDriver, firstConn := r.engine, r.driver, r.conn
	r.start(t, r.url)
	if firstConn == r.conn || firstDriver == r.driver {
		t.Fatal("replicas share a physical connection or generation driver")
	}
	firstGeneration, firstReady := firstDriver.State()
	secondGeneration, secondReady := r.driver.State()
	if !firstReady || !secondReady || !firstGeneration.Serving() || !secondGeneration.Serving() ||
		firstGeneration.Copy.Token != secondGeneration.Copy.Token {
		t.Fatalf("replicas are not serving the same generation: first=%+v second=%+v", firstGeneration, secondGeneration)
	}

	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	replicas := [2]*Engine{first, r.engine}
	var ready [2]chan pendingAtomicNATSAttempt
	var release [2]chan struct{}
	var applied, answered [2]chan error
	var reads [2]map[string]int
	for i, engine := range replicas {
		ready[i] = make(chan pendingAtomicNATSAttempt, 1)
		release[i] = make(chan struct{})
		applied[i], answered[i] = make(chan error, 1), make(chan error, 1)
		reads[i] = make(map[string]int)
		engine.cfg.Store = pendingAtomicObservedStore{
			Bucket: pendingAtomicNATSGateStore{Bucket: engine.cfg.Store, t: t, ready: ready[i], release: release[i]},
			reads:  reads[i],
			afterApply: func(batch rolelease.Batch, err error) {
				if pendingAtomicClearBatch(t, batch) {
					clear(reads[i])
					applied[i] <- err
				}
			},
		}
	}
	go func() { answered[0] <- replicas[0].Pass(ctx) }()
	winner := testwait.Receive(t, "the first replica's clear before its native atomic write", ready[0])
	go func() { answered[1] <- replicas[1].Pass(ctx) }()
	competitor := testwait.Receive(t, "the competing replica's clear from pre-clear reads", ready[1])
	for i, attempt := range []pendingAtomicNATSAttempt{winner, competitor} {
		if len(attempt.batch.Ops) != 2 || rolelease.ClassOf(attempt.batch.Kinds...) != rolelease.Settling {
			t.Fatalf("replica %d split the settling batch: %+v", i, attempt.batch)
		}
		revisions := map[string]uint64{r.leaseKey: leaseBefore.Revision, r.key: recordBefore.Revision}
		for _, op := range attempt.batch.Ops {
			revision, ok := revisions[op.Key]
			if !ok || op.Op != rolelease.OpUpdate || op.Revision != revision {
				t.Fatalf("replica %d did not condition both keys on pre-clear reads: op=%+v want=%v", i, op, revisions)
			}
			delete(revisions, op.Key)
		}
		if reads[i][r.leaseKey] == 0 || reads[i][r.key] == 0 {
			t.Fatalf("replica %d did not read both pre-clear keys: %v", i, reads[i])
		}
	}
	if !reflect.DeepEqual(winner.batch, competitor.batch) {
		t.Fatalf("replicas chose different clears of the same refusal: first=%+v second=%+v", winner.batch, competitor.batch)
	}
	leaseHeld, _ := r.lease(t)
	recordHeld, _ := r.record(t)
	if !reflect.DeepEqual(leaseHeld, leaseBefore) || !reflect.DeepEqual(recordHeld, recordBefore) {
		t.Fatalf("a parked replica changed a pre-clear key: lease=%+v record=%+v", leaseHeld, recordHeld)
	}
	r.notice(t, 3)
	notice := r.raw(t, 2, 3)
	before := r.tails(t)
	if before[1] != 1 || before[2] != 3 {
		t.Fatalf("competing drains duplicated a durable copy or notification: %v", before)
	}
	held := r.proxy.WithholdPublishAck("KV_"+rolelease.LeaseBucket, before[0]+2)
	defer held.Release()
	close(release[0])
	select {
	case <-held.Held():
	case err := <-applied[0]:
		t.Fatalf("native atomic clear answered before its acknowledgement was withheld: %v", err)
	case err := <-answered[0]:
		t.Fatalf("first drain ended before its native atomic acknowledgement was withheld: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	leaseCommitted, settledLease := r.lease(t)
	recordCommitted, settledRecord := r.record(t)
	state.Pending = nil
	lease.Active.Projects["INFRA"] = state
	wantRecord.State = rolelease.SendSettled
	wantRecord.Decision = pendingTestDecision(*r.installed.Active.Projects["INFRA"].Pending)
	committed := r.tails(t)
	if !reflect.DeepEqual(settledLease, lease) || !reflect.DeepEqual(settledRecord, wantRecord) ||
		committed != ([3]uint64{before[0] + 2, 1, 3}) ||
		leaseCommitted.Revision != before[0]+1 || recordCommitted.Revision != before[0]+2 {
		t.Fatalf("native commit exposed half a clear or changed preserved fields: lease=%+v want=%+v record=%+v want=%+v tails=%v", settledLease, lease, settledRecord, wantRecord, committed)
	}

	winner.cancel()
	if err := testwait.Receive(t, "the real atomic adapter after cancellation of its withheld acknowledgement", applied[0]); !errors.Is(err, rolelease.ErrAnswerLost) {
		t.Fatalf("committed native batch with a lost acknowledgement=%v, want ErrAnswerLost", err)
	}
	close(release[1])
	if err := testwait.Receive(t, "the real store's rejection of the competing stale atomic batch", applied[1]); !errors.Is(err, rolelease.ErrConditionFailed) {
		t.Fatalf("competing stale batch answer=%v, want ErrConditionFailed", err)
	}
	leaseRejected, _ := r.lease(t)
	recordRejected, _ := r.record(t)
	if !reflect.DeepEqual(leaseRejected, leaseCommitted) || !reflect.DeepEqual(recordRejected, recordCommitted) || r.tails(t) != committed {
		t.Fatalf("stale atomic compare changed a key or stream: lease=%+v record=%+v tails=%v", leaseRejected, recordRejected, r.tails(t))
	}
	for i := range replicas {
		if err := testwait.Receive(t, "a replica converging from fresh SEND and lease reads", answered[i]); err != nil {
			t.Fatalf("replica %d failed to converge: %v", i, err)
		}
		if reads[i][r.leaseKey] == 0 || reads[i][r.key] == 0 {
			t.Fatalf("replica %d did not reread both keys after its atomic answer: %v", i, reads[i])
		}
		select {
		case extra := <-ready[i]:
			t.Fatalf("replica %d retried the completed clear instead of converging: %+v", i, extra.batch)
		default:
		}
	}
	held.Release()
	for i, engine := range replicas {
		if err := engine.Pass(ctx); err != nil {
			t.Fatalf("replica %d replay: %v", i, err)
		}
	}
	leaseAfter, _ := r.lease(t)
	recordAfter, _ := r.record(t)
	if !reflect.DeepEqual(leaseAfter, leaseCommitted) || !reflect.DeepEqual(recordAfter, recordCommitted) || r.tails(t) != committed ||
		!reflect.DeepEqual(r.raw(t, 1, 1), payload) || !reflect.DeepEqual(r.letter(t, 1), deadLetter) ||
		!reflect.DeepEqual(r.raw(t, 2, 2), wake) || !reflect.DeepEqual(r.raw(t, 2, 3), notice) {
		t.Fatal("converged replica replay changed the selected answer, lease, original copy, wake, dead letter or sender notice")
	}
	r.notice(t, 3)
	if !firstConn.IsConnected() || !r.conn.IsConnected() || firstConn.Stats().Reconnects != 0 || r.conn.Stats().Reconnects != 0 {
		t.Fatal("acknowledgement loss replaced or reconnected a replica's physical connection")
	}
}
