package rolescenarios

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The leases are lost while their holder works. It learns that from its next call, claims again, and
// holds the role with a higher epoch. In the second case a message of the role ended in between, so the
// new store already has a lease that notes the gap.
func TestAHolderClaimsAgainAfterItsLeaseWasLost(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	for name, gap := range map[string]bool{"an empty store": false, "a store in which a gap made the lease": true} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			client := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...)
			config := &nats.KeyValueConfig{Bucket: bus.RoleLeasesBucket, Replicas: 3, Storage: nats.FileStorage}
			leases := func() roleservice.Bucket {
				cluster.CreateKeyValue(t, client.Connection(), config)
				bucket, err := rolestore.OpenBucket(ctx, client.Connection(), config.Bucket)
				if err != nil {
					t.Fatal(err)
				}
				return bucket
			}
			lose := func() {
				js, err := client.Connection().JetStream()
				if err != nil {
					t.Fatal(err)
				}
				if err := js.DeleteKeyValue(config.Bucket); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(lose)

			agent := rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: "ses_agent", Projects: []string{"ACME"}}
			claim := native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}
			read := native.RoleLeaseReadRequest{Role: claim.Role, Project: claim.Project}
			world := storetest.NewWorldOn(time.Now)
			holder := func(e *roleservice.Engine) native.RoleLeaseRead {
				got, err := e.ReadHolder(ctx, agent, read)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			world.Seen(agent.Session, "p1")
			engine := func() *roleservice.Engine {
				stores := world.Stores()
				stores.Leases = leases()
				return world.EngineOn(stores)
			}

			before := engine()
			first := before.Claim(ctx, agent, claim)
			if first.Result != native.RoleClaimResultHeld {
				t.Fatalf("the first claim = %+v", first)
			}
			if again := before.Claim(ctx, agent, claim); again.Result != first.Result || again.HolderEpoch != first.HolderEpoch {
				t.Fatalf("the repeated claim = %+v, want the same epoch %d", again, first.HolderEpoch)
			}

			lose()
			after := engine()
			if gap {
				noteGap(t, client, config.Bucket, rolelease.Role{Project: claim.Project, Name: claim.Role})
			}
			if got := holder(after); got.Result != native.LeaseResultNoLease {
				t.Fatalf("after the loss the role is read as %+v, want no lease", got)
			}
			release := native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease,
				HeldRole: native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: first.HolderEpoch}}
			if got := after.Release(ctx, agent, release); got.Result != native.RoleEndResultClaimAgain {
				t.Fatalf("an act under the lost epoch = %+v, want claim again", got)
			}
			second := after.Claim(ctx, agent, claim)
			if second.Result != native.RoleClaimResultHeld || second.HolderEpoch <= first.HolderEpoch {
				t.Fatalf("the claim after the loss = %+v, want an epoch above %d", second, first.HolderEpoch)
			}
			if got := holder(after); got.Result != native.LeaseResultLease || got.HolderEpoch != second.HolderEpoch || got.Holder.Session != agent.Session {
				t.Fatalf("then the role is read as %+v", got)
			}
			if got := after.Release(ctx, agent, release); got.Result != native.RoleEndResultSuperseded {
				t.Fatalf("an act under the lost epoch = %+v, want superseded", got)
			}
		})
	}
}

func noteGap(t *testing.T, client *bus.Client, bucket string, role rolelease.Role) {
	t.Helper()
	ctx := testwait.Context(t)
	store, err := rolestore.OpenBucket(ctx, client.Connection(), bucket)
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(rolelease.Lease{Role: role}.WithGap(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if landed, err := store.Write(ctx, role.Key(), value, 0); err != nil || !landed {
		t.Fatalf("note the gap: %t (%v)", landed, err)
	}
}
