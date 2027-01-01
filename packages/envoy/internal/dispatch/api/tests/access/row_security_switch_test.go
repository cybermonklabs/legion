//go:build testhooks

package access_test

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAPrivateProjectIsHiddenWithRowSecurityOffAndOn: alice owns both projects, carol is on their lists, and bob, a full
// member too, is on neither. While row security is off, the server's own checks alone hide the projects from bob: his
// transaction reads every row. They ask public.dispatch_privacy_active, and the control has that function follow the switch.
func TestAPrivateProjectIsHiddenWithRowSecurityOffAndOn(t *testing.T) {
	t.Parallel()
	const bob, carol = "bob", "carol@example.com"
	ctx := t.Context()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "FIRST", "SECOND")
	issues := map[string]string{}
	for _, project := range []string{"FIRST", "SECOND"} {
		issues[project] = testserver.CreateProjectIssue(t, handler, project, "Work of "+project, "")
		testserver.SeedMember(t, database, deps, carol, "full", project)
	}
	testserver.SeedMember(t, database, deps, bob, "full", "")

	makePrivate := func(project string) {
		t.Helper()
		by := model.Actor{Kind: "user", ID: "alice"}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := access.LockForAccessWrite(ctx, tx, project, "", ""); err != nil {
				return err
			}
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, by.ID, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by)
			return err
		}); err != nil {
			t.Fatalf("make %s private with row security off: %v", project, err)
		}
	}
	read := func(project, login string) (status int, body string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issues[project], nil, login)
		return response.Code, response.Body.String()
	}
	hides := func(when string, projects ...string) {
		t.Helper()
		missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/FIRST-999", nil, bob)
		for _, project := range projects {
			want := strings.ReplaceAll(missing.Body.String(), "FIRST-999", issues[project])
			if status, body := read(project, bob); status != http.StatusNotFound || body != want {
				t.Errorf("%s, bob's read of %s answers %d %s, want 404 and the words for an issue that does not exist: %s", when, issues[project], status, body, want)
			}
			if status, body := read(project, carol); status != http.StatusOK || !strings.Contains(body, "Work of "+project) {
				t.Errorf("%s, carol's read of %s answers %d %s, want 200 with the issue", when, issues[project], status, body)
			}
		}
	}
	owner := database.Pool.Config().ConnConfig.User
	works := func(when string, roles []string, bobReads bool) {
		t.Helper()
		for step, want := range roles {
			for reader, sees := range map[string][]string{carol: {"FIRST", "SECOND"}, bob: {}} {
				var role string
				var reads bool
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if err := store.SetViewer(ctx, tx, store.Viewer{Person: reader, Sees: sees, Open: true}); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `select set_config('role', public.dispatch_role_for_build($1), true)`, step+1); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select current_user::text, exists (select from issues where key = $1)`, issues["FIRST"]).Scan(&role, &reads)
				}); err != nil {
					t.Fatalf("%s, a transaction of %s for a build of step %d: %v", when, reader, step+1, err)
				}
				if wantReads := reader == carol || bobReads; role != want || reads != wantReads {
					t.Errorf("%s, a transaction of %s for a build of step %d works as %s and reads the issue: %t, want %s and %t", when, reader, step+1, role, reads, want, wantReads)
				}
			}
		}
	}
	off, on := []string{owner, store.OpenRole}, []string{store.RequestRole, store.RequestRole}

	makePrivate("FIRST")
	works("with FIRST private and row security off", off, true)
	hides("with FIRST private and row security off", "FIRST")
	makePrivate("SECOND")
	works("with both private and row security off", off, true)
	hides("with both private and row security off", "FIRST", "SECOND")

	apitest.SeedExec(t, database, "a handoff from before its table had keys", `set local session_replication_role = replica;
		insert into handoffs (issue_key, phase, version, body, author) values ('`+issues["FIRST"]+`', 'plan', 1, 'Before the keys.', '{"kind":"user","id":"alice"}')`)
	apitest.SeedExec(t, database, "the start of the key fill", `update key_fill_control set paused = false, duty = 1`)
	if err := database.FillKeysInBackground(ctx, slog.New(slog.DiscardHandler), clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Errorf("the key fill beside two private projects: %v", err)
	}
	if filled := apitest.CountRows(t, database, `select count(*) from handoffs where project_key = 'FIRST' and issue_key = $1`, issues["FIRST"]); filled != 1 {
		t.Errorf("the key fill gave %d handoffs their project, want 1", filled)
	}

	storetest.TurnRowSecurityOn(t, database)
	works("once row security is on", on, false)
	hides("once row security is on", "FIRST", "SECOND")
	if limited, err := database.TurnRowSecurityOff(ctx); err != nil || len(limited) != 0 {
		t.Errorf("turning row security off beside two private projects = %q, %v, want it off", limited, err)
	}
	works("once row security is off again", off, true)
	hides("once row security is off again", "FIRST", "SECOND")

	apitest.SeedExec(t, database, "have the condition of the server's own checks follow the switch", `
		alter function public.dispatch_privacy_active() rename to dispatch_privacy_active_of_projects;
		create function public.dispatch_privacy_active() returns boolean language sql stable security definer
			as $$ select public.dispatch_privacy_active_of_projects() and exists (select from public.row_security_switch where turned_on_at is not null) $$`)
	if status, body := read("FIRST", bob); status != http.StatusOK {
		t.Errorf("control: with a condition that follows the switch, bob's read of %s answers %d %s, want 200: nothing else hides it while row security is off", issues["FIRST"], status, body)
	}
}
