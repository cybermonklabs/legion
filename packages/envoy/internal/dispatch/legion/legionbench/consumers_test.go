package legionbench

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// script is a server's consumers as a test writes them: its n-th poll (from 0) owes owed[n], none
// where that is nil, and reads heads whose every feed stands at n+1 times 1, 10 and 100. It records
// the heads each poll was handed to hold the cursors to (the zero Heads for none) and when each
// poll began, from the wait's start, on the bubble's clock. A poll past owed's end is an error
// holding errPastScript.
type script struct {
	owed   [][]string
	lagged []Heads
	at     []time.Duration
}

func (s *script) poll(_ context.Context, lagged *Heads, began time.Time) (Poll, error) {
	n := len(s.at)
	s.at = append(s.at, time.Since(began))
	held := Heads{}
	if lagged != nil {
		held = *lagged
	}
	s.lagged = append(s.lagged, held)
	if n >= len(s.owed) {
		return Poll{}, fmt.Errorf("poll %d, with %d scripted: %w", n+1, len(s.owed), errPastScript)
	}
	read := int64(n + 1)
	return Poll{Heads: Heads{Events: read, Observations: 10 * read, Changes: 100 * read}, Owed: s.owed[n], Summary: fmt.Sprintf("poll %d", n+1)}, nil
}

// errPastScript is the error of a script's poll past its end.
var errPastScript = errors.New("a poll past the script's end")

// owing is what a poll that owes something owes.
var owing = []string{"the events cursor behind"}

// policies are the two benches' waits: measure's, whose timeout fails every poll past it that does
// not end the wait, and Legion's (OwedOnly), whose timeout fails only a poll that owes something.
var policies = []struct {
	name     string
	owedOnly bool
}{{"every poll past the timeout fails", false}, {"only an owing poll past the timeout fails", true}}

// TestAConsumerWaitEndsAtTheSecondGoodPollInARowHoldingEachToHeadsThreePollsOld: under either
// policy, with a timeout far off, the wait polls every Every and ends at the second of two polls in
// a row that owe nothing; a good poll whose next poll owes something counts for nothing. Each poll
// from the fourth is handed the heads the poll three before it read, and the first three none.
func TestAConsumerWaitEndsAtTheSecondGoodPollInARowHoldingEachToHeadsThreePollsOld(t *testing.T) {
	t.Parallel()
	for _, policy := range policies {
		synctest.Test(t, func(t *testing.T) {
			const every = 15 * time.Second
			s := &script{owed: [][]string{owing, owing, owing, owing, nil, owing, nil, nil, owing}}
			took, err := AwaitConsumers(t.Context(), ConsumerWait{Every: every, Timeout: time.Hour, OwedOnly: policy.owedOnly}, s.poll)
			if err != nil {
				t.Fatalf("%s: the wait answered %v, want it caught up", policy.name, err)
			}
			if len(s.at) != 8 || took != 7*every {
				t.Errorf("%s: the wait made %d polls and took %s, want 8 polls and %s: it ends at the second good poll in a row", policy.name, len(s.at), took, 7*every)
			}
			for n, at := range s.at {
				if at != time.Duration(n)*every {
					t.Errorf("%s: poll %d began %s after the wait's start, want %s", policy.name, n+1, at, time.Duration(n)*every)
				}
			}
			for n, lagged := range s.lagged {
				want := Heads{}
				if n >= LagPolls {
					read := int64(n - LagPolls + 1)
					want = Heads{Events: read, Observations: 10 * read, Changes: 100 * read}
				}
				if lagged != want {
					t.Errorf("%s: poll %d was handed the heads %+v, want %+v, those poll %d read", policy.name, n+1, lagged, want, n-LagPolls+1)
				}
			}
		})
	}
}

// TestTheTwoConsumerWaitsFailPastTheirTimeoutAtTheirOwnPolls: with polls 15 s apart and a timeout of
// 20 s, two polls that owe something and then good polls fail measure's wait at the third poll,
// the first good one, 30 s in, with nothing owed, since it would have to wait for a fourth; Legion's
// wait goes on to that fourth poll, which confirms the third, and ends caught up 45 s in. A poll
// that owes something past the timeout fails both, naming what it owes and the timeout. A second
// good poll past the timeout ends both caught up: the two good polls are checked before it.
func TestTheTwoConsumerWaitsFailPastTheirTimeoutAtTheirOwnPolls(t *testing.T) {
	t.Parallel()
	const every, timeout = 15 * time.Second, 20 * time.Second
	for _, policy := range policies {
		synctest.Test(t, func(t *testing.T) {
			wait := ConsumerWait{Every: every, Timeout: timeout, OwedOnly: policy.owedOnly}

			s := &script{owed: [][]string{owing, owing, nil, nil}}
			took, err := AwaitConsumers(t.Context(), wait, s.poll)
			var late *LateError
			if policy.owedOnly {
				if err != nil || len(s.at) != 4 || took != 3*every {
					t.Errorf("%s: a good poll past the timeout answered %v after %d polls and %s, want caught up at the fourth poll, %s in", policy.name, err, len(s.at), took, 3*every)
				}
			} else if !errors.As(err, &late) || late.Owed != nil || late.Timeout != timeout || len(s.at) != 3 || took != 2*every {
				t.Errorf("%s: a good poll past the timeout answered %v after %d polls and %s, want a LateError owing nothing at the third poll, %s in", policy.name, err, len(s.at), took, 2*every)
			}

			s = &script{owed: [][]string{owing, owing, owing, nil, nil}}
			took, err = AwaitConsumers(t.Context(), wait, s.poll)
			late = nil
			if !errors.As(err, &late) || !slices.Equal(late.Owed, owing) || late.Timeout != timeout || len(s.at) != 3 || took != 2*every {
				t.Errorf("%s: an owing poll past the timeout answered %v after %d polls and %s, want a LateError owing %q at the third poll, %s in", policy.name, err, len(s.at), took, owing, 2*every)
			}

			s = &script{owed: [][]string{nil, nil}}
			if took, err := AwaitConsumers(t.Context(), ConsumerWait{Every: every, Timeout: 10 * time.Second, OwedOnly: policy.owedOnly}, s.poll); err != nil || took != every {
				t.Errorf("%s: two good polls, the second past the timeout, answered %v after %s, want caught up %s in", policy.name, err, took, every)
			}
		})
	}
}

// TestAConsumerWaitsTimeoutBoundsNoPoll: a poll whose reads outlast the wait's timeout runs to its
// end on a context the timeout has not ended, and only then is the wait judged by its timeout.
func TestAConsumerWaitsTimeoutBoundsNoPoll(t *testing.T) {
	t.Parallel()
	for _, policy := range policies {
		synctest.Test(t, func(t *testing.T) {
			var ended error
			slow := func(ctx context.Context, _ *Heads, _ time.Time) (Poll, error) {
				time.Sleep(2 * time.Minute)
				ended = ctx.Err()
				return Poll{Owed: owing}, nil
			}
			took, err := AwaitConsumers(t.Context(), ConsumerWait{Every: 5 * time.Second, Timeout: time.Minute, OwedOnly: policy.owedOnly}, slow)
			if ended != nil {
				t.Errorf("%s: the poll's context had ended (%v) when its reads ended, past the timeout; want it live", policy.name, ended)
			}
			var late *LateError
			if !errors.As(err, &late) || took != 2*time.Minute {
				t.Errorf("%s: the wait answered %v after %s, want a LateError once the poll's two minutes ended", policy.name, err, took)
			}
		})
	}
}

// TestAConsumerWaitEndsAtAPollsErrorOrItsContext: a poll's error ends the wait with that error and
// no later poll, and a wait whose context has ended by the end of a poll ends with the context's
// error, with no sleep and no later poll.
func TestAConsumerWaitEndsAtAPollsErrorOrItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &script{owed: [][]string{owing}}
		if _, err := AwaitConsumers(t.Context(), ConsumerWait{Every: 5 * time.Second, Timeout: time.Hour}, s.poll); !errors.Is(err, errPastScript) || len(s.at) != 2 {
			t.Errorf("a wait whose second poll fails answered %v after %d polls, want that poll's error after 2", err, len(s.at))
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		polls := 0
		ending := func(context.Context, *Heads, time.Time) (Poll, error) {
			polls++
			cancel()
			return Poll{Owed: owing}, nil
		}
		took, err := AwaitConsumers(ctx, ConsumerWait{Every: 5 * time.Second, Timeout: time.Hour, OwedOnly: true}, ending)
		if !errors.Is(err, context.Canceled) || polls != 1 || took != 0 {
			t.Errorf("a wait whose context ended in its first poll answered %v after %d polls and %s, want context.Canceled after 1, with no sleep", err, polls, took)
		}
	})
}
