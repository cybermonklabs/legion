package model

import (
	"errors"
	"testing"
)

func TestATurnAnEarlierReleaseStoppedSaysItsRelayMadeNoSend(t *testing.T) {
	t.Parallel()
	first := NewSendTurn(nil)
	behind := NewSendTurn(first)
	first.Release(false)
	if err := behind.Await(t.Context()); !errors.Is(err, ErrSendTurnStopped) || !errors.Is(err, ErrRelayUnsent) {
		t.Fatalf("Await behind a turn released as not sent answered %v, want %v, which is %v", err, ErrSendTurnStopped, ErrRelayUnsent)
	}
}
