package rolestore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func unanswered(cause error) error { return fmt.Errorf("%w: %w", bus.ErrUnanswered, cause) }

func TestOnlyAMissingWordOfTheHubAndAMissingMetaLeaderAreSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"nobody answered in time", unanswered(context.DeadlineExceeded), true},
		{"nobody answered before the connection was lost", unanswered(bus.ErrRequestLostWithConnection), true},
		{"nobody answered, and the bus ended the wait", unanswered(context.Canceled), true},
		{"nobody answered, for a reason that nobody has thought of", unanswered(errors.New("the moon is in the way")), true},
		{"no meta leader", &nats.APIError{Code: 503, ErrorCode: 10008}, true},
		{"no meta leader, in the newer client", &jetstream.APIError{Code: 503, ErrorCode: 10008}, true},
		{"no error", nil, false},
		{"no connection", nats.ErrInvalidConnection, false},
		{"the caller left", context.Canceled, false},
		{"a time that ran out, and nobody says at which question", context.DeadlineExceeded, false},
		{"no responders", nats.ErrNoResponders, false},
		{"a refusal", bus.ErrPublishDenied, false},
		{"another server than the leader", bus.ErrNotFromLeader, false},
		{"no leader that answers", bus.ErrNoLeaderAnswered, false},
		{"the answer to another question", bus.ErrOtherAnswer, false},
		{"an offline stream", &jetstream.APIError{Code: 500, ErrorCode: 10118}, false},
		{"a missing stream", nats.ErrStreamNotFound, false},
		{"records that are not written yet", rolestore.ErrGroupsUnwritten, false},
		{"an error that nobody has thought of", errors.New("the moon is in the way"), false},
		{"no responders, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, nats.ErrNoResponders), false},
		{"a refusal, and then the end of the time", fmt.Errorf("%w: %w", bus.ErrPublishDenied, context.DeadlineExceeded), false},
		{"the answer to another question, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, bus.ErrOtherAnswer), false},
		{"an offline stream, and then nobody", unanswered(&jetstream.APIError{Code: 500, ErrorCode: 10118}), false},
	} {
		err := row.err
		if err != nil {
			err = fmt.Errorf("read a store: %w", err)
		}
		if got := rolestore.Silent(err); got != row.want {
			t.Errorf("%s is silence: %t, want %t", row.name, got, row.want)
		}
	}
}

func TestAnAnswerBeforeTheEndOfTheTimeIsNoSilence(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"a server that is not the leader": bus.ErrNotFromLeader,
		"a server without a meta leader":  &jetstream.APIError{Code: 503, ErrorCode: 10008},
	} {
		for when, row := range map[string]struct {
			wait  time.Duration
			asked int
		}{"while the second question waits": {300 * time.Millisecond, 2}, "between two questions": {10 * time.Millisecond, 1}} {
			ctx, cancel := context.WithTimeout(testwait.Context(t), row.wait)
			asked := 0
			_, err := rolestore.AtLeader(ctx, func(ctx context.Context) (int, error) {
				if asked++; asked == 1 {
					return 0, answer
				}
				<-ctx.Done()
				return 0, unanswered(ctx.Err())
			})
			cancel()
			if asked != row.asked {
				t.Fatalf("UNKNOWN: %s, %s: %d questions went out, want %d", name, when, asked, row.asked)
			}
			if !errors.Is(err, context.DeadlineExceeded) || rolestore.Silent(err) != rolestore.Silent(answer) {
				t.Errorf("%s answers, and the time ends %s: the read says %v, which is silence: %t, want %t", name, when, err, rolestore.Silent(err), rolestore.Silent(answer))
			}
		}
	}
}

func TestAnAskerWhoLeavesBetweenTwoQuestionsHearsNoSilence(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	_, err := rolestore.AtLeader(ctx, func(context.Context) (int, error) {
		leave()
		return 0, &jetstream.APIError{Code: 503, ErrorCode: 10008}
	})
	if rolestore.Silent(err) || !errors.Is(err, context.Canceled) {
		t.Errorf("the read of an asker who left says %v, want his own cancel alone", err)
	}
}

func TestAnAnswerAtTheEndOfATryIsNoSilence(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{"a refusal": bus.ErrPublishDenied, "a server that is not the leader": bus.ErrNotFromLeader} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			tries := 0
			_, err := rolestore.AtLeader(ctx, func(ctx context.Context) (int, error) {
				tries++
				<-ctx.Done()
				if tries == 1 {
					return 0, answer
				}
				return 0, unanswered(ctx.Err())
			})
			if tries < 2 {
				t.Fatalf("UNKNOWN: the question went out %d times, want it repeated after the first try's end", tries)
			}
			if rolestore.Silent(err) || !errors.Is(err, answer) {
				t.Errorf("the read says %v, want the answer that came at the end of its first try", err)
			}
		})
	}
}
