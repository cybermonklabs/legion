package serviceside

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const servers = 3

type onThree struct {
	*testing.T
	*testnats.Cluster
	streams []string
	fillers int
}

func startOnThree(t *testing.T) *onThree {
	t.Helper()
	t.Parallel()
	c := &onThree{T: t, Cluster: testnats.StartCluster(t, servers)}
	for n := range topology.RoleMailStreams {
		metadata := n.Metadata()
		metadata[bus.StreamIDMetadataKey] = n.Name() + "-identity"
		c.CreateStream(t, nats.StreamConfig{
			Name: n.Name(), Subjects: []string{n.Prefix() + ">"}, Discard: nats.DiscardNew, MaxMsgsPerSubject: 1, DiscardNewPerSubject: true, MaxBytes: 120_000,
			Replicas: servers, Metadata: metadata,
		})
		c.streams = append(c.streams, n.Name())
	}
	conn := testnats.Connect(t, c.URL())
	t.Cleanup(conn.Close)
	for bucket, keeps := range map[string]uint8{bus.RoleLeasesBucket: 3, bus.RoleOutcomesBucket: 1} {
		c.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: bucket, History: keeps, Replicas: servers})
		c.streams = append(c.streams, "KV_"+bucket)
	}
	return c
}

func (c *onThree) fixture() *fixture {
	c.Helper()
	conn := testnats.Connect(c.T, c.Servers[0].URL())
	c.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(c.T))
	if err != nil {
		c.Fatal(err)
	}
	f := &fixture{T: c.T, conn: conn, js: js, public: rolelease.Yes}
	f.side = f.newSide("dispatch-test")
	return f
}

func (c *onThree) ledBy(member int) *fixture {
	c.Helper()
	c.MoveStreamLeader(c.T, number.Name(), member)
	return c.fixture()
}

func (c *onThree) block(member int, name string) string {
	return filepath.Join(c.Servers[member].StoreDir(), "jetstream", "$G", "streams", number.Name(), "msgs", name)
}

func (c *onThree) rollTo(f *fixture, block string) {
	c.Helper()
	for range servers {
		c.fillers++
		last := f.store(fmt.Sprintf("%sfiller.%d", number.Prefix(), c.fillers), nil, make([]byte, 20_000))
		c.AwaitStreamStored(c.T, "$G", number.Name(), servers, last)
		if _, err := os.Stat(c.block(0, block)); err == nil {
			return
		}
	}
	c.Fatalf("the stream has not rolled to %s", block)
}

func (c *onThree) settle() {
	c.Helper()
	for _, stream := range c.streams {
		c.AwaitAgreedStreamLeader(c.T, stream)
	}
}

func (c *onThree) spoil(member int, block string) {
	c.Helper()
	c.Servers[member].Stop(c.T)
	path := c.block(member, block)
	if err := os.Remove(path); err != nil {
		c.Fatal(err)
	}
	if err := os.Mkdir(path, 0o750); err != nil {
		c.Fatal(err)
	}
	c.Servers[member].Start(c.T)
	c.AwaitReady(c.T)
	c.settle()
}

// TestACopyBehindABlockThatTheLeaderCannotReadIsRead spoils the middle one of three blocks on the leader alone.
func TestACopyBehindABlockThatTheLeaderCannotReadIsRead(t *testing.T) {
	c := startOnThree(t)
	f := c.fixture()
	first := f.cut(mailAt, 7, 0)
	f.copies(first, "before")
	c.rollTo(f, "2.blk")
	f.copies(first, "spoiled")
	c.rollTo(f, "3.blk")
	behind := f.cut(mailAt, 8, first.Revision)
	f.copies(behind, "behind-1", "behind-2")
	all := []string{"before", "behind-1", "behind-2"}
	f.owes(f.read(behind), "before", "spoiled", "behind-1", "behind-2")

	c.spoil(0, "2.blk")
	for what, after := range map[string][]rolemove.OwnCutoff{"the first reading": nil, "a reading from the cutoff behind the block": {behind}} {
		f = c.ledBy(0)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		read := f.side.Read(ctx, f.ask(after...))
		cancel()
		if got := ids(read); read.State != rolemove.ReadFound || !slices.Equal(got, all) {
			t.Errorf("%s: the reading is %d with %q, want %q: %s", what, read.State, got, all, read.Cause)
			continue
		}
		if len(read.Unreadable) != 1 || read.Unreadable[0].StoredID != "copy-spoiled" || !read.Unreadable[0].LeaderAlone {
			t.Errorf("%s: unreadable are %+v, want copy-spoiled alone, as asked for at the leader alone", what, read.Unreadable)
		}
		if p := read.Positions[number]; p.Read != 3 || p.Listed != 4 || p.Sequence < behind.Revision {
			t.Errorf("%s: the position is %+v, want 3 read of 4 listed up to %d at least", what, p, behind.Revision)
		}
		if got := read.Cutoffs[number].Values; len(got) != 2 || got[1].Revision != behind.Revision {
			t.Errorf("%s: the cutoffs are %+v, want that of %s too", what, got, contracts.CutoffSmall)
		}
	}
	f = c.ledBy(0)
	spoiled := rolemove.MailDelete{Store: mailAt, Subject: number.Prefix() + reviewer.Key() + ".copy-spoiled"}
	f.refused("the deletion of a copy that the leader cannot read", f.side.Delete(t.Context(), spoiled), rolemove.FailureCopyStays, "cannot delete it")
	f = c.ledBy(1)
	f.owes(f.read(), all...)
}
