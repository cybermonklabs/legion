//go:build natslive

package state

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestASignEndsOnlyOnTheRevisionItWasReadAt(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := testwait.Context(t)
	old := claim(t, s, 0, "old", 0)
	if answer, err := s.WriteSign(ctx, 0, signAt(4), old); err != nil || answer.Outcome != Stored {
		t.Fatalf("sign: %+v, %v", answer, err)
	}
	sign, judged, err := s.ReadSign(ctx, 0)
	if err != nil || sign != signAt(4) {
		t.Fatalf("sign: %+v at %d, %v", sign, judged, err)
	}
	owner := claim(t, s, 0, "new", old.Revision)
	if answer, err := s.WriteSign(ctx, 0, signAt(5), old); err != nil || answer.Outcome != Refused || answer.Seq != owner.Revision {
		t.Fatalf("a former owner's sign: %+v, %v", answer, err)
	}
	later, err := s.WriteSign(ctx, 0, signAt(6), owner)
	if err != nil || later.Outcome != Stored {
		t.Fatalf("later sign: %+v, %v", later, err)
	}
	if answer, err := s.DeleteSign(ctx, 0, judged); err != nil || answer.Outcome != Refused || answer.Seq != later.Seq {
		t.Fatalf("end of a sign that was replaced: %+v, %v", answer, err)
	}
	if sign, _, err := s.ReadSign(ctx, 0); err != nil || sign != signAt(6) {
		t.Fatalf("sign after a refused end: %+v, %v", sign, err)
	}
	if answer, err := s.DeleteSign(ctx, 0, 0); err == nil || answer.Outcome != Unknown {
		t.Fatalf("end of a sign that nobody read: %+v, %v", answer, err)
	}
	if answer, err := s.DeleteSign(ctx, 0, later.Seq); err != nil || answer.Outcome != Stored {
		t.Fatalf("end of the sign: %+v, %v", answer, err)
	}
	if _, _, err := s.ReadSign(ctx, 0); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("an ended sign still stands: %v", err)
	}
}

func TestALossValueIsDrawnOnce(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := testwait.Context(t)
	store := native.FanoutLossStoreMailboxes
	if _, _, err := s.ReadLoss(ctx, store); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("loss value before the first draw: %v", err)
	}
	drawn, err := s.WriteLoss(ctx, store, lossValue("a"), 0)
	if err != nil || drawn.Outcome != Stored {
		t.Fatalf("first draw: %+v, %v", drawn, err)
	}
	if answer, err := s.WriteLoss(ctx, store, lossValue("b"), 0); !errors.Is(err, bus.ErrSubjectExists) || answer.Outcome != Unknown {
		t.Fatalf("second first draw: %+v, %v", answer, err)
	}
	loss, revision, err := s.ReadLoss(ctx, store)
	if err != nil || loss != lossValue("a") || revision != drawn.Seq {
		t.Fatalf("drawn value: %+v at %d, %v", loss, revision, err)
	}
	next := lossValue("b")
	next.Before, next.Through = loss.Value, 7
	replaced, err := s.WriteLoss(ctx, store, next, revision)
	if err != nil || replaced.Outcome != Stored {
		t.Fatalf("next draw: %+v, %v", replaced, err)
	}
	if answer, err := s.WriteLoss(ctx, store, lossValue("c"), revision); err != nil || answer.Outcome != Refused || answer.Seq != replaced.Seq {
		t.Fatalf("draw on a stale revision: %+v, %v", answer, err)
	}
	if loss, _, err := s.ReadLoss(ctx, store); err != nil || loss != next {
		t.Fatalf("value after a stale draw: %+v, %v", loss, err)
	}
	if answer, err := s.WriteLoss(ctx, "other", lossValue("a"), 0); err == nil || answer.Outcome != Unknown {
		t.Fatalf("draw for an unknown store: %+v, %v", answer, err)
	}
}
