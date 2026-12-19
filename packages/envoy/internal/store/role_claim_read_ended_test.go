package store

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endsUnderItsRead is a caller's context, with no deadline, that ends while the leader read it
// bounds waits for that end, in the order in which the read's error wins: the read's own wait,
// woken by the end, has put its error in bus.BoundedOn's answer channel before the caller's wait
// sees the end. The caller's goroutine alone calls Done; the read waits on end itself. Done, which
// bus.BoundedOn calls before the call starts and the wait's select calls each time it is entered,
// first waits until every other goroutine of the test's bubble is durably blocked or has exited
// (synctest.Wait). Once the read waits (reading), that call ends the context, before it returns the
// channel the select waits on, and waits again until the read has returned its error and its
// goroutine has put it in the answer channel. The select then finds the answer and the end both
// ready, and either of its cases answers the read's error (bus.boundedBeside reads a ready answer
// when ctx ends). forced reports that the read had returned by then.
type endsUnderItsRead struct {
	context.Context

	end      chan struct{}
	ended    atomic.Bool
	reading  atomic.Bool
	returned atomic.Bool
	forced   bool
}

func newEndsUnderItsRead() *endsUnderItsRead {
	return &endsUnderItsRead{Context: context.Background(), end: make(chan struct{})}
}

func (c *endsUnderItsRead) Done() <-chan struct{} {
	if c.ended.Load() {
		return c.end
	}
	synctest.Wait()
	if c.reading.Load() {
		c.ended.Store(true)
		close(c.end)
		synctest.Wait()
		c.forced = c.returned.Load()
	}
	return c.end
}

func (c *endsUnderItsRead) Err() error {
	if c.ended.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// leaderReadUntil is the legacy side of a role bucket handle whose leader read is read
// (bus.LeaderReads, the seam bus.KeyValue.NewestFromLeader asks before it sends anything); any
// other call reaches the nil handle bucketNamed embeds, and panics.
type leaderReadUntil struct {
	bucketNamed

	read func(ctx context.Context, key string) (natsgo.KeyValueEntry, error)
}

func (k leaderReadUntil) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	return k.read(ctx, key)
}

// leaderReadError is the error the leader read gives when its wait ends with ended, as
// bus.KeyValue's leaderMessage names it.
func leaderReadError(key string, ended error) error {
	return fmt.Errorf("read key %s of KV bucket %s from its stream's leader: %w", key, bus.RoleClaimBucket, ended)
}

// A leader read of a role's claim that its caller's context ended is answered with that end,
// "read role <role>'s claim: context deadline exceeded". These are the read a hard claim of POST
// /v1/roles/set makes (roleClaimToWrite) and the one a soft claim of POST
// /v1/roles/set-if-holder makes (RoleClaimFromLeader). The read takes the caller's context too, so
// the one end ends both the read and bus.BoundedOn's wait for it. When the read's error is in the
// answer channel as the wait sees the end, bus.BoundedOn answers that error, which names the
// leader read: "read role <role>'s claim: read key <role> of KV bucket envoy_roles from its
// stream's leader: context deadline exceeded". The route's frozen-bus test
// (cmd/listener's TestAClaimWhoseRoleStoreStopsAnsweringIsAnsweredInsideTheBudget) met that text in
// the runs whose read goroutine ran first. Here the order is forced (endsUnderItsRead): the
// handle's leader read (leaderReadUntil) waits for the context's end and returns it named as the
// leader read names it. The handle has a connection, to an in-process stand-in the read sends
// nothing to, so bus.BoundedOn waits for the read as it waits for the production handle's
// (boundedBeside, where a handle with none would be waited for by Bounded), and the whole of it runs
// in a testing/synctest bubble.
//
// Control: the end of the leader read's own bound, which it arms when its caller's context shows
// no deadline, while the caller's context is still live, keeps the read's own error, since the
// caller did not end the read.
func TestALeaderReadOfARoleClaimThatItsCallersContextEndedIsAnsweredWithThatEnd(t *testing.T) {
	t.Parallel()
	const role = "role-store-read"
	for _, read := range []struct {
		name string
		read func(r *Registry, ctx context.Context) error
	}{
		{"a hard claim's read (roleClaimToWrite)", func(r *Registry, ctx context.Context) error {
			_, _, err := r.roleClaimToWrite(ctx, role, true)
			return err
		}},
		{"a conditional soft claim's read (RoleClaimFromLeader)", func(r *Registry, ctx context.Context) error {
			_, err := r.RoleClaimFromLeader(ctx, role)
			return err
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(emptyKeyList{bucket: bus.RoleClaimBucket}), natsgo.NoReconnect(), natsgo.Name(t.Name()))
				if err != nil {
					t.Fatalf("connect to the stand-in of bucket %s: %v", bus.RoleClaimBucket, err)
				}
				defer conn.Close()
				registryReading := func(leaderRead func(ctx context.Context, key string) (natsgo.KeyValueEntry, error)) *Registry {
					legacy := leaderReadUntil{bucketNamed: bucketNamed{name: bus.RoleClaimBucket}, read: leaderRead}
					return &Registry{roleKV: bus.NewKeyValue(legacy, nil, emptyStreams{conn: conn, stream: emptyStream{name: "KV_" + bus.RoleClaimBucket}})}
				}

				ctx := newEndsUnderItsRead()
				ended := registryReading(func(_ context.Context, key string) (natsgo.KeyValueEntry, error) {
					ctx.reading.Store(true)
					<-ctx.end
					err := leaderReadError(key, ctx.Err())
					ctx.returned.Store(true)
					return nil, err
				})
				err = read.read(ended, ctx)
				if !ctx.forced {
					t.Fatalf("UNKNOWN: the read had not returned its error when the caller's wait was handed the context's end (reading %t, returned %t), so the order this row is for was not made; the read answered %v", ctx.reading.Load(), ctx.returned.Load(), err)
				}
				if want := "read role " + role + "'s claim: " + context.DeadlineExceeded.Error(); err == nil || err.Error() != want || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the read its caller's context ended = %v, want %q, the caller's own end", err, want)
				}

				live, cancel := context.WithCancel(context.Background())
				defer cancel()
				ownBound := registryReading(func(_ context.Context, key string) (natsgo.KeyValueEntry, error) {
					return nil, leaderReadError(key, context.DeadlineExceeded)
				})
				err = read.read(ownBound, live)
				if want := "read role " + role + "'s claim: " + leaderReadError(role, context.DeadlineExceeded).Error(); err == nil || err.Error() != want {
					t.Fatalf("the read whose own bound ended under a live caller = %v, want %q, the read's own error", err, want)
				}
			})
		})
	}
}
