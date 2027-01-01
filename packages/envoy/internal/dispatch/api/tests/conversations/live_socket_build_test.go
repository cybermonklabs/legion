//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/readiness"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func stoppedHalfway(gone func(t *testing.T, database *store.Store, instance string)) func(*testing.T, *store.Store) {
	return func(t *testing.T, database *store.Store) {
		apitest.OneSettledBuild(t, database)
		apitest.PublishBuild(t, database, "build-next", "/assets/index-next.js")
		instance := apitest.RegisterProcess(t, database, "build-next", 0)
		if _, err := database.Pool.Exec(context.Background(), `
			update dashboard_builds set last_started_at = now() - interval '2 hours' where build = 'build-next'`); err != nil {
			t.Fatalf("move build-next's last start back two hours: %v", err)
		}
		gone(t, database, instance)
	}
}

// A page names its build on its live socket's upgrade. Once the fleet has served one build alone
// for an hour, a page of another build is told that its build is retired: Dispatch accepts the
// upgrade, so the page reads the close code, and closes the socket at once with
// contracts.LiveSocketBuildRetiredClose, which the page turns into Reload.
func TestALiveSocketOfARetiredBuildIsClosedAsRetired(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.OneSettledBuild(t, rig.Database)

	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, testserver.LiveSocketOfBuild(rig, "/assets/index-old.js"), apitest.AsUser("alice")).
		ServedBy(rig.Database).Read()
	closed := client.CloseError(t)
	if closed.Code != contracts.LiveSocketBuildRetiredClose || closed.Text != "build retired" {
		t.Fatalf("the socket of a retired build closed with %d %q, want %d \"build retired\"",
			closed.Code, closed.Text, contracts.LiveSocketBuildRetiredClose)
	}
	rig.Sockets(t, 0)
}

// Every other served socket is served as before: the live build's own, one that names a value no
// build's entry chunk spells (Vite's dev server names its build id) or one longer than any entry
// chunk, a bearer that names none, and any page while two builds are live (a rolling update or a
// rollback), while the one live build first
// started less than an hour ago, or within an hour of the fleet last serving another build: the
// end of a rollout that kept two builds live past an hour, a rollback to a build that first
// started days ago, and the undo of a rollout stopped halfway, whose process left by deregistering
// or by dying.
func TestALiveSocketIsServedUnlessItsBuildIsRetired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, build string
		header      http.Header
		arrange     func(t *testing.T, database *store.Store)
	}{
		{"the live build's own", "/assets/index-new.js", apitest.AsUser("alice"), apitest.OneSettledBuild},
		{"an entry chunk longer than 256 bytes", "/assets/index-" + strings.Repeat("x", 256) + ".js", apitest.AsUser("alice"), apitest.OneSettledBuild},
		{"a value that is no entry chunk", "1764470000000", apitest.AsUser("alice"), apitest.OneSettledBuild},
		{"the dev build", "dev", apitest.AsUser("alice"), apitest.OneSettledBuild},
		{"a bearer that names no build", "", apitest.WithBearer("agent-token"), apitest.OneSettledBuild},
		{"two live builds", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.OneSettledBuild(t, database)
			apitest.RegisterProcess(t, database, "build-old", 0)
		}},
		{"a live build that first started ten minutes ago", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.OneSettledBuild(t, database)
			apitest.FirstStartedAgo(t, database, "build-new", 10*time.Minute)
		}},
		{"no live process", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.PublishBuild(t, database, "build-new", "/assets/index-new.js")
			apitest.PublishBuild(t, database, "build-old", "/assets/index-old.js")
			apitest.FirstStartedAgo(t, database, "build-new", 2*time.Hour)
			apitest.Served(t, database, "build-old", 3*time.Hour, 2*time.Hour)
		}},
		{"a rollout that kept two builds live past an hour, the earlier build's last process gone ten minutes ago", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.OneSettledBuild(t, database)
			apitest.Served(t, database, "build-old", 3*time.Hour, 10*time.Minute)
		}},
		{"a rollback to a build that first started days ago, the newer build's last process gone ten minutes ago", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.OneSettledBuild(t, database)
			apitest.FirstStartedAgo(t, database, "build-new", 72*time.Hour)
			apitest.Served(t, database, "build-old", 2*time.Hour, 10*time.Minute)
		}},
		{"another build started ten minutes ago and not yet registered", "/assets/index-old.js", apitest.AsUser("alice"), func(t *testing.T, database *store.Store) {
			apitest.OneSettledBuild(t, database)
			apitest.PublishBuild(t, database, "build-next", "/assets/index-next.js")
			apitest.Served(t, database, "build-next", 10*time.Minute, 72*time.Hour)
		}},
		{"a rollout stopped halfway, its process deregistered just now", "/assets/index-next.js", apitest.AsUser("alice"),
			stoppedHalfway(func(t *testing.T, database *store.Store, instance string) {
				if _, err := database.Pool.Exec(context.Background(),
					`delete from server_processes where instance = $1::uuid`, instance); err != nil {
					t.Fatalf("deregister build-next's process: %v", err)
				}
			})},
		{"a rollout stopped halfway, its process gone without deregistering ten minutes ago", "/assets/index-next.js", apitest.AsUser("alice"),
			stoppedHalfway(func(t *testing.T, database *store.Store, instance string) {
				if _, err := database.Pool.Exec(context.Background(),
					`update server_processes set heartbeat_at = now() - interval '10 minutes' where instance = $1::uuid`, instance); err != nil {
					t.Fatalf("lapse build-next's process: %v", err)
				}
			})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
			row.arrange(t, rig.Database)
			client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, testserver.LiveSocketOfBuild(rig, row.build), row.header).
				ServedBy(rig.Database).Read()
			client.SendText(t, []byte(`{"type":"unsubscribe"}`))
			client.Refusal(t, "", "INVALID_FRAME")
			if !client.Open() {
				t.Fatal("the socket ended, want it served")
			}
		})
	}
}

func TestAPagePublishedByTheStepBeforeItServesRetiresNoLivePage(t *testing.T) {
	t.Parallel()
	const (
		candidate      = "staged-candidate"
		candidateEntry = "/assets/index-staged.js"
		older          = "older-build"
		olderEntry     = "/assets/index-older.js"
	)
	for _, row := range []struct {
		name      string
		register  bool
		republish bool
		refuse    bool
		rollback  bool
		prune     bool
	}{
		{name: "published five hours before serving"},
		{name: "first serve", register: true},
		{name: "second publish", register: true, republish: true},
		{name: "failed registration", register: true, refuse: true},
		{name: "rollback to an old hash", register: true, rollback: true},
		{name: "pruned before registration", register: true, prune: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
			db := rig.Database
			ctx := t.Context()
			apitest.PublishBuild(t, db, candidate, candidateEntry)
			apitest.PublishBuild(t, db, older, olderEntry)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`update dashboard_builds set first_started_at = now() - interval '5 hours',
				last_started_at = now() - interval '5 hours'`)
			var firstBefore, lastBefore time.Time
			scanStarts := func(first, last *time.Time) {
				t.Helper()
				if err := db.Pool.QueryRow(ctx, `select first_started_at, last_started_at
					from dashboard_builds where build = $1`, candidate).Scan(first, last); err != nil {
					t.Fatal(err)
				}
			}
			scanStarts(&firstBefore, &lastBefore)
			if !row.register || row.refuse || row.prune {
				apitest.RegisterProcess(t, db, older, 0)
			} else {
				apitest.Served(t, db, older, 3*time.Hour, 2*time.Hour)
			}
			if row.rollback {
				apitest.Served(t, db, candidate, 4*time.Hour, 3*time.Hour)
				scanStarts(&firstBefore, &lastBefore)
				apitest.Served(t, db, older, 2*time.Hour, 10*time.Minute)
			}
			if row.prune {
				exec(`delete from dashboard_builds where build = $1`, candidate)
			}
			if row.register {
				var assets []string
				if row.refuse {
					assets = []string{"assets/index-staged.js"}
				}
				registration, err := processes.Register(ctx, db.Pool, processes.Instance{
					DashboardBuild: candidate, SigningKeys: []string{"fingerprint"},
				}, func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return readiness.CheckAssets(ctx, tx, candidate, assets)
				})
				if registration != nil {
					testcleanup.Add(t, func() { _ = registration.Deregister(context.Background()) })
				}
				if row.refuse || row.prune {
					if !errors.Is(err, processes.ErrNotYet) || registration != nil {
						t.Fatalf("Register = %v, %v; want ErrNotYet and no registration", registration, err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if row.republish {
				var firstServe, lastServe time.Time
				scanStarts(&firstServe, &lastServe)
				exec(`update dashboard_builds set last_started_at = now() where build = $1`, candidate)
				var first, last time.Time
				scanStarts(&first, &last)
				if !first.Equal(firstServe) || !last.After(lastServe) {
					t.Errorf("republish changed first serve %s to %s or did not renew retention %s to %s", firstServe, first, lastServe, last)
				}
			}
			if !row.prune {
				var first, last time.Time
				scanStarts(&first, &last)
				switch {
				case !row.register || row.refuse:
					if !first.Equal(firstBefore) || !last.Equal(lastBefore) {
						t.Errorf("unserved build clocks changed from %s, %s to %s, %s", firstBefore, lastBefore, first, last)
					}
				case row.rollback:
					if !first.Equal(firstBefore) || !last.After(lastBefore) {
						t.Errorf("rollback clocks = %s, %s; want the original first %s and a renewed last", first, last, firstBefore)
					}
				default:
					if !first.After(firstBefore) || last.Before(first) || row.republish && !last.After(first) {
						t.Errorf("serving clocks = %s, %s; want first newer than publication %s, and last at or after it", first, last, firstBefore)
					}
				}
			}
			client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, testserver.LiveSocketOfBuild(rig, olderEntry), apitest.AsUser("alice")).
				ServedBy(db).Read()
			client.SendText(t, []byte(`{"type":"unsubscribe"}`))
			client.Refusal(t, "", "INVALID_FRAME")
			if !client.Open() {
				t.Fatal("the page's live socket closed before the fleet served one build for an hour")
			}
		})
	}
}
