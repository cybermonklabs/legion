package model

import (
	"errors"
	"testing"
	"time"
)

// An expired intent must stop without a send whether or not an earlier relay tried it.
func TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot(t *testing.T) {
	t.Parallel()
	tried := time.Now()
	for _, row := range []struct {
		name   string
		intent DeliveryIntent
		want   bool
	}{
		{"past its bound, never tried", DeliveryIntent{PastBound: true}, true},
		{"past its bound, tried and died before its settle", DeliveryIntent{PastBound: true, FirstTriedAt: &tried}, true},
		{"past its bound, tried and backed off", DeliveryIntent{PastBound: true, FirstTriedAt: &tried, AttemptCount: 2}, true},
		{"inside its bound, never tried", DeliveryIntent{}, false},
		{"inside its bound, tried", DeliveryIntent{FirstTriedAt: &tried}, false},
	} {
		if got := row.intent.GivesUp(); got != row.want {
			t.Errorf("%s: GivesUp() = %v, want %v", row.name, got, row.want)
		}
	}
}

func TestATurnAnEarlierReleaseStoppedSaysItsRelayMadeNoSend(t *testing.T) {
	t.Parallel()
	first := NewSendTurn(nil)
	behind := NewSendTurn(first)
	first.Release(false)
	if err := behind.Await(t.Context()); !errors.Is(err, ErrSendTurnStopped) || !errors.Is(err, ErrRelayUnsent) {
		t.Fatalf("Await behind a turn released as not sent answered %v, want %v, which is %v", err, ErrSendTurnStopped, ErrRelayUnsent)
	}
}
