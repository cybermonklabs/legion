package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type guardDecision func(absent bool, err error) rolelease.GuardOutcome

var errGuardNoResponders = errors.New("nats: no responders available for request")

func guardDecides(decide guardDecision, unreadable, stored bool, want rolelease.GuardOutcome) error {
	key, err := rolelease.LeaseKey(3, "INFRA.reviewer")
	if err != nil {
		return err
	}
	bucket := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	if stored {
		bucket.Put(key, []byte(`{}`))
	}
	bucket.Unreadable(key, unreadable)
	absent, err := bucket.Absent(context.Background(), key)
	if unreadable && !errors.Is(err, rolelease.ErrUnreadableSubject) {
		return fmt.Errorf("the fake guard answered (absent %t, %v), want ErrUnreadableSubject", absent, err)
	}
	return guardWant(decide, absent, err, want)
}

func guardWant(decide guardDecision, absent bool, err error, want rolelease.GuardOutcome) error {
	if got := decide(absent, err); got != want {
		return fmt.Errorf("the answer (absent %t, %v) decides %q, want %q", absent, err, got, want)
	}
	return nil
}

func TestAStoredButUnreadableAnswerIsUnavailable(t *testing.T) {
	rows := []recRow[guardDecision]{
		{"stored-but-unreadable", func(decide guardDecision) error {
			return guardDecides(decide, true, true, rolelease.GuardUnavailable)
		}},
		{"unanswered-request", func(decide guardDecision) error {
			return guardWant(decide, false, context.DeadlineExceeded, rolelease.GuardUnavailable)
		}},
		{"no-responders", func(decide guardDecision) error {
			return guardWant(decide, false, errGuardNoResponders, rolelease.GuardUnavailable)
		}},
		{"leader-confirmed-empty", func(decide guardDecision) error {
			return guardDecides(decide, false, false, rolelease.GuardEmpty)
		}},
		{"leader-confirmed-stored", func(decide guardDecision) error {
			return guardDecides(decide, false, true, rolelease.GuardStored)
		}},
	}
	faults := []recFault[guardDecision]{
		{"unreadable-answer-as-absent", "stored-but-unreadable", func(absent bool, err error) rolelease.GuardOutcome {
			if errors.Is(err, rolelease.ErrUnreadableSubject) {
				return rolelease.GuardEmpty
			}
			return rolelease.DecideGuardAnswer(absent, err)
		}},
	}
	recRunRows[guardDecision](t, rolelease.DecideGuardAnswer, rows, faults)
}
