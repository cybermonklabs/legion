//go:build natslive

package fanouttest_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type privateVisibility struct{}

func (privateVisibility) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// storedTimeReplica is a stepped owner of one partition as one replica, on a connection of its own.
type storedTimeReplica struct {
	p    *scan.Partition
	conn *natsgo.Conn
}

// FailStoredTimeReads fails every stored-time read of one replica, through the seam its
// configuration takes, and no other read: that replica's at-once owed read (ReadOwedNow) and its
// read of a source's stored time (StoredTimeAt) are refused while another replica's answer; that
// replica's copy write, its read of a message by sequence (bus.Client.MessageAt, the skipped-source
// read) and its NextBySubject source read each answer; and after answer its stored-time reads answer.
func TestFailStoredTimeReadsFailsOnlyThatReplicasReads(t *testing.T) {
	t.Parallel()
	const partitions = 3
	var durables []string
	for p := range uint32(partitions) {
		durables = append(durables, scan.Durable(p))
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: partitions})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Partitions: partitions})
	for p := range uint32(partitions) {
		if _, err := ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(p)); err != nil {
			t.Fatalf("create partition %d's durable: %v", p, err)
		}
	}
	heads := fanouttest.ContextHeads(t, ops)
	writer, err := jetstream.New(rig.Connect(t, 2, rig.Writer))
	if err != nil {
		t.Fatal(err)
	}
	var faults fanouttest.StoredTimeFaults
	start := func(holder string, partition uint32) storedTimeReplica {
		t.Helper()
		cfg := scan.Config{
			Partitions: partitions, Holder: holder, ContextCap: 8, ScopePermits: native.ScopePermits, Visibility: privateVisibility{},
			ContendEvery: 250 * time.Millisecond, RetryEvery: 100 * time.Millisecond,
		}
		cfg.MarksHooks.BeforeStoredTime = faults.Hook(holder)
		conn, proxy := rig.ConnectFanout(t, 0)
		cfg.Pinned = rig.KeepPinned(t, proxy.URL())
		p, err := scan.Activate(testnats.Context(t), conn, cfg, partition)
		if err != nil {
			t.Fatalf("activate partition %d as %s: %v", partition, holder, err)
		}
		t.Cleanup(p.Close)
		return storedTimeReplica{p: p, conn: conn}
	}
	a, b := start("replica-a", 1), start("replica-b", 2)
	ctx := testnats.Context(t)

	var sid string
	for i := 0; ; i++ {
		if sid = "ses_stored_time_" + strconv.Itoa(i); native.FanoutPartition(sid, partitions) == 1 {
			break
		}
	}
	c := heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{"INFRA"}, nativeaccounts.RigOwner, 1))
	c.Register()
	ack, err := writer.Publish(ctx, contracts.AgentSubject("INFRA", sid), []byte(`{"test":"direct"}`))
	if err != nil {
		t.Fatalf("publish a source to %s: %v", sid, err)
	}

	answer := fanouttest.FailStoredTimeReads(t, &faults, "replica-a")
	if _, _, err := a.p.StoredTimeAt(ctx, 1); err == nil {
		t.Error("replica-a's StoredTimeAt answered while its stored-time reads fail")
	}
	if _, err := a.p.ReadOwedNow(ctx); err == nil {
		t.Error("replica-a's ReadOwedNow answered, with a source owed, while its stored-time reads fail")
	}
	if _, seq, err := b.p.StoredTimeAt(ctx, 1); err != nil || seq != 1 {
		t.Errorf("replica-b's StoredTimeAt answered %d, %v; want the source at 1", seq, err)
	}
	if _, err := b.p.ReadOwedNow(ctx); err != nil {
		t.Errorf("replica-b's ReadOwedNow: %v", err)
	}

	testwait.Until(t, "replica-a to copy the source while its stored-time reads fail", func() (uint64, bool) {
		if a.p.Settled() < ack.Sequence {
			if err := a.p.CopyStep(ctx); err != nil {
				t.Fatalf("replica-a's copy step: %v", err)
			}
		}
		return a.p.Settled(), a.p.Settled() >= ack.Sequence
	})
	mailbox, err := native.SessionMailboxSubject(sid, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Leader(native.MailboxStream).LastBySubject(ctx, native.MailboxStream, mailbox); err != nil {
		t.Errorf("replica-a's copy of the source is not stored in %s: %v", mailbox, err)
	}
	client := &bus.Client{Conn: a.conn}
	if msg, err := client.MessageAt(ctx, bus.Stream, ack.Sequence); err != nil || msg.Sequence != ack.Sequence {
		t.Errorf("replica-a's read of the source by sequence answered %+v, %v", msg, err)
	}
	if msg, err := client.NextBySubject(ctx, bus.Stream, ">", ack.Sequence); err != nil || msg.Sequence != ack.Sequence {
		t.Errorf("replica-a's NextBySubject source read answered %+v, %v", msg, err)
	}

	answer()
	if _, seq, err := a.p.StoredTimeAt(ctx, 1); err != nil || seq != 1 {
		t.Errorf("replica-a's StoredTimeAt after answer answered %d, %v; want the source at 1", seq, err)
	}
}
