package cievents

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
)

type githubObject = map[string]any

func recordedObject(t *testing.T, file string, path ...string) githubObject {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	for _, name := range path {
		if list, ok := value.([]any); ok {
			index, _ := strconv.Atoi(name)
			value = list[index]
			continue
		}
		value = value.(githubObject)[name]
	}
	return value.(githubObject)
}

type answerReading struct {
	record, listener any
	matches          bool
	err              string
}

func readingOf(t *testing.T, in contracts.RepairInput) answerReading {
	t.Helper()
	msg, err := Decode(envelopeRaw(t, contracts.GithubCIRepairEnvelope(in), 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	got := answerReading{matches: receiptAnswerMatches(in.Kind, in.ObjectID, in.Attempt, in.ObjectName, in.HeadSHA, in.Body)}
	var object githubObject
	if err := json.Unmarshal(in.Body, &object); err != nil {
		t.Fatal(err)
	}
	owner, repo, _ := strings.Cut(in.Repo, "/")
	switch in.Kind {
	case contracts.GithubCheckRun:
		var run incoming
		if run, err = incomingOf(msg); err == nil {
			row, _ := run.onto(runRow{}, false)
			got.record = *row
		}
		got.listener, _ = contracts.GithubCIObservation(in.Kind, object, owner, repo, "")
	case contracts.GithubCheckSuite:
		var suite incomingSuite
		if suite, err = incomingSuiteOf(msg); err == nil {
			row, _ := suite.onto(suiteRow{}, false)
			got.record = *row
		}
		got.listener, _ = contracts.GithubCIObservation(in.Kind, object, owner, repo, "")
	case contracts.GithubWorkflowRun:
		var attempt incomingAttempt
		if attempt, err = incomingAttemptOf(msg); err == nil {
			got.record = *attempt.onto(attemptRow{}, false)
		}
		got.listener, _ = contracts.GithubWorkflowRunObservation(owner, repo, object)
	case contracts.GithubWorkflowJob:
		var job jobMessage
		if job, _, err = jobMessageOf(msg); err == nil {
			got.record, _ = job.onto(jobRow{}, false)
		}
	case contracts.GithubStatusKind:
		var status incomingStatus
		if status, err = incomingStatusOf(msg); err == nil {
			if row := status.onto(statusRow{}, false); row != nil {
				got.record = *row
			}
		}
		got.listener, _ = contracts.DecodeStatusListAnswer(in.Body)
	}
	if err != nil {
		got.err = err.Error()
	}
	return got
}

func memberPaths(value any, prefix string) []string {
	var paths []string
	switch value := value.(type) {
	case githubObject:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			paths = append(paths, prefix+name)
			paths = append(paths, memberPaths(value[name], prefix+name+".")...)
		}
	case []any:
		for _, each := range value {
			paths = append(paths, memberPaths(each, prefix)...)
		}
	}
	return paths
}

func dropMember(value any, path string) {
	if list, ok := value.([]any); ok {
		for _, each := range list {
			dropMember(each, path)
		}
		return
	}
	object, _ := value.(githubObject)
	name, rest, nested := strings.Cut(path, ".")
	if nested {
		dropMember(object[name], rest)
		return
	}
	delete(object, name)
}

func fillEmptyTexts(value any) {
	switch value := value.(type) {
	case githubObject:
		for name, member := range value {
			if member == "" {
				value[name] = "filled"
				continue
			}
			fillEmptyTexts(member)
		}
	case []any:
		for _, each := range value {
			fillEmptyTexts(each)
		}
	}
}

func encoded(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// The published answer holds only the members of GitHub's object that a reader takes, and both readers
// take the same from it as from the whole object: Dispatch's record with its check that the answer is
// the receipt's, and the listener. The objects are GitHub's recorded ones, in each state that a reader
// tells apart, and the commit status is one in the form that GitHub documents. A text recorded as empty
// gets a value, because a reader of it takes the same from an answer without it. A check run's title and
// summary hold 2,000 characters together at most, with a character of three bytes at the cut. No member
// is kept for nothing: without each one, some object of its kind reads differently. One of them is a
// suite's empty list of pull requests, which only the listener reads.
func TestAShortAnswerGivesTheSameRecord(t *testing.T) {
	t.Parallel()
	const titleRunes = 300
	longOutput := func(run githubObject) {
		run["output"] = githubObject{"title": "\x00" + strings.Repeat("t", titleRunes), "text": strings.Repeat("x", 5000),
			"summary": strings.Repeat("s", cievidence.OutputRunes-titleRunes-1) + "世界" + strings.Repeat("s", 500)}
	}
	rows := []struct {
		name, kind string
		object     githubObject
		edit       func(githubObject)
	}{
		{"completed", contracts.GithubCheckRun, recordedObject(t, "check_run-completed", "check_run"), nil},
		{"queued", contracts.GithubCheckRun, recordedObject(t, "check_run-created", "check_run"), nil},
		{"with an output", contracts.GithubCheckRun, recordedObject(t, "check_run-rerequested", "check_run"), nil},
		{"with a long output", contracts.GithubCheckRun, recordedObject(t, "check_run-completed", "check_run"), longOutput},
		{"cancelled, by REST", contracts.GithubCheckRun, recordedObject(t, "suite-cancelled-skipped-136221886086", "all", "check_runs", "0"), nil},
		{"completed", contracts.GithubCheckSuite, recordedObject(t, "check_suite-completed", "check_suite"), nil},
		{"queued, no pull request", contracts.GithubCheckSuite, recordedObject(t, "check_suite-requested", "check_suite"), nil},
		{"failed, by REST", contracts.GithubCheckSuite, recordedObject(t, "suite-failed-rerun-136210303757", "suite"), nil},
		{"completed", contracts.GithubWorkflowRun, recordedObject(t, "workflow_run-completed", "workflow_run"), nil},
		{"queued", contracts.GithubWorkflowRun, recordedObject(t, "workflow_run-requested", "workflow_run"), nil},
		{"second attempt on the default branch", contracts.GithubWorkflowRun, recordedObject(t, "workflow_run-completed", "workflow_run"),
			func(run githubObject) {
				run["run_attempt"], run["repository"].(githubObject)["default_branch"] = 2, run["head_branch"]
			}},
		{"completed", contracts.GithubWorkflowJob, recordedObject(t, "workflow_job-completed", "workflow_job"), nil},
		{"in progress", contracts.GithubWorkflowJob, recordedObject(t, "workflow_job-in_progress", "workflow_job"), nil},
		{"queued", contracts.GithubWorkflowJob, recordedObject(t, "workflow_job-queued", "workflow_job"), nil},
		{"waiting", contracts.GithubWorkflowJob, recordedObject(t, "workflow_job-waiting", "workflow_job"), nil},
		{"failed", contracts.GithubStatusKind, githubObject{"statuses": []any{githubObject{
			"url": "https://api.example.invalid/repos/octo-org/octo-repo/statuses/" + headSHA(770), "avatar_url": "https://example.invalid/avatar",
			"id": 1000001, "node_id": "SCRUBBED_NODE_ID_1", "state": "failure", "description": "Build has failed",
			"target_url": "https://ci.example.invalid/1000/output", "context": "ci/build", "created_at": "2026-12-19T03:41:07Z",
			"updated_at": "2026-12-19T03:41:07Z"}}}, nil},
	}
	kept, needed := map[string][]string{}, map[string][]string{}
	for _, row := range rows {
		fillEmptyTexts(row.object)
		if row.edit != nil {
			row.edit(row.object)
		}
		object := lanerepair.Object{Kind: row.kind, Repo: testRepo, HeadSHA: headSHA(770), Name: "ci/build"}
		if row.kind != contracts.GithubStatusKind {
			object.ID, object.HeadSHA, object.Name = int64(row.object["id"].(float64)), row.object["head_sha"].(string), ""
		}
		whole := encoded(t, row.object)
		inputs, err := (&lanerepair.Publisher{}).Prepare(lanerepair.Read{Object: object, Boundary: 9, BoundaryEpoch: 1, ReadAt: mins(5),
			Answers: []lanerepair.Answer{{Kind: row.kind, ID: object.ID, Status: http.StatusOK, Body: whole}}},
			lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
		if err != nil {
			t.Fatalf("%s %s: %v", row.kind, row.name, err)
		}
		short := inputs[0]
		reading := func(body json.RawMessage) answerReading {
			in := short
			in.Body = body
			return readingOf(t, in)
		}
		want := reading(whole)
		if want.err != "" || row.kind != contracts.GithubStatusKind && !want.matches {
			t.Fatalf("%s %s: the whole object reads %+v", row.kind, row.name, want)
		}
		if got := reading(short.Body); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s: the short answer reads\n%+v\nwant\n%+v", row.kind, row.name, got, want)
		}
		var body githubObject
		if err := json.Unmarshal(short.Body, &body); err != nil {
			t.Fatal(err)
		}
		if output, ok := body["output"].(githubObject); ok {
			title, _ := output["title"].(string)
			summary, _ := output["summary"].(string)
			runes := utf8.RuneCountInString(title) + utf8.RuneCountInString(summary)
			if runes > cievidence.OutputRunes || row.name == "with a long output" && !strings.HasSuffix(summary, "s世") {
				t.Errorf("%s %s: the short answer's title and summary hold %d characters and end with %q", row.kind, row.name, runes,
					summary[max(0, len(summary)-6):])
			}
		}
		for _, path := range memberPaths(body, "") {
			var less any
			if err := json.Unmarshal(short.Body, &less); err != nil {
				t.Fatal(err)
			}
			dropMember(less, path)
			kept[row.kind] = append(kept[row.kind], path)
			if !reflect.DeepEqual(reading(encoded(t, less)), want) {
				needed[row.kind] = append(needed[row.kind], path)
			}
		}
		envelope := func(body json.RawMessage) int {
			in := short
			in.Body = body
			return len(encoded(t, contracts.GithubCIRepairEnvelope(in)))
		}
		dropMember(row.object, "output.text")
		today := encoded(t, row.object)
		t.Logf("%s %s: a body of %d bytes becomes %d, a message of %d becomes %d", row.kind, row.name, len(today), len(short.Body),
			envelope(today), envelope(short.Body))
	}
	for kind, paths := range kept {
		for _, path := range slices.Compact(slices.Sorted(slices.Values(paths))) {
			if !slices.Contains(needed[kind], path) {
				t.Errorf("a %s answer keeps %q, and no reader takes it", kind, path)
			}
		}
	}
	suite := encoded(t, recordedObject(t, "check_suite-requested", "check_suite"))
	var listed githubObject
	if err := json.Unmarshal(suite, &listed); err != nil {
		t.Fatal(err)
	}
	before, _ := contracts.GithubCIObservation(contracts.GithubCheckSuite, listed, "octo-org", "octo-repo", "")
	delete(listed, "pull_requests")
	if after, _ := contracts.GithubCIObservation(contracts.GithubCheckSuite, listed, "octo-org", "octo-repo", ""); after == before || !before.SuiteListsNoPullRequest {
		t.Errorf("control: without its empty list of pull requests the suite reads the same: %+v", after)
	}
}
