//go:build testhooks

package requests_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// A Legion read of one issue holds the state the daemon recorded to the grants of its own
// snapshot: the reader loses PRIV between the sight gate's read of what it sees and that snapshot,
// and BRK's issue, which the daemon records as held by an issue of PRIV, behind that issue in its
// waiting line and waiting on an ask of it, names neither that issue nor that ask to the reader,
// and its place is counted over the line the reader still reads. The daemon wrote all of it while
// PRIV was public, so the gate's read, which saw PRIV, is the read that would admit it. The owner,
// who still reads PRIV, is named the blocker, the ask and the whole line by the same request: the
// control that each is what the answer would name.
func TestALegionIssueReadHoldsItsStateToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.RequireTaken(t, "name "+apitest.BrokerTestProject+"'s daemon", rig.AsPerson(t, http.MethodPut,
		"/api/v1/projects/"+apitest.BrokerTestProject+"/legion/daemon", map[string]any{"state_url": "http://legion-brk.invalid:13370"}),
		http.StatusOK)
	held := rig.Issue(t, apitest.BrokerTestProject, "Held by work of another project", nil)
	blocker := rig.Issue(t, apitest.PrivateTestProject, "The work that holds it", nil)
	apitest.RequireTaken(t, "ask on "+blocker, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+blocker+"/asks",
		map[string]any{"question": "Which way?"}), http.StatusCreated)
	var ask string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, blocker).Scan(&ask); err != nil {
		t.Fatalf("read the ask on %s: %v", blocker, err)
	}
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, held, legion.FieldPhase, `"awaiting_person"`, at)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, held, legion.FieldWaitingOn,
		fmt.Sprintf(`{"kind":"ask","ask":%q}`, ask), at)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
		fmt.Sprintf(`{"cap":1,"active":[],"waiting":[%[1]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[1]q]}]}`, blocker, held), at)
	hook.Act = func() {
		apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	}
	path := "/api/v2/issues/" + held + "?include=legion"
	stateOf := func(t *testing.T, what string, body []byte) *apitest.WireLegionIssueState {
		t.Helper()
		state := apitest.DecodeLegionIssue(t, apitest.LegionOfIssue(t, what, body)).State
		if state == nil {
			t.Fatalf("%s holds no state of %s, which the daemon records: %s", what, held, body)
		}
		return state
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	hook.Armed.Store(true)
	response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	if !hook.Ran.Load() {
		t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
			path, apitest.SnapshotReader, response.Code, response.Body.String())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: %d %s, want 200", path, apitest.SnapshotReader, response.Code, response.Body.String())
	}
	for _, secret := range []string{blocker, ask, apitest.PrivateTestProject} {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("%s as %s, who lost %s before the Legion read's snapshot, names %q: %s",
				path, apitest.SnapshotReader, apitest.PrivateTestProject, secret, response.Body.String())
		}
	}
	read := stateOf(t, path+" as "+apitest.SnapshotReader, response.Body.Bytes())
	if len(read.BlockedBy) != 0 || string(read.WaitingOn) != "null" ||
		read.WaitingLine == nil || *read.WaitingLine != (apitest.WireLegionWaitingLine{Place: 1, Length: 1}) {
		t.Errorf("%s as %s holds blocked_by %v, waiting_on %s and waiting_line %+v; want [], null and place 1 of 1, "+
			"the line without %s's issue", path, apitest.SnapshotReader, read.BlockedBy, read.WaitingOn, read.WaitingLine, apitest.PrivateTestProject)
	}
	owner := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "control: "+path+" as "+apitest.BrokerTestPerson, owner, http.StatusOK)
	whole := stateOf(t, "control: "+path+" as "+apitest.BrokerTestPerson, owner.Body.Bytes())
	if !slices.Equal(whole.BlockedBy, []string{blocker}) || !strings.Contains(string(whole.WaitingOn), ask) ||
		whole.WaitingLine == nil || *whole.WaitingLine != (apitest.WireLegionWaitingLine{Place: 2, Length: 2}) {
		t.Fatalf("control: %s as %s, who reads %s, holds blocked_by %v, waiting_on %s and waiting_line %+v; "+
			"want [%s], the ask %s and place 2 of 2", path, apitest.BrokerTestPerson, apitest.PrivateTestProject,
			whole.BlockedBy, whole.WaitingOn, whole.WaitingLine, blocker, ask)
	}
	requireTwoViewerReads(t, rig.Served, hook, path+" as "+apitest.BrokerTestPerson, func() int {
		return rig.AsPerson(t, http.MethodGet, path, nil).Code
	})
}

// TestALegionIssueReadHoldsItsIssueToTheGrantsOfItsOwnSnapshot takes the issue's own project from the reader between the sight gate's
// read of what it sees and the snapshot of the Legion read. The reader is refused with a 404 that holds nothing of the issue: at v2 the
// code is the one of an issue that does not exist, and at v1 it is NOT_FOUND. The owner, who still reads the project, gets the phase and
// the failure of the daemon's read by the same request.
func TestALegionIssueReadHoldsItsIssueToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []struct{ name, path, query, lost string }{
		{"v1", "/legion", "", "NOT_FOUND"}, {"v2", "", "?include=legion", "ISSUE_NOT_FOUND"},
	} {
		t.Run(version.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			apitest.RequireTaken(t, "name "+apitest.BrokerTestProject+"'s daemon", rig.AsPerson(t, http.MethodPut,
				"/api/v1/projects/"+apitest.BrokerTestProject+"/legion/daemon", map[string]any{"state_url": "http://legion-brk.invalid:13370"}),
				http.StatusOK)
			const title = "Snapshot issue title marker"
			const failure = "Snapshot issue daemon failure marker"
			key := rig.Issue(t, apitest.BrokerTestProject, title, nil)
			at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, key, legion.FieldPhase, `"implementing"`, at)
			apitest.SeedLegionRead(t, rig.Database, apitest.BrokerTestProject, at, failure)
			pathOf := func(issue string) string {
				return "/api/" + version.name + "/issues/" + issue + version.path + version.query
			}
			path := pathOf(key)
			control := func() int {
				response := rig.AsPerson(t, http.MethodGet, path, nil)
				apitest.RequireTaken(t, "the owner reads the issue", response, http.StatusOK)
				for _, marker := range []string{key, "implementing", failure} {
					if !strings.Contains(response.Body.String(), marker) {
						t.Errorf("the owner's answer lacks %q: %s", marker, response.Body)
					}
				}
				return response.Code
			}
			requireTwoViewerReads(t, rig.Served, hook, "the owner's read", control)
			hook.Act = func() {
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.BrokerTestProject)
			}
			testserver.AwaitBackgroundWrites(t, rig.Served)
			hook.Armed.Store(true)
			asReader := func(path string) *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			}
			response := asReader(path)
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so nothing was taken from it", path)
			}
			for _, refused := range []struct {
				what, code string
				response   *httptest.ResponseRecorder
			}{
				{"the read that lost its project", version.lost, response},
				{"a missing issue", "ISSUE_NOT_FOUND", asReader(pathOf(apitest.BrokerTestProject + "-9999"))},
			} {
				if answer := apitest.DecodeBody[apitest.RefusalAnswer](t, refused.response); refused.response.Code != http.StatusNotFound || answer.Code != refused.code {
					t.Errorf("%s: %d %s, want 404 %s", refused.what, refused.response.Code, refused.response.Body, refused.code)
				}
			}
			for _, marker := range []string{title, "implementing", failure} {
				if strings.Contains(response.Body.String(), marker) {
					t.Errorf("the read that lost its project exposes %q: %s", marker, response.Body)
				}
			}
			requireTwoViewerReads(t, rig.Served, hook, "the owner's read after the loss", control)
		})
	}
}
