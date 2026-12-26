package generation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestAnEmptyRecreatedLeaseBucketRebuildsItsOrphanCopiesBeforeComplete(t *testing.T) {
	r := newRig()
	r.moving(t, 8)
	caller := sendCaller()
	key := admissionKey(t, 7, rolelease.SendKeyHash(*caller, "orphan-publication"))
	record, _, err := rolelease.AdmitSend(key, rolelease.CanonicalSend{
		PublicationID: "orphan-publication", OriginSubject: "envoy.roles.v1.send.session." + session, StatedSender: session,
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: caller,
		Role: role, Project: project, Envelope: []byte(envelope), CreatedAt: now.Add(-time.Hour),
	})
	must(t, err)
	publication, err := rolelease.SendCopy(record, streamID, 0)
	must(t, err)
	r.mail.NextStoredAt(now.Add(-30 * time.Minute))
	stored, err := r.mail.Publish(context.Background(), publication)
	must(t, err)
	var completed bool
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind != rolelease.WriteGenerationComplete {
				continue
			}
			completed = true
			lease, err := rolelease.ReadRoleRecord(context.Background(), r.s, 8, role)
			must(t, err)
			if lease.State != rolelease.RecordActive {
				t.Fatal("complete preceded the lease that fences the orphan from legacy fallback")
			}
			rebuilt := r.record(t, 8, rolelease.SendKeyHash(*caller, record.PublicationID)).Send
			if rebuilt.State != rolelease.SendStored || rebuilt.Copy.Sequence != stored.Sequence || !rebuilt.ReadUnknown || !rebuilt.CreatedAt.Equal(stored.StoredAt) {
				t.Fatalf("complete preceded rebuilding the orphan under its original caller and publication: %+v", rebuilt)
			}
			if _, ok := r.s.Peek(indexKey(t, 8, stored.Sequence)); !ok {
				t.Fatal("complete preceded the orphan's derived index")
			}
		}
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || !completed || result.Copy.Body.From == nil || *result.Copy.Body.From != 0 {
		t.Fatalf("empty recreation did not rebuild before serving: %+v", result)
	}
	if copies := r.mail.Stored(); len(copies) != 1 || copies[0].PublicationID != "orphan-publication" {
		t.Fatalf("rebuilding duplicated or changed the orphan copy: %+v", copies)
	}
}

func TestAnUnattributedRetainedRoleCopyRefusesCompleteAndReadiness(t *testing.T) {
	r := newRig()
	r.moving(t, 8)
	_, err := r.mail.Publish(context.Background(), rolelease.Publish{
		Subject: native.RoleMailboxPrefix + role, MsgID: "unattributed-copy", Body: []byte(`{"payload":"no recovery wrapper"}`),
	})
	must(t, err)
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrRecoveryRefused) || result.Serving() {
		t.Fatalf("unattributed copy granted readiness: %+v, %v", result, err)
	}
	key, err := rolelease.CompleteKey(8)
	must(t, err)
	if _, ok := r.s.Peek(key); ok {
		t.Fatal("the move completed with an unattributed retained copy")
	}
}

func TestAProbeFencedRaiseWithALostAnswerRestartsWithoutRepeatingTheRaise(t *testing.T) {
	r := newRig()
	r.serving(t)
	r.s.Recreate()
	r.o.LoseNextAnswer()
	raised, err := r.d.Start(context.Background())
	must(t, err)
	if raised.Answer != rolelease.StartRaise || raised.Serving() {
		t.Fatalf("the recreated bucket did not fence and raise: %+v", raised)
	}
	if _, ok := r.s.Peek(rolelease.ProbeKey); !ok {
		t.Fatal("the serving authority was raised without its probe fence")
	}
	after, err := r.d.Start(context.Background())
	must(t, err)
	if !after.Serving() || after.Copy.Body.Generation != 5 {
		t.Fatalf("the lost-answer raise was repeated or stranded: %+v", after)
	}
}

func TestALostServingCASAnswerDoesNotBecomeReadyUntilAReadBackAttempt(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind == rolelease.WriteGenerationComplete {
				r.o.LoseNextAnswer()
			}
		}
	}
	lost, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrAnswerLost) || lost.Serving() {
		t.Fatalf("an unacknowledged serving CAS became ready: %+v, %v", lost, err)
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("a lost serving answer left readiness true")
	}
	landed, err := r.o.Read(context.Background())
	must(t, err)
	if landed.Body.State != rolelease.GenerationServing {
		t.Fatal("the planted lost answer did not follow a committed serving CAS")
	}
	served, err := r.d.Start(context.Background())
	must(t, err)
	if !served.Serving() || served.Copy.Token != landed.Token || served.Copy.Body.Generation != 1 {
		t.Fatalf("the read-back attempt did not serve the committed exact version: %+v", served)
	}
}

func TestAConflictingServingCASCannotPublishReadiness(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind == rolelease.WriteGenerationComplete {
				r.o.Rollback(rolelease.GenerationBody{Generation: 2, RecoveryID: "newer-recovery", State: rolelease.GenerationMoving})
			}
		}
	}
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrObjectConflict) || result.Serving() {
		t.Fatalf("a losing serving CAS published readiness: %+v, %v", result, err)
	}
	current, err := r.o.Read(context.Background())
	must(t, err)
	if current.Body.Generation != 2 || current.Body.State != rolelease.GenerationMoving {
		t.Fatalf("the losing attempt changed the winning authority: %+v", current)
	}
}

func TestInvalidationDuringAnchorIOCannotRestoreReadiness(t *testing.T) {
	r := newRig()
	r.serving(t)
	wrapped := invalidateAnchor{Object: r.o}
	driver := generation.New(&wrapped, r.s, r.mail, r.notes, fixedClock{})
	wrapped.invalidate = driver.Invalidate
	result, err := driver.Start(context.Background())
	if !errors.Is(err, generation.ErrAttemptEnded) || result.Serving() {
		t.Fatalf("an invalidated attempt restored readiness: %+v, %v", result, err)
	}
}

type invalidateAnchor struct {
	generation.Object
	invalidate func()
}

func (o *invalidateAnchor) Anchor(ctx context.Context, copy rolelease.GenerationCopy) (time.Time, error) {
	created, err := o.Object.Anchor(ctx, copy)
	o.invalidate()
	return created, err
}
