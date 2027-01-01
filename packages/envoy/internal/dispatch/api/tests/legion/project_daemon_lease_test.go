//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestProjectDaemonLease(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig, caller := stateReadTestRigOn(t, testserver.TestServerOptions{
		Clock: clocktest.New(time.Now().Add(time.Hour)), Logger: logger,
	})
	const project = apitest.BrokerTestProject
	leasePath := func(key string) string { return "/api/v2/projects/" + key + "/legion/daemon-lease" }
	get := func() *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodGet, leasePath(project), nil)
	}
	checkIn := func(sequence int) {
		t.Helper()
		body := checkInTestBody()
		body["stateSeq"] = sequence
		response := rig.Serve(caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", body))
		apitest.WantStatus(t, "accept the daemon's check-in", response, http.StatusNoContent)
	}
	readLease := func() (last, until, checked time.Time) {
		t.Helper()
		response := apitest.WantStatus(t, "read the visible project's lease", get(), http.StatusOK)
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		fields := apitest.DecodeBody[map[string]time.Time](t, response)
		last, until, checked = fields["last_check_in_at"], fields["lease_until"], fields["lease_checked_at"]
		if len(fields) != 3 || last.IsZero() || until.IsZero() || checked.IsZero() {
			t.Fatalf("lease response = %s, want exactly the three lease timestamps", response.Body)
		}
		if until.Sub(last) != 90*time.Second {
			t.Fatalf("stored lease runs from %s to %s, want 90 seconds", last, until)
		}
		return last, until, checked
	}

	empty := apitest.WantStatus(t, "read the known project before its first check-in", get(), http.StatusOK)
	apitest.WantStatus(t, "create a second issue-free project",
		rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "IDLE", "name": "Idle project"}), http.StatusCreated)
	if fields := apitest.DecodeBody[map[string]any](t, empty); fields == nil || len(fields) != 0 {
		t.Fatalf("lease before check-in = %s, want {}", empty.Body)
	}

	apitest.RequireRefused(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, leasePath(project), nil, ""),
		http.StatusUnauthorized, "NO_IDENTITY")
	before := len(apitest.AccessLines(t, logged))
	malformed := rig.AsPerson(t, http.MethodGet, leasePath("bad-key"), nil)
	apitest.RequireRefused(t, malformed, http.StatusBadRequest, "INVALID_PROJECT")
	apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), "code=INVALID_PROJECT")

	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	checkIn(1)
	first, expiry, checked := readLease()
	if checked.Before(first) || !checked.Before(expiry) {
		t.Fatalf("fresh lease last checked at %s, want between %s and %s", checked, first, expiry)
	}
	if last, until, observed := readLease(); !last.Equal(first) || !until.Equal(expiry) || !observed.After(checked) {
		t.Fatalf("the next read changed the lease or reused its clock: %s, %s, %s", last, until, observed)
	}
	idle := apitest.WantStatus(t, "read the other project's lease after this project's check-in",
		rig.AsPerson(t, http.MethodGet, leasePath("IDLE"), nil), http.StatusOK)
	if fields := apitest.DecodeBody[map[string]any](t, idle); fields == nil || len(fields) != 0 {
		t.Fatalf("the other project received a lease: %s", idle.Body)
	}

	pool := rig.Database.Pool
	var agedLast, agedUntil, dbBefore time.Time
	if err := pool.QueryRow(t.Context(), `update legion_daemon_check_ins
		set last_check_in_at = statement_timestamp() - interval '91 seconds',
		    lease_until = statement_timestamp() - interval '1 second'
		where project = $1 returning last_check_in_at, lease_until, clock_timestamp()`, project).
		Scan(&agedLast, &agedUntil, &dbBefore); err != nil {
		t.Fatal(err)
	}
	last, until, checkedAgain := readLease()
	if !last.Equal(agedLast) || !until.Equal(agedUntil) || !checkedAgain.After(checked) || checkedAgain.Before(dbBefore) || checkedAgain.Before(until) {
		t.Fatalf("expired lease = %s, %s, %s, want stored times %s, %s and a fresh check after %s", last, until, checkedAgain, agedLast, agedUntil, dbBefore)
	}

	checkIn(2)
	renewed, nextExpiry, nextCheck := readLease()
	if !renewed.After(last) || !nextExpiry.After(nextCheck) || nextCheck.Before(renewed) {
		t.Fatalf("renewed lease = %s, %s, %s, want current check-in and future expiry", renewed, nextExpiry, nextCheck)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from issues where project_key = $1`, project).Scan(&count); err != nil || count != 0 {
		t.Fatalf("lease fixture has %d issues, error %v, want an issue-free project", count, err)
	}

	const outsider = "lease-reader@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, project, apitest.BrokerTestPerson)
	readLease()
	const member = "lease-member@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "restricted", project)
	visible := apitest.WantStatus(t, "a restricted member can read the private project they can see",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, leasePath(project), nil, member), http.StatusOK)
	if fields := apitest.DecodeBody[map[string]time.Time](t, visible); !fields["last_check_in_at"].Equal(renewed) {
		t.Fatalf("the member did not receive the private project's check-in: %s", visible.Body)
	}
	for _, key := range []string{project, "NOLEASE"} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, leasePath(key), nil, outsider)
		apitest.RequireRefused(t, response, http.StatusNotFound, "PROJECT_NOT_FOUND")
	}
}
