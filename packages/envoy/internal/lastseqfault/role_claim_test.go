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
// A session acts as the role's holder in two ways, and the case reads both. Role delivery gives a
// role's messages to the session the claim record names (roles.ResolveHolder, through
// store.Registry.RoleClaim), so the Watch reads the claim through each session's own registry,
// every few milliseconds, from the moment the second claim goes out until the fault has cleared: a
// read that names the first session after the second was told its claim landed is a delivery that
// could still reach the first session. A session's client takes the claim's answer as holding the
// role until its next registration refresh, whose renewal (store.Registry.RenewRoleClaims, the Gate)
// renews nothing for a claim another write replaced.
func TestForcedOrderTheRoleClaimUnderTheLastSeqFault(t *testing.T) {
	var registries map[string]*store.Registry
	lastseqfault.Run(t, lastseqfault.Case{
		Row:     "A4",
		Record:  "a role's claim (store.Registry.SetRoleWithPrevious, internal/store/role_claim.go)",
		Owner:   "INFRA-7052",
		Account: "$G",
		Stream:  "KV_" + bus.RoleClaimBucket,
		Subject: "$KV." + bus.RoleClaimBucket + "." + faultRole,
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
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			first, firstRegistry := claimant(t, rig, 1, "session-a")
			second, secondRegistry := claimant(t, rig, 2, "session-b")
			registries = map[string]*store.Registry{first.Name: firstRegistry, second.Name: secondRegistry}
			return first, second
		},
		Watch: func(ctx context.Context, first, second *lastseqfault.Contender, stop <-chan struct{}) []lastseqfault.Reading {
			return watchClaims(ctx, registries, []*lastseqfault.Contender{first, second}, stop)
		},
		Bound: fmt.Sprintf("a session's client holds the role on its claim's answer until its next registration refresh, "+
			"every %s (contracts.SessionHeartbeat), whose renewal renews no claim another write replaced", contracts.SessionHeartbeat),
	})
}

// claimRead is how often the Watch reads the claim through each registry.
const claimRead = 2 * time.Millisecond

// watchClaims reads faultRole's claim through each contender's registry every claimRead until
// stop closes, and answers each reading, naming the contender whose session the claim names.
func watchClaims(ctx context.Context, registries map[string]*store.Registry, contenders []*lastseqfault.Contender, stop <-chan struct{}) []lastseqfault.Reading {
	sessions := map[string]string{}
	for _, who := range contenders {
		sessions[sessionOf(who.Name)] = who.Name
	}
	var readings []lastseqfault.Reading
	tick := time.NewTicker(claimRead)
	defer tick.Stop()
	for {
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
			readings = append(readings, lastseqfault.Reading{At: time.Now(), Reader: who.Name + "'s registry", Holder: holder})
		}
		select {
		case <-stop:
			return readings
		case <-ctx.Done():
			return readings
		case <-tick.C:
		}
	}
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
	unclaimed := uint64(0)
	return &lastseqfault.Contender{
		Name: name,
		Write: func(ctx context.Context) error {
			_, err := reg.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
				SessionID:           session,
				MachineID:           machine,
				Role:                faultRole,
				Soft:                true,
				IfClaimRevision:     &unclaimed,
				ReadClaimFromLeader: true,
			})
			return err
		},
		Owns: func(data []byte) bool {
			claim, err := store.DecodeRoleClaim(data)
			return err == nil && claim.HolderSessionID == session
		},
		Gate: func(ctx context.Context) (bool, string) {
			record := store.Interest{SessionID: session, MachineID: machine, Topics: []string{contracts.RoleTopicPrefix + faultRole}}
			renewal, err := reg.RenewRoleClaims(ctx, session, "", record, time.Now().UnixMilli(), nil)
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
