package prepush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// local is a local result of the steps given.
func local(steps ...run.StepResult) run.CIResult {
	return run.CIResult{Steps: steps}
}

// localCheck is a local check result of job (GitHub's display, "caller / called") named name: its
// Name is the step's display, the job's id then the step's name, as the executor writes it.
func localCheck(job, name string, index int, status, by string) run.StepResult {
	id := job[strings.LastIndex(job, " / ")+len(" / "):]
	return run.StepResult{Job: job, Name: id + "/" + name, Class: string(run.ClassCheck), Index: index, Status: status, SelectedBy: by}
}

func ciJob(name string, attempt int, steps ...CIStep) CIJob {
	return CIJob{Name: name, Attempt: attempt, Conclusion: "success", Steps: steps}
}

func TestCompareParityAgreesAndDisagrees(t *testing.T) {
	lint := func(conclusion string) CIJob {
		return ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Rule", Conclusion: conclusion})
	}
	for _, tc := range []struct {
		name  string
		local run.CIResult
		pr    []CIJob
		full  []CIJob
		wants []string // each a substring of one finding; none means agreement
	}{
		{"a step both ran and passed", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("success")}, nil, nil},
		{"a step both ran and failed", local(localCheck("lint / lint", "Rule", 0, run.StepFailed, "ci")), []CIJob{lint("failure")}, nil, nil},
		{"a step neither ran", local(localCheck("lint / lint", "Rule", 0, run.StepNotApplicable, "")), []CIJob{lint("skipped")}, nil, nil},
		{"CI ran a step the local run left out", local(localCheck("lint / lint", "Rule", 0, run.StepNotApplicable, "")), []CIJob{lint("success")}, nil, []string{"CI ran it and the local run did not"}},
		{"a skipped CI step is no proof", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("skipped")}, nil, []string{"the local run ran it and CI did not"}},
		{"the verdicts differ", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("failure")}, nil, []string{"passed here and failure on CI"}},
		{"an incomplete local step is unknown", local(localCheck("lint / lint", "Rule", 0, run.StepIncomplete, "ci")), []CIJob{lint("success")}, nil, []string{"UNKNOWN"}},
		{"a lane step the full run ran", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, []CIJob{lint("success")}, nil},
		{"a lane step the full run did not run", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, []CIJob{lint("skipped")}, []string{"the full run did not run it"}},
		{"a lane step with no full run", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, nil, []string{"no full run"}},
		{"a lane step the pull request ran", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("success")}, nil, []string{"CI held it back"}},
		{"a step CI named otherwise", local(localCheck("lint / lint", "Other", 0, run.StepPassed, "ci")), []CIJob{lint("success")}, nil, []string{"names step 2"}},
		{"a later attempt wins", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("failure"), func() CIJob { j := lint("success"); j.Attempt = 2; return j }()}, nil, nil},
		{"nothing compared", local(), []CIJob{lint("success")}, nil, []string{"UNKNOWN: no step"}},
	} {
		got := CompareParity(tc.local, tc.pr, tc.full)
		if len(tc.wants) == 0 && len(got) != 0 {
			t.Errorf("%s: findings %v, want agreement", tc.name, got)
		}
		for _, w := range tc.wants {
			if !strings.Contains(strings.Join(got, "\n"), w) {
				t.Errorf("%s: findings %v hold no %q", tc.name, got, w)
			}
		}
	}
}

// A step CI skipped because a step before it in its job failed is not compared: CI stops a job
// at its first failure, and the local run runs every check.
func TestCompareParityLeavesOutWhatCIStoppedBefore(t *testing.T) {
	local := local(localCheck("lint / lint", "First", 0, run.StepFailed, "ci"), localCheck("lint / lint", "Second", 1, run.StepPassed, "ci"))
	ci := []CIJob{ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "First", Conclusion: "failure"}, CIStep{Number: 3, Name: "Second", Conclusion: "skipped"})}
	if got := CompareParity(local, ci, nil); len(got) != 0 {
		t.Fatalf("findings %v, want none: CI never reached Second", got)
	}
	notCompared := NotCompared(local, ci)
	if len(notCompared) != 1 || !strings.Contains(notCompared[0], "Second") {
		t.Fatalf("not compared %v, want Second", notCompared)
	}
}

// A job with service containers has "Initialize containers" as CI's step 2, so its steps are
// numbered one further: the comparison finds each check at its number all the same.
func TestCompareParityCountsInitializeContainers(t *testing.T) {
	local := local(localCheck("docs / build", "Typecheck the site", 1, run.StepPassed, "ci"))
	ci := []CIJob{ciJob("docs / build", 1,
		CIStep{Number: 1, Name: "Set up job", Conclusion: "success"},
		CIStep{Number: 2, Name: "Initialize containers", Conclusion: "success"},
		CIStep{Number: 3, Name: "Run bun install", Conclusion: "success"},
		CIStep{Number: 4, Name: "Typecheck the site", Conclusion: "success"})}
	if got := CompareParity(local, ci, nil); len(got) != 0 {
		t.Fatalf("a job with services: %v", got)
	}
	if got := NotCompared(local, ci); len(got) != 0 {
		t.Fatalf("NotCompared with services: %v", got)
	}
}

// A full run holds the lane rewrite's checks to CI only when it tested the same tree: a full run
// of another tree is dropped, and each lane-only check is then UNKNOWN, naming the check.
func TestAFullRunOfAnotherTreeIsNotCompared(t *testing.T) {
	r := localCheck("test / test", "Test the notices", 1, run.StepPassed, "lane")
	res := local(r)
	res.Selection.TreeID = "aaaa"
	pr := []CIJob{ciJob("test / test", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 3, Name: "Test the notices", Conclusion: "skipped"})}
	full := []CIJob{ciJob("test / test", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 3, Name: "Test the notices", Conclusion: "success"})}
	if got := CompareParity(res, pr, fullOfTree(res, full, "aaaa")); len(got) != 0 {
		t.Fatalf("a full run of the same tree: %v", got)
	}
	got := CompareParity(res, pr, fullOfTree(res, full, "bbbb"))
	if len(got) != 1 || !strings.HasPrefix(got[0], "UNKNOWN: test / test: test/Test the notices") || !strings.Contains(got[0], "no full run of the same tree") {
		t.Fatalf("a full run of another tree: %v", got)
	}
}

// A merge group's run runs every check, the ones CI holds back on a pull request among them, so a
// local run of the group's own head holds each check that ran here to the group's verdict, and
// names the lane-only checks it compared.
func TestCompareWithMergeGroup(t *testing.T) {
	group := []CIJob{ciJob("test / test", 1,
		CIStep{Number: 1, Name: "Set up job", Conclusion: "success"},
		CIStep{Number: 2, Name: "Test the notices", Conclusion: "success"},
		CIStep{Number: 3, Name: "Test the checker", Conclusion: "failure"},
		CIStep{Number: 4, Name: "Test the docs", Conclusion: "skipped"})}
	agree := local(localCheck("test / test", "Test the notices", 0, run.StepPassed, "lane"), localCheck("test / test", "Test the checker", 1, run.StepFailed, "ci"))
	findings, lane := CompareWithMergeGroup(agree, group)
	if len(findings) != 0 || len(lane) != 1 || !strings.Contains(lane[0], "Test the notices") {
		t.Fatalf("agreeing runs: findings %v, lane %v", findings, lane)
	}
	for name, l := range map[string]run.CIResult{
		"a verdict that differs":          local(localCheck("test / test", "Test the notices", 0, run.StepFailed, "lane")),
		"a check the group did not run":   local(localCheck("test / test", "Test the docs", 2, run.StepPassed, "lane")),
		"a check the local run left open": local(localCheck("test / test", "Test the notices", 0, run.StepIncomplete, "lane")),
	} {
		if got, _ := CompareWithMergeGroup(l, group); len(got) == 0 {
			t.Errorf("%s: no finding", name)
		}
	}
}

// A step a cancelled CI run never judged (the run superseded by a later push) is not compared,
// and is listed as not compared, like a step CI's job stopped before.
func TestCompareParitySkipsWhatACancelledRunNeverJudged(t *testing.T) {
	local := local(localCheck("lint / lint", "First check", 0, run.StepPassed, "ci"), localCheck("lint / lint", "Second check", 1, run.StepPassed, "ci"))
	job := ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "First check", Conclusion: "cancelled"}, CIStep{Number: 3, Name: "Second check", Conclusion: "skipped"})
	job.Conclusion = "cancelled"
	if got := CompareParity(local, []CIJob{job}, nil); len(got) != 1 || !strings.HasPrefix(got[0], "UNKNOWN: no step") {
		t.Fatalf("a cancelled run: %v, want only that nothing was compared", got)
	}
	if got := NotCompared(local, []CIJob{job}); len(got) != 2 {
		t.Fatalf("the steps the cancelled run never judged are %v, want both", got)
	}
}

// The two checks that read GitHub's state as it is now are held to CI only on today's pull
// requests: against a recorded run they are not compared, and are listed as such; and a job the
// merge group does not start (a pull-request-only one) is not compared with the group.
func TestLiveChecksAndPullRequestOnlyJobsAreNotComparedWithRecords(t *testing.T) {
	l := local(localCheck("priority-conflicts", "Check this change against every approved or queued priority pull request", 1, run.StepFailed, "ci"),
		localCheck("pr-title", "Check the title", 2, run.StepPassed, "ci"),
		localCheck("changelog-fragments", "Warn about added changelog fragments", 1, run.StepPassed, "ci"),
		localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci"))
	group := []CIJob{
		ciJob("priority-conflicts", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Run actions/checkout", Conclusion: "success"}, CIStep{Number: 3, Name: "Check this change against every approved or queued priority pull request", Conclusion: "success"}),
		ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Rule", Conclusion: "success"}),
	}
	findings, _ := CompareWithMergeGroup(l, group)
	if len(findings) != 0 {
		t.Fatalf("findings %v, want none: the live checks and the pull-request-only job are not compared", findings)
	}
	if got := CompareParity(l, group, nil); slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, "priority") }) {
		t.Fatalf("a recorded pull request run's comparison holds the live check: %v", got)
	}
	not := NotCompared(l, group)
	if !slices.ContainsFunc(not, func(f string) bool {
		return strings.Contains(f, "priority-conflicts") && strings.Contains(f, "GitHub's state now")
	}) {
		t.Fatalf("the not-compared list %v does not name the live check and why", not)
	}
}

// On today's pull request, the live checks are held to its latest run's verdicts: each live
// check that ran here ran there, with the same verdict; the other checks are not this mode's.
func TestCompareLive(t *testing.T) {
	pr := []CIJob{
		ciJob("priority-conflicts", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Check the queue", Conclusion: "success"}),
		ciJob("pr-title", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Check the title", Conclusion: "failure"}),
	}
	agree := local(localCheck("priority-conflicts", "Check the queue", 0, run.StepPassed, "ci"), localCheck("pr-title", "Check the title", 0, run.StepFailed, "ci"), localCheck("lint / lint", "Rule", 0, run.StepFailed, "ci"))
	if got := CompareLive(agree, pr); len(got) != 0 {
		t.Fatalf("agreeing live checks: %v", got)
	}
	differ := local(localCheck("priority-conflicts", "Check the queue", 0, run.StepFailed, "ci"), localCheck("pr-title", "Check the title", 0, run.StepFailed, "ci"))
	if got := CompareLive(differ, pr); len(got) != 1 || !strings.Contains(got[0], "Check the queue") {
		t.Fatalf("a differing live check: %v", got)
	}
	if got := CompareLive(local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), pr); len(got) != 1 || !strings.HasPrefix(got[0], "UNKNOWN") {
		t.Fatalf("no live check compared: %v", got)
	}
}

// A recorded run read the pull request's labels as they were then: labelsAt replays the issue's
// labeled and unlabeled events up to the run's time.
func TestLabelsAtReplaysTheEventsBeforeTheRun(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/issues/7/events?per_page=100&page=1": `[{"event":"labeled","label":{"name":"lane:test"},"created_at":"2026-11-20T00:00:00Z"},{"event":"labeled","label":{"name":"full-ci"},"created_at":"2026-11-21T00:00:00Z"},{"event":"unlabeled","label":{"name":"lane:test"},"created_at":"2026-11-22T00:00:00Z"},{"event":"labeled","label":{"name":"late"},"created_at":"2026-11-24T00:00:00Z"}]`,
	})
	got, err := labelsAt(context.Background(), gh, "acme/repo", 7, "2026-11-23T00:00:00Z")
	if err != nil || !slices.Equal(got, []string{"full-ci"}) {
		t.Fatalf("labels at the run %v, %v; want [full-ci]", got, err)
	}
}

// A run whose changes job checked nothing out names its merge in another job's log: the merge is
// read from the first job, changes first, whose log holds it.
func TestReadMergeTargetReadsAnyCheckedOutJob(t *testing.T) {
	head, target := strings.Repeat("a", 40), strings.Repeat("b", 40)
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/actions/jobs/1/logs": "Run dorny/paths-filter\nno checkout here\n",
		"repos/acme/repo/actions/jobs/2/logs": "HEAD is now at 1234567 Merge " + head + " into " + target + "\n",
	})
	changes := ciJob("changes", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"})
	changes.ID = 1
	other := ciJob("ci-ok", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Run actions/checkout", Conclusion: "success"})
	other.ID = 2
	skipped := ciJob("lint / lint", 1)
	skipped.ID, skipped.Conclusion = 3, "skipped"
	h, tgt, err := ReadMergeTarget(context.Background(), gh, "acme/repo", []CIJob{skipped, changes, other})
	if err != nil || h != head || tgt != target {
		t.Fatalf("ReadMergeTarget = %s, %s, %v; want the merge ci-ok's log names", h, tgt, err)
	}
	none := ciJob("ci-ok", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"})
	none.ID = 1
	if _, _, err := ReadMergeTarget(context.Background(), gh, "acme/repo", []CIJob{none}); err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN") {
		t.Fatalf("a run whose logs name no merge gives %v", err)
	}
}

// A recorded run that names no pull request (GitHub's runs API leaves pull_requests empty for
// older runs) is given its pull request by number: its base, and its labels at the run's time.
func TestPullAtReadsTheBaseAndTheLabelsThen(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls/7":                             `{"number":7,"base":{"ref":"legion/INFRA-1-tree","sha":"b0"}}`,
		"repos/acme/repo/issues/7/events?per_page=100&page=1": `[{"event":"labeled","label":{"name":"full-ci"},"created_at":"2026-11-21T00:00:00Z"},{"event":"labeled","label":{"name":"late"},"created_at":"2026-11-24T00:00:00Z"}]`,
		"graphql": `{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":40,"filteredCount":0,"nodes":[]}}}}}`,
	})
	pr, err := pullAt(context.Background(), gh, "acme/repo", 7, "2026-11-23T00:00:00Z")
	if err != nil || pr.Number != 7 || pr.Base != "legion/INFRA-1-tree" || pr.BaseSHA != "b0" || !slices.Equal(pr.Labels, []string{"full-ci"}) {
		t.Fatalf("pullAt = %+v, %v", pr, err)
	}
}

// A stacked pull request's base moves to main when its base branch merges (GitHub's automatic
// base change), and a person can move it too: a run before a change saw the branch the change
// left, which the timeline names, so pullAt gives the base the run tested against.
func TestPullAtReadsTheBaseTheRunHad(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls/7":                             `{"number":7,"base":{"ref":"main"}}`,
		"repos/acme/repo/issues/7/events?per_page=100&page=1": `[]`,
		"graphql": `{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":219,"filteredCount":2,"nodes":[` +
			`{"createdAt":"2026-11-16T15:52:52Z","oldBase":"legion/INFRA-1-tree","newBase":"legion/INFRA-2-tree"},` +
			`{"createdAt":"2026-11-18T00:00:00Z","previousRefName":"legion/INFRA-2-tree","currentRefName":"main"}]}}}}}`,
	})
	for _, tc := range []struct{ at, want string }{
		{"2026-11-16T00:00:00Z", "legion/INFRA-1-tree"},
		{"2026-11-17T00:00:00Z", "legion/INFRA-2-tree"},
		{"2026-11-19T00:00:00Z", "main"},
	} {
		pr, err := pullAt(context.Background(), gh, "acme/repo", 7, tc.at)
		if err != nil || pr.Base != tc.want {
			t.Errorf("at %s pullAt = %+v, %v; want base %s", tc.at, pr, err, tc.want)
		}
	}
	// More base changes than one page holds cannot be replayed whole, and are refused. GitHub's
	// totalCount counts every item of the timeline whatever the item types asked; filteredCount
	// counts the base changes.
	many := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls/7":                             `{"number":7,"base":{"ref":"main"}}`,
		"repos/acme/repo/issues/7/events?per_page=100&page=1": `[]`,
		"graphql": `{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":101,"filteredCount":101,"nodes":[]}}}}}`,
	})
	if pr, err := pullAt(context.Background(), many, "acme/repo", 7, "2026-11-16T00:00:00Z"); err == nil {
		t.Errorf("a timeline of 101 base changes listing none gives %+v", pr)
	}
}

// A pull request with more than a page of issue events is read page by page.
func TestLabelsAtReadsEveryPage(t *testing.T) {
	var first []string
	for i := range 100 {
		first = append(first, fmt.Sprintf(`{"event":"commented","created_at":"2026-11-20T00:00:%02dZ"}`, i%60))
	}
	first[0] = `{"event":"labeled","label":{"name":"lane:test"},"created_at":"2026-11-20T00:00:00Z"}`
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/issues/7/events?per_page=100&page=1": "[" + strings.Join(first, ",") + "]",
		"repos/acme/repo/issues/7/events?per_page=100&page=2": `[{"event":"unlabeled","label":{"name":"lane:test"},"created_at":"2026-11-21T00:00:00Z"},{"event":"labeled","label":{"name":"full-ci"},"created_at":"2026-11-21T00:00:01Z"}]`,
	})
	got, err := labelsAt(context.Background(), gh, "acme/repo", 7, "2026-11-23T00:00:00Z")
	if err != nil || !slices.Equal(got, []string{"full-ci"}) {
		t.Fatalf("labels %v, %v; want [full-ci] from the second page", got, err)
	}
}

// A step that differs from CI because the recorded run cannot be replayed is an UNKNOWN finding,
// naming why, not a disagreement of verdicts: it read GitHub's state the records do not hold
// (main's tip through the API, as it is now), or the recorded tree's script fetches the local
// merge from GitHub, which does not hold it. Like every finding, it fails the comparison.
func TestAStepTheRecordsCannotReplayIsUnknown(t *testing.T) {
	dir := t.TempDir()
	for name, log := range map[string]string{
		"live.log":  "::error::could not read version.go on the base, the tip of main: gh api exited 1 (UNKNOWN: no record of gh api repos/o/r/contents/x?ref=main)\n",
		"merge.log": "fatal: remote error: upload-pack: not our ref 0f3e3c38390b6588115be68b1e02f9def2390227\n",
		"real.log":  "lint: a real finding\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ci := CIStep{Number: 3, Name: "Check", Conclusion: "success"}
	for log, want := range map[string]string{
		"live.log":  "UNKNOWN: lint: Check: it read GitHub's state the records do not hold",
		"merge.log": "UNKNOWN: lint: Check: the recorded tree's script fetches the local merge from GitHub",
		"real.log":  "lint: Check: failed here and success on CI",
	} {
		r := run.StepResult{Name: "lint/Check", Status: run.StepFailed, Log: filepath.Join(dir, log)}
		got := verdictFinding("lint: Check", r, ci)
		if len(got) != 1 || !strings.HasPrefix(got[0], want) {
			t.Errorf("%s: %v, want %q", log, got, want)
		}
	}
}

// flakyGH is a gh whose call of a path fails with HTTP 502 the first fails times, then answers
// body; any other path is a 404.
func flakyGH(t *testing.T, fails int, answers map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n[ \"$1\" = api ] || exit 2\ncount=\"" + dir + "/$(printf %s \"$2\" | cksum | cut -d' ' -f1)\"\nn=$(cat \"$count\" 2>/dev/null || echo 0)\necho $((n+1)) > \"$count\"\ncase \"$2\" in\n")
	for path, body := range answers {
		fmt.Fprintf(&script, "'%s') if [ \"$n\" -lt %d ]; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi; cat <<'EOF'\n%s\nEOF\n;;\n", path, fails, body)
	}
	script.WriteString("*) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;\nesac\n")
	gh := filepath.Join(dir, "gh")
	if err := os.WriteFile(gh, []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return gh
}

// GitHub answers a large page of a run's jobs with HTTP 502 at times, and a smaller one at once:
// ReadRunJobs reads 50 a page and retries a 502 with backoff; a 404 is no retry.
func TestReadRunJobsRetriesA502AndReadsFiftyAPage(t *testing.T) {
	old := ghRetryDelay
	ghRetryDelay = time.Millisecond
	t.Cleanup(func() { ghRetryDelay = old })
	gh := flakyGH(t, 2, map[string]string{
		"repos/acme/repo/actions/runs/7":                                    `{"run_attempt":1}`,
		"repos/acme/repo/actions/runs/7/attempts/1/jobs?per_page=50&page=1": `{"total_count":1,"jobs":[{"id":1,"name":"lint","run_attempt":1}]}`,
	})
	jobs, err := ReadRunJobs(context.Background(), gh, "acme/repo", 7)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ReadRunJobs = %v, %v", jobs, err)
	}
	if _, err := ReadRunJobs(context.Background(), gh, "acme/repo", 8); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("a 404 gives %v", err)
	}
	always := flakyGH(t, 100, map[string]string{"repos/acme/repo/actions/runs/9": `{"run_attempt":1}`})
	if _, err := ReadRunJobs(context.Background(), always, "acme/repo", 9); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("a 502 that stays gives %v", err)
	}
}

// A step of another job that reads GitHub's state as it is now (main's tip through the API) is
// held to today's pull requests with the live jobs, and left out of a record's comparison.
func TestALiveStepIsComparedLive(t *testing.T) {
	name := "Check the daemon API contract: the files that hold its number agree, and a change to it declares a number above the base's"
	l := local(localCheck("lint / lint", name, 1, run.StepFailed, "ci"), localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci"))
	pr := []CIJob{ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Rule", Conclusion: "success"}, CIStep{Number: 3, Name: name, Conclusion: "success"})}
	if got := CompareParity(l, pr, nil); len(got) != 0 {
		t.Fatalf("a record's comparison holds the live step: %v", got)
	}
	if got := CompareLive(l, pr); len(got) != 1 || !strings.Contains(got[0], "daemon API contract") {
		t.Fatalf("the live comparison: %v", got)
	}
	if not := NotCompared(l, pr); !slices.ContainsFunc(not, func(f string) bool {
		return strings.Contains(f, "daemon API contract") && strings.Contains(f, "GitHub's state now")
	}) {
		t.Fatalf("the not-compared list %v does not name the live step", not)
	}
}

// A run whose base branch GitHub has since deleted (a stacked pull request's base merges, and its
// branch goes) cannot be merged again: baseHeld names it UNKNOWN, rather than the merge failing
// on a target outside main's history.
func TestBaseHeldNamesADeletedBase(t *testing.T) {
	origin := testgit.Init(t, map[string]string{"a.txt": "a\n"})
	dir := filepath.Join(t.TempDir(), "clone")
	testgit.Git(t, filepath.Dir(dir), "clone", "-q", origin, dir)
	ctx := context.Background()
	if err := baseHeld(ctx, dir, 7, "main"); err != nil {
		t.Fatalf("a base origin holds gives %v", err)
	}
	err := baseHeld(ctx, dir, 7, "legion/INFRA-1-tree")
	if err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN: run 7 tested against legion/INFRA-1-tree") {
		t.Fatalf("a deleted base gives %v", err)
	}
	if err := baseHeld(ctx, filepath.Join(t.TempDir(), "none"), 7, "main"); err == nil || strings.HasPrefix(err.Error(), "UNKNOWN") {
		t.Fatalf("a clone that cannot be read gives %v, want the error itself", err)
	}
}

// The private-name rule's parity rows run where the term list is (the devbox's broker), alone:
// KeepSecretJobs leaves each job holding a step that reads the named secret, a call job whose
// workflow holds one, and the jobs they need, skips every other (one reading another secret
// among them), and names the steps that read it.
func TestKeepSecretJobsLeavesTheSecretStepsAndWhatTheyNeed(t *testing.T) {
	workflow := routerWorkflow + `  lint:
    needs: changes
    uses: ./.github/workflows/lint.yaml
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
  other:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Other check
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: "true"
`
	lint := `on:
  workflow_call:
    secrets:
      PRIVATE_NAME_TERMS:
        required: false
jobs:
  lint:
    runs-on: x
    steps:
      # prepush: check
      - name: Lint
        run: "true"
  private-names:
    runs-on: x
    steps:
      # prepush: check
      - name: Private names
        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: test -n "$PRIVATE_NAME_TERMS"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/lint.yaml": lint})
	kept, err := KeepSecretJobs(&plan, "PRIVATE_NAME_TERMS")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || !kept[stepPlace(".github/workflows/lint.yaml", 17)] {
		t.Fatalf("the steps that read a secret are %v", kept)
	}
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, c *run.Contexts) {
		o.Secret = BrokerSecrets(fakeBroker(t, "a-term"), []string{"AGENT_SECRETS_URL=https://broker.example.invalid"})
		c.Secrets = map[string]string{"PRIVATE_NAME_TERMS": ""}
	})
	if r := result(t, res, "Private names"); r.Status != run.StepPassed {
		t.Fatalf("the private-name step is %+v", r)
	}
	// The steps kept are found among the run's results by what the results carry: a step of a
	// called workflow has a result identity of the call's node, not the definition's.
	if got := onlySteps(res, kept); len(got.Steps) != 1 || !strings.HasSuffix(got.Steps[0].Name, "Private names") {
		t.Fatalf("onlySteps keeps %+v of the run, want the private-name step alone", got.Steps)
	}
	for _, name := range []string{"Lint", "Other check"} {
		if r := result(t, res, name); r.Status != run.StepNotApplicable {
			t.Errorf("%s is %+v, want skipped", name, r)
		}
	}
	// A plan with no step that reads the secret (the pull request's own after #6367 moved the
	// list to a pull_request_target workflow) runs nothing here, and names no step.
	_, bare := fixture(t, map[string]string{".github/workflows/ci.yaml": routerWorkflow})
	if kept, err := KeepSecretJobs(&bare, "PRIVATE_NAME_TERMS"); err != nil || len(kept) != 0 {
		t.Errorf("a plan with no secret step gives %v, %v", kept, err)
	}
	for _, w := range bare.Workflows {
		for _, j := range w.Jobs {
			if j.If != "false" {
				t.Errorf("the job %s of a plan with no secret step is kept", j.ID)
			}
		}
	}
}

// The private-name family's break hands the step the broker's list with one more term, one the
// tree holds: addedTermBroker wraps the real client, and the command sees both.
func TestAddedTermBrokerHandsTheListAndTheTerm(t *testing.T) {
	bin, err := addedTermBroker(t.TempDir(), fakeBroker(t, "first"), "PRIVATE_NAME_TERMS", "legion")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_SECRETS_URL", "https://broker.example.invalid")
	out, err := exec.Command(bin, "PRIVATE_NAME_TERMS", "--", "sh", "-c", `printf '%s' "$PRIVATE_NAME_TERMS"`).CombinedOutput()
	if err != nil || string(out) != "first\nlegion" {
		t.Fatalf("the wrapped broker hands %q, %v", out, err)
	}
	// A request for another secret goes through unchanged.
	out, err = exec.Command(bin, "OTHER", "--", "sh", "-c", `printf '%s' "$OTHER"`).CombinedOutput()
	if err != nil || string(out) != "first" {
		t.Fatalf("another secret is handed as %q, %v", out, err)
	}
}

// The private-name family's other control has no list to hand: refusingBroker refuses every
// request, as a broker without the secret does, so each step that reads it is incomplete.
func TestRefusingBrokerRefuses(t *testing.T) {
	bin, err := refusingBroker(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "PRIVATE_NAME_TERMS", "--", "true").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "UNKNOWN_SECRET") {
		t.Fatalf("the refusing broker gives %q, %v", out, err)
	}
}

// In the secret mode only the steps that read the secret are compared: onlySteps keeps their
// results and drops every other.
func TestOnlyStepsKeepsTheNamedResults(t *testing.T) {
	res := run.CIResult{Verdict: run.StepPassed, Steps: []run.StepResult{{Identity: "a", File: "f", Line: 1}, {Identity: "b", File: "f", Line: 2}, {Identity: "c", File: "g", Line: 1}}}
	got := onlySteps(res, map[string]bool{stepPlace("f", 1): true, stepPlace("g", 1): true})
	if len(got.Steps) != 2 || got.Steps[0].Identity != "a" || got.Steps[1].Identity != "c" || got.Verdict != run.StepPassed {
		t.Fatalf("onlySteps = %+v", got)
	}
	if len(res.Steps) != 3 {
		t.Fatal("onlySteps changed the result it was given")
	}
}

// The refusing broker's control holds when every step that reads the secret has a result and
// none passed: a run that kept no result checked nothing, and fails the control too.
func TestNoneRefusedPassedNeedsAResult(t *testing.T) {
	if err := noneRefusedPassed(nil); err == nil {
		t.Error("no result passes the control")
	}
	if err := noneRefusedPassed([]run.StepResult{{Name: "a", Status: run.StepIncomplete}, {Name: "b", Status: run.StepPassed}}); err == nil || !strings.Contains(err.Error(), "b passed") {
		t.Errorf("a passed step gives %v", err)
	}
	if err := noneRefusedPassed([]run.StepResult{{Name: "a", Status: run.StepIncomplete}}); err != nil {
		t.Errorf("an incomplete step gives %v", err)
	}
}

// The added term is one the tree holds in a few files: a require line of a go.mod, which the
// private-name scan reads (it skips go.sum), so the break fails the step quickly rather than
// matching every file. A tree with no go.mod require line gives none.
func TestTermTheTreeHolds(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"packages/daemon/go.mod": "module x\n\ngo 1.27\n\nrequire (\n\tgithub.com/spf13/cobra v1.10.2\n\tgopkg.in/yaml.v3 v3.0.1\n)\n"})
	term, err := termTheTreeHolds(context.Background(), repo)
	if err != nil || term != "github.com/spf13/cobra v1.10.2" {
		t.Fatalf("termTheTreeHolds = %q, %v", term, err)
	}
	bare := testgit.Init(t, map[string]string{"a.txt": "a\n"})
	if term, err := termTheTreeHolds(context.Background(), bare); err == nil {
		t.Fatalf("a tree with no go.mod gives %q", term)
	}
}

// Only a finding that names a verdict shows the break was read: an UNKNOWN one (a step the break
// slowed past its timeout) does not.
func TestVerdictFindingsLeaveOutUnknown(t *testing.T) {
	got := verdictFindings([]string{"a: UNKNOWN: the local run could not complete it (cancelled)", "b: passed here and failure on CI"})
	if len(got) != 1 || !strings.HasPrefix(got[0], "b:") {
		t.Fatalf("verdictFindings = %q", got)
	}
}

// A pull_request_target workflow's checks are on a run of their own: HeadRuns is the latest
// completed pull_request_target run of the head, by its workflow's path; a head with none has
// none.
func TestTargetRunsOfTheHead(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/actions/runs?head_sha=h1&event=pull_request_target&per_page=100": `{"total_count":3,"workflow_runs":[` +
			`{"id":7,"path":".github/workflows/private-names.yaml","created_at":"2026-12-01T01:00:00Z","status":"completed"},` +
			`{"id":9,"path":".github/workflows/private-names.yaml","created_at":"2026-12-01T02:00:00Z","status":"completed"},` +
			`{"id":11,"path":".github/workflows/private-names.yaml","created_at":"2026-12-01T03:00:00Z","status":"in_progress"}]}`,
		"repos/acme/repo/actions/runs?head_sha=h2&event=pull_request_target&per_page=100": `{"total_count":0,"workflow_runs":[]}`,
	})
	runs, err := HeadRuns(context.Background(), gh, "acme/repo", "h1", "pull_request_target")
	if err != nil || len(runs) != 1 || runs[".github/workflows/private-names.yaml"] != 9 {
		t.Fatalf("TargetRuns = %v, %v; want private-names.yaml's latest completed run, 9", runs, err)
	}
	if runs, err := HeadRuns(context.Background(), gh, "acme/repo", "h2", "pull_request_target"); err != nil || len(runs) != 0 {
		t.Fatalf("a head with no run gives %v, %v", runs, err)
	}
}

// A local run is never a draft's, so a recorded run of a draft pull request (CI skips its work)
// is not compared: draftAt replays the draft state at the run's time from the issue's draft
// events, starting from the state the first event changed, or the state now when there is none.
func TestDraftAtReplaysTheDraftEvents(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls/7":                             `{"number":7,"draft":false,"base":{"ref":"main"}}`,
		"repos/acme/repo/issues/7/events?per_page=100&page=1": `[{"event":"ready_for_review","created_at":"2026-11-20T00:00:00Z"},{"event":"convert_to_draft","created_at":"2026-11-22T00:00:00Z"},{"event":"ready_for_review","created_at":"2026-11-24T00:00:00Z"}]`,
		"graphql": `{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":3,"filteredCount":0,"nodes":[]}}}}}`,
	})
	for _, tc := range []struct {
		at    string
		draft bool
	}{{"2026-11-19T00:00:00Z", true}, {"2026-11-21T00:00:00Z", false}, {"2026-11-23T00:00:00Z", true}, {"2026-11-25T00:00:00Z", false}} {
		draft, err := draftAt(context.Background(), gh, "acme/repo", 7, tc.at)
		if err != nil || draft != tc.draft {
			t.Errorf("at %s draftAt = %v, %v; want %v", tc.at, draft, err, tc.draft)
		}
	}
}

// A read the records do not hold is a finding of the run, but a live job's (pr-title,
// priority-conflicts), which is compared on today's pull requests and never with a record: each
// miss line names the job that made it.
func TestMissFindingsLeaveOutTheLiveJobs(t *testing.T) {
	got := missFindings("pr-title\tapi rate_limit\npriority-conflicts\tapi graphql --input -\nlint\tapi repos/o/r/commits/main\n")
	if len(got) != 1 || got[0] != "UNKNOWN: a step of lint read gh api repos/o/r/commits/main, which the records do not hold" {
		t.Fatalf("missFindings = %q", got)
	}
}

// A router step the records cannot replay (the recorded tree's script fetches the local merge
// from GitHub, which never holds it) leaves the run's whole selection unknown: the run is one
// UNKNOWN naming it, not a finding for every job the failed router did not select.
func TestAnUnreplayableRouterStepIsTheRunsOneUnknown(t *testing.T) {
	dir := t.TempDir()
	merge := filepath.Join(dir, "merge.log")
	if err := os.WriteFile(merge, []byte("fatal: remote error: upload-pack: not our ref 0f3e3c38390b6588115be68b1e02f9def2390227\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run.CIResult{Steps: []run.StepResult{{Job: "changes", Name: "changes/Find the commit", Status: run.StepFailed, Log: merge}, {Job: "lint", Name: "lint/Check", Status: run.StepIncomplete}}}
	if got, ok := routerUnreplayable(res); !ok || !strings.Contains(got, "changes/Find the commit") || !strings.Contains(got, "fetches the local merge") {
		t.Fatalf("routerUnreplayable = %q, %v", got, ok)
	}
	res.Steps[0].Job = "lint"
	if got, ok := routerUnreplayable(res); ok {
		t.Fatalf("a step outside the router gives %q", got)
	}
}

// A live check is known by the script it runs, not by its name alone: a recorded tree names the
// daemon API contract check otherwise, and it still reads main's tip through the API as it is now.
func TestALiveCheckIsKnownByItsScript(t *testing.T) {
	r := run.StepResult{Job: "lint", Name: "lint/Check a change that touches the daemon API contract declares a number above the base's", Command: ".github/scripts/check-daemon-api-contract.sh"}
	if !isLive(r) {
		t.Fatal("the daemon API contract check under an older name is not live")
	}
	if isLive(run.StepResult{Job: "lint", Name: "lint/Check Go formatting", Command: "gofmt -l ."}) {
		t.Fatal("a formatting check is live")
	}
}

// A CI run cancelled before its router decided (a later push superseded it) judged no check: the
// jobs its router would have started never ran, so nothing of the local run is held to it.
func TestACIRunCancelledBeforeItsRouterIsTheRunsOneUnknown(t *testing.T) {
	jobs := []CIJob{ciJob("changes", 1), ciJob("lint", 1)}
	jobs[0].Conclusion, jobs[1].Conclusion = "cancelled", "skipped"
	if got, ok := ciRouterCancelled(jobs); !ok || !strings.Contains(got, "cancelled") {
		t.Fatalf("ciRouterCancelled = %q, %v", got, ok)
	}
	jobs[0].Conclusion = "success"
	if got, ok := ciRouterCancelled(jobs); ok {
		t.Fatalf("a router that succeeded gives %q", got)
	}
}

// A job a later push cancelled before its steps were recorded holds no step to compare: CI never
// judged its checks, so they are left out, as a cancelled step is.
func TestCompareParityLeavesOutAJobCancelledBeforeItsSteps(t *testing.T) {
	jobs := []CIJob{ciJob("envoy-client / envoy-client", 1)}
	jobs[0].Conclusion = "cancelled"
	local := run.CIResult{Steps: []run.StepResult{{Job: "envoy-client / envoy-client", Name: "envoy-client/Typecheck Envoy client", Index: 5, Class: string(run.ClassCheck), Status: run.StepPassed}}}
	for _, f := range CompareParity(local, jobs, nil) {
		if !strings.HasPrefix(f, "UNKNOWN: no step") {
			t.Errorf("a check of a job cancelled before its steps gives %q", f)
		}
	}
	if got := NotCompared(local, jobs); len(got) != 1 || !strings.Contains(got[0], "CI never judged it") {
		t.Errorf("NotCompared = %q", got)
	}
}

// Each root workflow a pull request starts has a run of its own: byRoot parts a local result by
// the root workflow each step's identity begins with, so workflow-files.yaml's steps are held to
// workflow-files.yaml's run and ci.yaml's, with the workflows it calls, to ci.yaml's.
func TestByRootPartsTheStepsByTheirRootWorkflow(t *testing.T) {
	res := run.CIResult{Steps: []run.StepResult{
		{Identity: ".github/workflows/ci.yaml#lint>.github/workflows/ci-job-lint.yaml#lint/#1"},
		{Identity: ".github/workflows/workflow-files.yaml#workflow-files/#1"},
		{Identity: ".github/workflows/ci.yaml#changes/#0"},
	}}
	parts := byRoot(res)
	if len(parts) != 2 || len(parts[".github/workflows/ci.yaml"].Steps) != 2 || len(parts[".github/workflows/workflow-files.yaml"].Steps) != 1 {
		t.Fatalf("byRoot = %+v", parts)
	}
}

// A run that holds no job (a workflow GitHub could not start) is its own kind of error: the
// driver's own run then has nothing to compare with, and another root workflow's such run is a
// record of no job.
func TestReadRunJobsOfARunWithNoJobIsANoJobsError(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/actions/runs/9":                                    `{"run_attempt":1,"head_sha":"h","event":"pull_request"}`,
		"repos/acme/repo/actions/runs/9/attempts/1/jobs?per_page=50&page=1": `{"total_count":0,"jobs":[]}`,
	})
	_, err := ReadRunJobs(context.Background(), gh, "acme/repo", 9)
	var none *NoJobsError
	if !errors.As(err, &none) || none.Run != 9 {
		t.Fatalf("ReadRunJobs of a run with no job = %v", err)
	}
}
