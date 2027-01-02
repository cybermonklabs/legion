//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstDaemon, secondDaemon = "https://first.invalid", "https://second.invalid"

type patchedDaemon struct {
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by"`
}

func daemonAt(stateURL string) map[string]any {
	return map[string]any{"daemon": map[string]any{"state_url": stateURL}}
}

func patchProject(t *testing.T, handler http.Handler, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project, body, "alice")
}

func storedDaemon(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select state_url || ' by ' || (created_by->>'id') from legion_settings where project = $1), 'none')
	`, project).Scan(&stored); err != nil {
		t.Fatalf("read the daemon of %s: %v", project, err)
	}
	return stored
}

func eventCount(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from events`)
}

// TestAPatchOfTheDaemonAnswersAsItsOwnRoutes sends each change to the daemon's own route for one project and as a patch of
// another. Both take and refuse the same addresses, store the same and append no event.
func TestAPatchOfTheDaemonAnswersAsItsOwnRoutes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "OWN", "PATCHED")
	before := eventCount(t, database)
	for _, address := range []struct{ name, stateURL string }{
		{"an address", firstDaemon},
		{"the same again", firstDaemon},
		{"another, with space around it and a slash at its end", " " + secondDaemon + "/ "},
		{"nothing", ""},
		{"no scheme", "legion.invalid:8080"},
		{"another scheme", "ftp://legion.invalid"},
		{"a path", "https://legion.invalid/legion"},
		{"a query", "https://legion.invalid?a=b"},
		{"a fragment", "https://legion.invalid#a"},
		{"a user", "https://user@legion.invalid"},
		{"a comma in the host", "https://a,b.invalid"},
	} {
		own := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/projects/OWN/legion/daemon", map[string]any{"state_url": address.stateURL}, "alice")
		patched := patchProject(t, handler, "PATCHED", daemonAt(address.stateURL))
		if own.Code != patched.Code {
			t.Errorf("%s: the patch answered %d %s, and the daemon's own route %d %s", address.name, patched.Code, patched.Body, own.Code, own.Body)
			continue
		}
		if own.Code != http.StatusOK {
			ownCode, _ := testserver.RefusalOf(t, own)
			code, words := testserver.RefusalOf(t, patched)
			if ownCode != apicode.LegionSettingInput.Name() || code != apicode.InvalidInput.Name() || !strings.HasPrefix(words, "body.daemon.state_url: ") {
				t.Errorf("%s: the patch is refused %s %q, and the daemon's own route refuses %s", address.name, code, words, ownCode)
			}
		} else if set, answer := apitest.DecodeBody[patchedDaemon](t, own), apitest.DecodeBody[struct{ Daemon patchedDaemon }](t, patched); answer.Daemon != set {
			t.Errorf("%s: the patch answered %+v, and the daemon's own route %+v", address.name, answer.Daemon, set)
		}
		if own, patched := storedDaemon(t, database, "OWN"), storedDaemon(t, database, "PATCHED"); own != patched {
			t.Errorf("%s: the patch stored %q, and the daemon's own route %q", address.name, patched, own)
		}
	}

	for _, removal := range []struct {
		name string
		own  int
	}{{"the daemon taken away", http.StatusNoContent}, {"no daemon to take away", http.StatusNotFound}} {
		own := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/OWN/legion/daemon", nil, "alice")
		patched := patchProject(t, handler, "PATCHED", map[string]any{"daemon": nil})
		if own.Code != removal.own || patched.Code != http.StatusOK || !strings.Contains(patched.Body.String(), `"daemon":null`) {
			t.Errorf("%s: the patch answered %d %s and the daemon's own route %d, want 200 with a null daemon and %d",
				removal.name, patched.Code, patched.Body, own.Code, removal.own)
		}
		if own, patched := storedDaemon(t, database, "OWN"), storedDaemon(t, database, "PATCHED"); own != "none" || patched != "none" {
			t.Errorf("%s: the projects hold %q and %q, want none", removal.name, own, patched)
		}
	}
	if after := eventCount(t, database); after != before {
		t.Errorf("the changes of the daemon appended %d events, want none", after-before)
	}
	apitest.RequireRefused(t, patchProject(t, handler, "NOSUCH", daemonAt(firstDaemon)), http.StatusNotFound, apicode.ProjectNotFound.Name())
}

// TestAPatchKeepsTheDaemonThatItDoesNotName also holds the answer to a patch of another member, which has no daemon.
func TestAPatchKeepsTheDaemonThatItDoesNotName(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	both := patchProject(t, handler, "CORE", map[string]any{"daemon": map[string]any{"state_url": firstDaemon}, "default_repository": "acme/app"})
	apitest.RequireTaken(t, "the daemon and the repository", both, http.StatusOK)
	other := patchProject(t, handler, "CORE", map[string]any{"default_repository": "acme/lib"})
	apitest.RequireTaken(t, "the repository alone", other, http.StatusOK)
	if strings.Contains(other.Body.String(), `"daemon"`) {
		t.Errorf("a patch without a daemon answered %s, want no member daemon", other.Body)
	}
	if stored, want := storedDaemon(t, database, "CORE"), firstDaemon+" by alice"; stored != want {
		t.Errorf("the project holds the daemon %q, want %q", stored, want)
	}
}

func TestAMisspelledMemberOfAPatchChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.RequireTaken(t, "the daemon", patchProject(t, handler, "CORE", daemonAt(firstDaemon)), http.StatusOK)
	send := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE", body, "alice", "the-patch-of-core")
	}
	held := func() string {
		members, err := json.Marshal(testserver.V2ProjectMembers(t, handler, "CORE"))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d events, the daemon %s and %s", eventCount(t, database), storedDaemon(t, database, "CORE"), members)
	}
	before := held()
	for misspelled, value := range map[string]any{"default_repositry": "acme/app", "Daemon": nil} {
		answer := send(map[string]any{misspelled: value, "proven_sessions": true})
		code, words := testserver.RefusalOf(t, answer)
		if answer.Code != http.StatusBadRequest || code != apicode.InvalidInput.Name() || !strings.Contains(words, "body."+misspelled) {
			t.Errorf("a patch with %s: %d %s, want 400 %s that names it", misspelled, answer.Code, answer.Body, apicode.InvalidInput.Name())
		}
		if after := held(); after != before {
			t.Errorf("after the refused patch with %s: %s, want %s", misspelled, after, before)
		}
	}
	apitest.RequireTaken(t, "the same key with the right member", send(map[string]any{"daemon": nil, "proven_sessions": true}), http.StatusOK)
	if stored := storedDaemon(t, database, "CORE"); stored != "none" {
		t.Errorf("after the patch that is spelled right the daemon is %s, want none", stored)
	}
}

// TestARefusedDaemonWritesNothingOfItsPatch sends the daemon beside a member that the caller may write. The controller's
// session may write the project's other settings, and not the daemon.
func TestARefusedDaemonWritesNothingOfItsPatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.ArchitectureAppOptions(t, apitest.TwoSourceFake()))
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
	path := "/api/v2/projects/" + apitest.BrokerTestProject
	apitest.RequireTaken(t, "the controller's own setting", rig.Send(t, "controller", http.MethodPatch, path, map[string]any{"proven_sessions": true}), http.StatusOK)
	before := eventCount(t, rig.Database)

	for _, daemon := range []any{map[string]any{"state_url": firstDaemon}, nil} {
		refused := rig.Send(t, "controller", http.MethodPatch, path, map[string]any{"proven_sessions": false, "gated_steps": []string{"spec"}, "daemon": daemon})
		apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
	}
	malformed := rig.AsPerson(t, http.MethodPatch, path, map[string]any{"proven_sessions": false, "daemon": map[string]any{"state_url": "no-address"}})
	apitest.RequireRefused(t, malformed, http.StatusBadRequest, apicode.InvalidInput.Name())

	if after := eventCount(t, rig.Database); after != before {
		t.Errorf("the refused patches appended %d events, want none", after-before)
	}
	if stored := storedDaemon(t, rig.Database, apitest.BrokerTestProject); stored != "none" {
		t.Errorf("after the refused patches the project holds the daemon %q, want none", stored)
	}
	if proven := testserver.V2ProjectMembers(t, rig.Handler, apitest.BrokerTestProject)["proven_sessions"]; string(proven) != "true" {
		t.Errorf("after the refused patches proven_sessions is %s, want true", proven)
	}
}

// TestARepeatedPatchOfTheDaemonRunsOnce sends a patch again under its key after another write has changed the daemon: the
// repeat gets the first answer, and the other write stands.
func TestARepeatedPatchOfTheDaemonRunsOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE", daemonAt(firstDaemon), "alice", "set-the-daemon")
	}
	first := send()
	apitest.RequireTaken(t, "the daemon", first, http.StatusOK)
	apitest.RequireTaken(t, "another daemon", patchProject(t, handler, "CORE", daemonAt(secondDaemon)), http.StatusOK)
	if again := send(); again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Errorf("the repeat answered %d %s, want the first answer, %d %s", again.Code, again.Body, first.Code, first.Body)
	}
	if stored, want := storedDaemon(t, database, "CORE"), secondDaemon+" by alice"; stored != want {
		t.Errorf("after the repeat the project holds the daemon %q, want %q", stored, want)
	}
}

// TestAPatchTakesTheProjectThenTheDaemonThenItsEvents holds the daemon's setting as the intake of the daemon's state does
// while it applies a message. The patch waits for it with the project's lock and before its first event, so the intake can
// take every lock that it still needs.
func TestAPatchTakesTheProjectThenTheDaemonThenItsEvents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.RequireTaken(t, "the daemon", patchProject(t, handler, "CORE", daemonAt(firstDaemon)), http.StatusOK)

	intake, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the intake's transaction: %v", err)
	}
	t.Cleanup(func() { _ = intake.Rollback(context.Background()) })
	if _, err := intake.Exec(t.Context(), `select state_url from legion_settings where project = 'CORE' for share`); err != nil {
		t.Fatalf("hold the daemon's setting: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- patchProject(t, handler, "CORE", map[string]any{"daemon": map[string]any{"state_url": secondDaemon}, "default_repository": "acme/app"})
	}()
	storetest.WaitForLockWaiters(t, intake, 1)

	var project, events int
	if err := intake.QueryRow(t.Context(), `
		select count(*) filter (where locktype = 'advisory' and granted),
		       count(*) filter (where relation = 'events'::regclass and mode = 'RowExclusiveLock')
		from pg_locks
		where pid in (select pid from pg_stat_activity where pg_backend_pid() = any(pg_blocking_pids(pid)))
	`).Scan(&project, &events); err != nil {
		t.Fatalf("read the locks of the waiting patch: %v", err)
	}
	if project == 0 || events != 0 {
		t.Errorf("the patch that waits for the daemon holds %d advisory locks and %d locks of the events, want the project's and none", project, events)
	}
	if err := intake.Commit(t.Context()); err != nil {
		t.Fatalf("end the intake's transaction: %v", err)
	}
	apitest.RequireTaken(t, "the patch after the intake", testwait.Receive(t, "the patch to answer", answered), http.StatusOK)
	if stored, want := storedDaemon(t, database, "CORE"), secondDaemon+" by alice"; stored != want {
		t.Errorf("the project holds the daemon %q, want %q", stored, want)
	}
}
