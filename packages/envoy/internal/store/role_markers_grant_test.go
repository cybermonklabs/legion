package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

// The real auth service, not the static rendered fixture, admits both listener kinds.
// Its test verifier controls identity alone; the production service decides every grant.
func testAdmittedRolePurges(t *testing.T) {
	t.Helper()
	for _, kind := range []string{"listener", "webhook-listener"} {
		t.Run("admitted "+kind, func(t *testing.T) {
			t.Parallel()
			account := "system:serviceaccount:example-ns:example-" + kind
			issued := time.Now().Truncate(time.Second)
			hub := testnatscallout.Start(t, kind+"/example-hub/*="+account,
				func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
					if raw != "test-platform-token" {
						return "", false, time.Time{}, time.Time{}, fmt.Errorf("unknown test token")
					}
					return account, false, issued, issued.Add(time.Hour), nil
				})
			conn, err := nats.Connect(hub.URL(), nats.UserInfo(natscred.ServiceUser, "test-platform-token"), nats.Name(t.Name()))
			if err != nil {
				t.Fatalf("service admission: %v; %s", err, hub.ServiceLog())
			}
			t.Cleanup(conn.Close)
			rig := markerRigOn(t, openRepairRig(t, bustest.Fixture(conn), nil, WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0))))
			rig.claim("floor")
			rig.marker("released")
			rig.server.Advance(2 * roleMarkerPurgeAge)
			read, records := rig.scan()
			report, err := rig.collector.collectRoleMarkers(t.Context(), rig.reg.roles(), read, records)
			if err != nil || report.subjectPurged != 1 {
				t.Fatalf("admitted %s purge: %+v, %v; %s", kind, report, err, hub.ServerLog())
			}
			rig.wantKeys("floor")
		})
	}
}

func TestARolePurgeTheServerRefusesIsLoggedOnceAndTheListenerServesOn(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.PURGE.KV_envoy_roles"
	granted := startGrantedServer(t, []string{subject})
	roles, err := granted.js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	rig := markerRigOn(t, &repairRig{t: t, conn: granted.conn, reg: granted.registry, roles: roles})
	rig.claim("floor")
	rig.marker("a")
	rig.marker("b")
	rig.server.Advance(2 * roleMarkerPurgeAge)
	for pass := range 3 {
		read, records := rig.scan()
		previousRefusal := granted.conn.LastError()
		before := rig.streams.reads
		returned := make(chan error, 1)
		go func() {
			_, err := rig.collector.collectRoleMarkers(t.Context(), rig.reg.roles(), read, records)
			returned <- err
		}()
		rig.loop.AwaitArmedAt(t, "the unanswered purge's request bound", rig.loop.Now().Add(bus.RequestTimeout))
		// Wait for the server's refusal, rather than cancel before a request was sent.
		testwait.Until(t, "the server to refuse this pass's purge", func() (string, bool) {
			trace := granted.srv.Log()
			return trace, strings.Count(trace, fmt.Sprintf("Publish Violation - Subject %q", subject)) >= pass+1
		})
		testwait.Until(t, "this purge's permission violation on its connection", func() (error, bool) {
			err := granted.conn.LastError()
			if err == nil || err == previousRefusal {
				return err, false
			}
			refused, ok := bus.RefusedPublishSubject(err)
			return err, ok && refused == subject
		})
		rig.loop.Advance(bus.RequestTimeout)
		if err := testwait.Receive(t, "the unanswered purge", returned); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, nats.ErrPermissionViolation) {
			t.Fatalf("the fake-clock bound did not end the refused purge with its violation: %v", err)
		}
		if rig.streams.reads != before+1 {
			t.Fatal("a refused purge did not end the subject batch at its first request")
		}
	}
	logs := rig.logs.String()
	if strings.Count(logs, `"msg":"role marker collection could not purge the bucket"`) != 1 || strings.Count(logs, `"msg":"role markers collected"`) != 3 {
		t.Fatal(logs)
	}
	if strings.Contains(logs, "permission denied") {
		t.Fatal("a missing answer was called proof of denied permission")
	}
	rig.caughtUp()
	if err := rig.reg.Ping(); err != nil {
		t.Fatal(err)
	}
	// These are the registry answers consumed by the role and session-list routes.
	claim, err := rig.reg.RoleClaim(t.Context(), "floor")
	if err != nil || claim.HolderSessionID != "ses_kept" {
		t.Fatalf("role answer: %+v, %v", claim, err)
	}
	if held, err := rig.reg.RolesHeldBy("ses_kept"); err != nil || len(held) != 1 || held[0] != "floor" {
		t.Fatalf("held roles: %v, %v", held, err)
	}
	rig.wantKeys("floor", "a", "b")
}
