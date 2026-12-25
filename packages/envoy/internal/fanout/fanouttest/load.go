package fanouttest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Load keeps sources flowing into ENVOY_NOTIFICATIONS: it stores one on each of its subjects in
// turn, every interval, through the writer's js, and records each one's sequence and the time its
// store was answered, until Stop. A store that fails is counted and not recorded.
type Load struct {
	stop chan struct{}
	done chan struct{}

	mu     sync.Mutex
	stored map[string][]LoadedSource
	failed int
}

// LoadedSource is a source Load stored: its sequence and when its store was answered.
type LoadedSource struct {
	Seq uint64
	At  time.Time
}

// StartLoad starts a Load on subjects, stopped when t ends if Stop has not stopped it before.
func StartLoad(t testing.TB, js jetstream.JetStream, every time.Duration, subjects ...string) *Load {
	t.Helper()
	l := &Load{stop: make(chan struct{}), done: make(chan struct{}), stored: map[string][]LoadedSource{}}
	go func() {
		defer close(l.done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			for _, subject := range subjects {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"load"}`)})
				cancel()
				l.mu.Lock()
				if err != nil || ack.Stream != bus.Stream {
					l.failed++
				} else {
					l.stored[subject] = append(l.stored[subject], LoadedSource{Seq: ack.Sequence, At: time.Now()})
				}
				l.mu.Unlock()
			}
			select {
			case <-l.stop:
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() { l.Stop() })
	return l
}

// Stop ends the load and waits for its last store, and answers how many stores failed.
func (l *Load) Stop() int {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// AwaitStoredAfter waits until the load has stored a source on subject whose store was sent after
// at, and answers the first such source.
func (l *Load) AwaitStoredAfter(t testing.TB, subject string, at time.Time) LoadedSource {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a source on %s stored after %s", subject, at.Format(time.RFC3339Nano)), func() (LoadedSource, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, src := range l.stored[subject] {
			if src.At.After(at) {
				return src, true
			}
		}
		return LoadedSource{}, false
	})
}

// StepDownLeader has stream's leader step down, asking through js, the operator's, and waits until
// another member leads it with every copy current; it answers the member that led it before.
// Neither a replica nor a server is lost.
func (r *Rig) StepDownLeader(t testing.TB, js jetstream.JetStream, stream string) string {
	t.Helper()
	s, err := js.Stream(context.Background(), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	old := ""
	if cluster := s.CachedInfo().Cluster; cluster != nil {
		old = cluster.Leader
	}
	for i := range r.Servers {
		if r.Name(i) != old {
			r.MoveLeader(t, js, stream, i)
			return old
		}
	}
	t.Fatalf("%s has no member to lead it but %s", stream, old)
	return old
}

// RequireLeaderChangeResumes steps envoy_fanout's leader down to another member while load flows
// to each of partitions on subjects, and fails t unless each partition copies the first source
// stored once the new leader leads within FenceStreamLossBound of the step-down's request, read at
// ENVOY_MAILBOXES' leader on the mailbox mailbox(p) names; copied(p) is partition p's copied
// sources. It logs the move's time and each partition's. Where drop holds, proxy, the replica's,
// drops the answer to every state batch commit (Nats-Batch-Commit) the replica sends from before the
// step-down, once the commits of partitions in all have met that drop, until the step-down
// completes, as an old leader that leaves a request in flight unanswered does.
func RequireLeaderChangeResumes(t testing.TB, rig *Rig, ops Operators, proxy *testnats.Proxy, load *Load, drop bool, partitions int, subjects []string, copied func(p int) []uint64, mailbox func(p int) string) {
	t.Helper()
	var dropped *testnats.LostAnswers
	if drop {
		dropped = proxy.LoseAnswers("", "Nats-Batch-Commit", 1<<20, 0)
		testwait.Until(t, "the replica's commits to meet the dropped answers", func() (int, bool) {
			n := dropped.Requests()
			return n, n >= partitions
		})
	}
	steppedDown := time.Now()
	old := rig.StepDownLeader(t, ops.JetStream(StateStream), StateStream)
	if dropped != nil {
		dropped.Stop()
	}
	moved := time.Now()
	if dropped != nil {
		t.Logf("%s's leader moved off %s %v after the step-down's request; the answers to %d commits were dropped", StateStream, old, moved.Sub(steppedDown), dropped.Requests())
	} else {
		t.Logf("%s's leader moved off %s %v after the step-down's request", StateStream, old, moved.Sub(steppedDown))
	}
	for p := range partitions {
		src := load.AwaitStoredAfter(t, subjects[p], moved)
		held := testwait.Holds(time.Until(steppedDown.Add(FenceStreamLossBound)), 100*time.Millisecond, func() bool {
			return slices.Contains(copied(p), src.Seq)
		})
		if !held {
			t.Errorf("partition %d did not copy the source at %d, the first stored once %s's new leader led, within %v of the step-down", p, src.Seq, StateStream, FenceStreamLossBound)
			continue
		}
		took := CopiedAt(t, ops.Leader(native.MailboxStream), mailbox(p), src.Seq).Sub(steppedDown)
		t.Logf("partition %d copied the first source stored once %s's new leader led %v after the step-down", p, StateStream, took)
		if took > FenceStreamLossBound {
			t.Errorf("partition %d copied the first source stored once %s's new leader led %v after the step-down, past %v", p, StateStream, took, FenceStreamLossBound)
		}
	}
	t.Logf("the load's stores that failed: %d", load.Stop())
}
