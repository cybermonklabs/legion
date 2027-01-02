//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

const waitReasonWithheld = "Wait reason withheld"

type nativeWaitSight struct {
	testserver.TaskSettlementFixture
	wait, hidden, reason string
}

func newNativeWaitSight(t *testing.T) nativeWaitSight {
	t.Helper()
	return newNativeWaitSightNaming(t, func(f nativeWaitSight) string { return "Waiting on " + f.hidden + " to merge" })
}

func newNativeWaitSightNaming(t *testing.T, reason func(nativeWaitSight) string) nativeWaitSight {
	t.Helper()
	rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	attempt := rig.Take(t, "work", rig.Team)
	worker := rig.Worker(t, "session-waiting-worker")
	proof := fmt.Sprintf(`"task_key":%q,"attempt":%q,"launch":1,"session":%q,"team_run":%q,"binding_id":%q`,
		apitest.TaskAttemptIn(t, rig.Workflow(t), attempt).TaskKey, attempt, worker.Token, rig.Team, rig.Confirm(t, attempt, rig.Team, worker))
	deps := *api.ServerDepsForTest(rig.Served)
	private := rig.Project(t)
	f := nativeWaitSight{TaskSettlementFixture: rig, wait: uuid.NewString(), hidden: rig.IssueIn(t, private).Key}
	f.reason = reason(f)
	testserver.MakeProjectPrivateFor(t, rig.Database, deps, private, "alice")
	testserver.SeedMember(t, rig.Database, deps, apitest.SightControl, "full", private)
	testserver.SeedMember(t, rig.Database, deps, apitest.SightOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, deps, apitest.SightRestricted, "restricted", rig.ProjectOf(t, rig.Issue))
	declared := rig.Call(t, http.MethodPut, "/workflow/waits/"+f.wait, rig.Daemon, json.RawMessage(
		`{"task_wait":{`+proof+`,"waiting_on":`+fmt.Sprintf("%q", f.reason)+`,"wake_at":"2026-12-28T08:00:00Z"}}`))
	apitest.WantStatus(t, "declare the native wait that names the hidden issue", declared, http.StatusOK)
	return f
}

type nativeWaitReasons struct {
	waitingOn string
	shown     *string
}

func (f nativeWaitSight) nativeReason(t *testing.T, what string, caller testserver.TourCaller, trees bool) (nativeWaitReasons, *httptest.ResponseRecorder) {
	t.Helper()
	request := f.RequestFor(t, http.MethodGet, "/workflow", caller, nil)
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := apitest.WantStatus(t, what, f.Serve(request), http.StatusOK)
	read := apitest.DecodeBody[struct {
		People struct {
			Waits []struct {
				ID       string `json:"id"`
				Current  bool   `json:"current"`
				TaskWait *struct {
					ID             string  `json:"id"`
					WaitingOn      string  `json:"waiting_on"`
					ShownWaitingOn *string `json:"shown_waiting_on"`
				} `json:"task_wait"`
			} `json:"waits"`
		} `json:"people"`
	}](t, response)
	for _, wait := range read.People.Waits {
		if wait.ID == f.wait {
			if !wait.Current || wait.TaskWait == nil || wait.TaskWait.ID != f.wait {
				t.Fatalf("%s: the native wait %s is %+v, want the current wait with its task_wait", what, f.wait, wait)
			}
			return nativeWaitReasons{waitingOn: wait.TaskWait.WaitingOn, shown: wait.TaskWait.ShownWaitingOn}, response
		}
	}
	t.Fatalf("%s: the workflow read has no row of the native wait %s: %s", what, f.wait, response.Body)
	return nativeWaitReasons{}, nil
}

func wantShown(t *testing.T, what string, got nativeWaitReasons, want string) {
	t.Helper()
	if got.shown == nil || *got.shown != want {
		shown := "no shown_waiting_on"
		if got.shown != nil {
			shown = fmt.Sprintf("the shown_waiting_on %q", *got.shown)
		}
		t.Errorf("%s: the native wait has %s beside the waiting_on %q, want the shown_waiting_on %q", what, shown, got.waitingOn, want)
	}
}

func TestANativeWaitReasonNamingAHiddenIssueIsWithheldFromWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	f := newNativeWaitSight(t)
	for _, reader := range []struct {
		name          string
		as            testserver.TourCaller
		reason, shown string
	}{
		{"a member who sees the named issue", testserver.TourPerson(apitest.SightControl), f.reason, f.reason},
		{"the daemon that runs the wait", f.Daemon, f.reason, waitReasonWithheld},
		{"a member who may not see the named issue", testserver.TourPerson(apitest.SightOutsider), waitReasonWithheld, waitReasonWithheld},
		{"a limited member of the wait's own project", testserver.TourPerson(apitest.SightRestricted), waitReasonWithheld, waitReasonWithheld},
	} {
		for _, form := range []struct {
			name  string
			trees bool
		}{{"JSON", false}, {"text trees", true}} {
			what := reader.name + " reads the workflow as " + form.name
			got, response := f.nativeReason(t, what, reader.as, form.trees)
			if got.waitingOn != reader.reason {
				t.Errorf("%s: the native wait's reason is %q, want %q", what, got.waitingOn, reader.reason)
			}
			wantShown(t, what, got, reader.shown)
			if reader.reason == waitReasonWithheld && strings.Contains(response.Body.String(), f.hidden) {
				t.Errorf("%s: the answer names the hidden issue %s: %s", what, f.hidden, response.Body)
			}
		}
	}
}

func TestTheDaemonThatRunsAWaitIsShownAReasonNamingAnIssueOfItsOwnProjectWhole(t *testing.T) {
	t.Parallel()
	f := newNativeWaitSightNaming(t, func(f nativeWaitSight) string { return "Waiting on " + f.Issue.Key + " to merge" })
	for _, trees := range []bool{false, true} {
		what := fmt.Sprintf("the daemon that runs the wait reads the workflow (text trees %t)", trees)
		got, _ := f.nativeReason(t, what, f.Daemon, trees)
		if got.waitingOn != f.reason {
			t.Errorf("%s: the native wait's reason is %q, want %q", what, got.waitingOn, f.reason)
		}
		wantShown(t, what, got, f.reason)
	}
}

func TestBothWaitRowsOfAnIssueStandForEachReaderWithTheirReasonsHeldToSight(t *testing.T) {
	t.Parallel()
	f := newNativeWaitSight(t)
	project := f.ProjectOf(t, f.Issue)
	privateReason := "Waiting on dispatch://" + f.hidden
	const publicReason = "Waiting on a build result"
	const privateWaitID = "retained-private-reason"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/issues/"+f.Issue.Key+"/record" || r.URL.Query().Get("view") != report.RetainedWaitsView ||
			r.Header.Get("Authorization") != "Bearer test-only-reader" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set(report.StateViewHeader, report.RetainedWaitsView)
		fmt.Fprintf(w, `{"key":%q,"waits":[
			{"id":%q,"task":"default","kind":"step","position":1,"attempt":2,"claim":"first-test-claim","waitingOn":%q,"declaredAt":"2027-01-01T22:00:00Z","wakeAt":"2027-01-01T23:00:00Z"},
			{"id":"retained-public-reason","task":"default","kind":"step","position":2,"attempt":3,"claim":"second-test-claim","waitingOn":%q,"declaredAt":"2027-01-01T22:00:00Z","wakeAt":"2027-01-01T23:00:00Z"}
		]}`, f.Issue.Key, privateWaitID, privateReason, publicReason)
	}))
	defer daemon.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte("test-only-reader"), 0o600); err != nil {
		t.Fatal(err)
	}
	api.ServerDepsForTest(f.Served).LegionStateReaders = legion.StateReaders{TokenDir: dir, URLs: map[string]string{project: daemon.URL}}
	apitest.NameLegionDaemon(t, f.Handler, project, daemon.URL)
	for _, reader := range []struct {
		name, login      string
		native, retained string
	}{
		{"a member who sees the named issue", apitest.SightControl, f.reason, privateReason},
		{"a member who may not see the named issue", apitest.SightOutsider, waitReasonWithheld, waitReasonWithheld},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+f.Issue.Key+"?include=legion", nil)
		request.Header.Set("X-Dispatch-User", reader.login)
		issue := apitest.WantStatus(t, reader.name+" reads the issue", f.Serve(request), http.StatusOK)
		var retained struct {
			Waits []legion.RetainedWait `json:"retained_waits"`
		}
		if err := json.Unmarshal(apitest.LegionOfIssue(t, reader.name+" reads the issue", issue.Body.Bytes()), &retained); err != nil {
			t.Fatal(err)
		}
		if len(retained.Waits) != 2 || retained.Waits[0].ID != privateWaitID || retained.Waits[0].WaitingOn != reader.retained ||
			retained.Waits[1].WaitingOn != publicReason {
			t.Errorf("%s: the retained waits are %+v, want both, the first with the reason %q and the second with %q",
				reader.name, retained.Waits, reader.retained, publicReason)
		}
		native, workflow := f.nativeReason(t, reader.name+" reads the workflow", testserver.TourPerson(reader.login), false)
		if native.waitingOn != reader.native {
			t.Errorf("%s: the native wait's reason is %q, want %q", reader.name, native.waitingOn, reader.native)
		}
		wantShown(t, reader.name+" reads the workflow", native, reader.native)
		if reader.native == waitReasonWithheld {
			for what, body := range map[string]string{"issue": issue.Body.String(), "workflow": workflow.Body.String()} {
				if strings.Contains(body, f.hidden) {
					t.Errorf("%s: the %s read names the hidden issue %s: %s", reader.name, what, f.hidden, body)
				}
			}
		}
	}
}
