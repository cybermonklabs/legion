package cichecks

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	selectName   = "test"
	selectRepo   = "acme/widgets"
	selectPlace  = "3c49b5c0, the head of acme/widgets#11535"
	prWorkflow   = ".github/workflows/pull-request.yaml"
	handWorkflow = ".github/workflows/run-required-jobs.yaml"
	ciWorkflow   = ".github/workflows/ci.yaml"
	codeQLApp    = int64(57789)
	codeQLSlug   = "github-advanced-security"
	ossApp       = int64(5447700)
	ossSlug      = "oss-ci"
)

var selectStart = time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return selectStart.Add(time.Duration(n) * time.Minute) }

func runURL(id int64) string { return fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id) }

func ran(id int64, name string, suite int64, conclusion string, start int) Run {
	return Run{
		ID: id, Name: name, AppID: GitHubActionsAppID, AppSlug: "github-actions", SuiteID: suite,
		Status: "completed", Conclusion: conclusion, StartedAt: minute(start), CompletedAt: minute(start + 1),
		URL: runURL(id),
	}
}

func ranUntil(id int64, name string, suite int64, conclusion string, start, end int) Run {
	run := ran(id, name, suite, conclusion, start)
	run.CompletedAt = minute(end)
	return run
}

func running(id int64, name string, suite int64, start int) Run {
	return Run{
		ID: id, Name: name, AppID: GitHubActionsAppID, AppSlug: "github-actions", SuiteID: suite,
		Status: "in_progress", StartedAt: minute(start), URL: runURL(id),
	}
}

func byApp(app int64, slug string, run Run) Run {
	run.AppID, run.AppSlug = app, slug
	return run
}

func inZone(run Run) Run {
	zone := time.FixedZone("UTC+1", 3600)
	run.StartedAt, run.CompletedAt = run.StartedAt.In(zone), run.CompletedAt.In(zone)
	return run
}

func unended(run Run) Run {
	run.CompletedAt = time.Time{}
	return run
}

func unstarted(run Run) Run {
	run.StartedAt = time.Time{}
	return run
}

func facts(path, event string, workflowRun int64, attempts ...Attempt) Suite {
	return Suite{State: SuiteKnown, Path: path, Event: event, WorkflowRunID: workflowRun, Attempts: attempts}
}

func attempt(number, start int) Attempt { return Attempt{Number: number, StartedAt: minute(start)} }

func openHead(t *testing.T, mapText string, suites map[int64]Suite, runs ...Run) Head {
	t.Helper()
	ciMap, err := Parse([]byte(mapText))
	if err != nil {
		t.Fatalf("Parse(%q): %v", mapText, err)
	}
	return Head{Map: ciMap, Runs: runs, Suites: suites, OpenCurrent: true, RunsWhole: true, Repo: selectRepo, Place: selectPlace}
}

func closedHead(t *testing.T, mapText string, suites map[int64]Suite, runs ...Run) Head {
	t.Helper()
	head := openHead(t, mapText, suites, runs...)
	head.OpenCurrent = false
	return head
}

type answerWant struct {
	ciCase      string
	runs        []int64
	conclusion  string
	mapped      bool
	missing     []int64
	unrecorded  bool
	failedReads []FailedRead
	says        []string
	saysNot     []string
	saysOnce    []string
}

type selectRow struct {
	name string
	ask  string
	head Head
	want answerWant
}

func selectOne(head Head, ask string) Answer {
	names := head.Map.RunNames([]string{ask})
	var kept []Run
	for _, run := range head.Runs {
		if _, held := names[run.Name]; held {
			kept = append(kept, run)
		}
	}
	head.Runs = kept
	return Select(head, []string{ask})[ask]
}

func checkRows(t *testing.T, rows []selectRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := selectOne(row.head, cmp.Or(row.ask, selectName))
			t.Logf("case %q, detail: %s", got.Case, got.Detail)
			ids := make([]int64, len(got.Runs))
			for index, run := range got.Runs {
				ids[index] = run.ID
			}
			if got.Case != row.want.ciCase || !slices.Equal(ids, row.want.runs) || got.Conclusion != row.want.conclusion ||
				got.Mapped != row.want.mapped || !slices.Equal(got.Missing, row.want.missing) || got.AttemptsUnrecorded != row.want.unrecorded || !slices.Equal(got.FailedReads, row.want.failedReads) {
				t.Errorf("Select answers case %q, runs %v, conclusion %q, mapped %t, missing %v, attempts unrecorded %t, failed reads %+v; want case %q, runs %v, conclusion %q, mapped %t, missing %v, attempts unrecorded %t, failed reads %+v\ndetail: %s",
					got.Case, ids, got.Conclusion, got.Mapped, got.Missing, got.AttemptsUnrecorded, got.FailedReads,
					row.want.ciCase, row.want.runs, row.want.conclusion, row.want.mapped, row.want.missing, row.want.unrecorded, row.want.failedReads, got.Detail)
			}
			for _, part := range row.want.says {
				if !strings.Contains(got.Detail, part) {
					t.Errorf("the detail does not name %q: %s", part, got.Detail)
				}
			}
			for _, part := range row.want.saysNot {
				if strings.Contains(got.Detail, part) {
					t.Errorf("the detail names %q: %s", part, got.Detail)
				}
			}
			for _, part := range row.want.saysOnce {
				if count := strings.Count(got.Detail, part); count != 1 {
					t.Errorf("the detail names %q %d times, want once: %s", part, count, got.Detail)
				}
			}
			if strings.Contains(got.Detail, "  ") || strings.HasSuffix(got.Detail, " ") {
				t.Errorf("the detail holds two spaces together or ends in one: %q", got.Detail)
			}
		})
	}
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func TestASameNamedRunOfAnotherAppProvesNoCICheck(t *testing.T) {
	t.Parallel()
	pr := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0))}
	checkRows(t, []selectRow{
		{
			name: "only another App's run of the name reads absent, naming that App",
			head: openHead(t, "", nil, byApp(codeQLApp, codeQLSlug, ran(20, selectName, 900, "success", 0))),
			want: answerWant{ciCase: CaseAbsent, says: []string{"App 15368", "App 57789 (github-advanced-security)"}},
		},
		{
			name: "another App with no slug is named by its id alone, once for its two runs",
			head: openHead(t, "", nil, byApp(codeQLApp, "", ran(20, selectName, 900, "success", 0)), byApp(codeQLApp, "", ran(21, selectName, 901, "success", 1))),
			want: answerWant{ciCase: CaseAbsent, says: []string{"App 15368"}, saysOnce: []string{"App 57789"}, saysNot: []string{"()"}},
		},
		{
			name: "a newer pass of another App leaves GitHub Actions' fail to decide",
			head: openHead(t, "", pr, ran(10, selectName, 100, "failure", 0), byApp(codeQLApp, codeQLSlug, ran(20, selectName, 900, "success", 2))),
			want: answerWant{runs: []int64{10}, conclusion: "failure"},
		},
		{
			name: "a mapped name whose only run is another App's reads absent, naming that App",
			head: openHead(t, "checks:\n  test:\n    - go / unit\n", nil, byApp(codeQLApp, codeQLSlug, ran(20, "go / unit", 900, "success", 0))),
			want: answerWant{ciCase: CaseAbsent, mapped: true, says: []string{"go / unit", "App 57789 (github-advanced-security)"}},
		},
		{
			name: "a run GitHub does not count beside another App's run reads absent, naming both",
			head: openHead(t, "", map[int64]Suite{300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0))},
				ran(30, selectName, 300, "success", 0), byApp(codeQLApp, codeQLSlug, ran(20, selectName, 900, "success", 1))),
			want: answerWant{ciCase: CaseAbsent, says: []string{id(30), "workflow_dispatch", "App 57789 (github-advanced-security)"}},
		},
	})
}

func TestTheMapsAppIsTheCIAppOfItsRepository(t *testing.T) {
	t.Parallel()
	codeQLMap := "apps:\n  CodeQL: 57789\n"
	actions := map[int64]Suite{100: facts(".github/workflows/codeql.yml", "pull_request", 1001, attempt(1, 0))}
	checkRows(t, []selectRow{
		{
			name: "the App apps names for CodeQL proves it, with no suite facts at an open head",
			ask:  "CodeQL",
			head: openHead(t, codeQLMap, actions, byApp(codeQLApp, codeQLSlug, ran(30, "CodeQL", 900, "success", 0)), ran(40, "CodeQL", 100, "failure", 1)),
			want: answerWant{runs: []int64{30}, conclusion: "success"},
		},
		{
			name: "GitHub Actions' run of a name apps gives another App proves nothing",
			ask:  "CodeQL",
			head: openHead(t, codeQLMap, actions, ran(40, "CodeQL", 100, "success", 1)),
			want: answerWant{ciCase: CaseAbsent, says: []string{"App 57789", "App 15368"}},
		},
		{
			name: "app_id is the CI App of each other name",
			head: openHead(t, "app_id: 999\n", actions, byApp(999, "acme-ci", ran(50, selectName, 901, "success", 0)), ran(60, selectName, 100, "failure", 1)),
			want: answerWant{runs: []int64{50}, conclusion: "success"},
		},
	})
}

func TestRunsThatAreNotWholeDecideNothing(t *testing.T) {
	t.Parallel()
	head := openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0))}, ran(10, selectName, 100, "success", 0))
	head.RunsWhole = false
	checkRows(t, []selectRow{{
		name: "a pass in a record whose runs are not whole reads unread",
		head: head,
		want: answerWant{ciCase: CaseReadFailed},
	}})
}

func touching(head Head, reason string, names ...string) Head {
	return touchingAs(head, reason, false, names...)
}

func touchingAs(head Head, reason string, failedRead bool, names ...string) Head {
	head.Unread = func(name string, _ int64) (string, []FailedRead, bool) {
		if !slices.Contains(names, name) {
			return "", nil, false
		}
		var reads []FailedRead
		if failedRead {
			reads = []FailedRead{{Kind: "check_suite", ObjectID: 100, Reason: reason}}
		}
		return reason, reads, true
	}
	return head
}

func TestANameAGapTouchesReadsUnreadAndNoOtherName(t *testing.T) {
	t.Parallel()
	suites := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0))}
	short := "check suite 100 holds fewer runs than it counts"
	gone := "GitHub answered 404 or 410 to a read of check suite 100 or of one of its runs"
	mapText := "checks:\n  test:\n    - go / unit\n    - go / race\n"
	checkRows(t, []selectRow{
		{
			name: "a pass of a name a gap touches reads unread, naming the gap",
			head: touching(openHead(t, "", suites, ran(10, selectName, 100, "success", 0)), short, selectName),
			want: answerWant{ciCase: CaseReadFailed, says: []string{selectName, short}},
		},
		{
			name: "a pass of a name no gap touches decides beside a gap of another name",
			head: touching(openHead(t, "", suites, ran(10, selectName, 100, "success", 0)), short, "lint"),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "an asked name a gap touches is not read through the map",
			head: touching(openHead(t, mapText, suites, ran(11, "go / unit", 100, "success", 0), ran(12, "go / race", 100, "success", 0)), short, selectName),
			want: answerWant{ciCase: CaseReadFailed, says: []string{short}},
		},
		{
			name: "a mapped name a gap touches holds the name unread",
			head: touching(openHead(t, mapText, suites, ran(11, "go / unit", 100, "success", 0), ran(12, "go / race", 100, "success", 0)), short, "go / race"),
			want: answerWant{ciCase: CaseReadFailed, mapped: true, says: []string{"go / race (unread)", short}},
		},
		{
			name: "a mapped fail decides beside a mapped name a gap touches",
			head: touching(openHead(t, mapText, suites, ran(11, "go / unit", 100, "failure", 0), ran(12, "go / race", 100, "success", 0)), short, "go / race"),
			want: answerWant{runs: []int64{11}, conclusion: "failure", mapped: true},
		},
		{
			name: "a pass of a name a failed read touches reads unread, carrying that read",
			head: touchingAs(openHead(t, "", suites, ran(10, selectName, 100, "success", 0)), gone, true, selectName),
			want: answerWant{ciCase: CaseReadFailed, failedReads: []FailedRead{{Kind: "check_suite", ObjectID: 100, Reason: gone}}, says: []string{selectName, gone}},
		},
		{
			name: "a mapped name a failed read touches holds the name unread, carrying that read",
			head: touchingAs(openHead(t, mapText, suites, ran(11, "go / unit", 100, "success", 0), ran(12, "go / race", 100, "success", 0)), gone, true, "go / race"),
			want: answerWant{ciCase: CaseReadFailed, mapped: true, failedReads: []FailedRead{{Kind: "check_suite", ObjectID: 100, Reason: gone}}, says: []string{"go / race (unread)", gone}},
		},
		{
			name: "a mapped fail decides beside a mapped name a failed read touches",
			head: touchingAs(openHead(t, mapText, suites, ran(11, "go / unit", 100, "failure", 0), ran(12, "go / race", 100, "success", 0)), gone, true, "go / race"),
			want: answerWant{runs: []int64{11}, conclusion: "failure", mapped: true},
		},
	})
}

func TestRunsOfTwoWorkflowsOfOneNameReadAsAmbiguous(t *testing.T) {
	t.Parallel()
	suites := map[int64]Suite{
		100: facts(prWorkflow, "pull_request", 1001, attempt(1, 0)),
		200: facts(ciWorkflow, "push", 2002, attempt(1, 0)),
	}
	ambiguous := answerWant{
		ciCase: CaseAmbiguous,
		says:   []string{id(10), id(20), prWorkflow, ciWorkflow, "1001", "2002", runURL(10), runURL(20), Path},
	}
	checkRows(t, []selectRow{
		{
			name: "two counted suites of two files that both passed",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "success", 1)),
			want: ambiguous,
		},
		{
			name: "two counted suites of two files where one failed",
			head: openHead(t, "", suites, ran(10, selectName, 100, "failure", 0), ran(20, selectName, 200, "success", 1)),
			want: ambiguous,
		},
	})
}

const (
	linuxName      = "unit-tests-2 / test"
	linuxPRRun     = int64(149587544943)
	linuxPRSuite   = int64(131569176232)
	linuxHandRun   = int64(149586833002)
	linuxHandSuite = int64(131569297724)
	linuxEntry     = "workflows:\n  unit-tests-2 / test: .github/workflows/run-required-jobs.yaml\n"

	shareName         = "dispatch-ui / dispatch-ui-share"
	shareHandRun      = int64(150523306409)
	shareHandSuite    = int64(132299898195)
	shareSkippedRun   = int64(150523338205)
	shareSkippedSuite = int64(132299850675)
)

func timeOf(text string) time.Time {
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		panic(err)
	}
	return parsed
}

func captured(id int64, name string, suite int64, conclusion, started, completed, url string) Run {
	return Run{
		ID: id, Name: name, AppID: GitHubActionsAppID, AppSlug: "github-actions", SuiteID: suite,
		Status: "completed", Conclusion: conclusion, StartedAt: timeOf(started), CompletedAt: timeOf(completed), URL: url,
	}
}

func capturedSuite(path, event string, workflowRun int64, starts ...string) Suite {
	attempts := make([]Attempt, len(starts))
	for index, start := range starts {
		attempts[index] = Attempt{Number: index + 1, StartedAt: timeOf(start)}
	}
	return Suite{State: SuiteKnown, Path: path, Event: event, WorkflowRunID: workflowRun, Attempts: attempts}
}

func linuxSuites() map[int64]Suite {
	return map[int64]Suite{
		linuxPRSuite:   capturedSuite(prWorkflow, "pull_request", 48668131083, "2026-12-10T23:00:36Z"),
		linuxHandSuite: capturedSuite(handWorkflow, "workflow_dispatch", 48668178799, "2026-12-10T23:00:51Z"),
	}
}

func linuxPRCheckRun() Run {
	return captured(linuxPRRun, linuxName, linuxPRSuite, "success", "2026-12-10T23:02:10Z", "2026-12-10T23:08:48Z",
		"https://github.com/acme/infra/actions/runs/48668131083/job/149587544943")
}

func linuxHandCheckRun() Run {
	return captured(linuxHandRun, linuxName, linuxHandSuite, "success", "2026-12-10T23:00:57Z", "2026-12-10T23:40:09Z",
		"https://github.com/acme/infra/actions/runs/48668178799/job/149586833002")
}

func linuxRuns() []Run { return []Run{linuxPRCheckRun(), linuxHandCheckRun()} }

func shareSuites() map[int64]Suite {
	return map[int64]Suite{
		shareHandSuite:    capturedSuite(ciWorkflow, "workflow_dispatch", 48937854096, "2026-12-12T05:44:50Z"),
		shareSkippedSuite: capturedSuite(ciWorkflow, "pull_request", 48937836910, "2026-12-12T05:44:37Z"),
	}
}

func shareRuns() []Run {
	return []Run{
		captured(shareHandRun, shareName, shareHandSuite, "success", "2026-12-12T06:35:25Z", "2026-12-12T06:41:18Z",
			"https://github.com/cybermonklabs/legion/actions/runs/48937854096/job/150523306409"),
		captured(shareSkippedRun, shareName, shareSkippedSuite, "skipped", "2026-12-12T06:12:19Z", "2026-12-12T06:12:19Z",
			"https://github.com/cybermonklabs/legion/actions/runs/48937836910/job/150523338205"),
	}
}

func TestARunGitHubDoesNotCountNeverDecidesWithoutAnEntry(t *testing.T) {
	t.Parallel()
	counted := map[int64]Suite{
		100: facts(prWorkflow, "pull_request", 1001, attempt(1, 0)),
		300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
	}
	rows := []selectRow{
		{
			name: "LINUX-3358 with no entry passes from the pull request's run",
			ask:  linuxName,
			head: openHead(t, "", linuxSuites(), linuxRuns()...),
			want: answerWant{runs: []int64{linuxPRRun}, conclusion: "success"},
		},
		{
			name: "INFRA-6274 with no entry has no result from the counted skipped run",
			ask:  shareName,
			head: openHead(t, "", shareSuites(), shareRuns()...),
			want: answerWant{runs: []int64{shareSkippedRun}, conclusion: "skipped"},
		},
		{
			name: "a run of a workflow_dispatch suite alone reads absent, naming its event",
			head: openHead(t, "", counted, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseAbsent, says: []string{id(30), "workflow_dispatch", Path}},
		},
		{
			name: "a dispatched fail beside a counted pass",
			head: openHead(t, "", counted, ran(10, selectName, 100, "success", 0), ran(30, selectName, 300, "failure", 1)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "at an open head, a suite whose event the record lacks holds the name unread",
			head: openHead(t, "", counted, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "success", 1)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{200}, says: []string{id(200)}},
		},
		{
			name: "INFRA-6274 with its deliveries withheld reads unread",
			ask:  shareName,
			head: openHead(t, "", nil, shareRuns()...),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{shareSkippedSuite, shareHandSuite}},
		},
		{
			name: "a suite the listing did not give holds the name unread and asks no second read",
			head: openHead(t, "", map[int64]Suite{100: counted[100], 200: {State: SuiteListed}}, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "success", 1)),
			want: answerWant{ciCase: CaseReadFailed, says: []string{id(200)}},
		},
		{
			name: "at an open head, the one run of a suite whose delivery is late reads unread",
			head: openHead(t, "", nil, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{300}, says: []string{id(300)}},
		},
		{
			name: "at an open head, a run that names no check suite reads unread and asks a whole read",
			head: openHead(t, "", nil, ran(30, selectName, 0, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{0}, says: []string{id(30)}},
		},
		{
			name: "at a closed head, the one suite whose event is not known counts",
			head: closedHead(t, "", nil, ran(30, selectName, 300, "success", 0)),
			want: answerWant{runs: []int64{30}, conclusion: "success"},
		},
		{
			name: "at a closed head, runs in two suites need their facts",
			ask:  shareName,
			head: closedHead(t, "", nil, shareRuns()...),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{shareSkippedSuite, shareHandSuite}},
		},
		{
			name: "at a closed head, the facts of the two suites decide",
			ask:  shareName,
			head: closedHead(t, "", shareSuites(), shareRuns()...),
			want: answerWant{runs: []int64{shareSkippedRun}, conclusion: "skipped"},
		},
	}
	noFile := func(event string, workflowRun int64) Suite { return facts("", event, workflowRun, attempt(1, 0)) }
	rows = append(rows,
		selectRow{
			name: "at a closed head, one run not completed of a suite the record lacks needs no facts",
			head: closedHead(t, "", nil, running(30, selectName, 300, 0)),
			want: answerWant{runs: []int64{30}},
		},
		selectRow{
			name: "at a closed head, two runs not completed of a suite the record lacks need its facts",
			head: closedHead(t, "", nil, running(30, selectName, 300, 0), running(31, selectName, 300, 1)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{300}, says: []string{id(300)}},
		},
		selectRow{
			name: "a run of a suite whose facts hold no workflow file, of an event GitHub does not count, reads absent",
			head: openHead(t, "", map[int64]Suite{300: noFile("workflow_dispatch", 3003)}, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseAbsent, says: []string{"check run 30 of a workflow not known, event workflow_dispatch"}},
		},
		selectRow{
			name: "runs of two suites whose facts hold no workflow file are of two files",
			head: openHead(t, "", map[int64]Suite{100: noFile("pull_request", 1001), 200: noFile("pull_request", 2002)},
				ran(10, selectName, 100, "success", 1), ran(20, selectName, 200, "failure", 2)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{"of 2 workflow files", "check run 10 of a workflow not known (success", "check run 20 of a workflow not known (failure"}},
		},
		selectRow{
			name: "a run not completed of a suite whose facts hold no workflow file is named so",
			head: openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)), 200: noFile("pull_request", 2002)},
				ran(10, selectName, 100, "success", 1), running(20, selectName, 200, 2)),
			want: answerWant{ciCase: CaseNotCompleted, says: []string{"check run 20 of a workflow not known, in_progress since"}},
		},
	)
	for index, event := range []string{"push", "pull_request", "pull_request_review", "pull_request_target", "deployment", "deployment_status"} {
		suite, run := int64(400+index), int64(40+index)
		rows = append(rows, selectRow{
			name: "a run of a " + event + " suite alone decides",
			head: openHead(t, "", map[int64]Suite{suite: facts(ciWorkflow, event, 4000+suite, attempt(1, 0))}, ran(run, selectName, suite, "success", 0)),
			want: answerWant{runs: []int64{run}, conclusion: "success"},
		})
	}
	checkRows(t, rows)
}

func TestAWorkflowsEntrySelectsItsRunsWhateverTheirEvent(t *testing.T) {
	t.Parallel()
	checkRows(t, []selectRow{
		{
			name: "LINUX-3358 with the entry passes from the dispatched run",
			ask:  linuxName,
			head: openHead(t, linuxEntry, linuxSuites(), linuxRuns()...),
			want: answerWant{runs: []int64{linuxHandRun}, conclusion: "success"},
		},
		{
			name: "INFRA-6274 with an entry naming ci.yaml passes from the dispatched run",
			ask:  shareName,
			head: openHead(t, "workflows:\n  dispatch-ui / dispatch-ui-share: .github/workflows/ci.yaml\n", shareSuites(), shareRuns()...),
			want: answerWant{runs: []int64{shareHandRun}, conclusion: "success"},
		},
		{
			name: "a run not completed of a workflow the entry excludes holds nothing",
			head: openHead(t, "workflows:\n  test: .github/workflows/run-required-jobs.yaml\n", map[int64]Suite{
				100: facts(prWorkflow, "pull_request", 1001, attempt(1, 0)),
				300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
			}, running(10, selectName, 100, 0), ran(30, selectName, 300, "success", 1)),
			want: answerWant{runs: []int64{30}, conclusion: "success"},
		},
	})
}

func TestTheMapsWorkflowProvesTheCheckAtEveryHead(t *testing.T) {
	t.Parallel()
	prRun := linuxPRCheckRun()
	checkRows(t, []selectRow{
		{
			name: "a head whose one run is of another file reads absent, naming that run",
			ask:  linuxName,
			head: openHead(t, linuxEntry, linuxSuites(), prRun),
			want: answerWant{ciCase: CaseAbsent, says: []string{id(linuxPRRun), prWorkflow, handWorkflow}},
		},
		{
			name: "a head whose one run is of the named file passes from it",
			ask:  linuxName,
			head: openHead(t, linuxEntry, linuxSuites(), linuxHandCheckRun()),
			want: answerWant{runs: []int64{linuxHandRun}, conclusion: "success"},
		},
		{
			name: "at a closed head, the one run of another file reads absent",
			ask:  linuxName,
			head: closedHead(t, linuxEntry, linuxSuites(), prRun),
			want: answerWant{ciCase: CaseAbsent, says: []string{id(linuxPRRun), prWorkflow}},
		},
		{
			name: "at a closed head, the entry needs the suite's facts",
			ask:  linuxName,
			head: closedHead(t, linuxEntry, nil, prRun),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{linuxPRSuite}},
		},
	})
}

func TestAnUnknownWorkflowNeverProvesASelectedCheck(t *testing.T) {
	t.Parallel()
	entry := "workflows:\n  test: .github/workflows/run-required-jobs.yaml\n"
	ossEntry := "apps:\n  test: 5447700\n" + entry
	checkRows(t, []selectRow{
		{
			name: "a run whose suite the listing did not give reads unread and asks no second read",
			head: openHead(t, entry, map[int64]Suite{300: {State: SuiteListed}}, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, says: []string{id(300), "not known"}},
		},
		{
			name: "the named workflow's pass beside a run whose suite the listing did not give",
			head: openHead(t, entry, map[int64]Suite{
				300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
				400: {State: SuiteListed},
			}, ran(30, selectName, 300, "success", 0), ran(40, selectName, 400, "failure", 1)),
			want: answerWant{ciCase: CaseReadFailed, says: []string{id(400), "not known"}},
		},
		{
			name: "a run whose suite the record lacks reads unread and asks a read",
			head: openHead(t, entry, nil, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{300}, says: []string{id(300), "not known"}},
		},
		{
			name: "a run whose suite's facts hold no workflow file reads unread",
			head: openHead(t, entry, map[int64]Suite{300: facts("", "pull_request", 3003, attempt(1, 0))}, ran(30, selectName, 300, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, says: []string{id(30), "not known"}},
		},
		{
			name: "a run of another App, which has no workflow, reads unread",
			head: openHead(t, ossEntry, nil, byApp(ossApp, ossSlug, ran(30, selectName, 900, "success", 0))),
			want: answerWant{ciCase: CaseReadFailed, says: []string{id(30), "not known"}},
		},
		{
			name: "the detail of suites the record lacks names the runs of each",
			head: openHead(t, "", nil, ran(30, selectName, 300, "success", 0), ran(31, selectName, 300, "failure", 1), ran(40, selectName, 400, "success", 2)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{300, 400}, says: []string{"check suite 300 (check runs 30 and 31)", "check suite 400 (check run 40)"}},
		},
		{
			name: "a run with no check suite is named in the detail",
			head: openHead(t, "", nil, ran(50, selectName, 0, "success", 0)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{0}, says: []string{"the check suite of check run 50, which is not known"}},
		},
		{
			name: "a skipped run of another App holds nothing",
			head: openHead(t, ossEntry, nil, byApp(ossApp, ossSlug, ran(30, selectName, 900, "skipped", 0))),
			want: answerWant{ciCase: CaseAbsent, says: []string{id(30)}},
		},
	})
}

func TestTheNewestSuiteAndTheLatestRunOfOneWorkflowDecideWhereTheyAgree(t *testing.T) {
	t.Parallel()
	suites := map[int64]Suite{
		100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
		200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 0)),
		300: facts(ciWorkflow, "push", 3003, attempt(1, 0)),
	}
	checkRows(t, []selectRow{
		{
			name: "two pull_request suites: the later suite's pass",
			head: openHead(t, "", suites, ran(10, selectName, 100, "failure", 0), ran(20, selectName, 200, "success", 1)),
			want: answerWant{runs: []int64{20}, conclusion: "success"},
		},
		{
			name: "two pull_request suites: the later suite's fail",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "failure", 1)),
			want: answerWant{runs: []int64{20}, conclusion: "failure"},
		},
		{
			name: "a pull_request suite and a push suite",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), ran(30, selectName, 300, "failure", 1)),
			want: answerWant{runs: []int64{30}, conclusion: "failure"},
		},
		{
			name: "where the newer suite's run is skipped, the older suite's run decides",
			head: openHead(t, "", suites, ran(10, selectName, 100, "failure", 0), ran(20, selectName, 200, "skipped", 1)),
			want: answerWant{runs: []int64{10}, conclusion: "failure"},
		},
		{
			name: "an older suite whose re-run holds the run of the higher id gives the newer suite's outcome too",
			head: openHead(t, "", suites, ran(40, selectName, 100, "success", 0), ran(20, selectName, 200, "success", 1)),
			want: answerWant{runs: []int64{40}, conclusion: "success"},
		},
		{
			name: "a newer suite whose one run was skipped is neither reading",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
				300: facts(ciWorkflow, "pull_request", 3003, attempt(1, 10)),
			}, ran(10, selectName, 100, "failure", 0), ran(20, selectName, 200, "success", 6), ran(30, selectName, 300, "skipped", 11)),
			want: answerWant{runs: []int64{20}, conclusion: "success"},
		},
		{
			name: "a newest suite that holds the latest run and is ambiguous itself gives its own detail",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
			}, ran(10, selectName, 100, "success", 1), ran(20, selectName, 200, "failure", 6), ran(21, selectName, 200, "success", 7)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{"distinct names"}, saysNot: []string{"two outcomes", "do not give one outcome", "newest suite"}},
		},
		{
			name: "a newer workflow_dispatch suite of the file is no newest suite",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				300: facts(ciWorkflow, "workflow_dispatch", 3003, attempt(1, 5)),
			}, ran(10, selectName, 100, "failure", 0), ran(30, selectName, 300, "success", 6)),
			want: answerWant{runs: []int64{10}, conclusion: "failure"},
		},
	})
}

func TestTwoSuitesOfOneWorkflowWhoseReadingsDisagreeAreAmbiguous(t *testing.T) {
	t.Parallel()
	suites := map[int64]Suite{
		100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10)),
		200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
	}
	recovery := "Re-run the job in the newest workflow run, or push a new head."
	noOne := "do not give one outcome"
	checkRows(t, []selectRow{
		{
			name: "an older suite whose re-run holds the run of the higher id and another outcome",
			head: openHead(t, "", suites, ran(10, selectName, 100, "failure", 1), ran(20, selectName, 200, "failure", 6), ran(40, selectName, 100, "success", 11)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{
				"The newest suite is workflow run 2002 (check suite 200), which gives check run 20 (failure",
				"The suite of the latest run is workflow run 1001 (check suite 100), which gives check run 40 (success",
				ciWorkflow, recovery,
			}},
		},
		{
			name: "an older suite whose copy of its fail, from a partial re-run of another job, is the latest run",
			head: openHead(t, "", suites, ranUntil(10, selectName, 100, "failure", 1, 5), ran(20, selectName, 200, "success", 6), ranUntil(30, selectName, 100, "failure", 1, 5)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{
				"The newest suite is workflow run 2002 (check suite 200), which gives check run 20 (success",
				"The suite of the latest run is workflow run 1001 (check suite 100), which gives check run 10 (failure",
				recovery,
			}},
		},
		{
			name: "a newest suite that is ambiguous itself beside the latest run's pass",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
			}, ran(20, selectName, 200, "failure", 6), ran(21, selectName, 200, "success", 7), ran(30, selectName, 100, "success", 8)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{"workflow run 2002 (check suite 200), which reads ambiguous", "check run 30 (success", noOne}, saysNot: []string{"two outcomes", recovery}},
		},
		{
			name: "a newest suite whose runs no recorded attempt places, beside the latest run's pass",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(2, 10)),
			}, ran(20, selectName, 200, "failure", 11), ran(21, selectName, 200, "success", 12), ran(30, selectName, 100, "success", 13)),
			want: answerWant{ciCase: CaseAmbiguous, unrecorded: true, says: []string{"workflow run 2002 (check suite 200), which reads ambiguous", "check run 30 (success", noOne}, saysNot: []string{recovery}},
		},
		{
			name: "the latest run's suite whose runs no recorded attempt places, beside the newest suite's pass",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(2, 10)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
			}, ran(20, selectName, 200, "success", 6), ran(30, selectName, 100, "failure", 11), ran(31, selectName, 100, "success", 12)),
			want: answerWant{ciCase: CaseAmbiguous, unrecorded: true, says: []string{"check run 20 (success", "workflow run 1001 (check suite 100), which reads ambiguous", noOne}, saysNot: []string{recovery}},
		},
		{
			name: "two suites that are each ambiguous themselves",
			head: openHead(t, "", map[int64]Suite{
				100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
				200: facts(ciWorkflow, "pull_request", 2002, attempt(1, 5)),
			}, ran(20, selectName, 200, "failure", 6), ran(21, selectName, 200, "success", 7), ran(30, selectName, 100, "failure", 1), ran(31, selectName, 100, "success", 2)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{"workflow run 2002 (check suite 200), which reads ambiguous", "workflow run 1001 (check suite 100), which reads ambiguous", noOne}, saysNot: []string{"two outcomes", recovery, "..", ".;"}},
		},
	})
}

func TestTheLatestSuiteOfANamedWorkflowDecides(t *testing.T) {
	t.Parallel()
	entry := "workflows:\n  test: .github/workflows/run-required-jobs.yaml\n"
	suites := map[int64]Suite{
		300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
		400: facts(handWorkflow, "workflow_dispatch", 4004, attempt(1, 5)),
	}
	checkRows(t, []selectRow{
		{
			name: "a failed dispatch followed by a passing one passes",
			head: openHead(t, entry, suites, ran(30, selectName, 300, "failure", 0), ran(40, selectName, 400, "success", 5)),
			want: answerWant{runs: []int64{40}, conclusion: "success"},
		},
		{
			name: "a passing dispatch followed by a failing one fails",
			head: openHead(t, entry, suites, ran(30, selectName, 300, "success", 0), ran(40, selectName, 400, "failure", 5)),
			want: answerWant{runs: []int64{40}, conclusion: "failure"},
		},
	})
}

func TestRunsOfOneSuiteThatConcludedAlikeDecide(t *testing.T) {
	t.Parallel()
	one := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0))}
	two := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10))}
	gap := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(2, 10))}
	rerun := map[int64]Suite{131569172323: capturedSuite(".github/workflows/preview.yaml", "pull_request_target", 48668129440,
		"2026-12-10T23:00:35Z", "2026-12-10T23:21:56Z")}
	skippedSelect := captured(149586746035, "select", 131569172323, "skipped", "2026-12-10T23:00:45Z", "2026-12-10T23:00:36Z",
		"https://github.com/acme/infra/actions/runs/48668129440/job/149586746035")
	passedSelect := captured(149598942422, "select", 131569172323, "success", "2026-12-10T23:22:02Z", "2026-12-10T23:23:15Z",
		"https://github.com/acme/infra/actions/runs/48668129440/job/149598942422")
	checkRows(t, []selectRow{
		{
			name: "two passes in one attempt",
			head: openHead(t, "", one, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "success", 2)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "two passes in a suite whose attempts are not recorded",
			head: openHead(t, "", gap, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "success", 2)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a pass and a skipped run of one attempt",
			head: openHead(t, "", one, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "skipped", 2)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "two skipped runs in attempt 1, a pass and a skipped run in attempt 2",
			head: openHead(t, "", two, ran(10, selectName, 100, "skipped", 1), ran(11, selectName, 100, "skipped", 2),
				ran(12, selectName, 100, "success", 11), ran(13, selectName, 100, "skipped", 12)),
			want: answerWant{runs: []int64{12}, conclusion: "success"},
		},
		{
			name: "the re-run of workflow run 48668129440 passes select from its second attempt",
			ask:  "select",
			head: openHead(t, "", rerun, skippedSelect, passedSelect),
			want: answerWant{runs: []int64{149598942422}, conclusion: "success"},
		},
		{
			name: "at a closed head, runs of one suite that concluded alike need no facts",
			head: closedHead(t, "", nil, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "success", 2)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
	})
}

func TestTwoJobsOfOneNameThatDisagreeAreAmbiguous(t *testing.T) {
	t.Parallel()
	one := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0))}
	checkRows(t, []selectRow{
		{
			name: "a fail and a pass in one attempt",
			head: openHead(t, "", one, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2)),
			want: answerWant{
				ciCase:  CaseAmbiguous,
				says:    []string{id(10), id(11), "attempt 1", runURL(10), runURL(11), ciWorkflow, "1001", "distinct names", "new head"},
				saysNot: []string{Path},
			},
		},
		{
			name: "two fails in one attempt decide",
			head: openHead(t, "", one, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "failure", 2)),
			want: answerWant{runs: []int64{11}, conclusion: "failure"},
		},
	})
}

func TestACopyOfAJobThatAPartialReRunDidNotRunCountsForNothing(t *testing.T) {
	t.Parallel()
	scanners := map[int64]Suite{124668340223: capturedSuite(prWorkflow, "pull_request", 46082747771,
		"2026-11-27T23:29:13Z", "2026-11-27T23:52:54Z")}
	scanner := func(checkRun int64) Run {
		return captured(checkRun, "superfans-scanners / test", 124668340223, "success", "2026-11-27T23:30:03Z", "2026-11-27T23:33:03Z",
			fmt.Sprintf("https://github.com/acme/infra/actions/runs/46082747771/job/%d", checkRun))
	}
	two := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10))}
	three := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10), attempt(3, 20))}
	twoJobs := []string{"check run 10 (failure, attempt 1", "check run 11 (failure, attempt 1", "distinct names", "new head"}
	checkRows(t, []selectRow{
		{
			name: "the partial re-run of suite 124668340223 passes from the run it copied",
			ask:  "superfans-scanners / test",
			head: openHead(t, "", scanners, scanner(140785496313), scanner(140792091038)),
			want: answerWant{runs: []int64{140785496313}, conclusion: "success"},
		},
		{
			name: "a fail, its passing re-run, and a later partial re-run's copy of that pass",
			head: openHead(t, "", three, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11), ran(12, selectName, 100, "success", 11)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a copy whose times GitHub wrote in another zone is still a copy",
			head: openHead(t, "", three, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11), inZone(ran(12, selectName, 100, "success", 11))),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a fail with the start and end of an earlier pass of its name is no copy of it",
			head: openHead(t, "", three, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "failure", 1)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{id(10), id(11), "attempt 1"}},
		},
		{
			name: "a second job's fail that shares a fail's start but not its end is no copy of it",
			head: openHead(t, "", three, ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 9),
				ranUntil(12, selectName, 100, "success", 21, 25)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{id(10), id(11), "attempt 1"}},
		},
		{
			name: "a second job's fail that shares a fail's end but not its start is no copy of it",
			head: openHead(t, "", three, ranUntil(10, selectName, 100, "failure", 1, 9), ranUntil(11, selectName, 100, "failure", 2, 9),
				ranUntil(12, selectName, 100, "success", 21, 25)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{id(10), id(11), "attempt 1"}},
		},
		{
			name: "two jobs that failed in one second, one re-run to a pass and the other copied, read ambiguous",
			head: openHead(t, "", two, ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 5),
				ranUntil(12, selectName, 100, "success", 11, 15), ranUntil(13, selectName, 100, "failure", 1, 5)),
			want: answerWant{ciCase: CaseAmbiguous, says: twoJobs},
		},
		{
			name: "two jobs that failed in one second, one re-run to a fail and then the other to a pass, each re-run copying the other, read ambiguous",
			head: openHead(t, "", three, ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 5),
				ranUntil(12, selectName, 100, "failure", 11, 15), ranUntil(13, selectName, 100, "failure", 1, 5),
				ranUntil(14, selectName, 100, "success", 21, 25), ranUntil(15, selectName, 100, "failure", 11, 15)),
			want: answerWant{ciCase: CaseAmbiguous, says: twoJobs},
		},
		{
			name: "a skipped run in the attempt a copy would come in makes two runs that share a start, end and conclusion two jobs",
			head: openHead(t, "", three, ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 5),
				ranUntil(12, selectName, 100, "skipped", 11, 12), ranUntil(13, selectName, 100, "success", 21, 25)),
			want: answerWant{ciCase: CaseAmbiguous, says: twoJobs},
		},
		{
			name: "runs that share a start before the oldest recorded attempt are no copies, so the detail names each",
			head: openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 3), attempt(2, 10))},
				ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 5), ranUntil(12, selectName, 100, "success", 11, 15)),
			want: answerWant{ciCase: CaseAmbiguous, unrecorded: true, says: []string{"check run 10 (failure, no recorded attempt", "check run 11 (failure, no recorded attempt", "check run 12 (success, attempt 2"}},
		},
		{
			name: "a job's own re-run after the attempt its copy came in leaves the copy a copy",
			head: openHead(t, "", three, ranUntil(10, selectName, 100, "failure", 1, 5), ranUntil(11, selectName, 100, "failure", 1, 5),
				ranUntil(12, selectName, 100, "success", 21, 25)),
			want: answerWant{runs: []int64{12}, conclusion: "success"},
		},
		{
			name: "runs with no end are no copies, though they share a start and a conclusion",
			head: openHead(t, "", two, unended(ran(10, selectName, 100, "failure", 1)), unended(ran(11, selectName, 100, "failure", 1))),
			want: answerWant{runs: []int64{11}, conclusion: "failure"},
		},
		{
			name: "two jobs that passed, each copied by a later partial re-run of another job, pass from their own runs",
			head: openHead(t, "", two, ranUntil(10, selectName, 100, "success", 1, 5), ranUntil(11, selectName, 100, "success", 2, 6),
				ranUntil(12, selectName, 100, "success", 1, 5), ranUntil(13, selectName, 100, "success", 2, 6)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
	})
}

const ciOKEnd = 8*24*60 + 3*60

func TestARunOfCIOKThatStartedFromTheEvidenceEndProvesNothing(t *testing.T) {
	t.Parallel()
	const ciOK, ciOKDraft = "ci-ok", "ci-ok (draft)"
	if !minute(ciOKEnd).Equal(contracts.CIOKEvidenceEnd) {
		t.Fatalf("minute(ciOKEnd) is %s, want contracts.CIOKEvidenceEnd %s", minute(ciOKEnd), contracts.CIOKEvidenceEnd)
	}
	suites := map[int64]Suite{
		100: facts(ciWorkflow, "pull_request", 1001, attempt(1, ciOKEnd-30)),
		200: facts(ciWorkflow, "pull_request", 2002, attempt(1, ciOKEnd-10)),
	}
	checkRows(t, []selectRow{
		{
			name: "a run that started at the end reads absent, naming its start",
			ask:  ciOK,
			head: openHead(t, "", suites, ran(10, ciOK, 100, "success", ciOKEnd)),
			want: answerWant{ciCase: CaseAbsent, says: []string{"CI run ci-ok", "started at " + minute(ciOKEnd).Format(time.RFC3339), "proves no check"}},
		},
		{
			name: "the run that started before the end decides, whatever later run of the name the head holds",
			ask:  ciOK,
			head: openHead(t, "", suites, ran(10, ciOK, 100, "failure", ciOKEnd-1), ran(20, ciOK, 200, "success", ciOKEnd)),
			want: answerWant{runs: []int64{10}, conclusion: "failure"},
		},
		{
			name: "a run with no start reads absent, saying it holds none",
			ask:  ciOK,
			head: openHead(t, "", suites, unstarted(ran(10, ciOK, 100, "success", ciOKEnd))),
			want: answerWant{ciCase: CaseAbsent, says: []string{"CI run ci-ok", "holds no start", "proves no check"}},
		},
	})
	t.Run("each name's newest run is named, though the head lists the runs newest first", func(t *testing.T) {
		t.Parallel()
		head := openHead(t, "", suites, ran(11, ciOK, 100, "success", ciOKEnd+20), ran(10, ciOK, 100, "success", ciOKEnd+10),
			ran(21, ciOKDraft, 200, "success", ciOKEnd+40), ran(20, ciOKDraft, 200, "success", ciOKEnd+30))
		answers := Select(head, []string{ciOK, ciOKDraft})
		for name, start := range map[string]int{ciOK: ciOKEnd + 20, ciOKDraft: ciOKEnd + 40} {
			got := answers[name]
			if got.Case != CaseAbsent || !strings.Contains(got.Detail, "started at "+minute(start).Format(time.RFC3339)) {
				t.Errorf("%s reads case %q, detail %q; want absent, naming the start of its newest run, %s", name, got.Case, got.Detail, minute(start).Format(time.RFC3339))
			}
		}
	})
}

func TestTheLatestRunOfASuiteOfAnotherAppDecides(t *testing.T) {
	t.Parallel()
	ossMap := "apps:\n  test: 5447700\n"
	checkRows(t, []selectRow{
		{
			name: "a fail followed by a pass passes",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 900, "failure", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 900, "success", 5))),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a pass followed by a fail fails",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 900, "success", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 900, "failure", 5))),
			want: answerWant{runs: []int64{11}, conclusion: "failure"},
		},
		{
			name: "a fail followed by a pass in another of its suites passes",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 900, "failure", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 901, "success", 5))),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a run not completed beside its pass names the App",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 900, "success", 0)), byApp(ossApp, ossSlug, running(11, selectName, 901, 5))),
			want: answerWant{ciCase: CaseNotCompleted, says: []string{"check run 11 by App 5447700 (oss-ci), in_progress since"}},
		},
	})
}

// Rule 5's two readings are GitHub Actions' alone: suites of another App, which hold no workflow
// run, are decided by the name's latest counting run across them, whichever suite is the newest.
func TestSuitesOfAnotherAppAreDecidedByTheirLatestRun(t *testing.T) {
	t.Parallel()
	ossMap := "apps:\n  test: 5447700\n"
	checkRows(t, []selectRow{
		{
			name: "the newer suite's fail before the older suite's later pass passes",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 901, "failure", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 900, "success", 5))),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "the newer suite's pass before the older suite's later fail fails",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 901, "success", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 900, "failure", 5))),
			want: answerWant{runs: []int64{11}, conclusion: "failure"},
		},
		{
			name: "a skipped later run leaves the latest counting run deciding",
			head: openHead(t, ossMap, nil, byApp(ossApp, ossSlug, ran(10, selectName, 901, "failure", 0)), byApp(ossApp, ossSlug, ran(11, selectName, 900, "success", 5)), byApp(ossApp, ossSlug, ran(12, selectName, 902, "skipped", 6))),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
	})
}

func TestASkippedRunIsNoResultBesideARunOfAnotherSuite(t *testing.T) {
	t.Parallel()
	bet := map[int64]Suite{
		131600068850: capturedSuite(".github/workflows/ci.yml", "pull_request", 48679855062, "2026-12-11T00:14:57Z"),
		131604330013: capturedSuite(".github/workflows/ci-by-hand.yml", "workflow_dispatch", 48681467491, "2026-12-11T00:25:44Z"),
	}
	betName := "test-tasks-root-and-lint"
	counted := map[int64]Suite{
		100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0)),
		200: facts(prWorkflow, "pull_request", 2002, attempt(1, 0)),
	}
	checkRows(t, []selectRow{
		{
			name: "BET-2252 passes from the run that ran",
			ask:  betName,
			head: openHead(t, "", bet,
				captured(149628693495, betName, 131600068850, "success", "2026-12-11T00:17:15Z", "2026-12-11T00:23:18Z",
					"https://github.com/acme/bench/actions/runs/48679855062/job/149628693495"),
				captured(149633837049, betName, 131604330013, "skipped", "2026-12-11T00:27:07Z", "2026-12-11T00:27:06Z",
					"https://github.com/acme/bench/actions/runs/48681467491/job/149633837049")),
			want: answerWant{runs: []int64{149628693495}, conclusion: "success"},
		},
		{
			name: "a skipped run of a counted suite of another file beside a pass",
			head: openHead(t, "", counted, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "skipped", 1)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "every run skipped, in two suites, gives the newest skipped run",
			head: openHead(t, "", counted, ran(10, selectName, 100, "skipped", 0), ran(20, selectName, 200, "skipped", 1)),
			want: answerWant{runs: []int64{20}, conclusion: "skipped"},
		},
	})
}

func TestAttemptsTellAReRunFromASecondJobOfOneName(t *testing.T) {
	t.Parallel()
	two := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10))}
	checkRows(t, []selectRow{
		{
			name: "a failed run whose re-run passed passes",
			head: openHead(t, "", two, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "a passing run whose re-run failed fails",
			head: openHead(t, "", two, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "failure", 11)),
			want: answerWant{runs: []int64{11}, conclusion: "failure"},
		},
		{
			name: "a skipped re-run keeps the first attempt's pass",
			head: openHead(t, "", two, ran(10, selectName, 100, "success", 1), ran(11, selectName, 100, "skipped", 11)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "a skipped re-run after a fail and its passing re-run keeps that pass",
			head: openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10), attempt(3, 20))},
				ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11), ran(12, selectName, 100, "skipped", 21)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "attempts the record holds out of order still tell the re-run",
			head: openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(2, 10), attempt(1, 0))},
				ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11)),
			want: answerWant{runs: []int64{11}, conclusion: "success"},
		},
		{
			name: "an attempt with no start tells no re-run",
			head: openHead(t, "", map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), Attempt{Number: 2})},
				ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 11)),
			want: answerWant{ciCase: CaseAmbiguous, unrecorded: true, says: []string{"no recorded attempt", "a new head decides"}},
		},
	})
}

func TestAPartialReRunOfASuiteWithTwoJobsOfOneNameIsAmbiguous(t *testing.T) {
	t.Parallel()
	two := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10))}
	three := map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10), attempt(3, 20))}
	ambiguous := answerWant{
		ciCase:  CaseAmbiguous,
		says:    []string{id(10), id(11), id(12), "attempt 1", "attempt 2", "distinct names", "new head"},
		saysNot: []string{Path},
	}
	checkRows(t, []selectRow{
		{
			name: "a fail and a pass in attempt 1, one pass in attempt 2",
			head: openHead(t, "", two, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2), ran(12, selectName, 100, "success", 11)),
			want: ambiguous,
		},
		{
			name: "a fail and a skipped run in attempt 1, one pass in attempt 2",
			head: openHead(t, "", two, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "skipped", 2), ran(12, selectName, 100, "success", 11)),
			want: ambiguous,
		},
		{
			name: "the same once attempt 3 holds a pass and a skipped run",
			head: openHead(t, "", three, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "skipped", 2), ran(12, selectName, 100, "success", 11),
				ran(13, selectName, 100, "success", 21), ran(14, selectName, 100, "skipped", 22)),
			want: ambiguous,
		},
		{
			name: "a re-run of the failed job beside its copy of the other job's pass",
			head: openHead(t, "", two, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2), ran(12, selectName, 100, "success", 11), ran(13, selectName, 100, "success", 2)),
			want: ambiguous,
		},
	})
}

func TestARunOfNoRecordedAttemptStopsTheAttemptsFromReplacingRuns(t *testing.T) {
	t.Parallel()
	notRecorded := answerWant{
		ciCase:     CaseAmbiguous,
		unrecorded: true,
		says:       []string{id(10), id(11), "not recorded", "new head"},
		saysNot:    []string{Path},
	}
	suite := func(attempts ...Attempt) map[int64]Suite {
		return map[int64]Suite{100: facts(ciWorkflow, "pull_request", 1001, attempts...)}
	}
	checkRows(t, []selectRow{
		{
			name: "recorded attempts [2]: a fail and a pass before its start, a pass after it",
			head: openHead(t, "", suite(attempt(2, 10)), ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2), ran(12, selectName, 100, "success", 11)),
			want: notRecorded,
		},
		{
			name: "recorded attempts [1,3]: a fail in attempt 1, a pass in attempt 3",
			head: openHead(t, "", suite(attempt(1, 0), attempt(3, 20)), ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 21)),
			want: notRecorded,
		},
		{
			name: "a run with no start beside a run that concluded otherwise",
			head: openHead(t, "", suite(attempt(1, 0), attempt(2, 10)), unstarted(ran(10, selectName, 100, "failure", 1)), ran(11, selectName, 100, "success", 11)),
			want: notRecorded,
		},
		{
			name: "a run that starts before the oldest recorded attempt",
			head: openHead(t, "", suite(attempt(1, 5)), ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 6)),
			want: notRecorded,
		},
		{
			name: "a fail and a pass in a suite with no recorded attempt",
			head: openHead(t, "", suite(), ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2)),
			want: notRecorded,
		},
		{
			name: "one run of the name whose attempt is not recorded decides",
			head: openHead(t, "", suite(attempt(2, 10)), ran(10, selectName, 100, "failure", 1)),
			want: answerWant{runs: []int64{10}, conclusion: "failure"},
		},
		{
			name: "at a closed head, runs of one suite that did not conclude alike need its facts",
			head: closedHead(t, "", nil, ran(10, selectName, 100, "failure", 1), ran(11, selectName, 100, "success", 2)),
			want: answerWant{ciCase: CaseReadFailed, missing: []int64{100}, says: []string{id(100)}},
		},
	})
}

func TestAnUnfinishedCompetingRunHoldsTheCheck(t *testing.T) {
	t.Parallel()
	suites := map[int64]Suite{
		100: facts(prWorkflow, "pull_request", 1001, attempt(1, 0), attempt(2, 10)),
		200: facts(ciWorkflow, "push", 2002, attempt(1, 0)),
		300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
	}
	checkRows(t, []selectRow{
		{
			name: "a run not completed beside a pass reads not_completed, naming it",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), running(20, selectName, 200, 3)),
			want: answerWant{ciCase: CaseNotCompleted, says: []string{id(20), ciWorkflow, minute(3).Format(time.RFC3339)}},
		},
		{
			name: "the pass decides once that run completes skipped",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "skipped", 3)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
		{
			name: "runs of two files once that run completes with a pass",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), ran(20, selectName, 200, "success", 3)),
			want: answerWant{ciCase: CaseAmbiguous, says: []string{id(10), id(20)}},
		},
		{
			name: "a re-run not completed beside its suite's fail",
			head: openHead(t, "", suites, ran(10, selectName, 100, "failure", 1), running(11, selectName, 100, 11)),
			want: answerWant{ciCase: CaseNotCompleted, says: []string{id(11), prWorkflow}},
		},
		{
			name: "one run not completed decides as today",
			head: openHead(t, "", suites, running(20, selectName, 200, 3)),
			want: answerWant{runs: []int64{20}},
		},
		{
			name: "a run not completed of a suite GitHub does not count holds nothing",
			head: openHead(t, "", suites, ran(10, selectName, 100, "success", 0), running(30, selectName, 300, 3)),
			want: answerWant{runs: []int64{10}, conclusion: "success"},
		},
	})
}

func TestAMappedNameWithRunsOfTwoWorkflowsMakesItsCheckAmbiguous(t *testing.T) {
	t.Parallel()
	const old = "test / test"
	mapText := "checks:\n  test / test:\n    - go / unit\n    - go / race\n"
	suites := map[int64]Suite{
		100: facts(prWorkflow, "pull_request", 1001, attempt(1, 0)),
		200: facts(ciWorkflow, "push", 2002, attempt(1, 0)),
		300: facts(handWorkflow, "workflow_dispatch", 3003, attempt(1, 0)),
		500: facts(prWorkflow, "pull_request", 5005),
	}
	unrecordedUnit := []Run{ran(12, "go / unit", 500, "failure", 1), ran(13, "go / unit", 500, "success", 2)}
	ambiguousUnit := []Run{ran(12, "go / unit", 100, "success", 0), ran(22, "go / unit", 200, "success", 1)}
	unitPass, racePass, raceFail := ran(12, "go / unit", 100, "success", 0), ran(11, "go / race", 100, "success", 0), ran(11, "go / race", 100, "failure", 0)
	unitUnread, raceUnread := ran(12, "go / unit", 400, "success", 0), ran(11, "go / race", 400, "success", 0)
	unitRunning := running(12, "go / unit", 100, 0)
	t.Run("a mapped whole-suite pass does not prove an individual check", func(t *testing.T) {
		t.Parallel()
		rollup := ran(10, "ci", 100, "success", 0)
		checkRows(t, []selectRow{
			{
				name: "the map names only the rollup",
				ask:  "unit",
				head: openHead(t, "checks:\n  unit: [ci]\n", suites, rollup),
				want: answerWant{ciCase: CaseAbsent, mapped: true},
			},
			{
				name: "the map also names an individual run",
				ask:  "unit",
				head: openHead(t, "checks:\n  unit: [ci, go / unit]\n", suites, rollup, unitPass),
				want: answerWant{runs: []int64{12}, conclusion: "success", mapped: true},
			},
		})
	})
	t.Run("only a missing own job allows a mapped failure notice", func(t *testing.T) {
		t.Parallel()
		rollup := ran(10, "ci", 100, "failure", 0)
		const checks = "checks:\n  unit: [ci]\n"
		missing := openHead(t, checks, suites, rollup)
		mixed := openHead(t, "checks:\n  unit: [ci, go / unit, go / race]\n", suites, rollup,
			ran(12, "go / unit", 100, "success", 0), ran(13, "go / race", 100, "failure", 0))
		passing := openHead(t, checks, suites, rollup, ran(12, "unit", 100, "success", 0))
		unread := missing
		unread.Unread = func(name string, _ int64) (string, []FailedRead, bool) { return "no answer", nil, name == "unit" }
		for _, row := range []struct {
			name string
			head Head
			ids  []int64
		}{
			{"missing own run", missing, []int64{10}},
			{"passing own run", passing, nil},
			{"unread own run", unread, nil},
			{"mapped passing and failing runs", mixed, []int64{10, 13}},
		} {
			t.Run(row.name, func(t *testing.T) {
				if got := SelectFailures(row.head, []string{"unit"})["unit"].IDs; !slices.Equal(got, row.ids) {
					t.Errorf("failure notice names runs %v, want %v", got, row.ids)
				}
			})
		}
	})
	at := func(runs ...Run) Head { return openHead(t, mapText, suites, runs...) }
	checkRows(t, []selectRow{
		{
			name: "a mapped name that R7 reads as ambiguous",
			ask:  old,
			head: at(append(ambiguousUnit, racePass)...),
			want: answerWant{ciCase: CaseAmbiguous, mapped: true, says: []string{"go / unit", id(12), id(22), prWorkflow, ciWorkflow}},
		},
		{
			name: "a mapped name ambiguous for attempts the record does not hold",
			ask:  old,
			head: at(append(unrecordedUnit, racePass)...),
			want: answerWant{ciCase: CaseAmbiguous, mapped: true, unrecorded: true, says: []string{"go / unit", "not recorded"}},
		},
		{
			name: "a fail decides over a mapped name ambiguous for attempts the record does not hold",
			ask:  old,
			head: at(append(unrecordedUnit, raceFail)...),
			want: answerWant{runs: []int64{11}, conclusion: "failure", mapped: true},
		},
		{
			name: "another mapped name with one run, which failed",
			ask:  old,
			head: at(append(ambiguousUnit, raceFail)...),
			want: answerWant{runs: []int64{11}, conclusion: "failure", mapped: true},
		},
		{
			name: "each mapped name passed, in the file's order",
			ask:  old,
			head: at(unitPass, racePass),
			want: answerWant{runs: []int64{12, 11}, conclusion: "success", mapped: true, says: []string{"go / unit", "go / race"}},
		},
		{
			name: "a fail precedes an unread name",
			ask:  old,
			head: at(unitUnread, raceFail),
			want: answerWant{runs: []int64{11}, conclusion: "failure", mapped: true, missing: []int64{400}},
		},
		{
			name: "an ambiguous name precedes an unread one",
			ask:  old,
			head: at(append(ambiguousUnit, raceUnread)...),
			want: answerWant{ciCase: CaseAmbiguous, mapped: true, missing: []int64{400}},
		},
		{
			name: "an unread name precedes one not completed",
			ask:  old,
			head: at(unitRunning, raceUnread),
			want: answerWant{ciCase: CaseReadFailed, mapped: true, missing: []int64{400}, says: []string{id(400)}},
		},
		{
			name: "a name not completed precedes one with no run",
			ask:  old,
			head: at(unitRunning),
			want: answerWant{ciCase: CaseNotCompleted, mapped: true, says: []string{"go / unit (in_progress, not concluded) and go / race (no run)"}},
		},
		{
			name: "a mapped name whose only run does not count is named so, with that run, beside a pass",
			ask:  old,
			head: at(ran(30, "go / unit", 300, "success", 0), racePass),
			want: answerWant{ciCase: CaseAbsent, mapped: true, says: []string{"the CI checks map of", "go / unit (no run that counts) and go / race (concluded success)", "check run 30", "workflow_dispatch"}},
		},
		{
			name: "a check whose own run does not count resolves through the map, saying so",
			ask:  old,
			head: at(ran(40, old, 300, "success", 0), unitPass, racePass),
			want: answerWant{runs: []int64{12, 11}, conclusion: "success", mapped: true, says: []string{"named test / test that counts"}},
		},
		{
			name: "a mapped name ambiguous for unrecorded attempts keeps them beside a name ambiguous for two jobs",
			ask:  old,
			head: at(append(unrecordedUnit, ran(31, "go / race", 100, "success", 0), ran(32, "go / race", 100, "failure", 2))...),
			want: answerWant{ciCase: CaseAmbiguous, mapped: true, unrecorded: true},
		},
		{
			name: "a mapped name whose run not completed stands beside its pass names that run",
			ask:  old,
			head: at(unitPass, running(22, "go / unit", 200, 3), racePass),
			want: answerWant{ciCase: CaseNotCompleted, mapped: true, says: []string{id(22), ciWorkflow, minute(3).Format(time.RFC3339)}},
		},
		{
			name: "a name with no run reads absent, naming it",
			ask:  old,
			head: at(racePass),
			want: answerWant{ciCase: CaseAbsent, mapped: true, says: []string{"go / unit"}},
		},
		{
			name: "a name with no run precedes one that proves nothing",
			ask:  old,
			head: at(ran(11, "go / race", 100, "skipped", 0)),
			want: answerWant{ciCase: CaseAbsent, mapped: true},
		},
		{
			name: "a skipped name gives no result beside a pass",
			ask:  old,
			head: at(ran(12, "go / unit", 100, "skipped", 0), racePass),
			want: answerWant{runs: []int64{12, 11}, conclusion: "skipped", mapped: true},
		},
		{
			name: "the old name's own run decides",
			ask:  old,
			head: at(ran(5, old, 100, "failure", 0), unitPass, racePass),
			want: answerWant{runs: []int64{5}, conclusion: "failure"},
		},
		{
			name: "the old name's only run is one GitHub does not count",
			ask:  old,
			head: at(ran(5, old, 300, "failure", 0), unitPass, racePass),
			want: answerWant{runs: []int64{12, 11}, conclusion: "success", mapped: true},
		},
	})
}

func TestMappedCIChecksRetainEachActualFailedReadOnce(t *testing.T) {
	t.Parallel()
	const words = "the CI repair gave up its read of check suite 100"
	for _, row := range []struct {
		name  string
		first FailedRead
		last  FailedRead
		want  []FailedRead
	}{
		{
			name:  "independent runs with identical words",
			first: FailedRead{Kind: "check_run", ObjectID: 11, Reason: words},
			last:  FailedRead{Kind: "check_run", ObjectID: 12, Reason: words},
			want:  []FailedRead{{Kind: "check_run", ObjectID: 11, Reason: words}, {Kind: "check_run", ObjectID: 12, Reason: words}},
		},
		{
			name:  "one actual read with different display words",
			first: FailedRead{Kind: "check_suite", ObjectID: 100, Reason: words},
			last:  FailedRead{Kind: "check_suite", ObjectID: 100, Reason: "GitHub answered 404"},
			want:  []FailedRead{{Kind: "check_suite", ObjectID: 100, Reason: words}},
		},
		{
			name:  "separate attempts of one object",
			first: FailedRead{Kind: "workflow_jobs", ObjectID: 1001, Attempt: 1, Reason: words},
			last:  FailedRead{Kind: "workflow_jobs", ObjectID: 1001, Attempt: 2, Reason: words},
			want: []FailedRead{{Kind: "workflow_jobs", ObjectID: 1001, Attempt: 1, Reason: words},
				{Kind: "workflow_jobs", ObjectID: 1001, Attempt: 2, Reason: words}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := openHead(t, "checks:\n  test:\n    - unit\n    - lint\n", nil)
			head.Unread = func(name string, _ int64) (string, []FailedRead, bool) {
				switch name {
				case "unit":
					return "the first display gap", []FailedRead{row.first}, true
				case "lint":
					return "the second display gap", []FailedRead{row.last}, true
				default:
					return "", nil, false
				}
			}
			got := selectOne(head, selectName)
			if got.Case != CaseReadFailed || !got.Mapped || !slices.Equal(got.FailedReads, row.want) {
				t.Errorf("mapped answer is %+v, want read_failed with actual reads %+v", got, row.want)
			}
		})
	}
}

func TestADirectCICheckRetainsEveryFailedReadBehindItsDisplayReason(t *testing.T) {
	t.Parallel()
	want := []FailedRead{
		{Kind: "check_run", ObjectID: 11, Reason: "the first read gave up"},
		{Kind: "check_run", ObjectID: 12, Reason: "the second read gave up"},
	}
	head := openHead(t, "", nil)
	head.Unread = func(string, int64) (string, []FailedRead, bool) {
		return "the record holds an earlier unresolved run", want, true
	}
	got := selectOne(head, selectName)
	if got.Case != CaseReadFailed || !slices.Equal(got.FailedReads, want) ||
		!strings.Contains(got.Detail, "the record holds an earlier unresolved run") {
		t.Errorf("direct answer is %+v, want the first display gap and both failed reads", got)
	}
}

func TestAgentAbsenceUsesTheSelectedNamesAndConfiguredApps(t *testing.T) {
	t.Parallel()
	const mapped = "checks:\n  old: [CodeQL]\napps:\n  CodeQL: 57789\n"
	suites := map[int64]Suite{
		100: facts(prWorkflow, "pull_request", 1000, attempt(1, 0)),
		200: facts(handWorkflow, "workflow_dispatch", 2000, attempt(1, 0)),
	}
	codeQL := func(conclusion string) Run {
		return byApp(codeQLApp, codeQLSlug, ran(11, "CodeQL", 100, conclusion, 1))
	}
	for _, row := range []struct {
		name, ask, mapping string
		runs               []Run
		eligible           bool
	}{
		{name: "configured skipped job", ask: "CodeQL", mapping: mapped, runs: []Run{codeQL("skipped")}, eligible: true},
		{name: "renamed configured skipped job", ask: "old", mapping: mapped, runs: []Run{codeQL("skipped")}, eligible: true},
		{name: "exact skip ignores mapped failure", ask: "old", mapping: mapped,
			runs: []Run{ran(12, "old", 100, "skipped", 1), codeQL("failure")}, eligible: true},
		{name: "exact failure beats mapped skip", ask: "old", mapping: mapped,
			runs: []Run{ran(12, "old", 100, "failure", 1), codeQL("skipped")}},
		{name: "wrong App success", ask: "CodeQL", mapping: mapped, runs: []Run{ran(11, "CodeQL", 100, "success", 1)}},
		{name: "unknown App success", ask: "CodeQL", mapping: mapped,
			runs: []Run{byApp(0, "", ran(11, "CodeQL", 100, "success", 1))}},
		{name: "wrong App skipped", ask: "CodeQL", mapping: mapped, runs: []Run{ran(11, "CodeQL", 100, "skipped", 1)}},
		{name: "wrong App skipped through map", ask: "old", mapping: mapped, runs: []Run{ran(11, "CodeQL", 100, "skipped", 1)}},
		{name: "unknown App skipped", ask: "CodeQL", mapping: mapped,
			runs: []Run{byApp(0, "", ran(11, "CodeQL", 100, "skipped", 1))}},
		{name: "wrong App original name cannot hide behind map", ask: "old", mapping: mapped,
			runs: []Run{byApp(codeQLApp, codeQLSlug, ran(12, "old", 100, "success", 1)), codeQL("skipped")}},
		{name: "excluded workflow event is not job absence", ask: "test",
			runs: []Run{ran(13, "test", 200, "failure", 1)}},
		{name: "excluded workflow file is not job absence", ask: "test", mapping: "workflows:\n  test: .github/workflows/ci.yaml\n",
			runs: []Run{ran(13, "test", 100, "failure", 1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer := selectOne(openHead(t, row.mapping, suites, row.runs...), row.ask)
			if answer.AbsenceEligible != row.eligible {
				t.Errorf("agent absence eligibility=%t, want %t: %+v", answer.AbsenceEligible, row.eligible, answer)
			}
		})
	}
}
