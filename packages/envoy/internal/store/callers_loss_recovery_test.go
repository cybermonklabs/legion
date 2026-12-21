package store

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	logs := &logtest.Buffer{}
	giveUp, _ := testwait.GiveUpAt(t)
	reg, err := Open(testwait.Context(t), bustest.Fixture(client.Connection()), WithReplicas(1), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))), WithRequestWait(time.Until(giveUp)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.StopWatch)
	testwait.Until(t, "the interest cache to finish its first read", func() (bool, bool) { return reg.watcher.Following(), reg.watcher.Following() })
	reg.StopWatch() // No periodic probe may consume a reply intended for this caller.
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
		// SetRoleWithPrevious reads its landed claim back on the new connection.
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

// A lost request ends the read, write or reaper pass, not the request's whole
// timeout. The next caller sees what landed. A claim's lost acknowledgement is
// instead read back by SetRoleWithPrevious, and the claimant is answered success. A role claim
// reaper pass whose scan of the bucket lost its read of the stream (roleClaimsUntil, kvwatch's
// drainScan) answers that loss, naming the read, and the next pass, which the reaper's loop runs
// at its next tick whatever a pass answered (StartRoleClaimReaper, everyInterval), scans again.
// That case's control is drainScan answering a failed read of the stream's state as a scan of
// nothing: the pass answers no error and the case fails at its check of the answer.
func TestEveryStoreBucketCallLostWithItsConnectionHasItsCallerRecovery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ReapRoleClaims", "ReapRoleClaims' scan", "RoleClaim", "SetRoleWithPrevious", "deleteInterestAt", "markRoleClaimHandedBack", "putInterestAt", "releaseReadExpiredRoleClaim", "releaseReadRoleClaim", "renewRoleClaim", "roleClaimToWrite", "roleClaimToWrite from the leader"} {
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
			case "ReapRoleClaims' scan":
				prefix = "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket
				call = func() error {
					_, err := reg.ReapRoleClaims(r.ctx, func(string) bool { return true }, 0, time.Minute)
					return err
				}
			case "ReapRoleClaims":
				keys := storeRoleClaimsUnderRefusedKeys(t, reg.roles().Legacy(), holder, []string{"x"})
				prefix = "$KV." + bus.RoleClaimBucket + "." + keys[0]
				call = func() error {
					var err error
					sweep, err = reg.ReapRoleClaims(r.ctx, func(string) bool { return true }, 0, time.Minute)
					return err
				}
			case "RoleClaim":
				prefix = "$JS.API.DIRECT.GET.KV_" + bus.RoleClaimBucket + "." + prefix
				call = func() error { _, err := reg.RoleClaim(r.ctx, role); return err }
			case "roleClaimToWrite":
				prefix = "$JS.API.DIRECT.GET.KV_" + bus.RoleClaimBucket + "." + prefix
				call = func() error { _, _, err := reg.roleClaimToWrite(r.ctx, role, false); return err }
			case "roleClaimToWrite from the leader":
				prefix = "$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket
				call = func() error { _, _, err := reg.roleClaimToWrite(r.ctx, role, true); return err }
			case "SetRoleWithPrevious":
				call = func() error {
					_, err := reg.SetRoleWithPrevious(r.ctx, RoleClaimRequest{Role: role, SessionID: holder, MachineID: "test-machine", ClientInstanceID: instance})
					return err
				}
			case "markRoleClaimHandedBack":
				call = func() error { return reg.markRoleClaimHandedBack(r.ctx, holder, role, claim) }
			case "releaseReadExpiredRoleClaim":
				call = func() error { _, err := reg.releaseReadExpiredRoleClaim(r.ctx, role, claim, 0); return err }
			case "releaseReadRoleClaim":
				call = func() error {
					_, err := reg.releaseReadRoleClaim(r.ctx, holder, role, claim, RoleReleaseAuthority{ClientInstanceID: instance})
					return err
				}
			case "renewRoleClaim":
				call = func() error { _, _, err := reg.renewRoleClaim(r.ctx, role, holder, instance, 0); return err }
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
		})
	}
}

// Each of the collector's three stream reads, and its purge, has an independent
// loss. Request gates select the exact read without sleeps or a competing probe. The scan
// between the first and second read reads the stream too (kvwatch.ScanExistingKeys), and a pass
// whose scan did not complete collects nothing and answers no error, so the gates of the second
// read and of the purged stream's read are armed after the scan, through the pass's hook. The
// scan's own read of the stream's state is lost too: the pass answers no error, its WARN says its
// scan did not complete and names that read (kvwatch's drainScan) and the loss, and the next pass,
// which the collector's loop runs at its next tick whatever a pass answered
// (interestMarkerCollector.run), scans again and collects.
//
// The control of the scan's read is drainScan answering a failed read of the stream's state as a
// scan of nothing: the pass then fails at its second read and the row fails at its check of the
// WARN.
func TestEveryInterestMarkerPassCallLostWithItsConnectionIsRetriedByTheNextPass(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first read", "scan's stream read", "second read", "purged stream read", "purge"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, testnats.URL(t))
			t.Cleanup(proxy.Restore)
			client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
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
			err = testwait.Receive(t, "the collector pass to answer before reconnect", answered)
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

// requireScanLossRefused fails the test unless a pass whose scan's read of the stream's state the
// drop lost answered no error and logged one WARN refusing to collect, saying its scan did not
// complete, with an error naming that read and the loss.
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
