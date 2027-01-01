package pace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestOnlyASignalExcusesAReplicaThatFailed(t *testing.T) {
	for _, c := range []struct {
		name   string
		cause  error
		after  time.Duration
		slices []fanouttest.SliceRun
		exit   int
		signal bool
	}{
		{"both got the signal, the replica first", Signal{Name: "terminated"}, 2 * time.Second, nil, 0, true},
		{"nothing came", nil, 0, nil, 1, false},
		{"the run ended for another reason", errors.New("the time is over"), time.Second, nil, 1, false},
		{"the signal came after the replica's whole run", Signal{Name: "terminated"}, 0, []fanouttest.SliceRun{{Done: true}}, 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, end := context.WithCancelCause(t.Context())
				defer end(nil)
				if c.cause != nil {
					time.AfterFunc(c.after, func() { end(c.cause) })
				}
				r, began := Result{Replica: Replica{Beside: true, ExitCode: 1}, Run: fanouttest.ReplicaRun{Slices: c.slices}}, time.Now()
				r.noteStop(ctx, began, began.Add(time.Minute), fanouttest.ReplicaConfig{TimesFrom: 9}, errors.New("the replica exited 1"), nil)
				if r.Replica.ExitCode != c.exit || (r.Signal != nil) != c.signal || r.Run.Stopped == "" || !r.Run.StoppedOutside.Equal(began.Add(time.Minute)) || !r.Run.Started.Equal(began) || r.Run.TimesFrom != 9 {
					t.Fatalf("exit %d, signal %+v, run %+v; want exit %d, a signal %v, and the run from its start to its end", r.Replica.ExitCode, r.Signal, r.Run, c.exit, c.signal)
				}
			})
		})
	}
}

func TestARunWhoseServersDoNotAnswerForTheMailboxesEnds(t *testing.T) {
	server, _ := testnats.StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true})
	conn, err := nats.Connect(server.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe("$JS.API.STREAM.INFO.>", func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- requireNoCopies(t.Context(), []string{server.ClientURL()}, 200*time.Millisecond) }()
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "nothing is played") {
			t.Errorf("no server answered for the mailboxes: %v, want that nothing is played, after the time for it", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the run still asks for the mailboxes after 20 s, want it to end after its time")
	}
}

func TestALoadThatEndsWithItsReplicaStoppedNothing(t *testing.T) {
	ended := fmt.Errorf("publish the window: %w", context.Canceled)
	for _, c := range []struct {
		name     string
		outside  error
		load     error
		stopping bool
	}{
		{"the replica had ended by itself", nil, ended, false},
		{"the run was ended from outside", errors.New("the time is over"), ended, true},
		{"the load failed", nil, errors.New("the log is gone"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, end := context.WithCancelCause(t.Context())
			defer end(nil)
			if c.outside != nil {
				end(c.outside)
			}
			r := Result{Run: fanouttest.ReplicaRun{Started: time.Now(), Slices: []fanouttest.SliceRun{{Err: "the state refused the row"}}}}
			r.noteStop(ctx, time.Now(), time.Now(), fanouttest.ReplicaConfig{}, nil, c.load)
			if (r.Run.Stopped != "") != c.stopping {
				t.Fatalf("a load that ended with %v: stopped for %q, want %s", c.load, r.Run.Stopped, map[bool]string{true: "a stop", false: "no stop"}[c.stopping])
			}
		})
	}
}

func TestARunThatWasStoppedKeepsTheReplicasOwnReason(t *testing.T) {
	ctx, end := context.WithCancelCause(t.Context())
	end(Signal{Name: "terminated"})
	r := Result{Run: fanouttest.ReplicaRun{Started: time.Now(), Stopped: "over the bound", StoppedAt: 1}}
	r.noteStop(ctx, time.Now(), time.Now(), fanouttest.ReplicaConfig{}, nil, nil)
	if r.Signal != nil || r.Run.Stopped != "over the bound" {
		t.Fatalf("a replica that had stopped itself: signal %+v, stopped for %q; want its own reason alone", r.Signal, r.Run.Stopped)
	}
}
