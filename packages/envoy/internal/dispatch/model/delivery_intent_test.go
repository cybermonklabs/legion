package model

import (
	"encoding/json"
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

// The relay tries an intent until its window bound, 72 hours from the earlier of its commit and its
// attempt's creation, and an intent first tried inside its first day only until a day after its
// commit where that comes first. An adopted intent's commit is its adoption, so an attempt opened
// long before it shortens its window.
func TestAnIntentsRetryDeadlineIsItsWindowOrItsDayWhereThatComesFirst(t *testing.T) {
	t.Parallel()
	commit := time.Date(2026, time.December, 18, 6, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return commit.Add(time.Duration(hours) * time.Hour) }
	for _, row := range []struct {
		name          string
		firstTried    *time.Time
		attemptOpened time.Time
		now           time.Time
		want          time.Time
	}{
		{"its first try now, inside its first day", nil, commit, at(1), at(24)},
		{"first tried inside its first day, tried again later", new(at(1)), commit, at(23), at(24)},
		{"its first try now, 30 hours after its commit", nil, commit, at(30), at(72)},
		{"first tried 30 hours after its commit", new(at(30)), commit, at(40), at(72)},
		{"its attempt opened 10 hours before its commit, first tried late", nil, at(-10), at(30), at(62)},
		{"adopted 60 hours after its attempt opened, tried at its adoption", nil, at(-60), commit, at(12)},
	} {
		intent := DeliveryIntent{CreatedAt: commit, FirstTriedAt: row.firstTried}
		if got := intent.RetryDeadline(row.attemptOpened, row.now); !got.Equal(row.want) {
			t.Errorf("%s: RetryDeadline() = %s, want %s", row.name, got, row.want)
		}
	}
}

func TestAWaitForAMissingAnswerMovesAnIntentsBoundByItsLength(t *testing.T) {
	t.Parallel()
	commit := time.Date(2026, time.December, 18, 6, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time { return new(commit.Add(time.Duration(hours) * time.Hour)) }
	for _, row := range []struct {
		name       string
		intent     DeliveryIntent
		want       *time.Time
		pausesLane bool
	}{
		{"never waited", DeliveryIntent{FirstTriedAt: at(1)}, at(24), false},
		{"waits since hour 2", DeliveryIntent{FirstTriedAt: at(2), UnansweredSince: at(2)}, at(122), true},
		{"waited 90 hours", DeliveryIntent{FirstTriedAt: at(1), RetryFrom: at(90)}, at(114), false},
		{"waited 90 hours and waits again since hour 95", DeliveryIntent{FirstTriedAt: at(1), RetryFrom: at(90), UnansweredSince: at(95)}, at(119), true},
		{"undecided since hour 2", DeliveryIntent{FirstTriedAt: at(2), UnansweredSince: at(2), Undecided: true}, at(122), false},
		{"waited 10 hours, first tried after its first day", DeliveryIntent{FirstTriedAt: at(30), RetryFrom: at(10)}, at(82), false},
	} {
		row.intent.CreatedAt = commit
		if got := row.intent.RetryDeadline(commit, *at(100)); !got.Equal(*row.want) {
			t.Errorf("%s: RetryDeadline() 100 hours after the commit = %s, want %s", row.name, got, row.want)
		}
		if got := row.intent.PausesLane(); got != row.pausesLane {
			t.Errorf("%s: PausesLane() = %v, want %v", row.name, got, row.pausesLane)
		}
	}
}

func TestADeliveryFrameKeepsTheBytesOfItsDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		delivery FrameDelivery
		want     string
	}{
		{"a message", FrameDelivery{Attempt: 2, Mode: "btw"}, `,"delivery":{"attempt":2,"mode":"btw"}}`},
		{"a mention", FrameDelivery{Attempt: 1, CommentID: "comment-1", Mode: "steer", Target: "role:owner"},
			`,"delivery":{"attempt":1,"comment_id":"comment-1","mode":"steer","target":"role:owner"}}`},
	} {
		event := Event{Type: "message.created"}
		carried, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(DeliveryFrame{Event: event, Delivery: row.delivery})
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"event":` + string(carried) + row.want; string(frame) != want {
			t.Errorf("%s goes as the frame %s, want %s", row.name, frame, want)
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
