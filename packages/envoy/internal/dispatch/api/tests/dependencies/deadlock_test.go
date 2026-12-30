//go:build testhooks

package dependencies_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func kindNamed(t *testing.T, name string) dependencyKind {
	t.Helper()
	for _, kind := range dependencyKinds() {
		if kind.name == name {
			return kind
		}
	}
	t.Fatalf("no dependency kind is named %q", name)
	return dependencyKind{}
}

// repeated answers the same request as often as it is called, each time with a proof of its own. An
// import is known again by its import_id, and every other write by its Idempotency-Key.
func repeated(t *testing.T, request *http.Request) func() *http.Request {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(request.URL.Path, "/workflow/import") {
		keyed(request, uuid.NewString())
	}
	return func() *http.Request {
		again := request.Clone(request.Context())
		again.Body = io.NopCloser(bytes.NewReader(body))
		if caller, _ := request.Context().Value(sentAs{}).(testserver.TourCaller); caller.Broker != nil {
			signed := caller.Broker.Caller.Signed(t, again.Method, apitest.TestServerURL+again.URL.Path, caller.Token)
			again.Header.Set("DPoP", signed.Header.Get("DPoP"))
		}
		return again
	}
}

func projectEvents(t *testing.T, roles dependencyRoles) int {
	t.Helper()
	var count int
	if err := roles.rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where coalesce(issue_key, payload->>'issue') like $1 || '-%'`, roles.project).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

//nolint:paralleltest // it installs the process's default log.
func TestAGraphWriteEndedAsADeadlockCanBeSentAgain(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)
	apitest.SeedExec(t, rig.Database, "the writes that PostgreSQL ends", `create sequence ended_writes`)
	apitest.SeedExec(t, rig.Database, "the writes that PostgreSQL ends", `
		create function end_writes() returns trigger language plpgsql as $$
		begin
			if nextval('ended_writes') <= tg_argv[0]::bigint then
				raise exception 'deadlock detected' using errcode = 'deadlock_detected';
			end if;
			return new;
		end $$`)
	// ends sends the request while PostgreSQL ends the first attempts of every write.
	ends := func(attempts int, request *http.Request) *httptest.ResponseRecorder {
		apitest.SeedExec(t, rig.Database, "start to end writes", `alter sequence ended_writes restart`)
		apitest.SeedExec(t, rig.Database, "start to end writes",
			fmt.Sprintf(`create trigger end_writes before insert on events for each row execute function end_writes('%d')`, attempts))
		defer apitest.SeedExec(t, rig.Database, "end no more writes", `drop trigger end_writes on events`)
		return rig.Serve(request)
	}
	const everyAttempt = 1 << 30
	keptNeeds := func(roles dependencyRoles) *http.Request {
		return roles.documentPlanRequest(2, apitest.GraphTask("work"))
	}
	for i, row := range []struct {
		name, kind string
		request    func(dependencyRoles) *http.Request
	}{
		{"a create", "a create with blockers", nil},
		{"a close", "a close", nil},
		{"a plan that needs an issue", "a plan that needs an issue", nil},
		{"a plan that changes no need", "a new version of a plan that needs an issue", keptNeeds},
		{"an import", "an import of a plan", nil},
		{"an admission", "check_admission", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind := kindNamed(t, row.kind)
			roles := kind.seed(t, rig, fmt.Sprintf("ENDED%d", i))
			if row.request == nil {
				row.request = kind.request
			}
			request := repeated(t, row.request(roles))
			graph, events := rig.graph(t), projectEvents(t, roles)
			before := strings.Count(logged.String(), "SQLSTATE 40P01")
			wantConflict(t, ends(everyAttempt, request()))
			if rig.graph(t) != graph || projectEvents(t, roles) != events {
				t.Error("the ended write left a change")
			}
			if strings.Count(logged.String(), "SQLSTATE 40P01") == before {
				t.Error("the log of the refused write does not hold PostgreSQL's error")
			}
			if answer := rig.Serve(request()); answer.Code/100 != 2 {
				t.Fatalf("the same request again answered %d %s", answer.Code, answer.Body)
			}
			written := projectEvents(t, roles)
			if written == events {
				t.Error("the same request again wrote no event")
			}
			if answer := rig.Serve(request()); answer.Code/100 != 2 || projectEvents(t, roles) != written {
				t.Errorf("the request sent once more answered %d and wrote %d events, want none", answer.Code, projectEvents(t, roles)-written)
			}
		})
	}
	t.Run("an admission whose first attempt alone is ended", func(t *testing.T) {
		kind := kindNamed(t, "check_admission")
		apitest.WantStatus(t, "the admission", ends(1, kind.request(kind.seed(t, rig, "ENDEDONCE"))), http.StatusOK)
	})
	if !strings.Contains(logged.String(), `cause="PostgreSQL ended it as a deadlock"`) {
		t.Errorf("the log names no write that PostgreSQL ended:\n%s", logged)
	}
}
