package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The commits of a run, as the Legion daemon writes them onto the run's record through a route of
// its own, PUT /issues/{key}/steps/{id}/commit-set, one row that /api/v1 and /api/v2 serve and
// answer alike: the commit the task's head was at when the run started and when it ended, and for
// a fix, the block id of the CI check it fixes. The reads of the issue's steps serve them, and the
// reads of a project count its fixes. Each test sends its writes at both paths of the row
// (commitSetVersions).

// Three commits of one task's head, in the order the head moved.
const (
	headX = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	headY = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1"
	headZ = "c3d4e5f60718293a4b5c6d7e8f9012345678a1b2"
)

// commitSetVersions are the prefixes of the commits row's two paths.
var commitSetVersions = []string{"/api/v1", "/api/v2"}

// commitSetPath is the commits row's path under version for the step record id of issue.
func commitSetPath(version, issue, id string) string {
	return version + "/issues/" + issue + "/steps/" + id + "/commit-set"
}

// putCommits writes body as the commits of the step record id of issue, at the commits row's path
// under version.
func putCommits(t *testing.T, handler http.Handler, version, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPut, commitSetPath(version, issue, id), body)
}

func putCommitsOK(t *testing.T, handler http.Handler, version, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := putCommits(t, handler, version, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write the commits of step %s of %s at %s: status=%d body=%s, want 200", id, issue, version, response.Code, response.Body.String())
	}
	return decodeBody[model.StepRecord](t, response)
}

// commitsOf is a record's start_commit, end_commit and fix_check, each as ptrText prints it.
func commitsOf(record model.StepRecord) string {
	return strings.Join([]string{ptrText(record.StartCommit), ptrText(record.EndCommit), ptrText(record.FixCheck)}, " ")
}

// v2StepsOf is GET /api/v2/issues/{key}/steps's runs of issue, read whole.
func v2StepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/steps: status=%d body=%s", issue, listed.Code, listed.Body.String())
	}
	return decodeBody[page[model.StepRecord]](t, listed).Items
}

// A run's record takes its commits through their route, each once, at either path: the start at X
// and the end at Y land beside the run's own start and end, a second end at Z changes nothing, and
// the same commits sent again answer the record as it stands. Both reads, GET
// /api/v1/issues/{key}/steps and GET /api/v2/issues/{key}/steps, list X and Y. The fix, the step's
// second run, takes the check it fixes, and the reads list it on that run alone. A record written
// with none of the three serves each as null. The step route takes no commit: a body that names
// one is written without it.
func TestTheCommitsRouteWritesEachFieldOnce(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			first, fix, tester := uuid.NewString(), uuid.NewString(), uuid.NewString()

			putStepOK(t, handler, issue, first, implementerStart(daemon))
			started := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), map[string]any{"start_commit": headX}))
			if ptrText(started.StartCommit) != headX || started.EndCommit != nil || started.StartedAt == nil {
				t.Fatalf("the start commit answers %s, want start_commit %s beside the run's start and no end_commit", asJSON(t, started), headX)
			}
			putStepOK(t, handler, issue, first, implementerEnd(daemon, "failed", stepEnd))
			ended := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), map[string]any{"end_commit": headY}))
			if ptrText(ended.StartCommit) != headX || ptrText(ended.EndCommit) != headY || ended.Result != "failed" {
				t.Fatalf("the end commit answers %s, want %s to %s beside the run's result", asJSON(t, ended), headX, headY)
			}
			for _, again := range []struct {
				name string
				body map[string]any
			}{
				{"a second end", map[string]any{"end_commit": headZ}},
				{"the same commits again", map[string]any{"start_commit": headX, "end_commit": headY}},
			} {
				answer := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), again.body))
				if ptrText(answer.StartCommit) != headX || ptrText(answer.EndCommit) != headY {
					t.Fatalf("%s answers %s, want the first, %s to %s", again.name, asJSON(t, answer), headX, headY)
				}
			}

			putStepOK(t, handler, issue, fix, withFields(implementerStart(daemon), map[string]any{"started_at": stepEnd}))
			fixed := putCommitsOK(t, handler, version, issue, fix, withFields(stepIdentity(daemon), map[string]any{"start_commit": headY, "fix_check": "k-ci"}))
			if ptrText(fixed.FixCheck) != "k-ci" || ptrText(fixed.StartCommit) != headY || fixed.Attempt != 2 {
				t.Fatalf("the fix's commits answer %s, want the step's second run, a fix of k-ci started at %s", asJSON(t, fixed), headY)
			}
			unwritten := putStepOK(t, handler, issue, tester, withFields(implementerStart(daemon), map[string]any{
				"step": 3, "role": "tester", "type": "testing", "start_commit": headZ, "end_commit": headZ, "fix_check": "k-ci",
			}))
			if unwritten.StartCommit != nil || unwritten.EndCommit != nil || unwritten.FixCheck != nil {
				t.Fatalf("the step route answers %s, want no commit and no check: the commits have a route of their own", asJSON(t, unwritten))
			}

			want := map[string]string{
				first:  headX + " " + headY + " null",
				fix:    headY + " null k-ci",
				tester: "null null null",
			}
			for _, read := range []struct {
				name string
				runs []model.StepRecord
			}{{"GET /api/v1/issues/{key}/steps", stepsOf(t, handler, issue)}, {"GET /api/v2/issues/{key}/steps", v2StepsOf(t, handler, issue)}} {
				got := map[string]string{}
				for _, record := range read.runs {
					got[record.ID] = commitsOf(record)
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s lists start_commit, end_commit, fix_check %v, want %v", read.name, got, want)
				}
			}
			raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
			for _, member := range []string{`"start_commit":null`, `"end_commit":null`, `"fix_check":null`} {
				if !strings.Contains(raw, member) {
					t.Fatalf("the read %s does not carry %s for a record that holds none", raw, member)
				}
			}
		})
	}
}

func TestStepCommitsReadsAllChecksFromOneCompletedFix(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A fix takes two failed jobs")
			fix := uuid.NewString()
			putStepOK(t, handler, issue, fix, implementerStart(daemon))
			putCommitsOK(t, handler, version, issue, fix, withFields(stepIdentity(daemon), map[string]any{
				"start_commit": headX, "fix_check": "k-first",
			}))
			putStepOK(t, handler, issue, fix, implementerEnd(daemon, "passed", stepEnd))
			answer := putCommits(t, handler, version, issue, fix, withFields(stepIdentity(daemon), map[string]any{
				"end_commit": headY, "fix_checks": []string{"k-first", "k-second"},
			}))
			const all = `"fix_checks":["k-first","k-second"]`
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), all) {
				t.Fatalf("write the completed fix's checks: %d %s, want 200 and %s", answer.Code, answer.Body.String(), all)
			}
			stored := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
			if !strings.Contains(stored, all) || !strings.Contains(stored, `"fix_check":"k-first"`) {
				t.Fatalf("the stored step lost its checks: %s", stored)
			}
		})
	}
}

// A commit is 40 lowercase hexadecimal digits, and only a run of kind step names a fix_check, by
// the kind the body names and by the kind the record holds: each other value is 400 STEP_INPUT
// naming the field, with nothing written. A fix_check holding U+0000 is refused by the body's
// decoder, 400 NUL_CHARACTER. Both paths answer every refusal the row declares, and no other: an
// undeclared query key, an issue that does not exist, a writer other than the issue's daemon, a
// run of another issue, and commits that name no identity sent to an id no record has, 404
// STEP_NOT_FOUND. The same writes with each value in its form land, which is the control: a block
// id holding a space and a colon is a fix_check, and a retro takes its commits.
func TestACommitsWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	declared := map[string]map[string]bool{}
	for _, route := range (&server{}).routes() {
		for _, version := range commitSetVersions {
			if route.Method == http.MethodPut && route.Pattern == version+"/issues/{key}/steps/{id}/commit-set" {
				declared[version] = map[string]bool{}
				for _, refusal := range route.Refusals {
					declared[version][refusal.Code.Name()] = true
				}
			}
		}
	}
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			if declared[version] == nil {
				t.Fatalf("the table mounts no PUT %s", commitSetPath(version, "{key}", "{id}"))
			}
			issue := createTestIssue(t, handler, "LEG", "A run of steps refused at "+version)
			other := createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A run of another issue", "force": true}, "alice").Key
			retro, elsewhere := uuid.NewString(), uuid.NewString()
			putStepOK(t, handler, issue, retro, withFields(retroIdentity(daemon, 1), map[string]any{"started_at": stepStart}))
			putStepOK(t, handler, other, elsewhere, implementerStart(daemon))

			drawn := map[string]bool{}
			for _, row := range []struct {
				name   string
				target string
				body   map[string]any
				code   apicode.Code
				says   []string
			}{
				{"a start_commit of 39 digits", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"start_commit": headX[:39]}), apicode.StepInput, []string{"start_commit"}},
				{"an end_commit in upper case", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"end_commit": strings.ToUpper(headY)}), apicode.StepInput, []string{"end_commit"}},
				{"a fix_check of a retro", commitSetPath(version, issue, uuid.NewString()),
					withFields(retroIdentity(daemon, 1), map[string]any{"fix_check": "k-ci"}), apicode.StepInput, []string{"fix_check"}},
				{"a fix_check of a merge", commitSetPath(version, issue, uuid.NewString()),
					withFields(retroIdentity(daemon, 1), map[string]any{"kind": "merge", "fix_check": "k-ci"}), apicode.StepInput, []string{"fix_check"}},
				{"a fix_check of a record held as a retro", commitSetPath(version, issue, retro),
					map[string]any{"actor": daemon, "fix_check": "k-ci"}, apicode.StepInput, []string{"fix_check"}},
				{"a fix_check holding U+0000", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"fix_check": "k\x00ci"}), apicode.NULCharacter, []string{"fix_check"}},
				{"an undeclared query key", commitSetPath(version, issue, retro) + "?zz_undeclared=1",
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.QueryKeyUnknown, []string{"zz_undeclared"}},
				{"an issue that does not exist", commitSetPath(version, "LEG-99999", uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"start_commit": headX}), apicode.IssueNotFound, []string{"LEG-99999"}},
				{"a writer other than the issue's daemon", commitSetPath(version, issue, retro),
					map[string]any{"actor": daemonSessionOf("OTHER"), "start_commit": headX}, apicode.StepWriter, []string{"legion-daemon:LEG"}},
				{"a run of another issue", commitSetPath(version, issue, elsewhere),
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.StepOtherIssue, []string{issue}},
				{"commits that name no identity to an id no record has", commitSetPath(version, issue, uuid.NewString()),
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.StepNotFound, nil},
			} {
				t.Run(row.name, func(t *testing.T) {
					response := sessionRequest(t, handler, http.MethodPut, row.target, row.body)
					expectRefusal(t, row.name, response, row.code.Status(), row.code.Name(), row.says...)
				})
				drawn[row.code.Name()] = true
			}
			delete(drawn, apicode.NULCharacter.Name())
			if !maps.Equal(drawn, declared[version]) {
				t.Errorf("the refused writes drew %v, want every refusal the row declares, %v", drawn, declared[version])
			}
			if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != retro || commitsOf(steps[0]) != "null null null" {
				t.Fatalf("the refused writes left %s, want the one retro and no commit or check", asJSON(t, steps))
			}
			if record := stepOf(t, handler, other, elsewhere); commitsOf(record) != "null null null" {
				t.Fatalf("the refused write of a run of %s left it %s, want no commit and no check", other, commitsOf(record))
			}

			landed := putCommitsOK(t, handler, version, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{
				"start_commit": headX, "end_commit": headY, "fix_check": "check 1: the unit job",
			}))
			if commitsOf(landed) != headX+" "+headY+" check 1: the unit job" {
				t.Fatalf("the write in its forms answers %s, want each value as written", asJSON(t, landed))
			}
			retroStarted := putCommitsOK(t, handler, version, issue, retro, map[string]any{"actor": daemon, "start_commit": headX})
			if ptrText(retroStarted.StartCommit) != headX || retroStarted.Kind != "retro" {
				t.Fatalf("a retro's commit answers %s, want the retro started at %s: any run takes its commits", asJSON(t, retroStarted), headX)
			}
		})
	}
}

// Only the daemon of the issue's project writes a run's commits, as only it writes the run's
// record, at either path: a person, an agent's session and the daemon of another project, each
// sending the body the daemon's own write lands with, are refused 403 STEP_WRITER, whether the
// record exists or not, and the record stays without a commit; the daemon's write of the same body
// lands, which is the control.
func TestTheCommitsRouteRefusesAnotherWriter(t *testing.T) {
	t.Parallel()
	commits := map[string]any{"start_commit": headX, "fix_check": "k-ci"}
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			recorded := uuid.NewString()
			putStepOK(t, handler, issue, recorded, implementerStart(daemonSessionOf("LEG")))

			for _, id := range []string{recorded, uuid.NewString()} {
				person := dispatchRequest(t, handler, http.MethodPut, commitSetPath(version, issue, id), withFields(stepIdentity(nil), commits), "alice")
				expectRefusal(t, "a person's commits of "+id, person, http.StatusForbidden, apicode.StepWriter.Name(), "legion-daemon:LEG", issue)
				for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
					refused := putCommits(t, handler, version, issue, id, withFields(stepIdentity(map[string]any{"kind": "session", "id": session}), commits))
					expectRefusal(t, "the commits of "+id+" as "+session, refused, http.StatusForbidden, apicode.StepWriter.Name(), "legion-daemon:LEG", issue)
				}
			}
			if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != recorded || steps[0].StartCommit != nil || steps[0].FixCheck != nil {
				t.Fatalf("the refused writes left %s, want the one run %s, with no commit and no check", asJSON(t, steps), recorded)
			}

			written := putCommitsOK(t, handler, version, issue, recorded, withFields(stepIdentity(daemonSessionOf("LEG")), commits))
			if ptrText(written.StartCommit) != headX || ptrText(written.FixCheck) != "k-ci" {
				t.Fatalf("the daemon's write answers %s, want start_commit %s and fix_check k-ci", asJSON(t, written), headX)
			}
		})
	}
}

// The reads of a project count each finished issue's fixes, its step records that name a
// fix_check, beside its failed steps: an issue whose implementer's step ran twice more as a fix of
// k-ci, after its tester failed once, reads fixes 2 and failed_steps 1. The control is the same
// issue with the second fix written without its check, which reads fixes 1: a count of the step's
// runs, of its later attempts or of the commits alone would read 2 there too. An issue with no fix
// reads fixes 0. The first fix's commits are written at /api/v1 and the second's at /api/v2, and
// GET /api/v2/projects/{key}/plans counts as GET /api/v1/projects/{key}/plans does.
func TestTheProjectReadCountsFixes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		secondChecked bool
		fixes         int
	}{
		{"two runs naming a check", true, 2},
		{"the control: one of them names none", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			issues := createListedIssues(t, handler, "LEG", 2)
			fixed, plain := issues[0], issues[1]
			daemon := daemonSessionOf("LEG")
			recordRuns(t, handler, "LEG", fixed,
				run{"step", "implementer", 2, new(at(0)), new(at(10)), "passed"},
				run{"step", "tester", 3, new(at(10)), new(at(20)), "failed"},
			)
			for index, checked := range []bool{true, row.secondChecked} {
				id := recordRuns(t, handler, "LEG", fixed, run{"step", "implementer", 2, new(at(30 + 10*index)), new(at(35 + 10*index)), "passed"})[0]
				commits := map[string]any{"start_commit": headX, "end_commit": headY}
				if checked {
					commits["fix_check"] = "k-ci"
				}
				putCommitsOK(t, handler, commitSetVersions[index], fixed, id, withFields(stepIdentity(daemon), commits))
			}
			recordRuns(t, handler, "LEG", plain, run{"step", "implementer", 2, new(at(0)), new(at(10)), "passed"})
			for index, key := range []string{fixed, plain} {
				closeIssue(t, handler, key)
				if _, err := database.Pool.Exec(context.Background(), "update issues set closed_at = $2 where key = $1", key, at(1000+index)); err != nil {
					t.Fatalf("close %s: %v", key, err)
				}
			}

			want := map[string][2]int{fixed: {row.fixes, 1}, plain: {0, 0}}
			v1 := map[string][2]int{}
			for _, issue := range readPlans(t, handler, "LEG", "").Issues {
				v1[issue.Issue] = [2]int{issue.Fixes, issue.FailedSteps}
			}
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/projects/LEG/plans: status=%d body=%s", listed.Code, listed.Body.String())
			}
			v2 := map[string][2]int{}
			for _, issue := range decodeBody[page[model.FinishedIssue]](t, listed).Items {
				v2[issue.Issue] = [2]int{issue.Fixes, issue.FailedSteps}
			}
			for _, read := range []struct {
				name   string
				counts map[string][2]int
			}{{"GET /api/v1/projects/LEG/plans", v1}, {"GET /api/v2/projects/LEG/plans", v2}} {
				if !maps.Equal(read.counts, want) {
					t.Errorf("%s counts fixes and failed_steps %v, want %v", read.name, read.counts, want)
				}
			}
			raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans", nil, "alice").Body.String()
			if !strings.Contains(raw, `"fixes":0`) {
				t.Fatalf("the read %s does not carry \"fixes\":0 for the issue with no fix", raw)
			}
		})
	}
}
