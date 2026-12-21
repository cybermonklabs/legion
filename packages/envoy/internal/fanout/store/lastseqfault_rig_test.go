//go:build odatrace

package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The names of the two contenders' connections in fan-out's lastseqfault rows, the first writer's
// and the second's, and the replica each holds its term as. The seam holds the second's publish by
// its connection's name.
const (
	lastSeqFirst        = "lastseqfault-fanout-a"
	lastSeqSecond       = "lastseqfault-fanout-b"
	lastSeqFirstHolder  = "replica-a"
	lastSeqSecondHolder = "replica-b"
)

// lastSeqPartition is the partition rows C1 to C4 contend for; row C5's authority writer is
// partition 0's.
const lastSeqPartition uint32 = 1

// lastSeqStateStream is envoy_fanout's stream, which holds the owner keys and the nonce keys.
const lastSeqStateStream = "KV_" + topology.FanoutStateBucket

// lastSeqGuardWriter is the writer label fan-out's guard counts its reads under.
const lastSeqGuardWriter = "fanout"

// lastSeqStateSubject is key's subject in envoy_fanout.
func lastSeqStateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// provisionLastSeqStores makes the stores an acquisition and an owner write on the rig, at three
// copies, through the applier production's provisioning makes every store with (internal/topology's
// Apply): ENVOY_NOTIFICATIONS as fanouttest's rig declares it, with the subjects of the provisioning
// table's row (nativeaccounts.NotificationsSubjects), deletes denied and no per-message TTL, and
// ENVOY_MAILBOXES, envoy_fanout and its liveness bucket as their fixed settings declare them, each
// stream with an identity of its own, which an acquisition reads. fanouttest.Stores places the same
// rows in the store accounts of fanouttest's own rig, which the harness's servers, with every client
// in one account, lack.
func provisionLastSeqStores(t *testing.T, rig *lastseqfault.Rig) {
	t.Helper()
	conn := testnats.Connect(t, rig.Cluster.URL())
	notifications := topology.Store{
		Stream: &natsgo.StreamConfig{
			Name:       bus.Stream,
			Subjects:   nativeaccounts.NotificationsSubjects(),
			Retention:  natsgo.LimitsPolicy,
			MaxAge:     contracts.DeliveryDuplicateWindow,
			Duplicates: contracts.DeliveryDuplicateWindow,
			Discard:    natsgo.DiscardNew,
			DenyDelete: true,
			DenyPurge:  true,
			Storage:    natsgo.FileStorage,
			Replicas:   3,
			Metadata:   map[string]string{bus.StreamIDMetadataKey: id.New()},
		},
		Owner:  "test fixture",
		Source: "internal/bus's stream with the native control families the provisioning table's row of ENVOY_NOTIFICATIONS adds",
	}
	mailboxes := topology.MailboxFixedSettings()
	mailboxes.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	state := topology.FanoutStateFixedSettings()
	stateConfig := state.Config()
	stateConfig.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	state.Stream, state.Bucket = &stateConfig, nil
	stores := []topology.Store{notifications, mailboxes, state, topology.FanoutLivenessFixedSettings()}
	if _, err := reconcile.Apply(testwait.Context(t), conn, stores, reconcile.FixedNames); err != nil {
		t.Fatalf("make fan-out's stores through the applier: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, row := range stores {
		testnats.AwaitStreamCopies(t, js, row.Name(), row.Config().Replicas)
	}
}

// lastSeqSettled waits for each of fan-out's stores to hold its three settled copies once the fault
// has cleared. The harness waits for the case's own stream alone (Rig.clear), and a Gate's
// acquisition reads and writes every store, through clients whose requests wait for the test's
// give-up: one sent while a store the restart left with no leader cannot answer it is never
// answered.
func lastSeqSettled(t *testing.T, rig *lastseqfault.Rig) {
	t.Helper()
	js := rig.Cluster.JetStream(t)
	for _, stream := range []string{bus.Stream, native.MailboxStream, lastSeqStateStream, "KV_" + topology.FanoutLivenessBucket} {
		testnats.AwaitSettledStream(t, js, stream)
	}
}

// lastSeqServerLogsEnv names a directory where each trial of a case that keeps its servers' logs
// writes them as it ends (lastSeqKeepServerLogs): what turned a member's JetStream off, which the
// outcome records only as the outage, is in that member's log.
const lastSeqServerLogsEnv = "LASTSEQFAULT_SERVER_LOGS"

// lastSeqKeepServerLogs writes, where lastSeqServerLogsEnv names a directory, each of the rig's
// servers' logs once the trial ends, before its servers stop, as <trial>.<server>.log, and the
// hook events that order what each server applied, checked and was sent, in the order the hooks
// saw them, as <trial>.events.log: each committed entry of stream as a server applied it, each
// read of a subject's last sequence, and each client publish.
func lastSeqKeepServerLogs(t *testing.T, rig *lastseqfault.Rig, stream string) {
	t.Helper()
	dir := os.Getenv(lastSeqServerLogsEnv)
	if dir == "" {
		return
	}
	t.Cleanup(func() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Errorf("make %s: %v", dir, err)
			return
		}
		trial := strings.ReplaceAll(t.Name(), "/", "_")
		for _, srv := range rig.Cluster.Servers {
			if err := os.WriteFile(filepath.Join(dir, trial+"."+srv.Name()+".log"), []byte(srv.Log()), 0o644); err != nil {
				t.Errorf("keep %s's log: %v", srv.Name(), err)
			}
		}
		events := rig.Hooks.Events(testnats.StreamApply, testnats.Stream(stream))
		for _, point := range []testnats.Point{testnats.LastSeqCheck, testnats.LastSeqRead, testnats.ClientPublish} {
			events = append(events, rig.Hooks.Events(point)...)
		}
		slices.SortFunc(events, func(a, b testnats.Event) int { return a.N - b.N })
		var lines strings.Builder
		for _, e := range events {
			fmt.Fprintf(&lines, "%s seq=%d recovering=%t\n", e, e.Seq, e.Recovering)
		}
		if err := os.WriteFile(filepath.Join(dir, trial+".events.log"), []byte(lines.String()), 0o644); err != nil {
			t.Errorf("keep the trial's hook events: %v", err)
		}
	})
}

// lastSeqConn is a connection of its own to the rig's member for contender n, named name, on a bus
// client that keeps the wall clock and dials again a member the run starts again, as the harness's
// own rows take theirs.
func lastSeqConn(t *testing.T, rig *lastseqfault.Rig, n int, name string) *natsgo.Conn {
	t.Helper()
	return bustest.Client(t, rig.ContenderURL(n), bustest.AnsweredOnTheWallClock(t, bus.WithName(name))...).Connection()
}

// lastSeqContender is holder's contender for partition on conn.
func lastSeqContender(t *testing.T, conn *natsgo.Conn, partition uint32, holder string) *store.Contender {
	t.Helper()
	c, err := store.NewContender(testwait.Context(t), conn, store.Config{Partition: partition, Holder: holder})
	if err != nil {
		t.Fatalf("%s's contender for partition %d: %v", holder, partition, err)
	}
	t.Cleanup(c.Close)
	return c
}

// lastSeqAcquire is holder's owner of partition, acquired on conn in every step. Nothing runs the
// owner (Owner.Run), so it renews no liveness and learns of a successor only through a write the
// successor's records refuse.
func lastSeqAcquire(t *testing.T, conn *natsgo.Conn, partition uint32, holder string) *store.Owner {
	t.Helper()
	owner, err := store.Acquire(testwait.Context(t), conn, store.Config{Partition: partition, Holder: holder})
	if err != nil {
		t.Fatalf("%s's acquisition of partition %d: %v", holder, partition, err)
	}
	return owner
}

// lastSeqActivation runs c's acquisition on from where the case's write left it, steps and then
// its activation, the compare-and-set on the owner-key revision c wrote at step 1, which a key
// another write replaced refuses. It answers the owner, or nil and why there is none.
func lastSeqActivation(ctx context.Context, c *store.Contender, steps ...func(context.Context) error) (*store.Owner, string) {
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return nil, "its acquisition stopped before its activation: " + err.Error()
		}
	}
	owner, err := c.Activate(ctx)
	if err != nil {
		return nil, "its activation was refused: " + err.Error()
	}
	return owner, ""
}

// lastSeqFenceHeld reports whether fence, at the sequence an owner's activation recorded, is the
// fence's newest version at its stream's leader, read by the guard's reader rule, and the owner's
// own: every write the fence guards expects that sequence, so another version refuses the owner's
// next one, and the owner's read after that refusal stops it.
func lastSeqFenceHeld(ctx context.Context, conn *natsgo.Conn, fence store.Fence, holder string, term uint64) (bool, string) {
	read, err := bus.ReadSubjectMessage(ctx, bus.JetStreamAPI{Requests: conn}, fence.Stream, fence.Subject, lastSeqGuardWriter)
	switch {
	case err != nil:
		return false, fmt.Sprintf("its read of %s failed, so its next write under the fence decides: %v", fence.Subject, err)
	case !read.Read.Listed || read.Read.Marker:
		return false, fmt.Sprintf("%s holds no version, so its next write under its version at %d is refused", fence.Subject, fence.Seq)
	case read.Read.Seq != fence.Seq:
		return false, fmt.Sprintf("%s's newest version is at %d, not its own at %d, so its next write under the fence is refused and it stops", fence.Subject, read.Read.Seq, fence.Seq)
	}
	version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](read.Message.Data)
	if err != nil || version.Holder != holder || version.Term != term {
		return false, fmt.Sprintf("%s's newest version at %d is not its term %d's, so it stops at its next write under the fence", fence.Subject, fence.Seq, term)
	}
	return true, fmt.Sprintf("%s's newest version is its own at %d, so its writes under the fence land", fence.Subject, fence.Seq)
}

// lastSeqFenceOf is the Owns of a contender whose fence versions name holder.
func lastSeqFenceOf(holder string) func([]byte) bool {
	return func(data []byte) bool {
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](data)
		return err == nil && version.Holder == holder
	}
}

// lastSeqFenceVersions are the fence versions subject holds, oldest first, read at stream's leader
// once the fault has cleared, and whether the newest names the one below it: an install that wrote
// over a version it read as absent names fence_seq 0, so a mailbox fence's owner owes no delete of
// the version below it (Owner.CleanUpFence), which stays until that owner's next install.
func lastSeqFenceVersions(ctx context.Context, conn *natsgo.Conn, stream, subject string) []string {
	client := &bus.Client{Conn: conn}
	var lines []string
	var seqs, named []uint64
	for next := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return append(lines, fmt.Sprintf("the read of %s's versions from %d failed: %v", subject, next, err))
		}
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](msg.Data)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s holds no fence version at %d: %v", subject, msg.Sequence, err))
		} else {
			lines = append(lines, fmt.Sprintf("%s holds %s's version of term %d at %d, naming fence_seq %d", subject, version.Holder, version.Term, msg.Sequence, version.FenceSeq))
			seqs, named = append(seqs, msg.Sequence), append(named, version.FenceSeq)
		}
		next = msg.Sequence + 1
	}
	if n := len(seqs); n > 1 && named[n-1] != seqs[n-2] {
		lines = append(lines, fmt.Sprintf("the newest version, at %d, names fence_seq %d, not the version at %d below it", seqs[n-1], named[n-1], seqs[n-2]))
	}
	return lines
}

// lastSeqPublishExpecting is a planted writer's store of data on subject in stream, on conn,
// conditional on the subject's last sequence being the one it is handed: the write a guard
// (bus.CreateIfAbsent) makes once its read found no value there.
func lastSeqPublishExpecting(conn *natsgo.Conn, stream, subject string, data []byte) func(context.Context, uint64) (uint64, error) {
	return func(ctx context.Context, last uint64) (uint64, error) {
		js, err := jetstream.New(conn)
		if err != nil {
			return 0, err
		}
		ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{
			jetstream.ExpectedStreamHeader:      {stream},
			jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(last, 10)},
		}})
		if err != nil {
			return 0, err
		}
		return ack.Sequence, nil
	}
}

// lastSeqPlanted reports whether trial runs a control whose change the row plants itself.
func lastSeqPlanted(trial lastseqfault.Trial) bool {
	return trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate
}
