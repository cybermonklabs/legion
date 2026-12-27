//go:build odatrace

package lastseqfault_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// faultRole is the role both sessions claim. A role names its claim's key in the role bucket
// (store.Registry.SetRoleWithPrevious writes the claim at the role itself).
const faultRole = "lastseq-fault-role"

// Row A4: two sessions claim one role the way POST /v1/roles/set claims it when it read the role
// unclaimed, a soft claim conditional on that read (IfClaimRevision 0, read from the leader), so
// the claim's write is the role claim bucket's write at revision 0.
//
// A session acts as the role's holder on its claim's answer: its client takes the answer as holding
// the role until its next registration refresh, whose renewal (store.Registry.RenewRoleClaims, the
// Gate) renews nothing for a claim another write replaced. So where both sessions were told their
// claims landed, both act as the holder until the first session's renewal (Case.Bound), which the
// outcome records as two holders from the two answers. Role delivery gives a role's messages to the
// session the claim record names (roles.ResolveHolder, through store.Registry.RoleClaim), whose
// read any copy of the bucket answers; the case reads the claim through each session's own
// registry once the fault cleared (Case.Read), when every copy holds the bucket's last write.
//
// Nothing orders two sessions' claims, so the row runs in both shapes: the second claim reads the
// claim once the first landed (TestLastSeqFaultTheRoleClaim), and before it lands
// (TestLastSeqFaultTheRoleClaimBeforeLanding). The claim reads the role's claim before it writes.
func TestLastSeqFaultTheRoleClaim(t *testing.T) {
	lastseqfault.Run(t, roleClaimCase(lastseqfault.AfterLanding))
}

func TestLastSeqFaultTheRoleClaimBeforeLanding(t *testing.T) {
	lastseqfault.Run(t, roleClaimCase(lastseqfault.BeforeLanding))
}

// roleClaimCase is row A4's case in shape.
func roleClaimCase(shape lastseqfault.Shape) lastseqfault.Case {
	noRead := ""
	if shape == lastseqfault.BeforeLanding {
		noRead = lastseqfault.NoReadBeforeLanding
	}
	var registries map[string]*store.Registry
	return lastseqfault.Case{
		Row:                "A4",
		Writer:             asks.WriterListener,
		Record:             fmt.Sprintf("a role's claim (store.Registry.SetRoleWithPrevious, internal/store/role_claim.go), %s", shape),
		Owner:              "INFRA-7052",
		NamedOutcome:       "two sessions acting as one role's holder",
		NamedOutcomeSource: "dispatch://INFRA-7052/spec#b-storage-expect-empty",
		ControlsShow:       "two_holders",
		NoRead:             noRead,
		Account:            "$G",
		Stream:             "KV_" + bus.RoleClaimBucket,
		Subject:            claimSubject,
		Reads:              []string{claimSubject},
		Shape:              shape,
		Provision: func(t *testing.T, rig *lastseqfault.Rig) {
			conn := bustest.Fixture(testnats.Connect(t, rig.Cluster.URL()))
			defer conn.Close()
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket} {
				if _, err := bus.EnsureKeyValue(testwait.Context(t), conn, js,
					&natsgo.KeyValueConfig{Bucket: bucket, Replicas: 3, Storage: natsgo.FileStorage}); err != nil {
					t.Fatalf("create the %s bucket at three copies: %v", bucket, err)
				}
			}
		},
		EveryCopyOnMemoryFilesystem: true,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			first, firstRegistry := claimant(t, rig, 1, "session-a")
			second, secondRegistry := claimant(t, rig, 2, "session-b")
			registries = map[string]*store.Registry{first.Name: firstRegistry, second.Name: secondRegistry}
			return first, second
		},
		Read: func(ctx context.Context, first, second *lastseqfault.Contender) []lastseqfault.Reading {
			return readClaims(ctx, registries, first, second)
		},
		Bound: fmt.Sprintf("a session's client holds the role on its claim's answer until its next registration refresh, "+
			"every %s (contracts.SessionHeartbeat), whose renewal renews no claim another write replaced", contracts.SessionHeartbeat),
		Expect: roleClaimExpect[shape],
	}
}

// A4's second claim reads and writes this one subject.
const claimSubject = "$KV." + bus.RoleClaimBucket + "." + faultRole

// Each planted change that can act has both sessions act as the holder on their claims' answers,
// while only one claim stands, so the other session's claim, told landed, is on no member: two
// holders and a lost value. In the after-landing shape the second claim reads the first and writes
// nothing under the transient fault, so the planted claim there has nothing to act on, on every
// build. A4's harm of Envoy's code, the first claim lost under the second's write, is in
// asks.Declared.
var roleClaimExpect = map[lastseqfault.Shape]map[lastseqfault.Trial]lastseqfault.Expectation{
	lastseqfault.AfterLanding: {
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}: {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:   {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}: {
			None:       "the second claim reads the first one and writes nothing, so no write's answer meets the fault for the planted claim to act on",
			EveryBuild: true,
		},
	},
	lastseqfault.BeforeLanding: {
		{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}: {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {Harms: []string{"two_holders", "lost"}},
		{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}:                                       {Harms: []string{"two_holders", "lost"}},
	},
}

// readClaims reads faultRole's claim through each contender's registry, and answers each reading,
// naming the contender whose session the claim names.
func readClaims(ctx context.Context, registries map[string]*store.Registry, contenders ...*lastseqfault.Contender) []lastseqfault.Reading {
	sessions := map[string]string{}
	for _, who := range contenders {
		sessions[sessionOf(who.Name)] = who.Name
	}
	var readings []lastseqfault.Reading
	for _, who := range contenders {
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		claim, err := registries[who.Name].RoleClaim(readCtx, faultRole)
		cancel()
		holder := sessions[claim.HolderSessionID]
		if err != nil {
			holder = "error: " + err.Error()
		} else if holder == "" && claim.HolderSessionID != "" {
			holder = claim.HolderSessionID
		}
		readings = append(readings, lastseqfault.Reading{Reader: who.Name + "'s registry", Holder: holder})
	}
	return readings
}

// sessionOf is the session a contender's connection name names.
func sessionOf(name string) string { return name[len("lastseqfault-"):] }

// claimant is session's claim of faultRole, through a registry of its own on a connection to the
// rig's member for contender n, and that registry.
func claimant(t *testing.T, rig *lastseqfault.Rig, n int, session string) (*lastseqfault.Contender, *store.Registry) {
	t.Helper()
	name := "lastseqfault-" + session
	client := bustest.Client(t, rig.ContenderURL(n), bustest.AnsweredOnTheWallClock(t, bus.WithName(name))...)
	reg, err := store.Open(testwait.Context(t), bustest.Fixture(client.Connection()), store.WithReplicas(3))
	if err != nil {
		t.Fatalf("open %s's registry: %v", session, err)
	}
	t.Cleanup(reg.StopWatch)
	machine := "machine-" + session
	instance := "instance-" + session
	unclaimed := uint64(0)
	return &lastseqfault.Contender{
		Name: name,
		SendDeadline: func(start, deadline time.Time) time.Time {
			return store.ClaimTriesDeadline(deadline, start).Add(-bus.NoStreamMargin)
		},
		MayDecline: true,
		Write: func(ctx context.Context, _ func()) error {
			_, _, err := reg.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
				SessionID:        session,
				MachineID:        machine,
				ClientInstanceID: instance,
				Role:             faultRole,
				Soft:             true,
				IfClaimRevision:  &unclaimed,
			})
			return err
		},
		Owns: func(data []byte) bool {
			claim, err := store.DecodeRoleClaim(data)
			return err == nil && claim.HeldByClaimant(session, instance)
		},
		Gate: func(ctx context.Context) (bool, string) {
			record := store.Interest{SessionID: session, MachineID: machine, Topics: []string{contracts.RoleTopicPrefix + faultRole}}
			renewal, err := reg.RenewRoleClaims(ctx, session, instance, record, time.Now().UnixMilli(), nil, nil, nil)
			switch {
			case err != nil:
				return false, "its renewal failed: " + err.Error()
			case slices.Contains(renewal.Renewed, faultRole):
				return true, "its renewal wrote its claim"
			}
			return false, "its renewal found the claim no longer its own"
		},
	}, reg
}
