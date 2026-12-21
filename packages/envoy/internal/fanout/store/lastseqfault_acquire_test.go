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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// lastSeqAcquisition is one run of row C1, C3 or C4: two replicas' contenders for
// lastSeqPartition, each on a connection of its own, the first holding its term as
// lastSeqFirstHolder and the second as lastSeqSecondHolder.
type lastSeqAcquisition struct {
	first, second         *store.Contender
	firstConn, secondConn *natsgo.Conn
}

func newLastSeqAcquisition(t *testing.T, rig *lastseqfault.Rig) *lastSeqAcquisition {
	t.Helper()
	r := &lastSeqAcquisition{firstConn: lastSeqConn(t, rig, 1, lastSeqFirst), secondConn: lastSeqConn(t, rig, 2, lastSeqSecond)}
	r.first = lastSeqContender(t, r.firstConn, lastSeqPartition, lastSeqFirstHolder)
	r.second = lastSeqContender(t, r.secondConn, lastSeqPartition, lastSeqSecondHolder)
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
			t.Fatalf("step 1 of a contender for partition %d: %v", lastSeqPartition, err)
		}
	}
}

// lastSeqFenceGate is the Gate of a contender in row C3 or C4: the rest of c's acquisition, steps
// and its activation (lastSeqActivation), and then whether the owner's fence, at the sequence its
// activation recorded, is still the fence's newest version (lastSeqFenceHeld). Where planted is set,
// the contender acts on its install's answer whatever that check answers, which it records.
func lastSeqFenceGate(c *store.Contender, conn *natsgo.Conn, holder string, planted bool, fence func(*store.Owner) store.Fence, steps ...func(context.Context) error) func(context.Context) (bool, string) {
	return func(ctx context.Context) (bool, string) {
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

// lastSeqPlanted reports whether trial runs a control whose change the case plants itself.
func lastSeqPlanted(trial lastseqfault.Trial) bool {
	return trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate
}

// Row C1: a partition's owner key, created where the partition never had an owner
// (store.Contender.TakeOwnerKey, createKey in contender.go): one atomic batch of the partition's
// checkpoint and the key, each expecting the last sequence the guard read on its subject
// (bus.CreateIfAbsent). The race is two replicas' step 1 for a partition no replica owned: each
// read the key, both fences and the checkpoint absent, and each creates the key at term 1 as its
// own holder. A step 1 whose create the stream refused reads the key again and writes it at the
// next term over the revision it read, a write that expects no empty key: the second's answer is
// then its create's refusal (lastSeqCreateKey), and the record it wrote replaces the first's as the
// protocol replaces a term's record (lastSeqOwnerKeyOf).
//
// The Gate is the rest of each contender's acquisition, both fence installs and then its
// activation, the compare-and-set on the owner-key revision it wrote: a contender whose key another
// write replaced is refused there and never acts as the partition's owner. The planted change of
// the PlantedNoGate control is a create without the checkpoint (lastSeqPlantedCreate).
func TestForcedOrderTheOwnerKeyCreateUnderTheLastSeqFault(t *testing.T) {
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "C1",
		Record:    "a partition's owner key, created with its checkpoint (store.Contender.TakeOwnerKey, createKey in internal/fanout/store/contender.go)",
		Owner:     "INFRA-8633",
		Account:   "$G",
		Stream:    lastSeqStateStream,
		Subject:   lastSeqStateSubject(store.OwnerKey(lastSeqPartition)),
		Provision: provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r := newLastSeqAcquisition(t, rig)
			gate := func(c *store.Contender) func(context.Context) (bool, string) {
				return func(ctx context.Context) (bool, string) {
					owner, why := lastSeqActivation(ctx, c, c.InstallCopyFence, c.InstallMailboxFence)
					if owner == nil {
						return false, why
					}
					return true, fmt.Sprintf("its activation at term %d landed on the owner-key revision it wrote", owner.Term())
				}
			}
			second := lastSeqCreateKey(r.second)
			if trial.Variant == lastseqfault.PlantedNoGate {
				second = lastSeqPlantedCreate(r.secondConn, lastSeqSecondHolder)
			}
			return &lastseqfault.Contender{Name: lastSeqFirst, Write: lastSeqCreateKey(r.first), Owns: lastSeqOwnerKeyOf(lastSeqFirstHolder, true), Gate: gate(r.first)},
				&lastseqfault.Contender{Name: lastSeqSecond, Write: second, Owns: lastSeqOwnerKeyOf(lastSeqSecondHolder, false), Gate: gate(r.second)}
		},
		Bound: "a contender acts as the partition's owner only from its activation, a compare-and-set on the owner-key revision it wrote, " +
			"and an owner's every state batch is conditional on that revision, so a key another write replaced refuses its next write",
	})
}

// lastSeqCreateKey is c's step 1 on a key it reads absent, which creates the key at term 1. The
// step starts c's read of the partition's state under the step's own context, and the activation
// joins that read, so the step runs under a context the harness's bound on the write does not end;
// each request of the step keeps its own bound. A step that ends at a later term wrote the key by
// compare-and-set after its create was refused, and answers that refusal.
func lastSeqCreateKey(c *store.Contender) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := c.TakeOwnerKey(context.WithoutCancel(ctx)); err != nil {
			return err
		}
		if term := c.Term(); term != 1 {
			return fmt.Errorf("its create of the owner key was refused, and it then wrote the key at term %d over the revision it read again", term)
		}
		return nil
	}
}

// lastSeqOwnerKeyOf is the Owns of the contender whose owner-key create names holder at term 1. The
// key holds one version, and a step 1 writes a later term's record only by compare-and-set over the
// revision it read, as the protocol replaces a term's record: where replaced is set, such a record
// counts as this contender's, the first's, whose create it replaced, and not as a value lost.
func lastSeqOwnerKeyOf(holder string, replaced bool) func([]byte) bool {
	return func(data []byte) bool {
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		return err == nil && (record.Holder == holder && record.Term == 1 || replaced && record.Term > 1)
	}
}

// lastSeqPlantedCreate is the planted change of the PlantedNoGate control: holder's owner key
// created at term 1 through the guard (bus.CreateIfAbsent) by the key's message alone, with no
// checkpoint and so none of the checkpoint's condition, as a create that trusts its guard would make
// it. The harness's own plant drops the Gate alone, and under the transient fault the checkpoint's
// condition, on a subject the fault leaves alone, refuses the second contender's batch.
func lastSeqPlantedCreate(conn *natsgo.Conn, holder string) func(context.Context) error {
	return func(ctx context.Context) error {
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutOwner{Term: 1, Holder: holder, Phase: listenerwire.FanoutPhaseAcquiring})
		if err != nil {
			return err
		}
		subject := lastSeqStateSubject(store.OwnerKey(lastSeqPartition))
		_, err = bus.CreateIfAbsent(ctx, bus.JetStreamAPI{Requests: conn}, lastSeqStateStream, subject, lastSeqGuardWriter, lastSeqPublishExpecting(conn, lastSeqStateStream, subject, value))
		return err
	}
}

// Row C3: a partition's copy fence, notifications.envoy.fanout.owner.<partition> in
// ENVOY_NOTIFICATIONS, installed where the contender's read finds no version
// (store.Contender.InstallCopyFence, install in fence.go), through the guard (bus.CreateIfAbsent).
// The race is two contenders' first installs after both took the owner key, the first at term 1
// and the second at term 2 over it: the first, which does not yet know the second took the key,
// installs its version, and the second's read found none.
//
// The Gate is the rest of each contender's acquisition, its mailbox fence's install and its
// activation, and then whether the copy fence's newest version is its own: every control record
// of an owner is conditional on its copy-fence version's sequence (fencedControl, authority.go).
// The planted change of both controls is a contender that acts as the fence's holder on its
// install's answer whatever that check answers, as row A3's walk keeps forwarding after a refusal:
// an install that a lasting fault after the second's reads meets lands, so the harness's own plant,
// which reads a refusal as success, has none to read.
func TestForcedOrderTheCopyFenceFirstInstallUnderTheLastSeqFault(t *testing.T) {
	subject := native.CopyFenceSubject(uint64(lastSeqPartition))
	var r *lastSeqAcquisition
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "C3",
		Record:    "a partition's copy fence, at its first install (store.Contender.InstallCopyFence, install in internal/fanout/store/fence.go)",
		Owner:     "INFRA-8633",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   subject,
		Provision: provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r = newLastSeqAcquisition(t, rig)
			r.takeKeys(t)
			planted := lastSeqPlanted(trial)
			first := &lastseqfault.Contender{
				Name: lastSeqFirst, Write: r.first.InstallCopyFence, Owns: lastSeqFenceOf(lastSeqFirstHolder),
				Gate: lastSeqFenceGate(r.first, r.firstConn, lastSeqFirstHolder, planted, (*store.Owner).CopyFence, r.first.InstallMailboxFence),
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecond, Write: r.second.InstallCopyFence, Owns: lastSeqFenceOf(lastSeqSecondHolder),
				Gate: lastSeqFenceGate(r.second, r.secondConn, lastSeqSecondHolder, planted, (*store.Owner).CopyFence, r.second.InstallMailboxFence),
			}
			return first, second
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqFenceVersions(ctx, r.firstConn, bus.Stream, subject)
		},
		Bound: "an owner's every control record is conditional on its copy-fence version's sequence, so a version another install " +
			"stored above it refuses the owner's next one, and the owner's read after that refusal stops it (fencedControl)",
	})
}

// Row C4: a partition's mailbox fence, notifications.envoy.mailbox.fence.<partition> in
// ENVOY_MAILBOXES, installed where the contender's read finds no version
// (store.Contender.InstallMailboxFence, install in fence.go), through the guard
// (bus.CreateIfAbsent). The race is row C3's on the mailbox fence: both contenders took the owner
// key, the first at term 1 and the second at term 2, and both installed their copy fences, the
// second's over the first's.
//
// The Gate is each contender's activation, and then whether the mailbox fence's newest version is
// its own: every copy and marker of an owner is conditional on its mailbox-fence version's
// sequence. The planted change of both controls is row C3's.
func TestForcedOrderTheMailboxFenceFirstInstallUnderTheLastSeqFault(t *testing.T) {
	subject := native.MailboxFenceSubject(uint64(lastSeqPartition))
	var r *lastSeqAcquisition
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "C4",
		Record:    "a partition's mailbox fence, at its first install (store.Contender.InstallMailboxFence, install in internal/fanout/store/fence.go)",
		Owner:     "INFRA-8633",
		Account:   "$G",
		Stream:    native.MailboxStream,
		Subject:   subject,
		Provision: provisionLastSeqStores,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			r = newLastSeqAcquisition(t, rig)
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
				Gate: lastSeqFenceGate(r.first, r.firstConn, lastSeqFirstHolder, planted, (*store.Owner).MailboxFence),
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecond, Write: r.second.InstallMailboxFence, Owns: lastSeqFenceOf(lastSeqSecondHolder),
				Gate: lastSeqFenceGate(r.second, r.secondConn, lastSeqSecondHolder, planted, (*store.Owner).MailboxFence),
			}
			return first, second
		},
		Effects: func(ctx context.Context, _ *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return lastSeqFenceVersions(ctx, r.firstConn, native.MailboxStream, subject)
		},
		Bound: "an owner's every copy and marker is conditional on its mailbox-fence version's sequence, so a version another install " +
			"stored above it refuses the owner's next one",
	})
}
