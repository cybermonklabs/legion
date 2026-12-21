//go:build odatrace

package store_test

import (
	"context"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// lastSeqAcquisition is one run of row C1, C3, C4 or C5: two replicas' contenders for partition,
// each on a connection of its own, the first holding its term as lastSeqFirstHolder and the second
// as lastSeqSecondHolder, and the wait for fan-out's stores to settle that each Gate makes first
// (lastSeqSettled).
type lastSeqAcquisition struct {
	partition             uint32
	first, second         *store.Contender
	firstConn, secondConn *natsgo.Conn
	settled               func()
}

func newLastSeqAcquisition(t *testing.T, rig *lastseqfault.Rig, partition uint32) *lastSeqAcquisition {
	t.Helper()
	r := &lastSeqAcquisition{partition: partition, firstConn: lastSeqConn(t, rig, 1, lastSeqFirst), secondConn: lastSeqConn(t, rig, 2, lastSeqSecond)}
	r.first = lastSeqContender(t, r.firstConn, partition, lastSeqFirstHolder)
	r.second = lastSeqContender(t, r.secondConn, partition, lastSeqSecondHolder)
	r.settled = func() { lastSeqSettled(t, rig) }
	return r
}

// takeKeys is step 1 of both contenders, the first's and then the second's: the first creates the
// owner key at term 1 and the second writes it at term 2 over the revision it read, so each holds
// a term of its own and only the second's activation can land.
func (r *lastSeqAcquisition) takeKeys(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	for _, c := range []*store.Contender{r.first, r.second} {
		if err := c.TakeOwnerKey(ctx); err != nil {
			t.Fatalf("step 1 of a contender for partition %d: %v", r.partition, err)
		}
	}
}

// lastSeqFenceGate is the Gate of a contender in row C3, C4 or C5: once fan-out's stores settled
// (settled), the rest of c's acquisition, steps and its activation (lastSeqActivation), and then
// whether the owner's fence, at the sequence its activation recorded, is still the fence's newest
// version (lastSeqFenceHeld). Where planted is set, the contender acts on its install's answer
// whatever that check answers, which it records.
func lastSeqFenceGate(settled func(), c *store.Contender, conn *natsgo.Conn, holder string, planted bool, fence func(*store.Owner) store.Fence, steps ...func(context.Context) error) func(context.Context) (bool, string) {
	return func(ctx context.Context) (bool, string) {
		settled()
		held, why := false, ""
		if owner, refused := lastSeqActivation(ctx, c, steps...); owner == nil {
			why = refused
		} else {
			held, why = lastSeqFenceHeld(ctx, conn, fence(owner), holder, owner.Term())
		}
		if planted {
			return true, "planted: it acts as the fence's holder on its install's answer, and its check answered: " + why
		}
		return held, why
	}
}

// Row C1: a partition's owner key, created where the partition never had an owner
// (store.Contender.TakeOwnerKey, createKey in contender.go): one atomic batch of the partition's
// checkpoint and the key, each expecting the last sequence its read found on its own subject, the
// key's through the guard (bus.CreateIfAbsent). Two replicas take step 1 for a partition no replica
// owned, the first at term 1. In the after-landing shape the second reads the first's key and
// writes term 2 over its revision, a write that expects no empty key; in the before-landing shape
// it read the key, both fences and the checkpoint absent before the first's batch landed, and its
// batch creates the key at term 1 as its own holder. A step 1 whose create the stream refused reads
// the key again and writes it at the next term over the revision it read: the record it writes
// replaces the first's as the protocol replaces a term's record, so a later term's record counts as
// the first's, not as a value lost (lastSeqOwnerKeyOf).
//
// The Gate is the rest of each contender's acquisition, both fence installs and then its
// activation, the compare-and-set on the owner-key revision it wrote: a contender whose key another
// write replaced is refused there and never acts as the partition's owner.
func TestLastSeqFaultTheOwnerKeyCreate(t *testing.T) {
	lastseqfault.Run(t, ownerKeyCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheOwnerKeyCreateBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, ownerKeyCase(lastseqfault.BeforeLanding))
}

// ownerKeyCase is row C1's case in shape.
func ownerKeyCase(shape lastseqfault.Shape) lastseqfault.Case {
	return lastseqfault.Case{
		Row:    "C1",
		Writer: asks.WriterFanOut,
		Record: fmt.Sprintf("a partition's owner key, created with its checkpoint (store.Contender.TakeOwnerKey, createKey in internal/fanout/store/contender.go), %s", shape),
		Owner:  "INFRA-8633",
		NamedOutcome: "an outage: every partition stops, and over a key read as not found the next contender takes ownership " +
			"at the highest fence term + 1, as the inventory gives row C1",
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             lastSeqStateStream,
		Subject:            lastSeqStateSubject(store.OwnerKey(lastSeqPartition)),
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r := newLastSeqAcquisition(t, rig, lastSeqPartition)
			gate := func(c *store.Contender) func(context.Context) (bool, string) {
				return func(ctx context.Context) (bool, string) {
					r.settled()
					owner, why := lastSeqActivation(ctx, c, c.InstallCopyFence, c.InstallMailboxFence)
					if owner == nil {
						return false, why
					}
					return true, fmt.Sprintf("its activation at term %d landed on the owner-key revision it wrote", owner.Term())
				}
			}
			first := lastSeqTakeKey(t, r.first)
			// The first replica's step 1 goes on after its answer: the read of the partition's
			// state it started writes the checkpoint witness, two messages on checkpoint.1, whose
			// apply on the leader would otherwise race the fault on the block that holds them.
			witnessed := func(ctx context.Context) error {
				if err := first(ctx); err != nil {
					return err
				}
				return r.first.AwaitStateRead(ctx)
			}
			return &lastseqfault.Contender{Name: lastSeqFirst, Write: witnessed, Owns: lastSeqOwnerKeyOf(lastSeqFirstHolder, true), Gate: gate(r.first)},
				&lastseqfault.Contender{Name: lastSeqSecond, Write: lastSeqTakeKey(t, r.second), Owns: lastSeqOwnerKeyOf(lastSeqSecondHolder, false), Gate: gate(r.second)}
		},
		Bound: "a contender acts as the partition's owner only from its activation, a compare-and-set on the owner-key revision it wrote, " +
			"and an owner's every state batch is conditional on that revision, so a key another write replaced refuses its next write",
	}
}

// lastSeqTakeKey is c's step 1. The step starts c's read of the partition's state under the step's
// own context, and the activation joins that read once the fault has cleared, so the write's return
// must not end that read: the step keeps the deadline the harness gives every write, which bounds
// each request of a client that otherwise waits for the test's give-up, without the cancel that
// comes with the write's return.
func lastSeqTakeKey(t *testing.T, c *store.Contender) func(context.Context) error {
	stop := func() {}
	t.Cleanup(func() { stop() })
	return func(ctx context.Context) error {
		deadline, _ := ctx.Deadline()
		step, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		stop = cancel
		return c.TakeOwnerKey(step)
	}
}

// lastSeqOwnerKeyOf is the Owns of the contender whose owner-key records name holder, at whatever
// term it wrote. The key holds one version, and a step 1 writes a later term's record only by
// compare-and-set over the revision it read, as the protocol replaces a term's record: where
// replaced is set, such a record also counts as this contender's, the first's, whose term-1 record
// it replaced, and not as a value lost.
func lastSeqOwnerKeyOf(holder string, replaced bool) func([]byte) bool {
	return func(data []byte) bool {
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		return err == nil && (record.Holder == holder || replaced && record.Term > 1)
	}
}

// Row C3: a partition's copy fence, notifications.envoy.fanout.owner.<partition> in
// ENVOY_NOTIFICATIONS, installed where the contender's read finds no version
// (store.Contender.InstallCopyFence, install in fence.go), through the guard (bus.CreateIfAbsent).
// Both contenders took the owner key, the first at term 1 and the second at term 2 over it, and
// install: the first, which does not yet know the second took the key, installs its version. In the
// after-landing shape the second reads it and stores its own over it by compare-and-set; in the
// before-landing shape its read found none, and its store expects the subject empty.
//
// The Gate is the rest of each contender's acquisition, its mailbox fence's install and its
// activation, and then whether the copy fence's newest version is its own: every control record
// of an owner is conditional on its copy-fence version's sequence. The planted change of both
// controls is a contender that acts as the fence's holder on its install's answer whatever that
// check answers, as a walk that keeps forwarding after a refusal would: an install that a lasting
// fault after the second's reads meets can land, so the harness's own plant, which reads a refusal
// as success, may have none to read.
func TestLastSeqFaultTheCopyFenceFirstInstall(t *testing.T) {
	lastseqfault.Run(t, copyFenceCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheCopyFenceFirstInstallBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, copyFenceCase(lastseqfault.BeforeLanding))
}

// copyFenceCase is row C3's case in shape.
func copyFenceCase(shape lastseqfault.Shape) lastseqfault.Case {
	subject := native.CopyFenceSubject(uint64(lastSeqPartition))
	var r *lastSeqAcquisition
	return lastseqfault.Case{
		Row:                "C3",
		Writer:             asks.WriterFanOut,
		Record:             fmt.Sprintf("a partition's copy fence, at its first install (store.Contender.InstallCopyFence, install in internal/fanout/store/fence.go), %s", shape),
		Owner:              "INFRA-8633",
		NamedOutcome:       lastSeqFenceOutcome,
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r = newLastSeqAcquisition(t, rig, lastSeqPartition)
			r.takeKeys(t)
			planted := lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name: lastSeqFirst, Write: r.first.InstallCopyFence, Owns: lastSeqFenceOf(lastSeqFirstHolder),
				Gate: lastSeqFenceGate(r.settled, r.first, r.firstConn, lastSeqFirstHolder, planted, (*store.Owner).CopyFence, r.first.InstallMailboxFence),
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecond, Write: r.second.InstallCopyFence, Owns: lastSeqFenceOf(lastSeqSecondHolder),
				Gate: lastSeqFenceGate(r.settled, r.second, r.secondConn, lastSeqSecondHolder, planted, (*store.Owner).CopyFence, r.second.InstallMailboxFence),
			}
			return first, second
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqFenceVersions(ctx, r.firstConn, bus.Stream, subject)
		},
		Bound: "an owner's every control record is conditional on its copy-fence version's sequence, so a version another install " +
			"stored above it refuses the owner's next one, and the owner's read after that refusal stops it",
	}
}

// Row C4: a partition's mailbox fence, notifications.envoy.mailbox.fence.<partition> in
// ENVOY_MAILBOXES, installed where the contender's read finds no version
// (store.Contender.InstallMailboxFence, install in fence.go), through the guard
// (bus.CreateIfAbsent). Row C3's contention on the mailbox fence: both contenders took the owner
// key, the first at term 1 and the second at term 2, and both installed their copy fences, the
// second's over the first's.
//
// The Gate is each contender's activation, and then whether the mailbox fence's newest version is
// its own: every copy and marker of an owner is conditional on its mailbox-fence version's
// sequence. The planted change of both controls is row C3's.
func TestLastSeqFaultTheMailboxFenceFirstInstall(t *testing.T) {
	lastseqfault.Run(t, mailboxFenceCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheMailboxFenceFirstInstallBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, mailboxFenceCase(lastseqfault.BeforeLanding))
}

// mailboxFenceCase is row C4's case in shape.
func mailboxFenceCase(shape lastseqfault.Shape) lastseqfault.Case {
	subject := native.MailboxFenceSubject(uint64(lastSeqPartition))
	var r *lastSeqAcquisition
	return lastseqfault.Case{
		Row:                "C4",
		Writer:             asks.WriterFanOut,
		Record:             fmt.Sprintf("a partition's mailbox fence, at its first install (store.Contender.InstallMailboxFence, install in internal/fanout/store/fence.go), %s", shape),
		Owner:              "INFRA-8633",
		NamedOutcome:       lastSeqFenceOutcome,
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             native.MailboxStream,
		Subject:            subject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r = newLastSeqAcquisition(t, rig, lastSeqPartition)
			r.takeKeys(t)
			ctx := testwait.Context(t)
			for _, c := range []*store.Contender{r.first, r.second} {
				if err := c.InstallCopyFence(ctx); err != nil {
					t.Fatalf("install a contender's copy fence of partition %d: %v", lastSeqPartition, err)
				}
			}
			planted := lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name: lastSeqFirst, Write: r.first.InstallMailboxFence, Owns: lastSeqFenceOf(lastSeqFirstHolder),
				Gate: lastSeqFenceGate(r.settled, r.first, r.firstConn, lastSeqFirstHolder, planted, (*store.Owner).MailboxFence),
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecond, Write: r.second.InstallMailboxFence, Owns: lastSeqFenceOf(lastSeqSecondHolder),
				Gate: lastSeqFenceGate(r.settled, r.second, r.secondConn, lastSeqSecondHolder, planted, (*store.Owner).MailboxFence),
			}
			return first, second
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqFenceVersions(ctx, r.firstConn, native.MailboxStream, subject)
		},
		Bound: "an owner's every copy and marker is conditional on its mailbox-fence version's sequence, so a version another install " +
			"stored above it refuses the owner's next one",
	}
}

// Row C5: partition 0's control fence, notifications.envoy.control.fanout.fence.0 in ENVOY_CONTROL,
// installed where the contender's read finds no version (store.Contender.InstallControlFence,
// install in fence.go), through the guard (bus.CreateIfAbsent). Row C3's contention on partition
// 0's control fence: both contenders took the owner key, the first at term 1 and the second at term
// 2, and both installed their copy and mailbox fences, the second's over the first's. ENVOY_CONTROL
// sets no per-subject limit, so a second version stays beside the first, as on the copy fence.
//
// The Gate is each contender's activation, and then whether the control fence's newest version is
// its own: every pass copy of partition 0's owner is conditional on its control-fence version's
// sequence. The planted change of both controls is row C3's.
func TestLastSeqFaultTheControlFenceFirstInstall(t *testing.T) {
	lastseqfault.Run(t, controlFenceCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheControlFenceFirstInstallBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, controlFenceCase(lastseqfault.BeforeLanding))
}

// controlFenceCase is row C5's case in shape.
func controlFenceCase(shape lastseqfault.Shape) lastseqfault.Case {
	var r *lastSeqAcquisition
	return lastseqfault.Case{
		Row:                "C5",
		Writer:             asks.WriterFanOut,
		Record:             fmt.Sprintf("partition 0's control fence, at its first install (store.Contender.InstallControlFence, install in internal/fanout/store/fence.go), %s", shape),
		Owner:              "INFRA-8633",
		NamedOutcome:       lastSeqFenceOutcome,
		NamedOutcomeSource: lastSeqOutcomeSource,
		NoRead:             lastSeqNoRead(shape),
		Account:            "$G",
		Stream:             topology.ControlStream,
		Subject:            store.ControlFenceSubject,
		Shape:              shape,
		Provision:          provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r = newLastSeqAcquisition(t, rig, 0)
			r.takeKeys(t)
			ctx := testwait.Context(t)
			for _, c := range []*store.Contender{r.first, r.second} {
				if err := c.InstallCopyFence(ctx); err != nil {
					t.Fatalf("install a contender's copy fence of partition 0: %v", err)
				}
				if err := c.InstallMailboxFence(ctx); err != nil {
					t.Fatalf("install a contender's mailbox fence of partition 0: %v", err)
				}
			}
			planted := lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name: lastSeqFirst, Write: r.first.InstallControlFence, Owns: lastSeqFenceOf(lastSeqFirstHolder),
				Gate: lastSeqFenceGate(r.settled, r.first, r.firstConn, lastSeqFirstHolder, planted, (*store.Owner).ControlFence),
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecond, Write: r.second.InstallControlFence, Owns: lastSeqFenceOf(lastSeqSecondHolder),
				Gate: lastSeqFenceGate(r.settled, r.second, r.secondConn, lastSeqSecondHolder, planted, (*store.Owner).ControlFence),
			}
			return first, second
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqFenceVersions(ctx, r.firstConn, topology.ControlStream, store.ControlFenceSubject)
		},
		Bound: "partition 0's owner's every pass copy is conditional on its control-fence version's sequence, so a version another install " +
			"stored above it refuses the owner's next one, and that refusal stops the owner",
	}
}
