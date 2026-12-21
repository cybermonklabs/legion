//go:build odatrace

package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/listenerwire"
)

// lastSeqCopyID is the copy whose re-store both owners record a nonce for.
const lastSeqCopyID = "lastseqfaultcopy"

// lastSeqNonceSubject is the subject of lastSeqCopyID's nonce key in envoy_fanout.
var lastSeqNonceSubject = lastSeqStateSubject(store.NonceKey(lastSeqPartition, lastSeqCopyID))

// lastSeqNonceOwner is one owner of lastSeqPartition in row C2: the nonce it records for
// lastSeqCopyID, and the nonce its write answered as in force, "" before one did.
type lastSeqNonceOwner struct {
	name     string
	conn     *natsgo.Conn
	owner    *store.Owner
	nonce    string
	recorded string
}

func newLastSeqNonceOwner(t *testing.T, rig *lastseqfault.Rig, n int, name, holder string) *lastSeqNonceOwner {
	t.Helper()
	conn := lastSeqConn(t, rig, n, name)
	return &lastSeqNonceOwner{name: name, conn: conn, owner: lastSeqAcquire(t, conn, lastSeqPartition, holder), nonce: id.New()}
}

// record is the owner's nonce create (Owner.recordNonce).
func (o *lastSeqNonceOwner) record(ctx context.Context) error {
	recorded, err := o.owner.RecordNonce(ctx, lastSeqCopyID, o.nonce, 0)
	o.recorded = recorded
	return err
}

// plantedRecord is the planted change of the before-landing PlantedNoGate control: the owner's
// nonce created through the guard (bus.CreateIfAbsent) by the batch's first message alone, expecting
// the key's last sequence the guard read and nothing of the owner key, as a create that trusts its
// guard would make it. The harness's own plant drops the Gate alone, and the owner-key revision a
// nonce batch carries refuses the deposed owner's batch before any Gate is asked.
func (o *lastSeqNonceOwner) plantedRecord(ctx context.Context) error {
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutNonce{Nonce: o.nonce, SettleSeq: 1})
	if err != nil {
		return err
	}
	_, err = bus.CreateIfAbsent(ctx, bus.JetStreamAPI{Requests: o.conn}, lastSeqStateStream, lastSeqNonceSubject, lastSeqGuardWriter,
		lastSeqPublishExpecting(o.conn, lastSeqStateStream, lastSeqNonceSubject, value))
	if err == nil {
		o.recorded = o.nonce
	}
	return err
}

// owns reports whether data is a nonce key's value holding the nonce the owner holds in force: its
// own, or the one a key already held, which its write took.
func (o *lastSeqNonceOwner) owns(data []byte) bool {
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutNonce](data)
	return err == nil && o.recorded != "" && value.Nonce == o.recorded
}

// holdsOwnerKey is the Gate: the owner's read of the owner key at envoy_fanout's leader
// (Owner.HoldsOwnerKey), which finds its revision only while it owns the partition. A deposed
// owner's nonce batch and every later state batch of it name a revision the key no longer holds.
func (o *lastSeqNonceOwner) holdsOwnerKey(ctx context.Context) (bool, string) {
	if err := o.owner.HoldsOwnerKey(ctx); err != nil {
		return false, "its read of the owner key found another revision, so it stops and stores nothing under its nonce: " + err.Error()
	}
	return true, "the owner key holds its revision, so it re-stores the copy under the nonce it recorded"
}

// Row C2: a nonce key, nonce.<partition>.<copy id> in envoy_fanout, created by an owner before it
// stores a copy or marker again under a nonce (store.Owner.recordNonce, nonce.go): one atomic batch
// whose first message expects the key's last sequence the guard read (bus.CreateIfAbsent) and whose
// second expects the owner key to hold the owner's revision. One owner creates its nonce keys one
// at a time and keeps each one it recorded, so the contention is two owners of the partition: the
// first writer is the owner at term 2, which took the partition from the second at term 1, and both
// re-store the same copy. The second, deposed and not yet told, reads the key once the first
// created it in the after-landing shape, and takes the nonce it holds; in the before-landing shape
// it read the key absent before the first created it.
//
// The Gate is each owner's read of the owner key (Owner.HoldsOwnerKey). Effects record the nonce
// the key holds and each owner's nonce in force: two owners that hold two nonces for one copy store
// it twice, each under a Nats-Msg-Id of its own.
func TestLastSeqFaultTheNonceKeyCreate(t *testing.T) {
	lastseqfault.Run(t, nonceKeyCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheNonceKeyCreateBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, nonceKeyCase(lastseqfault.BeforeLanding))
}

// nonceKeyCase is row C2's case in shape.
func nonceKeyCase(shape lastseqfault.Shape) lastseqfault.Case {
	var first, second *lastSeqNonceOwner
	return lastseqfault.Case{
		Row:                "C2",
		Writer:             asks.WriterFanOut,
		Record:             fmt.Sprintf("a nonce key of a copy's re-store, created in a batch conditional on the owner-key revision (store.Owner.recordNonce, internal/fanout/store/nonce.go), %s", shape),
		Owner:              "INFRA-8633",
		NamedOutcome:       "an outage, and over a key read as not found a copy can land twice (inferred), as the inventory gives row C2",
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             lastSeqStateStream,
		Subject:            lastSeqNonceSubject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			second = newLastSeqNonceOwner(t, rig, 2, lastSeqSecond, lastSeqSecondHolder)
			first = newLastSeqNonceOwner(t, rig, 1, lastSeqFirst, lastSeqFirstHolder)
			write := second.record
			if shape == lastseqfault.BeforeLanding && trial.Variant == lastseqfault.PlantedNoGate {
				write = second.plantedRecord
			}
			return &lastseqfault.Contender{Name: first.name, Write: first.record, Owns: first.owns, Gate: first.holdsOwnerKey},
				&lastseqfault.Contender{Name: second.name, Write: write, Owns: second.owns, Gate: second.holdsOwnerKey}
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqNonceEffects(ctx, first, second)
		},
		Bound: "an owner records a nonce only in a batch conditional on its owner-key revision, and acts on it only while the key holds that revision, " +
			"which every later state batch of the owner names",
		Expect: nonceKeyExpect[shape],
	}
}

// nonceKeyExpect is what C2's planted controls show where it is not the default, by shape.
var nonceKeyExpect = map[lastseqfault.Shape]map[lastseqfault.Trial]lastseqfault.Expectation{
	lastseqfault.AfterLanding: {
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}: {None: lastSeqNonceTaken},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {None: lastSeqNonceTaken},
	},
}

// lastSeqNonceTaken is why C2's after-landing PlantedSuccess control at the seam shows no harm.
const lastSeqNonceTaken = "the second owner's guard reads the first's nonce and the owner takes it, writing nothing, " +
	"so no write's refusal meets the fault for the planted change to read as success"

// lastSeqNonceEffects are the nonce the key holds once the fault has cleared, read at envoy_fanout's
// leader, and the nonce each owner holds in force for the copy.
func lastSeqNonceEffects(ctx context.Context, owners ...*lastSeqNonceOwner) []string {
	var lines []string
	msg, err := (&bus.Client{Conn: owners[0].conn}).LastBySubject(ctx, lastSeqStateStream, lastSeqNonceSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		lines = append(lines, "the nonce key holds no value")
	case err != nil:
		lines = append(lines, "the read of the nonce key failed: "+err.Error())
	default:
		holder := "neither owner's own"
		value, decodeErr := listenerwire.DecodeFanout[listenerwire.FanoutNonce](msg.Data)
		for _, o := range owners {
			if decodeErr == nil && value.Nonce == o.nonce {
				holder = o.name + "'s"
			}
		}
		lines = append(lines, fmt.Sprintf("the nonce key holds %s nonce at %d", holder, msg.Sequence))
	}
	var held []string
	for _, o := range owners {
		switch o.recorded {
		case "":
			lines = append(lines, o.name+" holds no nonce for the copy")
		case o.nonce:
			lines = append(lines, o.name+" holds its own nonce for the copy")
			held = append(held, o.recorded)
		default:
			lines = append(lines, o.name+" holds the other owner's nonce for the copy")
			held = append(held, o.recorded)
		}
	}
	if len(held) == 2 && held[0] != held[1] {
		lines = append(lines, "the two owners hold two nonces for one copy, so each re-store of it goes under a Nats-Msg-Id of its own and the mailbox can keep both")
	}
	return lines
}
