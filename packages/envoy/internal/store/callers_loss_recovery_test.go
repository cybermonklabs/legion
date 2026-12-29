package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type storeLossRig struct {
	client   *bus.Client
	hold     *testnats.ReplyHold
	registry *Registry
	ctx      context.Context
	logs     *logtest.Buffer
}

func newStoreLossRig(t *testing.T) *storeLossRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	logs := &logtest.Buffer{}
	reg, err := openOnScanClock(t, testwait.Context(t), bustest.Fixture(client.Connection()), WithReplicas(1), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the interest and role claim caches to finish their first reads", func() ([2]bool, bool) {
		interests, roles := reg.watcher.Following(), reg.roleWatcher.Following()
		return [2]bool{interests, roles}, interests && roles
	})
	reg.StopWatch()
	return &storeLossRig{client: client, hold: hold, registry: reg, ctx: testwait.Context(t), logs: logs}
}

func (r *storeLossRig) lose(t *testing.T, subject string, readBack bool, call func() error) error {
	t.Helper()
	held := r.hold.Hold(subject)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "a withheld reply on "+subject, func() (bool, bool) {
		select {
		case <-held.Withheld():
			return true, true
		case err := <-answered:
			t.Fatalf("caller returned before its reply was held: %v", err)
		default:
		}
		return false, false
	})
	if readBack {
		r.hold.Drop()
	} else {
		r.hold.Cut()
	}
	err := testwait.Receive(t, "the store caller to answer its lost request", answered)
	r.hold.Restore()
	testwait.Until(t, "the store client to reconnect", func() (string, bool) {
		return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
	})
	return err
}

// If this test fails because it is brittle, delete it.
func TestEveryStoreBucketCallLostWithItsConnectionHasItsCallerRecovery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ReapRoleClaims", "ReapRoleClaims' scan", "RoleClaim", "SetRoleWithPrevious", "deleteInterestAt", "markRoleClaimHandedBack", "putInterestAt", "readRoleRecordFromLeader", "releaseReadExpiredRoleClaim", "releaseReadRoleClaim", "renewRoleClaim"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStoreLossRig(t)
			reg := r.registry
			const role, holder, instance = "caller-loss", "ses_caller_loss", "process-one"
			putRenewedRoleClaim(t, reg.roles().Legacy(), role, holder, instance, time.Now())
			claim, err := reg.RoleClaim(r.ctx, role)
			if err != nil {
				t.Fatal(err)
			}
			prefix := "$KV." + bus.RoleClaimBucket + "." + role
			var call func() error
			var sweep RoleClaimSweep
			var interestRevision uint64
			var row Interest
			switch name {
			case "ReapRoleClaims", "ReapRoleClaims' scan":
				keys := storeRoleClaimsUnderRefusedKeys(t, reg.roles().Legacy(), holder, []string{"x"})
				prefix = "$KV." + bus.RoleClaimBucket + "." + keys[0]
				if name == "ReapRoleClaims' scan" {
					prefix = "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket
				}
				call = func() error {
					var err error
					sweep, err = reg.ReapRoleClaims(r.ctx, func(string) bool { return true }, 0, time.Minute)
					return err
				}
			case "RoleClaim":
				prefix = "$JS.API.DIRECT.GET.KV_" + bus.RoleClaimBucket + "." + prefix
				call = func() error { _, err := reg.RoleClaim(r.ctx, role); return err }
			case "readRoleRecordFromLeader":
				prefix = "$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket
				call = func() error {
					_, _, _, err := reg.readRoleRecordFromLeader(r.ctx, role)
					return err
				}
			case "SetRoleWithPrevious":
				call = func() error {
					_, _, err := reg.SetRoleWithPrevious(r.ctx, RoleClaimRequest{Role: role, SessionID: holder, MachineID: "test-machine", ClientInstanceID: instance})
					return err
				}
			case "markRoleClaimHandedBack":
				call = func() error {
					return reg.markRoleClaimHandedBack(r.ctx, holder, role, claim, roleEpochStatement{})
				}
			case "releaseReadExpiredRoleClaim":
				call = func() error { _, err := reg.releaseReadExpiredRoleClaim(r.ctx, role, claim, 0); return err }
			case "releaseReadRoleClaim":
				call = func() error {
					_, err := reg.releaseReadRoleClaim(r.ctx, holder, role, claim, RoleReleaseAuthority{ClientInstanceID: instance}, roleEpochStatement{})
					return err
				}
			case "renewRoleClaim":
				call = func() error {
					_, err := reg.renewRoleClaim(r.ctx, role, holder, instance, 0, roleEpochStatement{})
					return err
				}
			case "deleteInterestAt", "putInterestAt":
				row = Interest{SessionID: holder, MachineID: "test-machine", Topics: []string{"notifications.caller.loss"}, UpdatedAt: time.Now().UnixMilli()}
				interestRevision, err = reg.interests().Put(holder, interestFixture(t, holder, row, reg.now))
				if err != nil {
					t.Fatal(err)
				}
				prefix = "$KV." + bus.InterestBucket + "." + holder
				if name == "deleteInterestAt" {
					call = func() error {
						_, err := reg.deleteInterestAt(r.ctx, holder, interestRevision, kvchunk.Layout{}, nil)
						return err
					}
				} else {
					call = func() error {
						_, _, err := reg.putInterestAt(r.ctx, holder, row, interestFixture(t, holder, row, reg.now), interestRevision, kvchunk.Layout{}, nil)
						return err
					}
				}
			}
			err = r.lose(t, prefix, name == "SetRoleWithPrevious", call)
			switch name {
			case "SetRoleWithPrevious":
				if err != nil {
					t.Fatalf("the claimant's read-back did not confirm its landed claim: %v", err)
				}
			case "ReapRoleClaims":
				if err != nil || sweep.Skipped != 1 || !strings.Contains(r.logs.String(), bus.ErrRequestLostWithConnection.Error()) {
					t.Fatalf("lost reaper delete: sweep %+v, error %v, log %s", sweep, err, r.logs)
				}
			case "ReapRoleClaims' scan":
				if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "role claims: read the bucket's stream state") {
					t.Fatalf("the reaper pass whose scan lost its read of the stream answered %v, want the loss naming that read", err)
				}
			default:
				if !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Fatalf("caller answered %v, want the loss", err)
				}
			}
			if name == "deleteInterestAt" {
				if got, err := reg.interests().ReadFromLeader(r.ctx, holder); err != nil || got.Kind != bus.LeaderMarker {
					t.Fatalf("lost delete read back as %+v, %v", got, err)
				}
				if _, err := reg.deleteInterestAt(r.ctx, holder, interestRevision, kvchunk.Layout{}, nil); err != nil {
					t.Fatalf("next delete: %v", err)
				}
				return
			}
			if name == "putInterestAt" {
				stored, err := reg.interests().Get(holder)
				if err != nil || stored.Revision() <= interestRevision {
					t.Fatalf("lost write's read-back = %v, %v", stored, err)
				}
				if written, _, err := reg.putInterestAt(r.ctx, holder, row, interestFixture(t, holder, row, reg.now), stored.Revision(), kvchunk.Layout{}, nil); err != nil || !written.Stored {
					t.Fatalf("next write = %+v, %v", written, err)
				}
				return
			}
			claim, err = reg.RoleClaim(r.ctx, role)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "markRoleClaimHandedBack":
				if !claim.HandedBack {
					t.Fatal("the lost mark did not land")
				}
			case "releaseReadExpiredRoleClaim", "releaseReadRoleClaim":
				if claim.Revision != 0 {
					t.Fatalf("the lost delete left claim %+v", claim)
				}
			default:
				if claim.HolderSessionID != holder {
					t.Fatalf("read back claim %+v, want %s", claim, holder)
				}
			}
			if err := call(); err != nil {
				t.Fatalf("next caller: %v", err)
			}
			if name == "ReapRoleClaims' scan" && sweep.Reaped != 1 {
				t.Fatalf("the pass after the lost scan answered %+v, want the claim stored under the refused key reaped", sweep)
			}
		})
	}
}

func TestEveryInterestMarkerPassCallLostWithItsConnectionIsRetriedByTheNextPass(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first read", "scan's stream read", "second read", "purged stream read", "purge"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, testnats.URL(t))
			t.Cleanup(proxy.Restore)
			client := bustest.HeldClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
			records, logger := ownJSONLogs(t)
			reg := openRegistry(t, bustest.Fixture(client.Connection()), WithLogger(logger))
			reg.StopWatch()
			kv := reg.interests()
			seedMarkers(t, kv.Legacy(), 1)
			seedLive(t, kv.Legacy(), 1)
			collector := collectorOf(reg)
			streamRead := "$JS.API.STREAM.INFO.KV_" + bus.InterestBucket
			var gate *testnats.Withheld
			var afterScan func(*interestPass)
			gates := make(chan *testnats.Withheld, 1)
			switch name {
			case "first read", "scan's stream read":
				gate = proxy.Withhold(streamRead, "")
			case "purge":
				gate = proxy.Withhold("$JS.API.STREAM.PURGE.KV_"+bus.InterestBucket, "")
			default:
				afterScan = func(*interestPass) { gates <- proxy.Withhold(streamRead, "") }
			}
			answered := make(chan error, 1)
			go func() { _, err := collector.pass(client.JS(), afterScan); answered <- err }()
			if gate == nil {
				gate = testwait.Receive(t, "the pass's scan to end", gates)
			}
			if name == "purged stream read" || name == "scan's stream read" {
				testwait.Receive(t, "the read of the stream before the selected one", gate.Held())
				next := proxy.Withhold(streamRead, "")
				gate.Release()
				gate = next
			}
			testwait.Receive(t, "the selected collector request", gate.Held())
			proxy.Cut()
			gate.Release()
			err := testwait.Receive(t, "the collector pass to answer before reconnect", answered)
			if name == "scan's stream read" {
				requireScanLossRefused(t, err, records())
			} else if !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("collector answered %v, want the loss", err)
			}
			proxy.Restore()
			testwait.Until(t, "the collector client to reconnect", func() (string, bool) { return client.Connection().Status().String(), client.Connection().IsConnected() })
			if _, err := collector.pass(client.JS(), nil); err != nil {
				t.Fatalf("next pass: %v", err)
			}
			state, err := kv.ReadStreamState(context.Background())
			if err != nil || state.Msgs != 1 {
				t.Fatalf("after the next pass: %+v, %v; want the live key alone", state, err)
			}
		})
	}
}

func requireScanLossRefused(t *testing.T, err error, records []map[string]any) {
	t.Helper()
	if err != nil {
		t.Fatalf("the pass whose scan lost its read of the stream answered %v, want no error: a scan short of the bucket is no reading of it", err)
	}
	var refused []map[string]any
	for _, record := range records {
		if record["msg"] == "interest marker collection refused" {
			refused = append(refused, record)
		}
	}
	if len(refused) != 1 {
		t.Fatalf("the pass logged %d refusals, want one: %v", len(refused), records)
	}
	text, _ := refused[0]["error"].(string)
	if refused[0]["level"] != "WARN" || refused[0]["reason"] != "its scan of the bucket did not complete" ||
		!strings.Contains(text, "interest markers: read the bucket's stream state") || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the pass logged %v, want a WARN that its scan did not complete, naming the scan's read of the stream's state and %q", refused[0], bus.ErrRequestLostWithConnection)
	}
}

// An adoption whose connection is lost can still land after its caller gave up on it, so a request's
// next renewal knows the claim it tried to write whenever the loss came: while the adoption waited
// for an epoch above the claim's, or with its write sent. Control: an adoption that raises its epoch
// inside the bounded call leaves the caller no claim to know, which refuses the first row's second
// renewal as superseded.
func TestAnAdoptionLostWithItsConnectionRefusesNothingItsRequestStated(t *testing.T) {
	t.Parallel()
	for _, inTheWait := range []bool{true, false} {
		name := "with its write sent"
		if inTheWait {
			name = "in the wait for its epoch"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStoreLossRig(t)
			reg := r.registry
			const role, holder = "adoption-loss", "ses_adoption_loss"
			ahead := uint64(time.Now().Add(500 * time.Millisecond).UnixMicro())
			data, err := encodeRoleClaim(RoleClaim{HolderSessionID: holder, ClaimedAt: time.Now().UnixMilli(), GrantID: formatEpochGrantID(ahead, "0123456789abcdef0123456789abcdef")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.roles().Legacy().Put(role, data); err != nil {
				t.Fatal(err)
			}
			var reached atomic.Bool
			reached.Store(!inTheWait)
			waiting := make(chan struct{})
			var once sync.Once
			reg.epochNow = func() time.Time {
				if reached.Load() {
					return time.UnixMicro(int64(ahead) + 1)
				}
				once.Do(func() { close(waiting) })
				return time.UnixMicro(int64(ahead))
			}
			stated := NewHolderStatement(HolderEpochs{role: ahead}, nil)
			following := Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}}
			var first RoleRenewal
			renew := func() error {
				var err error
				first, err = reg.RenewRoleClaims(r.ctx, holder, roleClaimInstance, following, 0, nil, stated)
				return err
			}
			if inTheWait {
				answered := make(chan error, 1)
				go func() { answered <- renew() }()
				testwait.Receive(t, "the adoption to wait for its epoch", waiting)
				r.hold.Cut()
				testwait.Until(t, "the store client to lose its connection", func() (string, bool) {
					return r.client.Connection().Status().String(), !r.client.Connection().IsConnected()
				})
				r.hold.Restore()
				testwait.Until(t, "the store client to reconnect", func() (string, bool) {
					return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
				})
				reached.Store(true)
				err = testwait.Receive(t, "the first renewal to answer", answered)
			} else {
				err = r.lose(t, "$KV."+bus.RoleClaimBucket+"."+role, false, renew)
			}
			if err != nil && !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("UNKNOWN: the first renewal answered %+v with %v, want it landed or lost with its connection", first, err)
			}
			testwait.Until(t, "the adoption to land", func() (RoleClaim, bool) {
				claim, err := reg.RoleClaimFromLeader(r.ctx, role)
				return claim, err == nil && claim.HolderEpoch() == ahead+1 && claim.ClientInstanceID == roleClaimInstance
			})

			second, err := reg.RenewRoleClaims(r.ctx, holder, roleClaimInstance, following, 0, nil, stated.JudgedBy(first))

			if err != nil || len(second.Superseded) != 0 || !slices.Equal(second.Renewed, []string{role}) {
				t.Errorf("the request's second renewal answered %+v with %v, want %s renewed: its own adoption refuses nothing it stated", second, err, role)
			}
		})
	}
}
