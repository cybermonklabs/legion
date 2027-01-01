package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARegistryOverKeysAnEarlierListenerStoredOpensAndReapsThem(t *testing.T) {
	t.Parallel()
	readableRole, unreadableRole := testnats.LegacyKeys(bus.RoleClaimBucket, "r")
	readableSession, unreadableSession := testnats.LegacyKeys(bus.InterestBucket, "s")
	rawOnlyRole, rawOnlySession := testnats.RawOnlyKey(bus.RoleClaimBucket, "o"), testnats.RawOnlyKey(bus.InterestBucket, "o")
	stale := registryClockStart.Add(-time.Hour).UnixMilli()
	registry, rawInterests, rawRoles := openRegistryOver(t, func(_ natsgo.JetStreamContext, rawInterests, rawRoles natsgo.KeyValue) {
		for role, holder := range map[string]string{"reviewer": "ses_live", readableRole: readableSession, unreadableRole: unreadableSession, rawOnlyRole: "ses_gone"} {
			claim, err := json.Marshal(RoleClaim{HolderSessionID: holder, ClaimedAt: stale})
			if err != nil {
				t.Fatalf("encode claim: %v", err)
			}
			if _, err := rawRoles.Put(role, claim); err != nil {
				t.Fatalf("store the %d-byte role: %v", len(role), err)
			}
		}
		for _, sessionID := range []string{"ses_live", readableSession, unreadableSession, rawOnlySession} {
			putInterest(t, rawInterests, Interest{SessionID: sessionID, MachineID: "earlier", Topics: []string{"notifications.agent." + sessionID[:8]}, UpdatedAt: stale}, nil)
		}
	})
	assertRoleHolder(t, registry, "reviewer", "ses_live")
	assertRoleHolder(t, registry, readableRole, readableSession)
	for _, sessionID := range []string{"ses_live", readableSession, unreadableSession} {
		if _, err := registry.Get(context.Background(), sessionID); err != nil {
			t.Fatalf("get the %d-byte session's interest: %v", len(sessionID), err)
		}
	}
	if _, err := registry.Remove(context.Background(), "ses_elsewhere", nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("remove a session while an unreadable claim is stored: %v", err)
	}

	isAlive := func(sessionID string) bool { return sessionID == "ses_live" }
	if sweep, err := registry.Reap(t.Context(), func(sessionID string) (bool, error) { return isAlive(sessionID), nil }, interestLastWrite(registry), 0); err != nil || sweep != (InterestSweep{Reaped: 2}) {
		t.Fatalf("Reap = %+v, %v; want both earlier sessions' interests deleted", sweep, err)
	}
	if _, err := registry.ReapRoleClaims(context.Background(), isAlive, 0, 0); err != nil {
		t.Fatalf("reap role claims: %v", err)
	}
	for bucket, want := range map[natsgo.KeyValue][]string{rawInterests: {"ses_live", rawOnlySession}, rawRoles: {"reviewer", rawOnlyRole}} {
		keys, err := bucket.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatalf("list %s: %v", bucket.Bucket(), err)
		}
		slices.Sort(keys)
		slices.Sort(want)
		if !slices.Equal(keys, want) {
			t.Fatalf("%s holds %d keys after the reapers, want the live one and the one past a delete's bound", bucket.Bucket(), len(keys))
		}
	}
	assertRoleHolder(t, registry, "reviewer", "ses_live")
}

func TestAnEdgeReadsTheClaimOfTheLongestRoleASharedListenerWrites(t *testing.T) {
	t.Parallel()
	for _, machineBytes := range []int{30, 42, 53} {
		t.Run(strconv.Itoa(machineBytes), func(t *testing.T) {
			t.Parallel()
			longest := strings.Repeat("r", 3968)
			hub, rawInterests, _ := openRegistryOver(t, func(natsgo.JetStreamContext, natsgo.KeyValue, natsgo.KeyValue) {})
			if within, past := hub.roles().RefusesWrite(longest), hub.roles().RefusesWrite(longest+"r"); within != nil || past == nil {
				t.Fatalf("setup: a shared listener refuses a role of %d bytes with %v and one a byte longer with %v, want only the longer refused", len(longest), within, past)
			}
			stale := registryClockStart.Add(-time.Hour).UnixMilli()
			for role, holder := range map[string]string{longest: "ses_live", "planner": "ses_gone"} {
				claim, err := json.Marshal(RoleClaim{HolderSessionID: holder, ClaimedAt: stale})
				if err != nil {
					t.Fatalf("encode claim: %v", err)
				}
				if _, err := hub.roles().Put(role, claim); err != nil {
					t.Fatalf("store the %d-byte role as a shared listener does: %v", len(role), err)
				}
			}
			putInterest(t, rawInterests, Interest{SessionID: "ses_live", MachineID: "hub", Topics: []string{"notifications.agent.ses_live"}, UpdatedAt: stale}, nil)

			client, err := bus.Connect([]string{hub.roles().Conn().ConnectedUrl()}, bus.WithInboxPrefix("_INBOX_envoy_edge_"+strings.Repeat("e", machineBytes)), bus.WithStreamMessageReads())
			if err != nil {
				t.Fatalf("connect the edge: %v", err)
			}
			t.Cleanup(client.Close)
			edge, err := openOnScanClock(t, t.Context(), client.Conn, WithReplicas(1), WithClock(clocktest.New(registryClockStart).Now))
			if err != nil {
				t.Fatalf("open the edge's registry: %v", err)
			}
			if err := edge.WaitForCacheReady(testwait.Context(t)); err != nil {
				t.Fatalf("wait for the edge's cache: %v", err)
			}
			sweep, err := edge.ReapRoleClaims(t.Context(), func(sessionID string) bool { return sessionID == "ses_live" }, 0, 0)
			if err != nil || sweep.Reaped != 1 {
				t.Errorf("the edge's role reaper = %+v, %v; want the gone session's claim deleted and no other", sweep, err)
			}
			assertRoleHolder(t, hub, "planner", "")
			assertRoleHolder(t, hub, longest, "ses_live")
			claim, err := edge.roles().Get(longest)
			if err != nil {
				t.Fatalf("read the claim to renew it: %v", err)
			}
			if _, err := edge.roles().Update(longest, claim.Value(), claim.Revision()); err != nil {
				t.Errorf("the edge cannot renew the claim of a role of %d bytes: %v", len(longest), err)
			}
			outage := errors.New("the list of private projects did not answer")
			for _, sessionID := range []string{"ses_live", strings.Repeat("s", 3960)} {
				if recorded := edge.RecordRenewalFailures(sessionID, outage, nil, HolderEpochs{longest: 1}); !slices.Equal(recorded, []string{longest}) {
					t.Errorf("the edge recorded %d roles of an outage for a session id of %d bytes that states a role of %d bytes, want that role", len(recorded), len(sessionID), len(longest))
				}
			}
			sweep, err = edge.ReapRoleClaims(t.Context(), func(string) bool { return false }, 0, 0)
			if err != nil || sweep.Reaped != 1 {
				t.Errorf("the edge's role reaper = %+v, %v; want the longest role's claim deleted", sweep, err)
			}
			assertRoleHolder(t, hub, longest, "")
		})
	}
}

func TestAClaimOfARoleAnEarlierListenersSessionHeldSucceeds(t *testing.T) {
	t.Parallel()
	readable, unreadable := testnats.LegacyKeys(bus.InterestBucket, "s")
	roles := map[string]string{"legacy-readable": readable, "legacy-unreadable": unreadable}
	registry, _, _ := openRegistryOver(t, func(_ natsgo.JetStreamContext, rawInterests, rawRoles natsgo.KeyValue) {
		for role, holder := range roles {
			claim, err := json.Marshal(RoleClaim{HolderSessionID: holder, ClaimedAt: registryClockStart.UnixMilli()})
			if err != nil {
				t.Fatalf("encode claim: %v", err)
			}
			if _, err := rawRoles.Put(role, claim); err != nil {
				t.Fatalf("store the claim of %s: %v", role, err)
			}
			putInterest(t, rawInterests, Interest{SessionID: holder, MachineID: "earlier", Topics: []string{"notifications.agent." + holder, "notifications.role." + role}, UpdatedAt: registryClockStart.UnixMilli()}, nil)
		}
	})
	registerBeforeClaim(t, registry, "ses_new", "example-host")
	for role, holder := range roles {
		item, _, err := registry.SetRole("ses_new", "example-host", role, false)
		if err != nil {
			t.Fatalf("claim %s from a %d-byte session: %v", role, len(holder), err)
		}
		if !slices.Contains(item.Topics, "notifications.role."+role) {
			t.Fatalf("the claimant's interest %v lacks the role's topic", item.Topics)
		}
		assertRoleHolder(t, registry, role, "ses_new")
	}
}

func TestARegistryOverKeysOutsideTheNATSKeyAlphabetGoesOn(t *testing.T) {
	t.Parallel()
	type stored struct {
		bucket, key string
		value       any
	}
	open := func(t *testing.T, entries ...stored) (*Registry, natsgo.KeyValue, natsgo.KeyValue) {
		t.Helper()
		return openRegistryOver(t, func(js natsgo.JetStreamContext, _, _ natsgo.KeyValue) {
			for _, entry := range entries {
				buf, err := json.Marshal(entry.value)
				if err != nil {
					t.Fatalf("encode %s in %s: %v", entry.key, entry.bucket, err)
				}
				if _, err := js.Publish("$KV."+entry.bucket+"."+entry.key, buf); err != nil {
					t.Fatalf("store %s in %s: %v", entry.key, entry.bucket, err)
				}
			}
		})
	}
	stale := registryClockStart.Add(-time.Hour).UnixMilli()
	interest := func(sessionID string) stored {
		return stored{bus.InterestBucket, sessionID, Interest{SessionID: sessionID, MachineID: "earlier", Topics: []string{"notifications.agent." + sessionID}, UpdatedAt: stale}}
	}
	claim := func(role, holder string) stored {
		return stored{bus.RoleClaimBucket, role, RoleClaim{HolderSessionID: holder, ClaimedAt: stale, ClientInstanceID: roleClaimInstance}}
	}
	keys := func(t *testing.T, bucket natsgo.KeyValue) []string {
		t.Helper()
		keys, err := bucket.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatalf("list %s: %v", bucket.Bucket(), err)
		}
		slices.Sort(keys)
		return keys
	}
	isAlive := func(sessionID string) bool { return sessionID == "ses_live" }

	t.Run("the interest reaper skips an interest it cannot delete", func(t *testing.T) {
		t.Parallel()
		registry, rawInterests, _ := open(t, interest("ses:bad"), interest("ses_live"), interest("ses_gone"))
		if sweep, err := registry.Reap(t.Context(), func(sessionID string) (bool, error) { return isAlive(sessionID), nil }, interestLastWrite(registry), 0); err != nil || sweep != (InterestSweep{Reaped: 1}) {
			t.Fatalf("Reap = %+v, %v; want ses_gone's interest deleted and ses:bad's skipped", sweep, err)
		}
		if got, want := keys(t, rawInterests), []string{"ses:bad", "ses_live"}; !slices.Equal(got, want) {
			t.Fatalf("interests after the reaper = %v, want %v", got, want)
		}
	})

	t.Run("removing a session skips a claim it cannot read", func(t *testing.T) {
		t.Parallel()
		registry, _, _ := open(t, claim("bad:role", "ses_leaving"), claim("reviewer", "ses_leaving"), interest("ses_leaving"))
		if _, err := registry.Remove(context.Background(), "ses_leaving", nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("remove a session while a claim is stored under bad:role: %v", err)
		}
		assertRoleHolder(t, registry, "reviewer", "")
		assertInterestTopicsForSession(t, registry, "ses_leaving")
	})

	t.Run("the role reaper skips a claim it cannot read or delete", func(t *testing.T) {
		t.Parallel()
		registry, _, rawRoles := open(t, claim("bad:role", "ses_gone"), claim("reviewer", "ses_live"), claim("planner", "ses_gone"))
		if sweep, err := registry.ReapRoleClaims(context.Background(), isAlive, 0, 0); err != nil || sweep.Reaped != 1 {
			t.Fatalf("reap role claims = %+v, %v; want planner's, skipping bad:role", sweep, err)
		}
		if got, want := keys(t, rawRoles), []string{"bad:role", "reviewer"}; !slices.Equal(got, want) {
			t.Fatalf("claims after the role reaper = %v, want %v", got, want)
		}
	})
}

func openRegistryOver(t *testing.T, seed func(js natsgo.JetStreamContext, rawInterests, rawRoles natsgo.KeyValue)) (*Registry, natsgo.KeyValue, natsgo.KeyValue) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawInterests, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create interest bucket: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create role bucket: %v", err)
	}
	seed(js, rawInterests, rawRoles)
	registry, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clocktest.New(registryClockStart).Now))
	if err != nil {
		t.Fatalf("open the registry over the stored keys: %v", err)
	}
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the cache: %v", err)
	}
	return registry, rawInterests, rawRoles
}
