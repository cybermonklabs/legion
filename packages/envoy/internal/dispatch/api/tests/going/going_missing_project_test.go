//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAbsentHeldProjectGoingKeepsAuthorOnlyReadsAndNoProjectPrivacy(t *testing.T) {
	t.Parallel()
	const answerText = "Observed answer under a missing held project."
	answerer := &fakeAnswerer{frames: []going.Event{
		going.Text(answerText),
		going.End(7, 0),
	}}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Answerer: answerer})
	storetest.AsFilled(t, rig.Database)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-holding-missing-brk"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "dave@example.com", "restricted", "")

	var brkExists bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, apitest.BrokerTestProject).Scan(&brkExists); err != nil || brkExists {
		t.Fatalf("fixture project %s exists=%t (%v), want absent", apitest.BrokerTestProject, brkExists, err)
	}

	response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/going-requests", token, map[string]any{
		"words": "What is going on across Dispatch?",
	}))
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/going-requests with absent held project: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.AskedRun](t, response)
	if created.Project != "" {
		t.Fatalf("created request project = %q, want empty", created.Project)
	}

	var storedProject, storedOwner, writerProject, writerOrigin string
	var storedParties []string
	var writerDecides bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce(project_key, ''), coalesce(owner, ''), parties, coalesce(writer_project, ''), writer_decides, coalesce(writer_origin, '')
		from going_requests where id = $1::uuid
	`, created.ID).Scan(&storedProject, &storedOwner, &storedParties, &writerProject, &writerDecides, &writerOrigin); err != nil {
		t.Fatal(err)
	}
	if storedProject != "" || storedOwner != "session:"+apitest.BrokerTestSession || !slices.Equal(storedParties, []string{"person:" + apitest.BrokerTestPerson}) ||
		writerProject != apitest.BrokerTestProject || !writerDecides || writerOrigin != "missing-project" {
		t.Fatalf("stored going_request project=%q owner=%q parties=%q writer_project=%q writer_decides=%t writer_origin=%q, want no project, the session as owner, its person as the only party, origin=missing-project",
			storedProject, storedOwner, storedParties, writerProject, writerDecides, writerOrigin)
	}

	testserver.GoingRoutesRig{Handler: rig.Handler, Server: rig.Served, Database: rig.Database}.AwaitTerminal(t, created.ID)

	streamPath := "/api/v2/going-requests/" + created.ID + "/stream"
	refsPath := "/api/v1/references?to=" + url.QueryEscape("dispatch://interaction/"+created.ID)

	for _, surface := range []string{streamPath, refsPath} {
		own := rig.Serve(caller.Presenting(t, http.MethodGet, surface, token, nil))
		if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), answerText) {
			t.Fatalf("author GET %s: status=%d body=%s, want 200 containing answer", surface, own.Code, own.Body.String())
		}
		for _, other := range []string{"carol@example.com", "dave@example.com"} {
			denied := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, surface, nil, "", ""), other))
			if denied.Code != http.StatusNotFound || strings.Contains(denied.Body.String(), answerText) {
				t.Fatalf("non-author %s GET %s: status=%d body=%s, want 404 without answer text", other, surface, denied.Code, denied.Body.String())
			}
		}
	}

	requests := storetest.Request(t, rig.Database)
	countRow := func(viewer store.Viewer) int {
		t.Helper()
		var n int
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select count(*) from going_requests where id = $1::uuid`, created.ID).Scan(&n); err != nil {
			t.Fatalf("count going_requests as %+v: %v", viewer, err)
		}
		return n
	}
	if n := countRow(store.Viewer{Person: apitest.BrokerTestPerson, Open: false}); n != 1 {
		t.Fatalf("limited author party count = %d, want 1", n)
	}
	if n := countRow(store.Viewer{Person: "dave@example.com", Open: false}); n != 0 {
		t.Fatalf("limited non-party raw count = %d, want 0", n)
	}
}

// TestARunLeavesOutAProjectThatDoesNotExist: an agent's token can name a project that Dispatch does not have. The control
// is a run that keeps the name: its worker is refused, and once a project is private its own person finds no run.
func TestARunLeavesOutAProjectThatDoesNotExist(t *testing.T) {
	t.Parallel()
	const missing = "NOPE"
	for _, later := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run("a "+later+" project takes the name later", func(t *testing.T) {
			t.Parallel()
			roster := &replacedRoster{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: roster.serve(t)})
			runner := newSourceRunner(t, rig)
			for session, projects := range map[string][]string{"ses-launch": {apitest.BrokerTestProject, missing}, "ses-secret": {apitest.PrivateTestProject}} {
				if _, err := store.RecordSessionUse(t.Context(), rig.Database.Pool, store.SessionUse{Session: session, Person: "carol", Projects: projects, Broker: true}); err != nil {
					t.Fatalf("record the use of %s: %v", session, err)
				}
			}
			roster.sessions.Store(`[{"session_id":"ses-launch","title":"The open launch","last_seen":100},
				{"session_id":"ses-secret","title":"The hidden launch","last_seen":100}]`)
			testserver.ExpireStoredRoster(t, rig.Served)
			status := func(run sourceRun) int {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, apitest.CommandBarRuns+"/"+run.id, nil, "", ""), "bob@example.com")).Code
			}

			readRoster := func(run sourceRun) (string, error) {
				answer, err := run.client.Call(t.Context(), agentwire.CallRequest{Run: run.id, LeaseToken: run.token, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
				if err == nil && answer.Status != http.StatusOK {
					err = fmt.Errorf("the roster answers %d %s", answer.Status, answer.Body)
				}
				return string(answer.Body), err
			}

			control := runner.start(t)
			if _, err := readRoster(control); err != nil {
				t.Fatal(err)
			}
			apitest.SeedExec(t, rig.Database, "a copy that keeps the missing name",
				`update going_runs set copied_project_keys = array_append(copied_project_keys, $2::text) where id = $1::uuid`, control.id, missing)
			if _, err := readRoster(control); err == nil {
				t.Error("control: the worker of the run that keeps the missing name goes on, want a refusal")
			}

			run := runner.start(t)
			body, err := readRoster(run)
			if err != nil {
				t.Fatal(err)
			}
			for _, title := range []string{"The open launch", "The hidden launch"} {
				if !strings.Contains(body, title) {
					t.Fatalf("the roster holds %s, want %q", body, title)
				}
			}
			require := func(when string, want int) {
				t.Helper()
				if got := run.copied(t); !slices.Equal(got, []string{apitest.BrokerTestProject, apitest.PrivateTestProject}) {
					t.Errorf("%s: the run names the projects %v, want %s and %s", when, got, apitest.BrokerTestProject, apitest.PrivateTestProject)
				}
				if code := status(run); code != want {
					t.Errorf("%s: bob reads the run as %d, want %d", when, code, want)
				}
			}
			if _, err := readRoster(run); err != nil {
				t.Errorf("the worker reads on: %v", err)
			}
			run.write(t, "The run goes on.")
			run.end(t)
			require("every project is public", http.StatusOK)

			by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", apitest.PrivateTestProject)
			require("bob sees the private project", http.StatusOK)
			if code := status(control); code != http.StatusNotFound {
				t.Errorf("control: bob, who sees both of its projects, reads the run that keeps the missing name as %d, want 404", code)
			}

			apitest.RequireTaken(t, "create the project of the missing name",
				rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": missing, "name": "Later"}), http.StatusCreated)
			if later == model.ProjectPrivate {
				apitest.AccessWrite(t, rig.Database, "make the later project private", func(tx pgx.Tx) error {
					if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, missing, apitest.BrokerTestPerson, by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, missing, model.ProjectPrivate, by)
					return err
				})
			}
			require("a project has the name", http.StatusOK)

			apitest.SeedExec(t, rig.Database, "take bob off the private project",
				`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = 'bob@example.com'`, apitest.PrivateTestProject)
			require("bob lost the private project", http.StatusNotFound)
		})
	}
}

// TestAHiddenProjectStaysInACopy: with the caller's rights, a hidden project looks like a name that no project has.
func TestAHiddenProjectStaysInACopy(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", "")
	rig.MakePrivate(t)
	requests := storetest.Request(t, rig.Database)
	asBob := store.WithViewer(t.Context(), store.Viewer{Person: "bob@example.com", Sees: []string{apitest.BrokerTestProject}, Open: true})
	copied := core.GoingCopyProtection{Projects: []string{"NOPE", apitest.PrivateTestProject, apitest.BrokerTestProject}}
	want := []string{apitest.BrokerTestProject, apitest.PrivateTestProject}

	if got, err := core.GoingCopyProtectionProjectsForTest(&copied, asBob, requests.Pool); err != nil || !slices.Equal(got, want) {
		t.Errorf("on the pool, bob's copy keeps %v, %v; want %v", got, err, want)
	}
	apitest.SeedExec(t, rig.Database, "an agent of the private project", `insert into agent_sessions (id, project_key, placed_by_broker) values ('agent-in-a-copy', $1, true)`, apitest.PrivateTestProject)
	var named core.GoingCopyProtection
	if err := core.GoingCopyProtectionAddAgentsForTest(&named, []byte(`[{"kind":"session","id":"agent-in-a-copy"},{"kind":"session","id":"agent-without-a-row"}]`)); err != nil {
		t.Fatal(err)
	}
	if got, err := core.GoingCopyProtectionProjectsForTest(&named, asBob, requests.Pool); err != nil || !slices.Equal(got, []string{apitest.PrivateTestProject}) {
		t.Errorf("a copy that names an agent keeps %v, %v; want the project that is stored for the agent, %s", got, err, apitest.PrivateTestProject)
	}
	tx, err := requests.Pool.Begin(asBob)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(asBob)
	if got, err := core.GoingCopyProtectionProjectsForTest(&copied, asBob, tx); err != nil || !slices.Equal(got, want) {
		t.Errorf("in a transaction, bob's copy keeps %v, %v; want %v", got, err, want)
	}
	var seen []string
	if err := tx.QueryRow(asBob, core.CopiedProjectsQueryForTest, copied.Projects, []string{"agent-in-a-copy"}).Scan(&seen); err != nil || !slices.Equal(seen, []string{apitest.BrokerTestProject}) {
		t.Errorf("control: with bob's own rights the same question answers %v, %v; want %s alone", seen, err, apitest.BrokerTestProject)
	}
}
