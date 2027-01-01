package testnats_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type copiesAnswer struct {
	after time.Duration
	info  *natsgo.StreamInfo
	err   error
}

type scriptedCopies struct {
	natsgo.JetStreamContext
	began  time.Time
	sent   atomic.Int32
	open   atomic.Int32
	most   atomic.Int32
	answer func(read int, at time.Duration) copiesAnswer
}

func (js *scriptedCopies) StreamInfo(_ string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	open := js.open.Add(1)
	defer js.open.Add(-1)
	for most := js.most.Load(); open > most && !js.most.CompareAndSwap(most, open); most = js.most.Load() {
	}
	ended := context.Background()
	for _, opt := range opts {
		switch bound := opt.(type) {
		case natsgo.ContextOpt:
			ended = bound.Context
		case natsgo.MaxWait:
			var cancel context.CancelFunc
			ended, cancel = context.WithTimeout(context.Background(), time.Duration(bound))
			defer cancel()
		}
	}
	scripted := js.answer(int(js.sent.Add(1)), time.Since(js.began))
	if scripted.err != nil {
		return nil, scripted.err
	}
	var answered <-chan time.Time
	if scripted.info != nil {
		answered = time.After(scripted.after)
	}
	select {
	case <-answered:
		return scripted.info, nil
	case <-ended.Done():
		return nil, ended.Err()
	}
}

func threeCopies(leader string, current bool) *natsgo.StreamInfo {
	since := time.Now()
	return &natsgo.StreamInfo{
		Config: natsgo.StreamConfig{Name: "COPIES", Replicas: 3},
		Cluster: &natsgo.ClusterInfo{Leader: leader, LeaderSince: &since, Replicas: []*natsgo.PeerInfo{
			{Name: "n2", Current: current},
			{Name: "n3", Current: true},
		}},
	}
}

func TestACopiesWaitEndsAtTheFirstAnswerThatShowsItsFact(t *testing.T) {
	unanswered := copiesAnswer{}
	for _, row := range []struct {
		name   string
		answer func(read int, at time.Duration) copiesAnswer
		by     time.Duration
	}{
		{"a first read that is never answered", func(read int, _ time.Duration) copiesAnswer {
			if read == 1 {
				return unanswered
			}
			return copiesAnswer{info: threeCopies("n1", true)}
		}, 2 * time.Second},
		{"a first read answered 10008", func(read int, _ time.Duration) copiesAnswer {
			if read == 1 {
				return copiesAnswer{err: &natsgo.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}}
			}
			return copiesAnswer{info: threeCopies("n1", true)}
		}, testwait.Poll},
		{"every read answered 8 s after it was sent", func(int, time.Duration) copiesAnswer {
			return copiesAnswer{after: 8 * time.Second, info: threeCopies("n1", true)}
		}, 8 * time.Second},
		{"a first answer that shows a lagging copy, then the second read's that shows none", func(read int, at time.Duration) copiesAnswer {
			switch read {
			case 1:
				return copiesAnswer{after: 3 * time.Second, info: threeCopies("n1", false)}
			case 2:
				return copiesAnswer{after: 4*time.Second - at, info: threeCopies("n1", true)}
			}
			return unanswered
		}, 4 * time.Second},
		{"every read of the first 9.3 s answered at 9.3 s with a lagging copy, then reads that show none", func(_ int, at time.Duration) copiesAnswer {
			if at < 9300*time.Millisecond {
				return copiesAnswer{after: 9300*time.Millisecond - at, info: threeCopies("n1", false)}
			}
			return copiesAnswer{info: threeCopies("n1", true)}
		}, 9300*time.Millisecond + testwait.Poll},
		{"a server that answers no read sent in its first 10.005 s", func(_ int, at time.Duration) copiesAnswer {
			if at < 10005*time.Millisecond {
				return unanswered
			}
			return copiesAnswer{info: threeCopies("n1", true)}
		}, 10*time.Second + testwait.Poll},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				js := &scriptedCopies{began: time.Now(), answer: row.answer}
				info := testnats.AwaitStreamCopies(t, js, "COPIES", 3)
				if took := time.Since(js.began); took > row.by {
					t.Errorf("the wait ended after %s and %d reads, want an end by %s", took, js.sent.Load(), row.by)
				}
				if info == nil || info.Cluster == nil || !info.Cluster.Replicas[0].Current {
					t.Errorf("the wait returned %+v, want the answer that shows three settled copies", info)
				}
				if open := js.open.Load(); open != 0 {
					t.Errorf("%d reads were still open when the wait returned", open)
				}
			})
		})
	}
}

type waitThatFails struct {
	testing.TB
	deadline time.Time
	failure  string
}

func (w *waitThatFails) Deadline() (time.Time, bool) { return w.deadline, true }

func (w *waitThatFails) Fatalf(format string, args ...any) {
	w.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func awaitCopies(t testing.TB, wait *waitThatFails, js *scriptedCopies) (info *natsgo.StreamInfo, failure string) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		info = testnats.AwaitStreamCopies(wait, js, "COPIES", 3)
	}()
	<-ended
	if open := js.open.Load(); open != 0 {
		t.Errorf("%d reads were still open when the wait ended", open)
	}
	return info, wait.failure
}

func TestACopiesWaitTakesASlowAnswerToAReadSentAtItsGiveUp(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		began := time.Now()
		margin := testwait.Margin()
		wait := &waitThatFails{TB: t, deadline: began.Add(2 * margin)}
		giveUp, bounded := testwait.GiveUpAt(wait)
		if !bounded {
			t.Fatalf("the wait with deadline %s was not bounded", wait.deadline.UTC().Format(time.RFC3339Nano))
		}
		js := &scriptedCopies{began: began, answer: func(_ int, at time.Duration) copiesAnswer {
			if began.Add(at).Before(giveUp) {
				return copiesAnswer{}
			}
			return copiesAnswer{after: 8 * time.Second, info: threeCopies("n1", true)}
		}}
		info, failure := awaitCopies(t, wait, js)
		returned := time.Now()
		t.Logf("began=%s margin=%s deadline=%s giveUp=%s returned=%s reads=%d",
			began.UTC().Format(time.RFC3339Nano), margin,
			wait.deadline.UTC().Format(time.RFC3339Nano), giveUp.UTC().Format(time.RFC3339Nano),
			returned.UTC().Format(time.RFC3339Nano), js.sent.Load())
		if failure != "" {
			t.Errorf("the wait failed with %q, want no failure", failure)
		}
		if info == nil || info.Config.Replicas != 3 || info.Cluster == nil || info.Cluster.Leader != "n1" ||
			len(info.Cluster.Replicas) != 2 || !info.Cluster.Replicas[0].Current || !info.Cluster.Replicas[1].Current {
			t.Errorf("the wait returned %+v, want the answer that shows three settled copies", info)
		}
		if !returned.After(giveUp) {
			t.Errorf("the wait returned at %s, not after its give-up %s",
				returned.UTC().Format(time.RFC3339Nano), giveUp.UTC().Format(time.RFC3339Nano))
		}
	})
}

func TestACopiesWaitThatGivesUpNamesTheLastCopiesItRead(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		js := &scriptedCopies{began: time.Now(), answer: func(read int, _ time.Duration) copiesAnswer {
			if read == 2 {
				return copiesAnswer{info: threeCopies("n1", false)}
			}
			return copiesAnswer{}
		}}
		wait := &waitThatFails{TB: t, deadline: time.Now().Add(time.Minute)}
		_, failure := awaitCopies(t, wait, js)
		for _, want := range []string{"3 copies configured", "n2", context.DeadlineExceeded.Error()} {
			if !strings.Contains(failure, want) {
				t.Errorf("the wait failed with %q, want it to hold %q", failure, want)
			}
		}
	})
}

func TestAWaitWhoseReadsAreNeverAnsweredKeepsItsOpenReadsBounded(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		js := &scriptedCopies{began: time.Now(), answer: func(int, time.Duration) copiesAnswer { return copiesAnswer{} }}
		wait := &waitThatFails{TB: t, deadline: time.Now().Add(2 * time.Minute)}
		if _, failure := awaitCopies(t, wait, js); failure == "" {
			t.Fatal("the wait whose reads were never answered did not give up")
		}
		const bound = 21
		if most := js.most.Load(); most < 2 || most > bound {
			t.Fatalf("the wait held up to %d reads open at once, want between 2 and %d: while a turn's read is open, an extra read starts every 500 ms, and each read stays open at most 10 s", most, bound)
		}
	})
}
