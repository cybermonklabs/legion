package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// importedPull is what Dispatch stores for the number that an import sends.
type importedPull struct {
	stored, hidden, foreign bool
}

const (
	importedPullBranch = "concealed-branch"
	importedPullTitle  = "Concealed title"
	importedPullBase   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	importedPullReview = 438
)

// importPull sends an import that names one pull at every place that an import can: the plan's task, an earlier
// attempt with its launch and its review, and the prepared placement. The pull is on no branch of the issue and
// bound to no task, so only the import ties it to the daemon.
func importPull(t *testing.T, pull importedPull) (preparedPlacementFixture, string) {
	t.Helper()
	f := newPreparedPlacementFixture(t)
	f.branch = importedPullBranch
	if pull.stored {
		owner := f.issue.Key
		if pull.foreign {
			owner = f.routeTour.issue(t).Key
		}
		f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &owner, true)
		seedExec(t, f.database, "record the pull's title and base", `update pull_request_heads
			set title = $3, base_sha = $4, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
			where repo = $1 and number = $2`, preparedFixtureRepo, preparedPlacementNumber, importedPullTitle, importedPullBase)
	}
	hidden := preparedPlacementNumber
	if !pull.hidden {
		hidden++
	}
	f.hidePull(t, preparedFixtureRepo, hidden, false)

	attempts := f.body["attempts"].([]map[string]any)
	reviewer, earlier := f.worker(t, "session-imported-review"), uuid.NewString()
	review := map[string]any{
		"id": earlier, "task": preparedPlacementTask, "team_run": f.team, "current": false, "started_at": "2026-12-01T10:00:00Z",
		"inputs": f.queued["inputs"], "legacy_task": "d", "legacy_place": 1, "legacy_review_id": importedPullReview,
		"launches": []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": uuid.NewString(),
			"agent_key": "reviewer", "placement": f.want}},
		"report": map[string]any{"id": uuid.NewString(), "issue": f.issue.Key, "run": earlier, "launch": 1, "session": reviewer.Token,
			"status": report.Historical, "summary": "Reviewed the change", "verdict": "pass", "commit": f.want.Revision,
			"pull_request": report.ResultPullRequest{Repository: f.want.Repository, Number: f.want.PullRequest}},
	}
	attempts[0]["started_at"] = "2026-12-01T09:00:00Z"
	f.queued["started_at"], f.queued["previous_attempt"] = "2026-12-01T11:00:00Z", earlier
	f.body["attempts"] = []map[string]any{attempts[0], review, f.queued}
	f.importWorkflow(t, 1)
	return f, earlier
}

type importedAddress struct {
	Repository string
	Number     int
}

type importedAddresses struct {
	Prepared, Launched        *report.Placement
	Plan, Definition, Earlier importedAddress
	Review                    int64
}

func (f preparedPlacementFixture) sentAddresses() importedAddresses {
	pull := importedAddress{f.want.Repository, f.want.PullRequest}
	return importedAddresses{Prepared: &f.want, Launched: &f.want, Plan: pull, Definition: pull, Earlier: pull, Review: importedPullReview}
}

func (f preparedPlacementFixture) readAddresses(t *testing.T, caller tourCaller, earlier string) (importedAddresses, *httptest.ResponseRecorder) {
	t.Helper()
	response := wantStatus(t, "read the imported workflow", f.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
	snapshot := decodeBody[report.IssueWorkflowSnapshot](t, response)
	var got importedAddresses
	for _, task := range snapshot.Plan.Tasks {
		if task.ID == preparedPlacementTask {
			got.Plan = importedAddress{task.Repository, task.PullRequest}
		}
	}
	for _, attempt := range snapshot.Attempts {
		definition := importedAddress{attempt.Definition.Repository, attempt.Definition.PullRequest}
		switch attempt.ID {
		case f.attempt:
			got.Prepared, got.Definition = attempt.PreparedPlacement, definition
		case earlier:
			got.Earlier, got.Review = definition, attempt.LegacyReviewID
			if len(attempt.Launches) == 1 {
				got.Launched = attempt.Launches[0].Placement
			}
		}
	}
	return got, response
}

var importedIdentity = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z`)

// likeAnyImport leaves out what names one fixture, so that the answers of two can be compared.
func (f preparedPlacementFixture) likeAnyImport(response *httptest.ResponseRecorder) string {
	body := strings.ReplaceAll(response.Body.String(), f.issue.Key, "<issue>")
	return importedIdentity.ReplaceAllString(strings.ReplaceAll(body, legionProjectOf(f.issue.Key), "<project>"), "<id>")
}

func TestAnImportingDaemonReadsBackTheAddressesItSent(t *testing.T) {
	answers := make(map[string][]string)
	for _, tc := range []struct {
		name   string
		pull   importedPull
		launch int
	}{
		{name: "unknown", pull: importedPull{hidden: true}, launch: http.StatusOK},
		{name: "public", pull: importedPull{stored: true}, launch: http.StatusOK},
		{name: "hidden", pull: importedPull{stored: true, hidden: true}, launch: http.StatusOK},
		{name: "hidden, of another issue", pull: importedPull{stored: true, hidden: true, foreign: true}, launch: http.StatusConflict},
		{name: "public, of another issue", pull: importedPull{stored: true, foreign: true}, launch: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, earlier := importPull(t, tc.pull)
			answer := func(response *httptest.ResponseRecorder) {
				answers[tc.name] = append(answers[tc.name], f.likeAnyImport(response))
				if !tc.pull.hidden {
					return
				}
				for _, stored := range []string{importedPullBranch, importedPullTitle, importedPullBase} {
					if strings.Contains(response.Body.String(), stored) {
						t.Errorf("the daemon got %q of the hidden pull: %s", stored, response.Body)
					}
				}
			}
			got, read := f.readAddresses(t, f.daemon, earlier)
			if want := f.sentAddresses(); !reflect.DeepEqual(got, want) {
				t.Errorf("the daemon reads its import back as %+v, want %+v", got, want)
			}
			answer(read)
			if others, _ := f.readAddresses(t, tourPerson("alice"), earlier); tc.pull.hidden && others != (importedAddresses{}) {
				t.Errorf("a person got the hidden pull: %+v", others)
			}

			binding := f.binding(t)
			for _, session := range []string{"", f.worker(t, "session-imported-launch").Token} {
				binding.Session = session
				response := wantStatus(t, "confirm the prepared launch", f.call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/1", f.daemon, binding), tc.launch)
				answer(response)
				if tc.launch != http.StatusOK {
					f.launchCount(t, 0)
					return
				}
				confirmed := decodeBody[report.Confirmation](t, response)
				if confirmed.Placement == nil || *confirmed.Placement != f.want || confirmed.HiddenFromProject != tc.pull.hidden {
					t.Fatalf("the confirmation = %+v, want %+v marked hidden=%t", confirmed, f.want, tc.pull.hidden)
				}
			}
			launched, read := f.readAddresses(t, f.daemon, earlier)
			if want := f.sentAddresses(); !reflect.DeepEqual(launched, want) {
				t.Errorf("after the launch the daemon reads its import back as %+v, want %+v", launched, want)
			}
			answer(read)
			for _, attempt := range decodeBody[report.IssueWorkflowSnapshot](t, read).Attempts {
				if attempt.ID == f.attempt && (len(attempt.Launches) != 1 || attempt.Launches[0].Placement == nil || *attempt.Launches[0].Placement != f.want) {
					t.Errorf("the daemon reads its own launch as %+v, want it on %+v", attempt.Launches, f.want)
				}
			}
		})
	}
	unknown, hidden := answers["unknown"], answers["hidden"]
	if len(unknown) != 4 || len(hidden) != len(unknown) {
		t.Fatalf("compared %d answers on the unknown pull with %d on the hidden one, want 4 of each", len(unknown), len(hidden))
	}
	for i := range unknown {
		if unknown[i] != hidden[i] {
			t.Errorf("answer %d tells the hidden pull from an unknown one:\nunknown %s\nhidden  %s", i, unknown[i], hidden[i])
		}
	}
}

func TestAnImportIsReadBackByTheDaemonThatSentItAfterTheIssueMoved(t *testing.T) {
	for name, pull := range map[string]importedPull{"unknown": {hidden: true}, "hidden": {stored: true, hidden: true}} {
		t.Run(name, func(t *testing.T) {
			f, earlier := importPull(t, pull)
			project := f.project(t)
			setDefaultRepository(t, f.handler, project, preparedFixtureRepo)
			present := outageByItsDaemon(t, f.routeTour, project, nil).As
			seedExec(t, f.database, "let the issue keep its key", `alter table issues disable trigger issues_key_has_project_prefix`)
			seedExec(t, f.database, "move the issue", `update issues set project_key = $2 where key = $1`, f.issue.Key, project)
			if got, read := f.readAddresses(t, present, earlier); got != (importedAddresses{}) {
				t.Errorf("the daemon of the issue's present project got what another daemon sent: %+v\n%s", got, read.Body)
			}
			if got, _ := f.readAddresses(t, f.daemon, earlier); !reflect.DeepEqual(got, f.sentAddresses()) {
				t.Errorf("the daemon that sent the import reads it back as %+v, want %+v", got, f.sentAddresses())
			}
		})
	}
}
