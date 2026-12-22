//go:build unix

package testnats

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// A hold fails by name when the lead of its stream changed while its routes were frozen and that
// change matters to the test: its leader's member stopped, so the held write draws no answer or
// another member leads. A hold released before anything changed records nothing, and one whose
// follower campaigned records the change only when its leader does not lead again once the held
// write is answered.
func TestAHoldWhoseLeadChangedWhileItsRoutesWereFrozenFailsByName(t *testing.T) {
	t.Parallel()
	const named = "the lead of stream KV_held changed while the hold of $KV.held.k froze the cluster's routes"
	// byOutcome judges a release whose leader may lead again: nothing recorded while no copy is at
	// a later term than the hold's; otherwise, once member 0 has settled the group's lead past that
	// term (settledPast), nothing recorded or a held write with no answer while member 0 leads, and
	// "no longer leads" while it does not. A loaded machine can let a follower campaign in any hold,
	// the one released at once among them.
	byOutcome := func(t *testing.T, cluster *Cluster, group string, term uint64, errs []string) {
		if cluster.leaderChange(group, term) == "" {
			if len(errs) != 0 {
				t.Fatalf("the release recorded %q, and no copy of the stream's group is past term %d", errs, term)
			}
			return
		}
		if len(errs) > 1 || len(errs) == 1 && !strings.Contains(errs[0], named) {
			t.Fatalf("the release recorded %q, want the lead change named or nothing", errs)
		}
		cluster.settledPast(t, group, 0, term)
		g := cluster.raftGroup(0, group)
		leads := g != nil && g.State == natsserver.Leader.String()
		switch {
		case len(errs) == 0 && !leads:
			t.Fatalf("the release recorded nothing, but member %s does not lead the stream: %+v", cluster.Name(0), g)
		case len(errs) == 1 && leads && !strings.Contains(errs[0], "drew no answer"):
			t.Fatalf("the release recorded %q, but the held write was answered and member %s leads the stream again: %+v", errs, cluster.Name(0), g)
		case len(errs) == 1 && !leads && !strings.Contains(errs[0], "no longer leads") && !strings.Contains(errs[0], "drew no answer"):
			t.Fatalf("the release recorded %q, want it to say member %s no longer leads or the held write drew no answer: %+v", errs, cluster.Name(0), g)
		}
	}
	for _, row := range []struct {
		name string
		// meanwhile runs between the hold and its release.
		meanwhile func(t *testing.T, cluster *Cluster, group string, term uint64)
		// check judges what the release recorded.
		check func(t *testing.T, cluster *Cluster, group string, term uint64, errs []string)
	}{
		{"released at once", nil, byOutcome},
		{"released after its leader's member stopped", func(t *testing.T, cluster *Cluster, _ string, _ uint64) {
			cluster.Servers[0].Stop(t)
		}, func(t *testing.T, _ *Cluster, _ string, _ uint64, errs []string) {
			if len(errs) != 1 || !strings.Contains(errs[0], named) {
				t.Fatalf("the release recorded %q, want the lead change named", errs)
			}
		}},
		{"released once a follower campaigned", func(t *testing.T, cluster *Cluster, group string, term uint64) {
			until(t, boundOf(t), "a follower of the frozen stream to campaign past term "+strconv.FormatUint(term, 10), func() (string, bool) {
				change := cluster.leaderChange(group, term)
				return change, change != ""
			})
		}, byOutcome},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster := StartCluster(t, 3)
			conn := Connect(t, cluster.Servers[0].URL())
			t.Cleanup(conn.Close)
			cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: "held", Replicas: 3, Storage: natsgo.FileStorage})
			cluster.MoveStreamLeader(t, "KV_held", 0)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if err := AwaitWrite(t, "the put of the held key", func(ctx context.Context) error {
				_, err := js.Publish("$KV.held.k", []byte("v"), natsgo.Context(ctx))
				return err
			}); err != nil {
				t.Fatalf("put the held key: %v", err)
			}
			info := AwaitSettledStream(t, cluster.JetStream(t), "KV_held")
			group := info.Cluster.RaftGroup
			led := cluster.raftGroup(0, group)
			if led == nil {
				t.Fatalf("member %s lists no Raft group %s", cluster.Name(0), group)
			}

			recorder := &errorRecorder{TB: t}
			release := cluster.HoldReplicatingWrite(recorder, "KV_held", "$KV.held.k")
			if row.meanwhile != nil {
				row.meanwhile(t, cluster, group, led.Term)
			}
			release()

			recorder.mu.Lock()
			errs := recorder.errors
			recorder.mu.Unlock()
			row.check(t, cluster, group, led.Term, errs)
		})
	}
}

// errorRecorder is t with each Errorf recorded rather than failing t. Its deadline is t's.
type errorRecorder struct {
	testing.TB

	mu     sync.Mutex
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if timed, ok := r.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

// recorded is a copy of the failures Errorf recorded so far.
func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}
