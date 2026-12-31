//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

type ciStateWant struct {
	state, reason, ciCase string
	roles                 []string
	proved                bool
}

func stateOfCheck(check displaymodel.CheckBlock, head core.CheckStateHeadForTest, answer core.CheckStateCIForTest, proved bool) ciStateWant {
	placed := check
	placed.Results = slices.Clone(check.Results)
	var ci *model.CheckCI
	if proved {
		ci = core.CheckStateCICiForTest(&answer)
		if core.CheckStateCIResultForTest(&answer) != nil {
			derived := *core.CheckStateCIResultForTest(&answer)
			moved := false
			derived.CommitStands, derived.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
			placed.Results = append(placed.Results, derived)
		}
	}
	number := core.CheckStatePullRequestNumberForTest(&core.CheckStateHeadPullRequestsForTest(&head)[0])
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: core.CheckStateHeadRepoForTest(&head), Commit: core.CheckStateHeadShaForTest(&head), PullRequest: &number}
	subject := core.SubjectStateForTest(placed, basis, core.CheckStateHeadRepoForTest(&head), core.CheckStateCIFallbackForTest(&answer), core.PassAndFailCommitsForTest(placed), ci)
	want := ciStateWant{state: subject.Answer, reason: subject.Reason, roles: subject.Roles, proved: proved}
	if ci != nil {
		want.ciCase = ci.Case
	}
	return want
}

func fixtureCheckRuns(t *testing.T) map[int64]map[string]any {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatalf("read the listener's rules fixture: %v", err)
	}
	var fixture struct {
		CheckRuns []map[string]any `json:"checkRuns"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the listener's rules fixture: %v", err)
	}
	runs := map[int64]map[string]any{}
	for _, run := range fixture.CheckRuns {
		if built, ok := run["name"].(map[string]any); ok {
			times, _ := built["times"].(float64)
			repeat, _ := built["repeat"].(string)
			then, _ := built["then"].(string)
			run["name"] = strings.Repeat(repeat, int(times)) + then
		}
		id, _ := run["id"].(float64)
		runs[int64(id)] = run
	}
	return runs
}

// Each case of what Dispatch's CI record holds of a check CI proves at a head gives its state
// there, read through the settler's one read of CI (checkStatesCIAt) and the reader of the record
// in its database (cievents.StoreReader), each record written as the CI-lane intake writes it, by
// the build's handlers (ciRecordRig): a read that fails answers an error and no states.
// A head the record holds no row of, current or former, is unknown for read_failed,
// its detail saying the record holds no row of the head, and answers no error, since no read
// failed; a record without the job's run is no for absent; a run queued or in progress, and a
// rerun in progress after a success, no for not_completed; success yes of the role ci, at a
// current head, at a former one, and where the run's rows stand under another spelling of the
// repository's name; neutral, skipped and cancelled no for no_result; each failing conclusion no
// for fail, under its own word, and a conclusion the event's cases do not list under failure.
// Then: one run with no time at a commit two pull requests share, delivered completed and in
// progress, in either order, and read with either pull request first, is yes once; the two names
// of the listener's rules fixture past 2,048 runes are two names; a `ci_check` padded with blanks
// is the run it names, and one of blanks alone is no check of CI's; of two blocks that name one
// job, the one holding a recorded result is an ordinary check, decided by that result, while the
// other is CI's; and a `ci_check` naming the merge bot's run or the merge
// window's is an ordinary check, never proved by that run, beside a check of the same head that is.
func TestEachCIRecordCaseGivesItsState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	r := apitest.NewCIRecordRig(t)
	r.Attach(database.Pool)
	reader := cievents.StoreReader{Queryer: database.Pool}
	const repo = "acme/widgets"
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	unit := func(results ...displaymodel.CheckResult) []displaymodel.CheckBlock {
		return []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", "acme-unit", results...)}
	}
	readFailed := ciStateWant{state: model.PassStandsUnknown, reason: model.PassSubjectReasonReadFailed, ciCase: "read_failed", proved: true}
	readErr := errors.New("the CI record's tables do not answer")
	no := func(reason, ciCase string) ciStateWant {
		return ciStateWant{state: model.PassStandsNo, reason: reason, ciCase: ciCase, proved: true}
	}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{core.CiResultRoleForTest}, proved: true}
	current := func(numbers ...int) []core.CheckStatePullRequestForTest {
		prs := make([]core.CheckStatePullRequestForTest, len(numbers))
		for index, number := range numbers {
			prs[index] = *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})
		}
		return prs
	}
	type row struct {
		name   string
		sha    string
		prs    []core.CheckStatePullRequestForTest
		checks []displaymodel.CheckBlock
		write  func(sha string)
		reader cievents.Reader
		want   map[string]ciStateWant
		failed bool
		detail string
	}
	rows := []row{
		{name: "a read that fails", prs: current(1), write: func(string) {},
			reader: failingCIReader{err: readErr}, failed: true},
		{name: "a success under another spelling of the repository's name", prs: current(6), write: func(sha string) {
			r.Webhook("Acme/Widgets", sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}},
		{name: "no row at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, detail: "the record holds no row of the head"},
		{name: "no row at a former head", prs: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 8, IsFormer: true})}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, detail: "the record holds no row of the head"},
		{name: "a success at a former head", prs: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 9, IsFormer: true})}, write: func(sha string) {
			r.Webhook(repo, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.Webhook(repo, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}},
		{name: "a read that fails at a commit one number's current and former rows share",
			prs:    []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5, RowRepo: "upstream/widgets", IsFormer: true})},
			write:  func(string) {},
			reader: failingCIReader{err: readErr}, failed: true},
		{name: "a rerun in progress after a success", prs: current(11), write: func(sha string) {
			r.Webhook(repo, sha, "acme-unit", 110, "completed", "success", at)
			r.Webhook(repo, sha, "acme-unit", 111, "in_progress", "", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "not_completed")}},
		{name: "a conclusion the event's cases do not list", prs: current(12), write: func(sha string) {
			r.Webhook(repo, sha, "acme-unit", 120, "completed", "a_conclusion_github_adds_later", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonFail, "failure")}},
	}
	for index, run := range []struct{ status, conclusion string }{
		{"queued", ""}, {"in_progress", ""}, {"completed", "success"},
		{"completed", "neutral"}, {"completed", "skipped"}, {"completed", "cancelled"},
		{"completed", "failure"}, {"completed", "timed_out"}, {"completed", "action_required"}, {"completed", "startup_failure"}, {"completed", "stale"},
	} {
		number := 20 + index
		want := no(model.PassSubjectReasonFail, run.conclusion)
		switch run.conclusion {
		case "":
			want = no(model.PassSubjectReasonNoResult, "not_completed")
		case "success":
			want = yes
		case "neutral", "skipped", "cancelled":
			want = no(model.PassSubjectReasonNoResult, run.conclusion)
		}
		rows = append(rows, row{name: "a run " + run.status + " " + run.conclusion, prs: current(number), write: func(sha string) {
			r.Webhook(repo, sha, "acme-unit", int64(number), run.status, run.conclusion, at)
		}, want: map[string]ciStateWant{"k3": want}})
	}
	for index, order := range []struct {
		name           string
		completedFirst bool
		prs            []core.CheckStatePullRequestForTest
	}{
		{"delivered in progress, then completed, read #40 first", false, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"delivered in progress, then completed, read #41 first", false, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
		{"delivered completed, then in progress, read #40 first", true, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"delivered completed, then in progress, read #41 first", true, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
	} {
		sha := fmt.Sprintf("%040d", 400+index)
		id := int64(4000 + index)
		rows = append(rows, row{name: "one run with no time at a commit two pull requests share, " + order.name, sha: sha, prs: order.prs, write: func(sha string) {
			if order.completedFirst {
				r.Webhook(repo, sha, "acme-unit", id, "completed", "success", "")
				r.Webhook(repo, sha, "acme-unit", id, "in_progress", "", "")
				return
			}
			r.Webhook(repo, sha, "acme-unit", id, "in_progress", "", "")
			r.Webhook(repo, sha, "acme-unit", id, "completed", "success", "")
		}, want: map[string]ciStateWant{"k3": yes}})
	}
	long := fixtureCheckRuns(t)
	failedName, passedName := long[130]["name"].(string), long[131]["name"].(string)
	if !strings.HasPrefix(passedName, failedName[:2048]) || contracts.CheckNameKey(failedName) == failedName {
		t.Fatalf("the fixture's runs 130 and 131 are not two names past 2,048 runes that share their first 2,048")
	}
	rows = append(rows,
		row{name: "two names past 2,048 runes that share their first 2,048", prs: current(50),
			checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k-long-a", failedName), apitest.StateCheckBlock("k-long-b", passedName)},
			write:  func(sha string) { apitest.DeliverCIRuns(t, r, repo, sha, []map[string]any{long[130], long[131]}) },
			want:   map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k-padded", "  acme-unit  "),
				apitest.StateCheckBlock("k-blank", "   ", apitest.PlacedResult("k-blank", "tester", "pass", apitest.CiRecordSHA(51))),
			},
			write: func(sha string) { r.Webhook(repo, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k-recorded", "acme-unit", apitest.PlacedResult("k-recorded", "tester", "fail", apitest.CiRecordSHA(52))),
				apitest.StateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.Webhook(repo, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}},
		row{name: "a ci_check naming the merge bot's run or the window's", prs: current(53),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k3", "acme-unit"),
				apitest.StateCheckBlock("k-bot", checknames.MergeBotCheck),
				apitest.StateCheckBlock("k-window", checknames.MergeWindowCheck),
			},
			write: func(sha string) {
				r.Webhook(repo, sha, "acme-unit", 530, "completed", "success", at)
				r.Webhook(repo, sha, checknames.MergeBotCheck, 531, "completed", "success", at)
				r.Webhook(repo, sha, checknames.MergeWindowCheck, 532, "completed", "failure", at)
			},
			want: map[string]ciStateWant{"k3": yes, "k-bot": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
				"k-window": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult}}},
	)

	for _, row := range rows {
		sha := row.sha
		if sha == "" {
			sha = apitest.CiRecordSHA(core.CheckStatePullRequestNumberForTest(&row.prs[0]))
		}
		row.write(sha)
		checks := row.checks
		if checks == nil {
			checks = unit()
		}
		read := row.reader
		if read == nil {
			read = reader
		}
		head := *core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{Repo: repo, Sha: sha, Checks: checks, PullRequests: row.prs})
		answers, err := apiMoveDelivery.CheckStatesCIAtForTest(t.Context(), read, cievents.DispatchChecks{}, head)
		if failed := err != nil; failed != row.failed {
			t.Fatalf("%s: the read answered %v, want failed %t", row.name, err, row.failed)
		}
		if err != nil {
			if len(answers) != 0 || !errors.Is(err, readErr) {
				t.Fatalf("%s: the read answered %d states and %v, want no states and the injected read error", row.name, len(answers), err)
			}
			pullRequest := "#" + strconv.Itoa(core.CheckStatePullRequestNumberForTest(&row.prs[0]))
			if strings.Count(err.Error(), pullRequest) != 1 || !strings.Contains(err.Error(), repo) || !strings.Contains(err.Error(), sha) {
				t.Fatalf("%s: the error %v did not identify %s %s at %s once", row.name, err, repo, pullRequest, sha)
			}
			continue
		}
		for _, check := range checks {
			answer, proved := answers[check.BlockID]
			got := stateOfCheck(check, head, answer, proved)
			want := row.want[check.BlockID]
			if got.state != want.state || got.reason != want.reason || got.ciCase != want.ciCase || got.proved != want.proved || !slices.Equal(got.roles, want.roles) {
				t.Fatalf("%s: %s is %+v, want %+v (the read: %+v)", row.name, check.BlockID, got, want, core.CheckStateCICiForTest(&answer))
			}
		}
		if row.detail != "" {
			if answer := answers["k3"]; core.CheckStateCICiForTest(&answer) == nil || !strings.Contains(core.CheckStateCICiForTest(&answer).Detail, row.detail) {
				t.Fatalf("%s: k3 reads %+v, want a detail holding %q", row.name, core.CheckStateCICiForTest(&answer), row.detail)
			}
		}
		if len(answers) != countProved(row.want) {
			t.Fatalf("%s: the read answered %d checks, want %d", row.name, len(answers), countProved(row.want))
		}
	}
	t.Run("what a settle does with the marks it read", ciRecordCasesSettle)
}

func countProved(want map[string]ciStateWant) int {
	count := 0
	for _, w := range want {
		if w.proved {
			count++
		}
	}
	return count
}

func ciRecordCasesSettle(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server at the head."))
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	evidence := (*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler))
	(*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	read := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
	began := testserver.DatabaseNow(t, rig.Database.Pool)
	failed := testserver.SettleOwed(t, rig)
	ended := testserver.DatabaseNow(t, rig.Database.Pool)
	left := apitest.MarksHeld(t, rig.Database, rig.Issue)
	for _, mark := range left {
		if slices.Contains(read, mark.Id) {
			t.Fatalf("the settle kept the mark %d it read, want each mark it read deleted", mark.Id)
		}
	}
	apitest.WantRetryDuring(t, left, began, ended, (*core.CheckStatesScheduleRetryForTest(apiMoveDelivery.CheckStatesSettlerScheduleForTest(rig.Settler))))
	if len(failed) != 0 {
		t.Errorf("the first, failed CI read published %v, want no events", apitest.EventLines(failed))
	}
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); held {
		t.Errorf("the first, failed CI read stored %+v, want no published state", row)
	}

	(*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = evidence
	rig.Exec(t, `update check_states_owed set due_at = now() where id = $1`, left[0].Id)
	wantCISuccess(t, "the retry is the first completed read", testserver.SettleOwed(t, rig), apitest.EachHeadH1)
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Errorf("the completed read left %d marks, want none", left)
	}
}

func ciMapOutageAtScale(t *testing.T) {
	t.Parallel()
	const heads, checks, firstPR = 10, 80, 70
	const changedPR, changedJob, rerunID = firstPR + 5, 17, 100_000
	checkID := func(job int) string { return fmt.Sprintf("k%d", job) }
	jobName := func(job int) string { return fmt.Sprintf("acme-job-%d", job) }
	var verification strings.Builder
	for job := range checks {
		verification.WriteString(apitest.CheckStatesBlock(checkID(job), apitest.CiCheckOrdinary+` ci_check="`+jobName(job)+`"`, "CI runs "+jobName(job)+"."))
		verification.WriteByte('\n')
	}
	rig := testserver.NewCheckStatesRig(t, verification.String())
	apitest.StoreCIChecksMap(t, rig.Database, apitest.CiJobRepository, apitest.CiMapCommit, nil, nil, nil)

	want := make(map[apitest.StateWant]bool, heads*checks)
	started, completed := apitest.CiTime(t, apitest.CiRunStartedAt), apitest.CiTime(t, apitest.CiRunCompletedAt)
	for number := firstPR; number < firstPR+heads; number++ {
		sha := apitest.CiRecordSHA(number)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, number, sha, "open", rig.Issue)
		runs := make([]cieventstest.Run, checks)
		for job := range runs {
			runs[job] = cieventstest.Run{
				Repo: apitest.CiJobRepository, SHA: sha, Name: jobName(job), ID: int64(number*checks + job),
				SuiteID: int64(number), Conclusion: "success", StartedAt: started, CompletedAt: completed,
			}
			want[apitest.StateWant{Check: checkID(job), Head: sha, State: "yes", Reason: ""}] = true
		}
		rig.Ci.W().Head(runs...)
	}
	baseline := testserver.SettleOwed(t, rig)
	if len(baseline) != heads*checks {
		t.Fatalf("the baseline published %d check.state_changed events, want %d", len(baseline), heads*checks)
	}
	for _, event := range baseline {
		key := apitest.WantOf(event)
		if !want[key] || event.Issue != rig.Issue || event.Payload.Repo != apitest.CiJobRepository ||
			event.Payload.CICase != "success" || !slices.Equal(event.Payload.Roles, []string{core.CiResultRoleForTest}) || event.Seq <= 0 {
			t.Fatalf("the baseline contained an unexpected or duplicate event: seq=%d, %s", event.Seq, event.Line())
		}
		delete(want, key)
	}

	published := func() string {
		t.Helper()
		var count int
		var rows string
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(jsonb_agg(to_jsonb(s) order by head_sha, check_block_id), '[]')::text
			from check_states s where issue_key = $1 and repo = $2`,
			rig.Issue, apitest.CiJobRepository).Scan(&count, &rows)
		if err != nil {
			t.Fatalf("read published states and their event sequences: %v", err)
		}
		if count != heads*checks {
			t.Errorf("found %d published check states, want %d", count, heads*checks)
		}
		return rows
	}
	before := published()
	rig.Owe(t, rig.Issue)
	restore := failCIMapQuery(t, rig)
	began := testserver.DatabaseNow(t, rig.Database.Pool)
	failed := testserver.SettleOwed(t, rig)
	ended := testserver.DatabaseNow(t, rig.Database.Pool)
	afterFailure := published()
	retry := apitest.MarksHeld(t, rig.Database, rig.Issue)
	restore()
	apitest.WantRetryDuring(t, retry, began, ended, (*core.CheckStatesScheduleRetryForTest(apiMoveDelivery.CheckStatesSettlerScheduleForTest(rig.Settler))))

	rig.Exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].Id)
	recovered := testserver.SettleOwed(t, rig)
	afterRecovery := published()
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Errorf("the completed retry left %d marks, want none", left)
	}

	changedSHA := apitest.CiRecordSHA(changedPR)
	rig.Ci.Webhook(apitest.CiJobRepository, changedSHA, jobName(changedJob), rerunID, "completed", "failure", completed.Add(5*time.Minute).Format(time.RFC3339))
	changed := testserver.SettleOwed(t, rig)
	t.Logf("persisted check.state_changed counts: baseline=%d, failed read=%d, unchanged recovery=%d, failed rerun=%d",
		len(baseline), len(failed), len(recovered), len(changed))
	if len(failed) != 0 {
		t.Logf("first event during the failed read: %s", failed[0].Line())
	}
	if len(recovered) != 0 {
		t.Logf("first event during recovery: %s", recovered[0].Line())
	}
	if got := []int{len(failed), len(recovered), len(changed)}; !slices.Equal(got, []int{0, 0, 1}) {
		t.Errorf("failed read, unchanged recovery, and failed rerun published %v events, want [0 0 1]", got)
	}
	if afterFailure != before {
		t.Error("the failed map read changed published check states or their event sequences")
	}
	if afterRecovery != before {
		t.Error("the unchanged recovery changed published check states or their event sequences")
	}
	apitest.WantEvents(t, "one job failed on one head", changed, apitest.StateWant{Check: checkID(changedJob), Head: changedSHA, State: "no", Reason: "fail"})
	event := changed[0]
	if event.Issue != rig.Issue || event.Payload.Repo != apitest.CiJobRepository || event.Payload.CICase != "failure" ||
		!slices.Equal(event.Payload.PullRequests, []int{changedPR}) ||
		!slices.Equal(event.Payload.Results, []string{fmt.Sprintf("ci-run:%d", rerunID)}) {
		t.Errorf("the failed rerun published %s, want the failure on %s#%d", event.Raw, apitest.CiJobRepository, changedPR)
	}
	wantPublished(t, "the failed rerun", rig, checkID(changedJob), apitest.CiJobRepository, changedSHA,
		stateAt{state: "no", reason: "fail", ciCase: "failure"})

	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		fmt.Sprintf("/api/v1/issues/%s/events?after=%d", rig.Issue, baseline[len(baseline)-1].Seq), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue event feed: status=%d body=%s", response.Code, response.Body.String())
	}
	var sequences []int
	for _, listed := range apitest.DecodeBody[[]model.Event](t, response) {
		if listed.Type == model.CheckStateChangedEventType {
			sequences = append(sequences, listed.Seq)
		}
	}
	if len(sequences) != 1 || int64(sequences[0]) != event.Seq {
		t.Errorf("the issue feed page after the baseline has %d check state events, want only event %d", len(sequences), event.Seq)
	}
}

func failCIMapQuery(t *testing.T, rig *testserver.CheckStatesRig) func() {
	t.Helper()
	rig.Exec(t, `alter table ci_check_map_heads rename to ci_check_map_heads_unavailable`)
	return func() {
		t.Helper()
		rig.Exec(t, `alter table ci_check_map_heads_unavailable rename to ci_check_map_heads`)
	}
}

func wantLiveCheckReadsDiscloseAFailedCIMapRead(t *testing.T, rig *testserver.CheckStatesRig) {
	t.Helper()
	handler := newRouteServer(t, rig)

	for _, route := range testserver.CiReadsRoutes {
		check := route.Checks(t, handler, rig.Issue)["k3"]
		if check.CI == nil || check.CI.Case != "success" || check.CI.Commit != apitest.EachHeadH1 || check.PassStands.Answer != "yes" {
			t.Errorf("%s before the map failure: ci=%+v, pass_stands=%+v; want yes at %s", route.Name, check.CI, check.PassStands, apitest.EachHeadH1)
		}
	}

	restore := failCIMapQuery(t, rig)
	defer restore()
	for _, route := range testserver.CiReadsRoutes {
		check := route.Checks(t, handler, rig.Issue)["k3"]
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != core.CiCaseReadFailedForTest || check.CI.Commit != apitest.EachHeadH1 ||
			!strings.Contains(check.CI.Detail, `relation "ci_check_map_heads" does not exist`) {
			t.Errorf("%s during the map failure: ci=%+v; want the PostgreSQL map error at %s", route.Name, check.CI, apitest.EachHeadH1)
		}
		subjects := check.PassStands.Subjects
		if check.PassStands.Answer != "unknown" || len(check.Results) != 0 || len(subjects) != 1 ||
			subjects[0].Basis.Commit != apitest.EachHeadH1 || subjects[0].Answer != "unknown" || subjects[0].Reason != "read_failed" {
			t.Errorf("%s during the map failure: pass_stands=%+v, results=%+v; want unknown/read_failed at %s and no results",
				route.Name, check.PassStands, check.Results, apitest.EachHeadH1)
		}
	}
}

// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead: ACME-1 holds acme/widgets#70 and
// acme/gadgets#70, open at one commit S. A subject's own run decides it, and another repository's
// result at S counts there only where a pass and a fail meet: with a success in acme/widgets and a
// run in progress in acme/gadgets, the settler publishes k3 yes in acme/widgets and no for
// not_completed in acme/gadgets, while the results route, which counts every repository's derived
// result at S, answers yes at both; with a success beside a failure both answer unknown for
// pass_and_fail at both; with a failure beside a run in progress, the settler publishes no for
// fail and no for not_completed, and the route no for fail at both. Both read Dispatch's CI record
// of each repository at S, and neither asks GitHub for CI. It fails where no settler stores a
// state: it compares the states stored, not their events, so a settler that appends no
// check.state_changed passes it.
func TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	type run struct {
		id                 int64
		status, conclusion string
	}
	completed := func(id int64, conclusion string) run { return run{id: id, status: "completed", conclusion: conclusion} }
	inProgress := func(id int64) run { return run{id: id, status: "in_progress"} }
	for _, row := range []struct {
		name                     string
		widgetsRun, gadgetsRun   run
		settlerWidgets, settlerG stateAt
		unreadRepo               string
		routeWidgets, routeG     stateAt
	}{
		{
			name:       "a success beside a run in progress",
			widgetsRun: completed(910, "success"), gadgetsRun: inProgress(911),
			settlerWidgets: stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}},
			routeG:         stateAt{state: "yes", ciCase: core.CiCaseNotCompletedForTest, roles: []string{core.CiResultRoleForTest}},
		},
		{
			name:       "a success beside a failure",
			widgetsRun: completed(912, "success"), gadgetsRun: completed(913, "failure"),
			settlerWidgets: stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			settlerG:       stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
			routeWidgets:   stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			routeG:         stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
			unreadRepo:     gadgets,
		},
		{
			name:       "a failure beside a run in progress",
			widgetsRun: completed(914, "failure"), gadgetsRun: inProgress(915),
			settlerWidgets: stateAt{state: "no", reason: "fail", ciCase: "failure"},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: core.CiCaseNotCompletedForTest},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
			rig.Exec(t, `update projects set default_repo = $1 where key = $2`, widgets, apitest.CiJobProject)
			route := newRouteServer(t, rig)
			for _, at := range []struct {
				repo string
				run  run
			}{{widgets, row.widgetsRun}, {gadgets, row.gadgetsRun}} {
				apitest.WriteHead(t, rig.Database, at.repo, 70, apitest.EachHeadH1, "open", rig.Issue)
				observed := ""
				if at.run.status == "completed" {
					observed = apitest.CiRunCompletedAt
				}
				rig.Ci.Webhook(at.repo, apitest.EachHeadH1, apitest.CheckStatesJob, at.run.id, at.run.status, at.run.conclusion, observed)
			}
			testserver.SettleOwed(t, rig)
			wantPublished(t, row.name, rig, "k3", widgets, apitest.EachHeadH1, row.settlerWidgets)
			wantPublished(t, row.name, rig, "k3", gadgets, apitest.EachHeadH1, row.settlerG)
			subjects := routeSubjects(t, route, rig.Issue, "k3", widgets)
			for repo, want := range map[string]stateAt{widgets: row.routeWidgets, gadgets: row.routeG} {
				subject, held := subjects[repo+"@"+apitest.EachHeadH1]
				if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !held || !got.same(want) {
					t.Fatalf("%s: the results route answers k3 at %s %s (held %v), want %s", row.name, repo, got, held, want)
				}
			}
			if row.unreadRepo != "" {
				(*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: (*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)), repo: row.unreadRepo}
				rig.Owe(t, rig.Issue)
				apitest.WantEvents(t, "one read failed at the shared commit", testserver.SettleOwed(t, rig))
				wantPublished(t, "one read failed at the shared commit", rig, "k3", widgets, apitest.EachHeadH1, row.settlerWidgets)
				wantPublished(t, "one read failed at the shared commit", rig, "k3", gadgets, apitest.EachHeadH1, row.settlerG)
			}
		})
	}
}

type unreadCI struct {
	cievents.Reader
	repo, head string
}

func (r unreadCI) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if (r.repo == "" || repo == r.repo) && (r.head == "" || sha == r.head) {
		return cievents.Head{}, errors.New("the CI record's tables do not answer")
	}
	return r.Reader.Read(ctx, repo, sha)
}

const checkStatesJobB = "acme-integration"

var checkStatesWithTwoJobs = apitest.CheckStatesWithCI + "\n" +
	apitest.CheckStatesBlock("k4", apitest.CiCheckOrdinary+` ci_check="`+checkStatesJobB+`"`, "CI runs the integration tests at the head.")

func dueMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	return apitest.DueCheckStateMarks(t, database)
}

func dueMarksHeld(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&count); err != nil {
		t.Fatalf("count the due marks of %s: %v", issue, err)
	}
	return count
}

func wantCISuccess(t *testing.T, what string, events []apitest.CheckStatesEvent, head string) {
	t.Helper()
	apitest.WantEvents(t, what, events, apitest.StateWant{Check: "k3", Head: head, State: "yes", Reason: ""})
	if !slices.Equal(events[0].Payload.Roles, []string{core.CiResultRoleForTest}) || events[0].Payload.CICase != "success" {
		t.Fatalf("%s: k3 at %.6s has roles %v and ci_case %q, want [ci] and success", what, head, events[0].Payload.Roles, events[0].Payload.CICase)
	}
}

type checkStatesIntakeRig struct {
	*testserver.CheckStatesRig
	uri       string
	publisher *envoybustest.Client
}

func newCheckStatesIntakeRig(t *testing.T, verification string) *checkStatesIntakeRig {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, verification)
	_, uri := testnats.Start(t)
	publisher, err := envoybustest.ConnectOwningStream([]string{uri}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	return &checkStatesIntakeRig{CheckStatesRig: rig, uri: uri, publisher: publisher}
}

func (r *checkStatesIntakeRig) startIntake(t *testing.T, holder string) {
	t.Helper()
	testserver.SettleOwed(t, r.CheckStatesRig)
	if left := dueMarks(t, r.Database); left != 0 {
		t.Fatalf("%d marks are left before the intake starts, want none", left)
	}
	r.runIntake(t)
	testwait.Until(t, "the take-over's mark of "+holder, func() (int, bool) {
		marks := dueMarksHeld(t, r.Database, holder)
		return marks, marks >= 1
	})
	if events := testserver.SettleOwed(t, r.CheckStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the take-over's mark published %v, want nothing: no state changed", apitest.EventLines(events))
	}
	if left := dueMarks(t, r.Database); left != 0 {
		t.Fatalf("%d marks are left once the take-over's mark is settled, want none", left)
	}
}

func (r *checkStatesIntakeRig) runIntake(t *testing.T) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.Callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{r.uri}, envoybustest.WithName(name))
		},
		Pool:       r.Database.Pool,
		Leases:     leases,
		GitHub:     api.ServerDepsForTest(r.Served).GitHub,
		Broker:     api.ServerDepsForTest(r.Served).Events,
		Attributor: api.ServerDepsForTest(r.Served).Attributor,
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
}

func (r *checkStatesIntakeRig) awaitAcked(t *testing.T, last uint64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return true, err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
	})
}

func (r *checkStatesIntakeRig) pushed(t *testing.T, number int, before, head, issue string, at time.Time) uint64 {
	t.Helper()
	owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "synchronize", "repo": apitest.CiJobRepository, "number": strconv.Itoa(number), "author": "octocat",
		"state": "open", "before": before, "head_sha": head, "head_ref": "legion/work", "base_ref": "main",
		"title": issue + ": a change", "url": fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CiJobRepository, number),
		"updated_at": at.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the push of #%d: %v", number, err)
	}
	id := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	stored, err := r.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id,
		Topic:   contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)),
		Payload: string(payload), TraceID: id, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("publish the push of #%d: %v", number, err)
	}
	return stored.Sequence
}

func (r *checkStatesIntakeRig) holderBefore(t *testing.T) (letGo func()) {
	t.Helper()
	inbox := natsgo.NewInbox()
	before, err := r.publisher.Conn.Subscribe(inbox, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("subscribe the holder before: %v", err)
	}
	if _, err := r.publisher.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: consumernames.DispatchDeliveryDurable, DeliverSubject: inbox, FilterSubject: "notifications.github.>",
		AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the durable the holder before delivers from: %v", err)
	}
	return func() {
		t.Helper()
		if err := before.Unsubscribe(); err != nil {
			t.Fatalf("the holder before letting go: %v", err)
		}
		testwait.Until(t, "the holder before letting the durable go", func() (bool, bool) {
			info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
			return true, err == nil && !info.PushBound
		})
	}
}

func (r *checkStatesIntakeRig) FormerHeads(t *testing.T, number int) []string {
	t.Helper()
	rows, err := r.Database.Pool.Query(t.Context(),
		`select head_sha from pull_request_former_heads where lower(repo) = lower($1) and number = $2 order by head_sha`, apitest.CiJobRepository, number)
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	return heads
}

// TestASettledCIRunPublishesTheStateOfItsCheck: #70 is open at H1 and attributed to ACME-1, whose
// k3 CI proves, while the run of k3's job goes on, and the settler publishes k3 at H1 no for
// not_completed. The run concludes with success in a batch of the CI lane, which marks ACME-1 in
// its own transaction (cievents.MarkOwed, check_states_owe_commit), exactly once, since the batch
// is the one that changed the record: the settle that follows publishes k3 at H1 yes, from ci,
// with the CI case success, and leaves no mark; a settle whose transaction fails keeps the mark. A
// run of a pull request no issue holds, or of one that is not open, leaves no mark. The settler's
// GitHub stand-in logs no request. Its cases that publish a state fail at a settler that appends
// no check.state_changed; with the writer of these deliveries calling no cievents.MarkOwed
// (cieventstest.Writer), it fails at the batch's mark.
func TestASettledCIRunPublishesTheStateOfItsCheck(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *testserver.CheckStatesRig {
		t.Helper()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WantEvents(t, "k3 at H1 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		return rig
	}
	settled := func(t *testing.T, rig *testserver.CheckStatesRig) {
		t.Helper()
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 1 {
			t.Fatalf("the batch that concluded #70's run left %d marks of %s, want 1", marks, rig.Issue)
		}
	}
	t.Run("the run concluded", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		wantCISuccess(t, "k3's run concluded", testserver.SettleOwed(t, rig), apitest.EachHeadH1)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 0 {
			t.Fatalf("the settle left %d marks of %s, want none", marks, rig.Issue)
		}
	})
	t.Run("the settle's transaction failed", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		before := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
		after := apitest.LastEventID(t, rig.Database)
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
		defer cancel()
		(*core.CheckStatesHooksAfterComputeForTest(apiMoveDelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) { cancel() }
		apiMoveDelivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
		(*core.CheckStatesHooksAfterComputeForTest(apiMoveDelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = nil
		if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
			t.Fatalf("a settle whose transaction failed published %v, want nothing", apitest.EventLines(events))
		}
		if kept := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)); !slices.Equal(kept, before) {
			t.Fatalf("after a settle whose transaction failed %s holds the marks %v, want them as they were: %v", rig.Issue, kept, before)
		}
		wantCISuccess(t, "the kept mark's next settle", testserver.SettleOwed(t, rig), apitest.EachHeadH1)
	})
	t.Run("a pull request that no issue holds, or that is not open", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 99, eachHeadH2, "open", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "closed", rig.Issue)
		testserver.SettleOwed(t, rig)
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH2, apitest.CheckStatesJob, 991, "completed", "success", apitest.CiRunCompletedAt)
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 711, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarks(t, rig.Database); marks != 0 {
			t.Fatalf("the runs of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
}

// TestARecordWriteTheBuildBeforeLeftUnmarkedIsPublishedAfterTheTakeOver: during a rolling release
// the build before this one writes Dispatch's CI record from the CI lane and marks no issue for
// it, and its delivery intake holds the delivery durable until this build's takes it over. #70 is
// attributed to ACME-1 at H1 while the run of k3's job goes on, and the settler publishes k3 at H1
// no for not_completed. While a holder before -- a subscriber bound to the durable that
// acknowledges every message and marks nothing -- holds the durable, the run's success is written
// into the record with no mark (the marks of this build's batch are deleted), and k3 stays
// published no. Once the holder lets go, this build's intake takes the durable over, and the marking its
// bind starts (cievents.MarkOpenHeadsOwed) marks ACME-1, and the settle publishes k3 at H1 yes,
// with roles [ci] and ci_case success. The CI intake marks so too after its bind (a delivery test).
// It fails at a settler that appends no check.state_changed, and where the take-over marks none.
func TestARecordWriteTheBuildBeforeLeftUnmarkedIsPublishedAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesIntakeRig(t, apitest.CheckStatesWithCI)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "k3 at H1 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})

	letGo := rig.holderBefore(t)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)
	wantPublished(t, "the success the build before wrote with no mark", rig.CheckStatesRig, "k3", apitest.CiJobRepository, apitest.EachHeadH1,
		stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseNotCompletedForTest})
	letGo()

	rig.runIntake(t)
	testwait.Until(t, "the take-over's mark of "+rig.Issue, func() (int, bool) {
		marks := dueMarksHeld(t, rig.Database, rig.Issue)
		return marks, marks >= 1
	})
	wantCISuccess(t, "the settle after the take-over", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
}

// TestOneJobsResultIsPublishedWhileAnotherJobRuns: k3 and k4 are checks CI proves, k3 naming job
// A and k4 job B, and #70 is open at H1, attributed to ACME-1. While job B still runs, the batch of
// the CI lane that concludes job A with success marks ACME-1 once: at the current head, the settle
// publishes k3 yes while k4 stays no for not_completed; at a former head, once
// synchronize(before=H1, head=H2) has moved #70, A's late success at H1 beside B still running is
// marked through H1's former head row and published yes at H1 the same way. No mark is made by
// hand, and the settler's GitHub stand-in logs no request. It fails at a settler that appends no
// check.state_changed; with check_states_owe_commit marking no former head, k3 stays no in the
// second row.
func TestOneJobsResultIsPublishedWhileAnotherJobRuns(t *testing.T) {
	t.Parallel()
	for _, former := range []bool{false, true} {
		name := "at the current head"
		if former {
			name = "at a former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "in_progress", "", "")
			pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
			if former {
				pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
			}
			testserver.SettleOwed(t, rig)
			if left := dueMarks(t, rig.Database); left != 0 {
				t.Fatalf("%d marks are left before job A concludes, want none", left)
			}
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
			if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 1 {
				t.Fatalf("the batch of job A's success left %d marks of %s, want 1", marks, rig.Issue)
			}
			events := testserver.SettleOwed(t, rig)
			wantCISuccess(t, "job A's success at H1 beside job B running", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
			if k4 := apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", apitest.EventLines(k4))
			}
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != core.CiCaseNotCompletedForTest {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no for not_completed", row, held)
			}
		})
	}
	t.Run("a failed rollup while its suite is still running", func(t *testing.T) {
		t.Parallel()
		const rollup = "ci"
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="ci"`, "Run the individual check.")+
			"\n"+apitest.CheckStatesBlock("k4", apitest.CiCheckOrdinary+` ci_check="`+checkStatesJobB+`"`, "Run integration.")+
			"\n"+apitest.CheckStatesBlock("k5", apitest.CiCheckOrdinary+` ci_check="unit"`, "Run the mapped individual check."))
		apitest.WriteHead(t, rig.Database, ciLaneFedRepo, ciLaneFedNumber, ciLaneFedHead, "open", rig.Issue)
		apitest.StoreCIChecksMap(t, rig.Database, ciLaneFedRepo, apitest.CiMapCommit, nil, nil, map[string][]string{"unit": {rollup}})
		lane := newCILaneFedRig(t, rig.Database.Pool)
		workflow := ciLaneFedWorkflowRun()
		workflow["action"] = "in_progress"
		run := workflow["workflow_run"].(map[string]any)
		run["status"], run["conclusion"] = "in_progress", nil
		suite := ciLaneFedSuite()
		suite["action"] = "requested"
		fields := suite["check_suite"].(map[string]any)
		fields["status"], fields["conclusion"], fields["latest_check_runs_count"] = "in_progress", nil, 2
		lane.Deliver("check_suite", suite)
		lane.Deliver("workflow_run", workflow)
		job := func(id int64, name, status string) {
			t.Helper()
			data := ciLaneFedFailedRun()
			fields := data["check_run"].(map[string]any)
			fields["id"], fields["name"], fields["status"] = id, name, status
			if status == "in_progress" {
				data["action"] = "created"
				fields["conclusion"], fields["completed_at"] = nil, nil
			}
			lane.Deliver("check_run", data)
		}
		job(ciLaneFedRunID+1, checkStatesJobB, "in_progress")
		job(ciLaneFedRunID, rollup, "in_progress")
		lane.Settle("the two running jobs")
		for _, event := range testserver.SettleOwed(t, rig) {
			if event.Payload.CICase == apiMoveDelivery.CiCaseFailureForTest {
				t.Fatalf("the running jobs published a failure: %+v", event.Payload)
			}
		}
		checks := []string{"k3", "k5"}
		before := make(map[string]apitest.PublishedState, len(checks))
		for _, check := range checks {
			state, held := apitest.PublishedRow(t, rig.Database, rig.Issue, ciLaneFedRepo, ciLaneFedHead, check)
			if !held {
				t.Fatalf("no individual standing was published for %s while the jobs were running", check)
			}
			before[check] = state
		}
		job(ciLaneFedRunID, rollup, "completed")
		lane.Settle("the rollup job failure")
		recorded := lane.Read()
		var siblingRunning, rollupFailed bool
		for _, run := range recorded.Runs {
			siblingRunning = siblingRunning || run.Name == checkStatesJobB && string(run.Status) == "in_progress"
			rollupFailed = rollupFailed || run.ID == ciLaneFedRunID && string(run.Conclusion) == "failure"
		}
		if recorded.Whole() || !siblingRunning || !rollupFailed {
			t.Fatalf("CI intake did not record one failure and one running job in an unsettled suite: %+v", recorded)
		}
		events := testserver.SettleOwed(t, rig)
		for _, check := range checks {
			failed := apitest.EventsOfCheck(events, check, ciLaneFedHead)
			if len(failed) != 1 || failed[0].Payload.CICase != apiMoveDelivery.CiCaseFailureForTest ||
				!slices.Equal(failed[0].Payload.FailedCIRunIDs, []int64{ciLaneFedRunID}) ||
				failed[0].Payload.Reason == model.PassSubjectReasonFail {
				t.Errorf("the failed rollup published %v for %s; want one failure with its run ID, without deciding the individual check", apitest.EventLines(failed), check)
			}
			prior := before[check]
			if state, held := apitest.PublishedRow(t, rig.Database, rig.Issue, ciLaneFedRepo, ciLaneFedHead, check); !held ||
				state.State != prior.State || state.Reason != prior.Reason || !slices.Equal(state.Roles, prior.Roles) {
				t.Errorf("the rollup failure changed standing for %s: before=%+v after=%+v (held=%t)", check, prior, state, held)
			}
		}
		job(ciLaneFedRunID, rollup, "completed")
		lane.Settle("a repeat of the same rollup failure")
		events = testserver.SettleOwed(t, rig)
		for _, check := range checks {
			if repeated := apitest.EventsOfCheck(events, check, ciLaneFedHead); len(repeated) != 0 {
				t.Errorf("the repeated rollup failure published %v for %s, want no new event", apitest.EventLines(repeated), check)
			}
		}
	})
	t.Run("a distinct failed run publishes even when standing is unchanged", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
		for _, id := range []int64{901, 903} {
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, id, "completed", "failure", apitest.CiRunCompletedAt)
			events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
			if len(events) != 1 || events[0].State() != model.PassStandsNo ||
				!slices.Equal(events[0].Payload.FailedCIRunIDs, []int64{id}) {
				t.Errorf("failure of run %d at the same head published %v", id, apitest.EventLines(events))
			}
		}
	})
	t.Run("a passing mapped job is not evidence for the failure notice", func(t *testing.T) {
		t.Parallel()
		const passingName = "go / unit"
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="ci"`, "Run the suite.")+
			"\n"+apitest.CheckStatesBlock("k4", apitest.CiCheckOrdinary+` ci_check="unit"`, "Run the individual check."))
		apitest.WriteHead(t, rig.Database, ciLaneFedRepo, ciLaneFedNumber, ciLaneFedHead, "open", rig.Issue)
		apitest.StoreCIChecksMap(t, rig.Database, ciLaneFedRepo, apitest.CiMapCommit, nil, nil, map[string][]string{"unit": {"ci", passingName}})
		lane := newCILaneFedRig(t, rig.Database.Pool)
		rollup := ciLaneFedFailedRun()
		rollup["check_run"].(map[string]any)["name"] = "ci"
		passed := ciLaneFedFailedRun()
		passedRun := passed["check_run"].(map[string]any)
		passedRun["id"], passedRun["name"], passedRun["conclusion"] = ciLaneFedRunID+1, passingName, "success"
		suite := ciLaneFedSuite()
		suite["check_suite"].(map[string]any)["latest_check_runs_count"] = 2
		lane.Deliver("check_run", rollup)
		lane.Deliver("check_run", passed)
		lane.Deliver("check_suite", suite)
		lane.Deliver("workflow_run", ciLaneFedWorkflowRun())
		lane.Settle("the failed rollup and passing individual job")
		events := testserver.SettleOwed(t, rig)
		for _, check := range []string{"k3", "k4"} {
			got := apitest.EventsOfCheck(events, check, ciLaneFedHead)
			if len(got) != 1 || got[0].Payload.CICase != apiMoveDelivery.CiCaseFailureForTest {
				t.Fatalf("check %s: want one failure event, got %v", check, apitest.EventLines(got))
			}
			payload := got[0].Payload
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var notice struct {
				RunIDs []int64 `json:"failed_ci_run_ids"`
			}
			if err := json.Unmarshal(encoded, &notice); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(notice.RunIDs, []int64{ciLaneFedRunID}) {
				t.Errorf("check %s: notice named run IDs %v, want only %d; results=%v", check, notice.RunIDs, ciLaneFedRunID, payload.Results)
			}
			if check == "k4" && (*payload.State != model.PassStandsYes ||
				!slices.Equal(payload.Results, []string{fmt.Sprintf("ci-run:%d", ciLaneFedRunID+1)})) {
				t.Errorf("the mapped check must count only the individual pass; got state=%s results=%v", *payload.State, payload.Results)
			}
		}
	})
}

// TestARecordedCIFailureStandsAfterAnotherJobPasses: k3 names job A and k4 job B, and #70 is open
// at H1, attributed to ACME-1. Job A fails while job B runs, and the settle publishes k3 at H1 no
// for failure. Job B then passes at H1: the settle publishes k4 yes, no event of k3, and k3's
// published state is as it was. Mutant: another job's success decides k3 (k3 reads yes).
func TestARecordedCIFailureStandsAfterAnotherJobPasses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "in_progress", "", "")
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "failure", apitest.CiRunCompletedAt)
	testserver.SettleOwed(t, rig)
	failed, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3")
	if !held || failed.State != "no" || failed.CiCase != apiMoveDelivery.CiCaseFailureForTest {
		t.Fatalf("k3 at H1 is published %+v (held %v) after job A failed, want no for failure", failed, held)
	}
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "completed", "success", apitest.CiRunCompletedAt)
	events := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "job B's success at H1 beside job A's failure", apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1),
		apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "yes"})
	if k3 := apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1); len(k3) != 0 {
		t.Errorf("job B's success published k3 at H1: %v, want k3 unchanged", apitest.EventLines(k3))
	}
	if after, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); !held ||
		after.State != failed.State || after.Reason != failed.Reason || after.CiCase != failed.CiCase || !slices.Equal(after.Roles, failed.Roles) {
		t.Errorf("k3 at H1 is published %+v (held %v) after job B passed, want it as before: %+v", after, held, failed)
	}
}

// TestTheSettlerTakesCIResultsFromDispatchsRecordAlone: the settler reads each CI job's result
// from Dispatch's CI record of the head (cievents.Read), with the server's GitHub client a
// stand-in that logs every request, answers 500 and fails the test on any.
//
//  1. The record of H1 holds the run of k3's job concluded with success before the settler's first
//     settle, as at the deploy: that settle publishes k3 at H1 yes, from ci, with CI case success.
//     1a. Runs stored under two spellings of the repository's name, the row's and GitHub's, are one
//     head's: a success under GitHub's case beside another job's run under the row's is yes; a
//     success under the row's case and a newer run's failure under GitHub's is no for fail.
//     1b. A push this deploy's intake never delivered makes no former head: once a build before this
//     one has acknowledged the push that made H1 the head, the intake's start publishes H1's
//     states and records no former head of #70; a push after it records H1 as a former head, keeps
//     H1's states published and publishes H2's.
//  2. #70 at H4 holds k3's run in progress and its terminal event is withheld: k3 is no for
//     not_completed, and a later settle publishes no yes. The CI lane then brings the terminal
//     success, its batch marks ACME-1 once, and the settle that follows publishes yes.
//
// In every case the server's stand-in logs no request. Its cases that publish a state fail at a
// settler that appends no check.state_changed; with the writer of these deliveries calling no
// cievents.MarkOwed, case 2 fails at the batch's mark; with the record read under the row's
// spelling alone, 1a's cases read absent and yes.
func TestTheSettlerTakesCIResultsFromDispatchsRecordAlone(t *testing.T) {
	t.Parallel()
	t.Run("1 a result the record holds before the first settle", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		after := apitest.LastEventID(t, rig.Database)
		passed := make(chan struct{})
		waits := 0
		(*core.CheckStatesHooksWaitingForTest(api.ServerCheckStatesHooksForTest(rig.Served))) = func(time.Time, bool) {
			waits++
			if waits == 2 {
				close(passed)
			}
		}
		leases, err := rig.Callers.For("startup check states")
		if err != nil {
			t.Fatalf("reserve the startup loop's lease connection: %v", err)
		}
		background := api.ServerBackgroundForTest(rig.Served)
		stop := apitest.RunCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) {
			background.RunCheckStates(ctx, leases, wake)
		}, nil)
		testwait.Receive(t, "the initial background pass to end with no wake", passed)
		stop()
		wantCISuccess(t, "the initial background pass", apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, rig.Database, after), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	})
	t.Run("1a two spellings of one head's repository", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			write  func(rig *testserver.CheckStatesRig)
			want   apitest.StateWant
			ciCase string
		}{
			{
				name: "a success under GitHub's case beside another job's run under the row's",
				write: func(rig *testserver.CheckStatesRig) {
					rig.Ci.Webhook("acme/widgets", apitest.EachHeadH1, "lint", 700, "completed", "success", apitest.CiRunCompletedAt)
					rig.Ci.Webhook("Acme/Widgets", apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
				},
				want: apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, ciCase: "success",
			},
			{
				name: "a success under the row's case, then a newer run's failure under GitHub's",
				write: func(rig *testserver.CheckStatesRig) {
					rig.Ci.Webhook("acme/widgets", apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
					rig.Ci.Webhook("Acme/Widgets", apitest.EachHeadH1, apitest.CheckStatesJob, 702, "completed", "failure", "2026-12-01T09:05:00Z")
				},
				want: apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}, ciCase: "failure",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
				row.write(rig)
				apitest.WriteHead(t, rig.Database, "acme/widgets", 70, apitest.EachHeadH1, "open", rig.Issue)
				events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
				apitest.WantEvents(t, row.name, events, row.want)
				if events[0].Payload.CICase != row.ciCase {
					t.Fatalf("%s: k3 at H1 has ci_case %q, want %q", row.name, events[0].Payload.CICase, row.ciCase)
				}
			})
		}
	})
	t.Run("1b no former head from before the deploy", func(t *testing.T) {
		t.Parallel()
		const formerH0 = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
		rig := newCheckStatesIntakeRig(t, apitest.CheckStatesWithCI)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		storedResult(t, rig.CheckStatesRig, "k1", "tester", "pass", formerH0, "")
		storedResult(t, rig.CheckStatesRig, "k1", "tester", "pass", apitest.EachHeadH1, "")
		letGo := rig.holderBefore(t)
		before := rig.pushed(t, 70, formerH0, apitest.EachHeadH1, rig.Issue, time.Now().Add(-time.Hour))
		rig.awaitAcked(t, before, "the holder before acknowledging the pre-deploy push")
		letGo()
		rig.startIntake(t, rig.Issue)
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held || row.State != "yes" {
			t.Fatalf("k1 at H1 after the first start is %+v (held %v), want yes", row, held)
		}
		if formers := rig.FormerHeads(t, 70); len(formers) != 0 {
			t.Fatalf("#70 has the former heads %v after the first start, want none: no push of this deploy named one", formers)
		}
		if at := eventsAt(apitest.CheckStateEventsAfter(t, rig.Database, 0), apitest.CiJobRepository, formerH0); len(at) != 0 {
			t.Fatalf("the first start published %v at H0, want nothing", apitest.EventLines(at))
		}
		after := rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now().Add(time.Minute))
		rig.awaitAcked(t, after, "the intake acknowledging the push after the deploy")
		if formers := rig.FormerHeads(t, 70); !slices.Equal(formers, []string{apitest.EachHeadH1}) {
			t.Fatalf("#70 has the former heads %v after a push of this deploy, want H1", formers)
		}
		events := testserver.SettleOwed(t, rig.CheckStatesRig)
		if at := eventsAt(events, apitest.CiJobRepository, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("the push published %v at H1, want nothing: its states stay published", apitest.EventLines(at))
		}
		if at := eventsAt(events, apitest.CiJobRepository, eachHeadH2); len(at) == 0 {
			t.Fatal("the push published nothing at H2")
		}
	})
	t.Run("2 a late terminal event", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH4, apitest.CheckStatesJob, 941, "in_progress", "", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, eachHeadH4, "open", rig.Issue)
		apitest.WantEvents(t, "k3 at H4 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", eachHeadH4),
			apitest.StateWant{Check: "k3", Head: eachHeadH4, State: "no", Reason: "no_result"})
		rig.Owe(t, rig.Issue)
		if events := testserver.SettleOwed(t, rig); len(events) != 0 {
			t.Fatalf("a settle while the terminal event is withheld published %v, want nothing", apitest.EventLines(events))
		}
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH4, apitest.CheckStatesJob, 941, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 1 {
			t.Fatalf("the batch of the late terminal event at H4 left %d marks of %s, want 1", marks, rig.Issue)
		}
		wantCISuccess(t, "the settle after the late event", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", eachHeadH4), eachHeadH4)
	})
}

// TestALaneBatchThatChangesAHeadMarksTheIssuesThere: #70 of the rig's repository is open at H1,
// attributed to ACME-1 and linked by a second issue, whose own repository is another. k3's run at
// H1 is in progress, and the settler published k3 there no for not_completed. A batch of the CI
// lane that concludes the run with success, applied as the intake applies one (the build's
// handlers, then cievents.MarkOwed in the batch's transaction), marks ACME-1 and the linking issue
// owed, one mark each, and the settle that reads them publishes k3 at H1 yes, from ci, with no
// request to GitHub. The same delivery again is a batch that changes nothing the record serves, and
// marks no issue. Mutants: cieventstest.Writer calls no MarkOwed, or check_states_owe_commit marks
// nothing (no mark after the batch, and k3 stays no); MarkOwed marks a head whose served facts did
// not change (a mark after the same delivery again). Tests in delivery mutate the CI intake's call.
func TestALaneBatchThatChangesAHeadMarksTheIssuesThere(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	linked := rig.FileIssue(t, "A change that links the pull request")
	rig.Exec(t, `update issues set repo = 'acme/docs' where key = $1`, linked)
	rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		linked, "https://github.com/"+apitest.CiJobRepository+"/pull/70")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "in_progress", "", "")
	apitest.WantEvents(t, "k3 at H1 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if left := dueMarks(t, rig.Database); left != 0 {
		t.Fatalf("%d marks are left before the batch, want none", left)
	}

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
	if attributed, links := dueMarksHeld(t, rig.Database, rig.Issue), dueMarksHeld(t, rig.Database, linked); attributed != 1 || links != 1 {
		t.Fatalf("the batch that concluded k3's run left %d marks of %s and %d of %s, want one each", attributed, rig.Issue, links, linked)
	}
	wantCISuccess(t, "the settle of the batch's marks", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	if logged := rig.Github.Logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}

	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 701, 701, "completed", "success", "", apitest.CiRunCompletedAt)
	if marks := dueMarks(t, rig.Database); marks != 0 {
		t.Fatalf("the same delivery again left %d marks, want none: it changed nothing the record serves", marks)
	}
}

func TestListenerSettlementSupersedesAnOpenHeadWithoutAResultsRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesIntakeRig(t, checkStatesWithTwoJobs)
	records := &apitest.ListenerBridgeFixture{Repository: apitest.CiJobRepository, Commit: apitest.EachHeadH1}
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rig.Database, StagedCI: true, CiRecords: records,
	})
	rig.Settler = rig.SettlerOf(t, deps, "legacy listener supersession", core.CheckStatesHooksForTest{})
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	owner, repo, _ := strings.Cut(apitest.CiJobRepository, "/")
	jobA := cirecord.Check{Name: apitest.CheckStatesJob, CheckRunID: 901, AppID: contracts.GithubActionsAppID, SuiteID: "100",
		Status: "completed", Conclusion: "success", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	state := cirecord.State{Owner: owner, Repo: repo, Number: "70", SHA: apitest.EachHeadH1, Generation: 1, RunsWhole: true,
		Checks: map[string]cirecord.Check{contracts.CheckNameKey(apitest.CheckStatesJob): jobA}, SuiteFacts: apitest.BridgeSuiteFacts()}
	state.SettledHash = state.Hash()
	records.Set(state, true, nil)
	rig.startIntake(t, rig.Issue)
	id := recordCheckStatesFallback(t, handler, rig.CheckStatesRig)

	stale := state
	stale.SettledHash = strings.Repeat("0", len(state.SettledHash))
	folded := state
	folded.HeadRecords = []cirecord.State{state, stale}
	records.Set(folded, true, nil)
	rig.Owe(t, rig.Issue)
	testserver.SettleOwed(t, rig.CheckStatesRig)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "unknown" || row.CiCase != core.CiCaseReadFailedForTest {
		t.Fatalf("published state with a stale listener hash: %+v (held=%t), want unread", row, held)
	}
	wantCheckStatesSupersession(t, rig.CheckStatesRig, id, core.CiNeverSupersededForTest)

	state.Generation++
	jobB := cirecord.Check{Name: checkStatesJobB, CheckRunID: 902, AppID: contracts.GithubActionsAppID, SuiteID: "100",
		Status: "completed", Conclusion: "failure", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	state.Checks = map[string]cirecord.Check{contracts.CheckNameKey(apitest.CheckStatesJob): jobA, contracts.CheckNameKey(checkStatesJobB): jobB}
	state.SettledHash = state.Hash()
	records.Set(state, true, nil)
	payload, err := json.Marshal(cirecord.SummaryOf(state))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := rig.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: t.Name(), Source: "github", SourceEventID: t.Name(), TraceID: t.Name(),
		Topic: contracts.GithubSubject(owner, repo, "pr.70.checks"), Payload: string(payload), IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the listener settlement: %v", err)
	}
	rig.awaitAcked(t, stored.Sequence, "intake of the listener settlement")
	requireCheckStatesCIFailure(t, rig.CheckStatesRig, id)
}

func TestACopySettledBeforeTheListenersRecordIsAnsweredAtItsSettlement(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesIntakeRig(t, apitest.CheckStatesWithCI)
	records := &apitest.ListenerBridgeFixture{Repository: apitest.CiJobRepository, Commit: apitest.EachHeadH1}
	_, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rig.Database, StagedCI: true, CiRecords: records,
	})
	rig.Settler = rig.SettlerOf(t, deps, "legacy listener record after its copy", core.CheckStatesHooksForTest{})
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	owner, repo, _ := strings.Cut(apitest.CiJobRepository, "/")
	record := func(generation uint64, job cirecord.Check) cirecord.State {
		state := cirecord.State{Owner: owner, Repo: repo, Number: "70", SHA: apitest.EachHeadH1, Generation: generation, RunsWhole: true,
			Checks: map[string]cirecord.Check{contracts.CheckNameKey(apitest.CheckStatesJob): job}, SuiteFacts: apitest.BridgeSuiteFacts()}
		state.SettledHash = state.Hash()
		return state
	}
	failed := cirecord.Check{Name: apitest.CheckStatesJob, CheckRunID: 901, AppID: contracts.GithubActionsAppID, SuiteID: "100",
		Status: "completed", Conclusion: "failure", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	records.Set(record(1, failed), true, nil)
	rig.startIntake(t, rig.Issue)
	stands := func(when, state string) {
		t.Helper()
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); !held || row.State != state {
			t.Fatalf("%s, k3's published state is %+v (held=%t), want %s", when, row, held, state)
		}
	}
	stands("while the listener's record holds the failed run", "no")

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	if dueMarksHeld(t, rig.Database, rig.Issue) == 0 {
		t.Fatal("the applied copy left no mark of its issue")
	}
	if events := testserver.SettleOwed(t, rig.CheckStatesRig); len(events) != 0 {
		t.Fatalf("the settle before the record's write published %v, want nothing", apitest.EventLines(events))
	}
	stands("before the record's write", "no")

	passed := failed
	passed.CheckRunID, passed.Conclusion = 902, "success"
	settled := record(2, passed)
	records.Set(settled, true, nil)
	payload, err := json.Marshal(cirecord.SummaryOf(settled))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := rig.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: t.Name(), Source: "github", SourceEventID: t.Name(), TraceID: t.Name(),
		Topic: contracts.GithubSubject(owner, repo, "pr.70.checks"), Payload: string(payload), IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the listener settlement: %v", err)
	}
	rig.awaitAcked(t, stored.Sequence, "intake of the listener settlement")
	wantCISuccess(t, "the settle of the listener's settlement", testserver.SettleOwed(t, rig.CheckStatesRig), apitest.EachHeadH1)
}

func TestEventFedCIQueuesAndSupersedesAnOpenHeadWithoutAResultsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.Handler, rig)

	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, 902, "queued", "", apitest.CiRunStartedAt, "")
	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 902, apitest.CiWorkflowPath, "schedule", 902, 1, apitest.CiAttemptStartedAt)
	recorded, err := (*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)).Read(t.Context(), apitest.CiJobRepository, apitest.EachHeadH1)
	if err != nil {
		t.Fatal(err)
	}
	at := delivery.NewestHead{Repo: apitest.CiJobRepository, HeadSHA: apitest.EachHeadH1, Number: 70}
	selected, _ := core.CiSelectForTest(recorded, apiMoveDelivery.CheckStatesSettlerDispatchForTest(rig.Settler), cichecks.Map{}, []string{checkStatesJobB}, true, at)
	if !core.EventAbsenceVerifiedForTest(recorded) || selected[checkStatesJobB].Case != cichecks.CaseAbsent {
		t.Fatalf("ordinary selection with the filtered queued run: %+v, want absent from a complete record", selected[checkStatesJobB])
	}
	testserver.SettleOwed(t, rig)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State == "yes" || row.CiCase == core.CiCaseAbsentForTest {
		t.Fatalf("published state while job B is queued: %+v (held=%t), want the fallback not to count", row, held)
	}
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 903, "completed", "failure", apitest.CiRunCompletedAt)
	requireCheckStatesCIFailure(t, rig, id)
}

// While the write that marks k3's agent result superseded is refused, the settle still marks k4's
// failure and publishes nothing. A counted pass and a counted failure take different write paths.
func TestOneAuthorityThatFailsLeavesTheOtherChecksSuperseded(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			t.Parallel()
			checkIndependentSupersession(t, conclusion)
		})
	}
}

func checkIndependentSupersession(t *testing.T, conclusion string) {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, "lint", 901, "completed", "success", apitest.CiRunCompletedAt)
	fallback := map[string]string{}
	for _, check := range []string{"k3", "k4"} {
		response := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s's result while its job is absent: %d %s", check, response.Code, response.Body.String())
		}
		fallback[check] = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	testserver.SettleOwed(t, rig)
	wantState := func(what, k3, k4 string) {
		t.Helper()
		for check, state := range map[string]string{"k3": k3, "k4": k4} {
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != state {
				t.Fatalf("%s: %s is published as %+v (held=%t), want %s", what, check, row, held, state)
			}
		}
	}
	wantState("while neither job ran", "yes", "yes")

	rig.Exec(t, `create function refuse_k3() returns trigger language plpgsql as $$
		begin
			raise exception 'the mark of k3 is refused';
		end $$`)
	rig.Exec(t, `create trigger refuse_k3_superseded before update of ci_superseded on check_results for each row
		when (new.check_block_id = 'k3') execute function refuse_k3()`)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", conclusion, apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 903, "completed", "failure", apitest.CiRunCompletedAt)
	if events := testserver.SettleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle with one failed authority published %v, want nothing", events)
	}
	wantState("while k3's authority fails", "yes", "yes")
	wantCheckStatesSupersession(t, rig, fallback["k3"], core.CiNeverSupersededForTest)
	wantCheckStatesSupersession(t, rig, fallback["k4"], core.CiSupersededFailureForTest)

	rig.Exec(t, `drop trigger refuse_k3_superseded on check_results`)
	rig.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.Issue)
	events := testserver.SettleOwed(t, rig)
	if conclusion == "success" {
		wantState("once both authorities are read", "yes", "no")
		wantCheckStatesSupersession(t, rig, fallback["k3"], core.CiSupersededPassForTest)
		return
	}
	if len(events) != 2 || len(apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1)) != 1 || len(apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1)) != 1 {
		t.Fatalf("the settle once both authorities are read published %v, want one event of k3 and one of k4", events)
	}
	wantState("once both authorities are read", "no", "no")
}

func TestACISupersessionOfAHolderThatLostItsLeaseIsNotStored(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.Handler, rig)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "completed", "failure", apitest.CiRunCompletedAt)

	held := newHoldOnce(t)
	(*core.CheckStatesHooksAfterMarksForTest(apiMoveDelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = held.Hook
	settled := make(chan [3]bool, 1)
	ctx := poolguard.WithTransactionTracking(t.Context())
	go func() {
		ran, failed, owed := apiMoveDelivery.CheckStatesSettlerSettleForTest(rig.Settler, ctx, rig.Issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	held.await(t, "the former holder's settle")
	pool, lease := rig.Database.Pool, apiMoveDelivery.CheckStatesLeasePrefixForTest+rig.Issue
	dutytest.LoseLease(t, pool, lease)
	if _, err := duty.AdvanceGeneration(t.Context(), pool, lease); err != nil {
		t.Fatalf("the successor's take of the lease: %v", err)
	}
	held.Release()
	if outcome := testwait.Receive(t, "the former holder's settle", settled); outcome != [3]bool{false, true, false} {
		t.Fatalf("the former holder's settle answered ran, failed, owed = %v, want a settle its refused write ended", outcome)
	}
	wantCheckStatesSupersession(t, rig, id, core.CiNeverSupersededForTest)
	requireCheckStatesCIFailure(t, rig, id)
}

func recordCheckStatesFallback(t *testing.T, handler http.Handler, rig *testserver.CheckStatesRig) string {
	t.Helper()
	response := testserver.RecordResult(t, handler, rig.Issue, apitest.ResultBody("k4", "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result while job B is absent: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	testserver.SettleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, core.CiNeverSupersededForTest)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "yes" || row.CiCase != "" {
		t.Fatalf("published state before job B appears: %+v (held=%t), want a pass from the verified absence", row, held)
	}
	return id
}

func wantCheckStatesSupersession(t *testing.T, rig *testserver.CheckStatesRig, id string, want core.CiSupersessionForTest) {
	t.Helper()
	var value int16
	if err := rig.Database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id=$1::uuid`, id).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if got := core.CiSupersessionForTest(value); got != want {
		t.Fatalf("stored supersession=%d, want %d", got, want)
	}
}

func requireCheckStatesCIFailure(t *testing.T, rig *testserver.CheckStatesRig, id string) {
	t.Helper()
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatal("the CI delivery left no mark for the open head")
	}
	testserver.SettleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, core.CiSupersededFailureForTest)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != apiMoveDelivery.CiCaseFailureForTest {
		t.Errorf("published state after job B: %+v (held=%t), want the CI failure", row, held)
	}
}

// TestTheSettlerReadsUnreadOnlyTheNamesAGapTouches: k3 names job A and k4 job B, and #70 is open
// at H1. Dispatch's CI record holds job A's success in a whole suite of its own, and job B's
// success in suite 9002, which it holds no completion of: a gap of that suite, which touches the
// names of its runs and every name the head does not hold, job A's not among them. The settle
// publishes k3 yes from job A's run and k4 unknown for read_failed, its detail naming suite 9002.
// Once the suite's workflow run and completion land, their batch marks ACME-1, and the settle
// publishes k4 yes and leaves k3 as it was. Mutant: the gap read as a mark of the whole head (k3
// unknown for read_failed too).
func TestTheSettlerReadsUnreadOnlyTheNamesAGapTouches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, 9002, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	events := testserver.SettleOwed(t, rig)
	wantCISuccess(t, "job A's run, which no gap touches", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	apitest.WantEvents(t, "job B's run in a suite the record holds no completion of", apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1),
		apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	answers, err := apiMoveDelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
		*core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: apitest.EachHeadH1, PullRequests: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob), apitest.StateCheckBlock("k4", checkStatesJobB)}}))
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	if ci := core.CheckStateCICiOfForTest(answers["k3"]); ci.Case != "success" {
		t.Fatalf("k3 reads %s/%s %q, want job A's success", ci.State, ci.Case, ci.Detail)
	}
	if ci := core.CheckStateCICiOfForTest(answers["k4"]); ci.State != model.CIStateUnread || ci.Case != core.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "9002") {
		t.Fatalf("k4 reads %s/%s %q, want unread for read_failed naming suite 9002", ci.State, ci.Case, ci.Detail)
	}

	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 9002, ".github/workflows/integration.yaml", "pull_request", 79002, 1, apitest.CiAttemptStartedAt)
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatalf("the batch of suite 9002's completion left no mark of %s", rig.Issue)
	}
	events = testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "suite 9002's completion landed", apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1), apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if k3 := apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1); len(k3) != 0 {
		t.Fatalf("suite 9002's completion moved k3: %v, want it as it was", apitest.EventLines(k3))
	}
}

// TestTheSettlerReadsEveryCheckUnreadAtAHeadWithNoRow: k3 names job A and k4 job B, and #70 is
// open at H1, of which Dispatch's CI record holds no row: no GitHub delivery, repair or backfill
// answer of its CI has reached Dispatch. The settle publishes k3 and k4 unknown for read_failed,
// each detail saying the record holds no row of the head, and leaves no mark, since no read failed:
// the lane's first batch at H1 marks the issue. That batch, job A's success, marks ACME-1, and the
// settle publishes k3 yes and k4 no for absent: a head the record holds names no run of job B.
// Mutant: a head with no row read as a head with no runs (k3 and k4 no for absent at once).
func TestTheSettlerReadsEveryCheckUnreadAtAHeadWithNoRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	events := testserver.SettleOwed(t, rig)
	for _, check := range []string{"k3", "k4"} {
		at := apitest.EventsOfCheck(events, check, apitest.EachHeadH1)
		apitest.WantEvents(t, check+" at a head with no row", at, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
		if at[0].Payload.CICase != core.CiCaseReadFailedForTest {
			t.Fatalf("%s at a head with no row has ci_case %q, want %s", check, at[0].Payload.CICase, core.CiCaseReadFailedForTest)
		}
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the settle of a head with no row left %d marks of %s, want none: no read failed", left, rig.Issue)
	}
	answers, err := apiMoveDelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
		*core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: apitest.EachHeadH1, PullRequests: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob), apitest.StateCheckBlock("k4", checkStatesJobB)}}))
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	for _, check := range []string{"k3", "k4"} {
		if ci := core.CheckStateCICiOfForTest(answers[check]); ci.State != model.CIStateUnread || ci.Case != core.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "no row") {
			t.Fatalf("%s reads %s/%s %q, want unread for read_failed saying the record holds no row of H1", check, ci.State, ci.Case, ci.Detail)
		}
	}

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatalf("the lane's first batch at H1 left no mark of %s", rig.Issue)
	}
	events = testserver.SettleOwed(t, rig)
	wantCISuccess(t, "job A's success", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	apitest.WantEvents(t, "job B, which the head does not hold", apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1), apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); row.CiCase != core.CiCaseAbsentForTest {
		t.Fatalf("k4 at H1 has ci_case %q once the head holds a row, want %s", row.CiCase, core.CiCaseAbsentForTest)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// whose head is the fork's commit (head_repo and read_via the rig's repository) is settled by the
// row's own key, while its CI record, where Dispatch holds none of the head under the parent, is the
// fork's, under the commit's repository:
//
//   - a: a batch of the CI lane at the fork's commit marks the issue the parent's row is attributed
//     to, through the row's head repository (check_states_owe_commit), and the settle publishes k3
//     yes at the subject, the fork's commit, naming the parent's pull request;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the batch's mark reads no head repository (no mark, k3 stays unknown); the former heads'
// statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); a subject's pull request carries no row key (b).
func TestAParentHeadsSettleReadsItsRowByItsOwnKey(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, parent, 70, eachHeadH3, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $2, head_repo = $2, head_repo_id = 4242 where repo = $1 and number = 70`, parent, apitest.CiJobRepository)
	apitest.WantEvents(t, "the fork's commit with no row", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", eachHeadH3), apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "unknown", Reason: "read_failed"})

	t.Run("a a batch at the fork's commit", func(t *testing.T) {
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 961, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
			t.Fatalf("the batch at %s's commit left no mark of %s, whose %s#70 has its head there", apitest.CiJobRepository, rig.Issue, parent)
		}
		events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", eachHeadH3)
		wantCISuccess(t, "the fork's success", events, eachHeadH3)
		if events[0].Payload.Repo != apitest.CiJobRepository || !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
			t.Fatalf("k3's event names %s %v, want the fork's %s and the parent's #70", events[0].Payload.Repo, events[0].Payload.PullRequests, apitest.CiJobRepository)
		}
	})

	t.Run("b the former heads of an open parent pull request", func(t *testing.T) {
		const formerH5 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
		rig.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, parent, formerH5)

		subjects, err := core.CheckStateSubjectsForTest(t.Context(), apiMoveDelivery.CheckStatesSettlerPoolForTest(rig.Settler), []delivery.AttributedHead{{
			Repo: parent, HeadRepo: apitest.CiJobRepository, Number: 70, HeadSHA: eachHeadH3, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		want := map[string]struct {
			pull    core.CheckStatePullRequestForTest
			current bool
		}{
			formerH5:   {*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: true, RowRepo: parent}), false},
			eachHeadH3: {*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: false, RowRepo: parent, OrdinaryRepo: parent}), true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[core.CheckStateSubjectHeadForTest(&subject)]
			if !held || seen[core.CheckStateSubjectHeadForTest(&subject)] || core.CheckStateSubjectRepoForTest(&subject) != apitest.CiJobRepository || core.CheckStateSubjectCurrentForTest(&subject) != wanted.current ||
				len(core.CheckStateSubjectPullRequestsForTest(&subject)) != 1 || core.CheckStateSubjectPullRequestsForTest(&subject)[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, eachHeadH3, formerH5, apitest.CiJobRepository, wanted.pull, wanted.current)
			}
			seen[core.CheckStateSubjectHeadForTest(&subject)] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, eachHeadH3, formerH5)
		}
	})
}

// TestTheSettlerReadsSharedCIOnce: #70 of the rig's repository and #70 of its parent,
// acme-upstream/widgets, whose head is the fork's, are open at one commit H1 and attributed to
// ACME-1, so one subject, the fork's commit, holds two pull request rows of one number. The settle
// asks the parent's CI record for a fact of H1 once, finds none, reads the fork's once
// (NewestHead.CIRecordRepo), and publishes k3 at H1 yes, naming #70 once. Mutants: a read for each
// pull request row (a record read twice); a head's pull requests not folded by number ([70 70]).
func TestTheSettlerReadsSharedCIOnce(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, parent, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, apitest.CiJobRepository, parent)

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	counting := &readsByRepository{reader: cievents.StoreReader{Queryer: rig.Database.Pool}, reads: map[string]int{}}
	(*apiMoveDelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = counting
	events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)

	if want := map[string]int{parent: 1, apitest.CiJobRepository: 1}; !maps.Equal(counting.held(), want) {
		t.Errorf("settling the shared head read the CI records %v, want %v", counting.held(), want)
	}
	wantCISuccess(t, "k3 at the shared head", events, apitest.EachHeadH1)
	if !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
		t.Errorf("k3's event at the shared head names the pull requests %v, want [70]", events[0].Payload.PullRequests)
	}
}

func TestTheSettlerReadsTheCIOfPullRequestsTheCheckAppliesTo(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	for _, scope := range []struct {
		name, attrs string
		want        stateAt
	}{
		{"unqualified branch", ` branches="legion/work"`, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}},
		{"no branch restriction", "", stateAt{state: "no", reason: "fail", ciCase: apiMoveDelivery.CiCaseFailureForTest}},
	} {
		t.Run(scope.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`+scope.attrs, "The unit tests pass."))
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			apitest.WriteHead(t, rig.Database, parent, 70, apitest.EachHeadH1, "open", rig.Issue)
			rig.Exec(t, `update pull_request_heads set head_ref = 'legion/work' where number = 70 and repo in ($1, $2)`, apitest.CiJobRepository, parent)
			rig.Exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, apitest.CiJobRepository, parent)
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
			rig.Ci.Webhook(parent, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)

			testserver.SettleOwed(t, rig)
			wantPublished(t, scope.name, rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, scope.want)
		})
	}
}

type readsByRepository struct {
	reader cievents.Reader
	mu     sync.Mutex
	reads  map[string]int
}

func (r *readsByRepository) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	r.mu.Lock()
	r.reads[repo]++
	r.mu.Unlock()
	return r.reader.Read(ctx, repo, sha)
}

func (r *readsByRepository) held() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.reads)
}

func TestCheckStatesSwitchAndRollbackUseOnlyTheSelectedCIRecord(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithTwoJobs, apitest.CheckStatesRigOptions{})
	pool := rig.Database.Pool
	ctx := t.Context()
	const generation = int64(1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 900, "completed", "success", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "failure", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "completed", "success", apitest.CiRunCompletedAt)
	wantLegacy := func(phase string) {
		t.Helper()
		wantPublished(t, phase, rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
		wantPublished(t, phase, rig, "k4", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseAbsentForTest})
	}
	testserver.SettleOwed(t, rig)
	wantLegacy("before the switch")

	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("switch without a full backfill: %v, want refusal", err)
	}
	rig.Exec(t, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		select $2, 0, stream_epoch, stream_seq, now(), now() from ci_lane_controls where generation = $1
		on conflict (durable, worker) do update set stream_epoch = excluded.stream_epoch`, generation, envoybustest.DispatchCIDurable)
	if err := cievents.RecordFullBackfill(ctx, pool, generation, envoybustest.DispatchCIDurable); err != nil {
		t.Fatalf("seed the backfill against the legacy cursor: %v", err)
	}
	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("a matching legacy cursor cannot prove the dedicated notification intake's progress: %v", err)
	}
	switchTo := func(next int64) {
		t.Helper()
		rig.Exec(t, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
			select $2, 0, stream_epoch, stream_seq, now(), now() from ci_lane_controls where generation = $1
			on conflict (durable, worker) do update set stream_epoch = excluded.stream_epoch, last_applied_seq = excluded.last_applied_seq,
				last_applied_published_at = excluded.last_applied_published_at, last_commit_at = excluded.last_commit_at`, next, cievidence.NotificationsDurable)
		if err := cievents.RecordFullBackfill(ctx, pool, next, cievidence.NotificationsDurable); err != nil {
			t.Fatalf("record the completed backfill for generation %d: %v", next, err)
		}
		if err := cievents.SetServing(ctx, pool, next, true); err != nil {
			t.Fatalf("switch to event evidence for generation %d: %v", next, err)
		}
	}
	switchTo(generation)
	testserver.SettleOwed(t, rig)
	wantPublished(t, "after the switch", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "no", reason: "fail", ciCase: apiMoveDelivery.CiCaseFailureForTest})
	wantPublished(t, "after the switch", rig, "k4", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})

	if err := cievents.SetServing(ctx, pool, generation, false); err != nil {
		t.Fatalf("roll back to legacy evidence: %v", err)
	}
	testserver.SettleOwed(t, rig)
	wantLegacy("after rollback")

	rig.Exec(t, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (2, 'activate', 'second-activation', 'test', $1, 1, 1, 'lane-control:2:second-activation', '{}')`,
		apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Hour))
	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("switch using the old generation: %v, want refusal", err)
	}
	switchTo(2)
	testserver.SettleOwed(t, rig)
	for _, check := range []string{"k3", "k4"} {
		wantPublished(t, "after switching to the new generation without coverage at H1", rig,
			check, apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "unknown", reason: "read_failed", ciCase: core.CiCaseReadFailedForTest})
	}
}

type countingCIRecords struct {
	records interface {
		Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error)
	}
	reads atomic.Int32
}

func (c *countingCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	c.reads.Add(1)
	return c.records.Head(ctx, owner, repo, number, sha)
}

func fixtureListenerCheckRuns(t *testing.T) map[uint64]map[string]any {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatalf("read the listener's rules fixture: %v", err)
	}
	var fixture struct {
		CheckRuns []map[string]any `json:"checkRuns"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the listener's rules fixture: %v", err)
	}
	runs := map[uint64]map[string]any{}
	for _, run := range fixture.CheckRuns {
		if built, ok := run["name"].(map[string]any); ok {
			times, _ := built["times"].(float64)
			repeat, _ := built["repeat"].(string)
			then, _ := built["then"].(string)
			run["name"] = strings.Repeat(repeat, int(times)) + then
		}
		id, _ := run["id"].(float64)
		runs[uint64(id)] = run
	}
	return runs
}

// Each case of what the listener's record holds of a check CI proves at a head gives its
// state there, read through the settler's one read of CI (checkStatesCIAt) and a real reader of
// the listener's bucket (cistore.WithSettlerLookup), with each record the listener's own store
// wrote, but the two that no writer of this module writes, which are put under the head's key: a
// read that failed (the bus closed, a record that does not decode, one that names another head)
// answers an error and no states; an overflowed record is unknown for read_failed and settles; no record,
// at a current head and at a former one, is unknown for read_failed, its detail saying the bucket
// holds no record; a record without the job's run is no for absent; a run queued or in progress,
// and a rerun in progress after a success, no for not_completed; success yes of the role ci, also
// at a former head whose record holds no facts of the run's one suite, which cannot change the
// answer there; neutral, skipped and cancelled no for no_result; each failing conclusion no for
// fail, under its own word, and a conclusion the event's cases do not list under failure. The
// expiry of every record a read found comes back by pull request, the overflow's included, which
// carries the expiry of each key it matched. Then: one run copied
// onto two pull requests at one commit with no time, completed in one and in progress in the
// other, either way round and read in either order, is yes once; the two names of the listener's
// rules fixture past 2,048 runes are found under the key the listener cut them to; a `ci_check`
// padded with blanks is the run it names, and one of blanks alone is no check of CI's; of two
// blocks that name one job, the one holding a recorded result is an ordinary check, decided by
// that result, while the other is CI's; and a `ci_check` naming the merge bot's run or the merge
// window's is an ordinary check, never proved by that run, beside a check of the same head that is.
//
// What the settle does with its marks in each case (the overflow settles them; a read that failed
// deletes the marks it read and inserts a retry mark with failures 1, due 30 s on) is the
// settler's, and the subtest at the test's end holds it (ciRecordCasesSettle); the rows hold the
// answer the settle reads to choose (ciReadSettles). The settle's subtest fails at a settler that
// appends no check.state_changed: the state it waits for never comes.
func TestEachCIRecordCaseGivesItsStateInLegacyMode(t *testing.T) {
	t.Parallel()
	r := apitest.NewListenerCIRig(t)
	const owner, repo = "acme", "widgets"
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	unit := func(results ...displaymodel.CheckResult) []displaymodel.CheckBlock {
		return []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", "acme-unit", results...)}
	}
	readFailed := ciStateWant{state: model.PassStandsUnknown, reason: model.PassSubjectReasonReadFailed, ciCase: "read_failed", proved: true}
	no := func(reason, ciCase string) ciStateWant {
		return ciStateWant{state: model.PassStandsNo, reason: reason, ciCase: ciCase, proved: true}
	}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{core.CiResultRoleForTest}, proved: true}
	current := func(numbers ...int) []core.CheckStatePullRequestForTest {
		prs := make([]core.CheckStatePullRequestForTest, len(numbers))
		for index, number := range numbers {
			prs[index] = *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})
		}
		return prs
	}
	type expiryWant func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest
	none := func(string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest { return nil }
	type row struct {
		name       string
		sha        string
		prs        []core.CheckStatePullRequestForTest
		pullChecks []workflowstore.PullCheckScope
		checks     []displaymodel.CheckBlock
		write      func(sha string)
		reader     *cirecord.Reader
		want       map[string]ciStateWant
		failed     bool
		settles    bool
		expiry     expiryWant
		detail     string
	}
	sharedOverflow := row{
		name:  "an overflowed record shared by a current and former head",
		prs:   []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5, RowRepo: "upstream/widgets", IsFormer: true})},
		write: func(sha string) { r.Overflow(owner, repo, 5, sha) },
		want:  map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest {
			expires := r.ExpiresAt(owner, repo, 5, sha)
			return map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{
				*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 5}):                           *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires}),
				*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: "upstream/widgets", Number: 5}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires, IsFormer: true}),
			}
		},
	}
	branchScopedOverflow := sharedOverflow
	branchScopedOverflow.name = "an overflowed record shared with a former head outside the check's branch scope"
	branchScopedOverflow.sha = apitest.CiRecordSHA(405)
	branchScopedOverflow.pullChecks = []workflowstore.PullCheckScope{{Number: 5, Checks: []string{"k3"}}}
	down := testnats.Connect(t, r.Uri)
	closed := r.Open(down)
	rows := []row{
		{name: "the bus does not answer", prs: current(1), write: func(string) {}, reader: closed,
			failed: true, expiry: none},
		{name: "a record that does not decode", prs: current(2), write: func(sha string) { r.Put(owner, repo, 2, sha, "not a record") },
			failed: true, expiry: none},
		{name: "a record that names another head", prs: current(3), write: func(sha string) {
			r.Put(owner, repo, 3, sha, `{"owner":"acme","repo":"widgets","number":"4","sha":"`+sha+`","checks":{},"suites":{}}`)
		}, failed: true, expiry: none},
		sharedOverflow,
		branchScopedOverflow,
		{name: "an overflowed record beside a later success under another spelling", prs: current(6), write: func(sha string) {
			r.Overflow("Acme", "Widgets", 6, sha)
			r.Webhook(owner, repo, 6, sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest {
			return map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 6}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: r.ExpiresAt("Acme", "Widgets", 6, sha), Latest: r.ExpiresAt(owner, repo, 6, sha), MultiKey: true})}
		}},
		{name: "no record at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "no record at a former head", prs: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 8, IsFormer: true})}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "a success at a former head", prs: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 9, IsFormer: true})}, write: func(sha string) {
			r.Webhook(owner, repo, 9, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest {
			expires := r.ExpiresAt(owner, repo, 9, sha)
			return map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 9}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires, IsFormer: true})}
		}},
		{name: "a success at a former head whose record holds no facts of its suite", prs: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 13, IsFormer: true})},
			write: func(sha string) {
				r.ActionsRun(owner, repo, 13, sha, "acme-unit", 130, 1300, "completed", "success", at, at)
			},
			want: map[string]ciStateWant{"k3": yes}, settles: true},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.Webhook(owner, repo, 10, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}, settles: true, expiry: func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest {
			expires := r.ExpiresAt(owner, repo, 10, sha)
			return map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 10}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires})}
		}},
		{name: "a rerun in progress after a success", prs: current(11), write: func(sha string) {
			r.Webhook(owner, repo, 11, sha, "acme-unit", 110, "completed", "success", at)
			r.Webhook(owner, repo, 11, sha, "acme-unit", 111, "in_progress", "", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "not_completed")}, settles: true},
		{name: "a conclusion the event's cases do not list", prs: current(12), write: func(sha string) {
			r.Webhook(owner, repo, 12, sha, "acme-unit", 120, "completed", "a_conclusion_github_adds_later", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonFail, "failure")}, settles: true},
	}
	for index, run := range []struct{ status, conclusion string }{
		{"queued", ""}, {"in_progress", ""}, {"completed", "success"},
		{"completed", "neutral"}, {"completed", "skipped"}, {"completed", "cancelled"},
		{"completed", "failure"}, {"completed", "timed_out"}, {"completed", "action_required"}, {"completed", "startup_failure"}, {"completed", "stale"},
	} {
		number := 20 + index
		want := no(model.PassSubjectReasonFail, run.conclusion)
		switch run.conclusion {
		case "":
			want = no(model.PassSubjectReasonNoResult, "not_completed")
		case "success":
			want = yes
		case "neutral", "skipped", "cancelled":
			want = no(model.PassSubjectReasonNoResult, run.conclusion)
		}
		rows = append(rows, row{name: "a run " + run.status + " " + run.conclusion, prs: current(number), write: func(sha string) {
			r.Webhook(owner, repo, number, sha, "acme-unit", uint64(number), run.status, run.conclusion, at)
		}, want: map[string]ciStateWant{"k3": want}, settles: true})
	}
	for index, order := range []struct {
		name      string
		completed int
		prs       []core.CheckStatePullRequestForTest
	}{
		{"#41 completed, read #40 first", 41, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"#41 completed, read #41 first", 41, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
		{"#40 completed, read #40 first", 40, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"#40 completed, read #41 first", 40, []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
	} {
		sha := fmt.Sprintf("%040d", 400+index)
		rows = append(rows, row{name: "one run with no time at a commit two pull requests share, " + order.name, sha: sha, prs: order.prs, write: func(sha string) {
			for _, number := range []int{40, 41} {
				if number == order.completed {
					r.Webhook(owner, repo, number, sha, "acme-unit", 4000, "completed", "success", "")
				} else {
					r.Webhook(owner, repo, number, sha, "acme-unit", 4000, "in_progress", "", "")
				}
			}
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest {
			return map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{
				*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 40}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: r.ExpiresAt(owner, repo, 40, sha), Latest: r.ExpiresAt(owner, repo, 40, sha), IsFormer: true}),
				*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: 41}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: r.ExpiresAt(owner, repo, 41, sha), Latest: r.ExpiresAt(owner, repo, 41, sha)}),
			}
		}})
	}
	long := fixtureListenerCheckRuns(t)
	failedName, passedName := long[130]["name"].(string), long[131]["name"].(string)
	if !strings.HasPrefix(passedName, failedName[:2048]) || contracts.CheckNameKey(failedName) == failedName {
		t.Fatalf("the fixture's runs 130 and 131 are not two names past 2,048 runes that share their first 2,048")
	}
	rows = append(rows,
		row{name: "two names past 2,048 runes that share their first 2,048", prs: current(50),
			checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k-long-a", failedName), apitest.StateCheckBlock("k-long-b", passedName)},
			write: func(sha string) {
				for _, id := range []uint64{130, 131} {
					object := long[id]
					object["head_sha"] = sha
					object["check_suite"] = map[string]any{"id": float64(id)}
					observation, ok := contracts.GithubCIObservation("check_run", object, owner, repo, "50")
					if !ok {
						t.Fatalf("the fixture's run %d maps to no observation", id)
					}
					r.RecordRun(observation)
					r.WorkflowRun(owner, repo, 50, sha, id, apitest.CiWorkflowPath, "pull_request", id, 1, apitest.CiAttemptStartedAt)
				}
			},
			want: map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}, settles: true},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k-padded", "  acme-unit  "),
				apitest.StateCheckBlock("k-blank", "   ", apitest.PlacedResult("k-blank", "tester", "pass", apitest.CiRecordSHA(51))),
			},
			write: func(sha string) { r.Webhook(owner, repo, 51, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}, settles: true},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k-recorded", "acme-unit", apitest.PlacedResult("k-recorded", "tester", "fail", apitest.CiRecordSHA(52))),
				apitest.StateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.Webhook(owner, repo, 52, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}, settles: true},
		row{name: "a ci_check naming the merge bot's run or the window's", prs: current(53),
			checks: []displaymodel.CheckBlock{
				apitest.StateCheckBlock("k3", "acme-unit"),
				apitest.StateCheckBlock("k-bot", checknames.MergeBotCheck),
				apitest.StateCheckBlock("k-window", checknames.MergeWindowCheck),
			},
			write: func(sha string) {
				r.Webhook(owner, repo, 53, sha, "acme-unit", 530, "completed", "success", at)
				r.Webhook(owner, repo, 53, sha, checknames.MergeBotCheck, 531, "completed", "success", at)
				r.Webhook(owner, repo, 53, sha, checknames.MergeWindowCheck, 532, "completed", "failure", at)
			},
			want: map[string]ciStateWant{"k3": yes, "k-bot": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
				"k-window": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult}}, settles: true},
	)
	down.Close()

	for _, row := range rows {
		sha := row.sha
		if sha == "" {
			sha = apitest.CiRecordSHA(core.CheckStatePullRequestNumberForTest(&row.prs[0]))
		}
		row.write(sha)
		checks := row.checks
		if checks == nil {
			checks = unit()
		}
		reader := row.reader
		if reader == nil {
			reader = r.Reader
		}
		head := *core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{Repo: owner + "/" + repo, Sha: sha, Checks: checks, PullRequests: row.prs})
		head.PullChecks = row.pullChecks
		answers, expiry, _, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), reader, head)
		if failed := err != nil; failed != row.failed || apiMoveDelivery.CiReadSettlesForTest(err) != row.settles {
			t.Fatalf("%s: the read answered %v, want failed %t and settled %t", row.name, err, row.failed, row.settles)
		}
		if row.settles && row.failed {
			var overflow *cirecord.OverflowError
			if !errors.As(err, &overflow) {
				t.Fatalf("%s: the read answered %v, want a *cistore.OverflowError", row.name, err)
			}
			for _, pr := range row.prs {
				key := *apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: core.CheckStatePullRequestRowRepoForTest(&pr), Number: core.CheckStatePullRequestNumberForTest(&pr)})
				want := *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: overflow.ExpiresAt, Latest: overflow.LastExpiresAt, MultiKey: overflow.MultiKey, IsFormer: core.CheckStatePullRequestIsFormerForTest(&pr)})
				if got, held := apiMoveDelivery.CiExpiryByPRForTest(&expiry)[key]; !held || got != want {
					t.Fatalf("%s: the read's expiry of %s#%d is %+v (held %t), want the overflow's %+v", row.name, core.CheckStatePullRequestRowRepoForTest(&pr), core.CheckStatePullRequestNumberForTest(&pr), got, held, want)
				}
			}
		}
		if row.expiry != nil {
			if want := row.expiry(sha); !sameExpiry(apiMoveDelivery.CiExpiryByPRForTest(&expiry), want) {
				t.Fatalf("%s: the read's expiry is %+v, want %+v", row.name, apiMoveDelivery.CiExpiryByPRForTest(&expiry), want)
			}
		}
		if row.failed && !row.settles {
			place := owner + "/" + repo + " #" + strconv.Itoa(core.CheckStatePullRequestNumberForTest(&row.prs[0])) + " at " + sha
			if len(answers) != 0 || strings.Count(err.Error(), place) != 1 {
				t.Fatalf("%s: the read answered %d states and %v, want no states and one error that names %s", row.name, len(answers), err, place)
			}
			continue
		}
		for _, check := range checks {
			answer, proved := answers[check.BlockID]
			got := stateOfCheck(check, head, answer, proved)
			want := row.want[check.BlockID]
			if got.state != want.state || got.reason != want.reason || got.ciCase != want.ciCase || got.proved != want.proved || !slices.Equal(got.roles, want.roles) {
				t.Fatalf("%s: %s is %+v, want %+v (the read: %+v)", row.name, check.BlockID, got, want, core.CheckStateCICiForTest(&answer))
			}
		}
		if row.detail != "" {
			if answer := answers["k3"]; core.CheckStateCICiForTest(&answer) == nil || !strings.Contains(core.CheckStateCICiForTest(&answer).Detail, row.detail) {
				t.Fatalf("%s: k3 reads %+v, want a detail holding %q", row.name, core.CheckStateCICiForTest(&answer), row.detail)
			}
		}
		if len(answers) != countProved(row.want) {
			t.Fatalf("%s: the read answered %d checks, want %d", row.name, len(answers), countProved(row.want))
		}
	}
	t.Run("what a settle does with the marks it read", listenerCIRecordCasesSettle)
}

func sameExpiry(got, want map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest) bool {
	if len(got) != len(want) {
		return false
	}
	for key, w := range want {
		g, held := got[key]
		if !held || !apiMoveDelivery.PrExpiryEarliestForTest(&g).Equal(apiMoveDelivery.PrExpiryEarliestForTest(&w)) || !apiMoveDelivery.PrExpiryLatestForTest(&g).Equal(apiMoveDelivery.PrExpiryLatestForTest(&w)) || apiMoveDelivery.PrExpiryMultiKeyForTest(&g) != apiMoveDelivery.PrExpiryMultiKeyForTest(&w) || apiMoveDelivery.PrExpiryIsFormerForTest(&g) != apiMoveDelivery.PrExpiryIsFormerForTest(&w) {
			return false
		}
	}
	return true
}

// TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings is the settler's half of cistore's
// test of the same name: #90 is open at H1 under acme/widgets, and the record of its run is under
// acme/widgets, put first, and under Acme/Widgets, put later. The first settle stores the later
// key's expiry, its put and the bucket's hour, as the pull request's ci_record_expires_at, and,
// the head's records being under two keys, of which the first can go while the second stays,
// leaves one mark due a second after the first key's expiry. It fails at a settler that appends no
// check.state_changed: the states it waits for never come.
// If this test fails because it is brittle, delete it.
func TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	rig.Listener.Webhook("acme", "widgets", 90, apitest.EachHeadH1, apitest.CheckStatesJob, 7, "completed", "success", "2026-12-01T09:00:00Z")
	rig.Listener.Webhook("Acme", "Widgets", 90, apitest.EachHeadH1, "lint", 9, "completed", "success", "2026-12-01T09:00:00Z")
	earliest, latest := rig.Listener.ExpiresAt("acme", "widgets", 90, apitest.EachHeadH1), rig.Listener.ExpiresAt("Acme", "Widgets", 90, apitest.EachHeadH1)
	if !earliest.Before(latest) {
		t.Fatalf("the two keys expire at %s and %s, want the first before the second", earliest, latest)
	}
	apitest.WriteHead(t, rig.Database, "acme/widgets", 90, apitest.EachHeadH1, "open", rig.Issue)
	wantEventSet(t, "#90 at H1", testserver.SettleOwed(t, rig),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	var stored time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select ci_record_expires_at from pull_request_heads where repo = 'acme/widgets' and number = 90`).Scan(&stored); err != nil || !stored.Equal(latest.Truncate(time.Microsecond)) {
		t.Fatalf("#90's ci_record_expires_at is %s (%v), want %s, the later key's expiry", stored, err, latest)
	}
	var due time.Time
	var marks int
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select count(*), coalesce(max(due_at), 'epoch') from check_states_owed where issue_key = $1`, rig.Issue).Scan(&marks, &due); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.Issue, err)
	}
	if want := earliest.Add(time.Second); marks != 1 || due.Sub(want).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, the last due at %s; want one, due at %s, a second after the first key expires", rig.Issue, marks, due, want)
	}
}

func listenerCIRecordCasesSettle(t *testing.T) {
	t.Parallel()
	owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
	for _, row := range []struct {
		name  string
		write func(rig *testserver.CheckStatesRig)
		retry bool
	}{
		{"an overflowed record", func(rig *testserver.CheckStatesRig) { rig.Listener.Overflow(owner, name, 70, apitest.EachHeadH1) }, false},
		{"a record that names another head", func(rig *testserver.CheckStatesRig) {
			rig.Listener.Put(owner, name, 70, apitest.EachHeadH1, `{"owner":"`+owner+`","repo":"`+name+`","number":"71","sha":"`+apitest.EachHeadH1+`","checks":{},"suites":{}}`)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
			row.write(rig)
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			read := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
			began := testserver.DatabaseNow(t, rig.Database.Pool)
			var want []apitest.StateWant
			if !row.retry {
				want = []apitest.StateWant{{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"}}
			}
			apitest.WantEvents(t, row.name, apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), want...)
			ended := testserver.DatabaseNow(t, rig.Database.Pool)
			if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); held == row.retry {
				t.Fatalf("%s: k3 at H1 has a published state: %t, want %t", row.name, held, !row.retry)
			}
			left := apitest.MarksHeld(t, rig.Database, rig.Issue)
			for _, mark := range left {
				if slices.Contains(read, mark.Id) {
					t.Fatalf("%s: the settle kept the mark %d it read, want each mark it read deleted", row.name, mark.Id)
				}
			}
			switch {
			case !row.retry && len(left) != 0:
				t.Fatalf("%s: the settle left the marks %+v, want none", row.name, left)
			case row.retry:
				apitest.WantRetryDuring(t, left, began, ended, (*core.CheckStatesScheduleRetryForTest(apiMoveDelivery.CheckStatesSettlerScheduleForTest(rig.Settler))))
			}
		})
	}
}

// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHeadInLegacyMode: ACME-1 holds acme/widgets#70 and
// acme/gadgets#70, open at one commit S. A subject's own run decides it, and another repository's
// result at S counts there only where a pass and a fail meet: with a success in acme/widgets and a
// run in progress in acme/gadgets, the settler publishes k3 yes in acme/widgets and no for
// not_completed in acme/gadgets, while the results route, which counts every repository's derived
// result at S, answers yes at both; with a success beside a failure both answer unknown for
// pass_and_fail at both; with a failure beside a run in progress, the settler publishes no for
// fail and no for not_completed, and the route no for fail at both. The settler's stand-in is asked
// nothing. It fails where no settler stores a state: it compares the states stored, not their
// events, so a settler that appends no check.state_changed passes it.
func TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHeadInLegacyMode(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	completed := func(id int64, conclusion string) map[string]any {
		return apitest.CompletedRun(id, apitest.CheckStatesJob, conclusion)
	}
	for _, row := range []struct {
		name                     string
		widgetsRun, gadgetsRun   map[string]any
		settlerWidgets, settlerG stateAt
		routeWidgets, routeG     stateAt
	}{
		{
			name:       "a success beside a run in progress",
			widgetsRun: completed(910, "success"), gadgetsRun: apitest.PendingRun(911, apitest.CheckStatesJob, "in_progress"),
			settlerWidgets: stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}},
			routeG:         stateAt{state: "yes", ciCase: core.CiCaseNotCompletedForTest, roles: []string{core.CiResultRoleForTest}},
		},
		{
			name:       "a success beside a failure",
			widgetsRun: completed(912, "success"), gadgetsRun: completed(913, "failure"),
			settlerWidgets: stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			settlerG:       stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
			routeWidgets:   stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			routeG:         stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
		},
		{
			name:       "a failure beside a run in progress",
			widgetsRun: completed(914, "failure"), gadgetsRun: apitest.PendingRun(915, apitest.CheckStatesJob, "in_progress"),
			settlerWidgets: stateAt{state: "no", reason: "fail", ciCase: "failure"},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: core.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: core.CiCaseNotCompletedForTest},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
			rig.Exec(t, `update projects set default_repo = $1 where key = $2`, widgets, apitest.CiJobProject)
			route, github := newLegacyRouteServer(t, rig)
			for _, at := range []struct {
				repo string
				run  map[string]any
			}{{widgets, row.widgetsRun}, {gadgets, row.gadgetsRun}} {
				apitest.WriteHead(t, rig.Database, at.repo, 70, apitest.EachHeadH1, "open", rig.Issue)
				owner, name, _ := strings.Cut(at.repo, "/")
				status, _ := at.run["status"].(string)
				conclusion, _ := at.run["conclusion"].(string)
				observed := ""
				if status == "completed" {
					observed = apitest.CiRunCompletedAt
				}
				rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, uint64(at.run["id"].(int64)), status, conclusion, observed)
				github.Set(at.repo, apitest.EachHeadH1, at.run)
			}
			testserver.SettleOwed(t, rig)
			wantPublished(t, row.name, rig, "k3", widgets, apitest.EachHeadH1, row.settlerWidgets)
			wantPublished(t, row.name, rig, "k3", gadgets, apitest.EachHeadH1, row.settlerG)
			subjects := routeSubjects(t, route, rig.Issue, "k3", widgets)
			for repo, want := range map[string]stateAt{widgets: row.routeWidgets, gadgets: row.routeG} {
				subject, held := subjects[repo+"@"+apitest.EachHeadH1]
				if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !held || !got.same(want) {
					t.Fatalf("%s: the results route answers k3 at %s %s (held %v), want %s", row.name, repo, got, held, want)
				}
			}
		})
	}
}

const (
	settledH5 = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	settledH6 = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	settledH7 = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	settledH8 = "b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8"
)

type ciSettlementRig struct {
	*checkStatesIntakeRig
	stopSummary func()
}

func newCISettlementRig(t *testing.T, verification string) *ciSettlementRig {
	t.Helper()
	return newCISettlementRigWith(t, verification, apitest.CheckStatesRigOptions{})
}

func newCISettlementRigWith(t *testing.T, verification string, options apitest.CheckStatesRigOptions) *ciSettlementRig {
	t.Helper()
	rig := newCheckStatesRigWith(t, verification, options)
	publisher, err := envoybustest.ConnectOwningStream([]string{rig.Listener.Uri}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	settlement := &ciSettlementRig{checkStatesIntakeRig: &checkStatesIntakeRig{CheckStatesRig: rig, uri: rig.Listener.Uri, publisher: publisher}}
	if !options.NoSummaryLoop {
		settlement.startSummaryLoop(t)
	}
	return settlement
}

func (r *ciSettlementRig) startSummaryLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := cirecordtest.StartSummaryLoop(ctx, r.Listener.Store, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_legacy_held", "held"), logging.New("listener"))
	var stopSummaryOnce sync.Once
	r.stopSummary = func() {
		stopSummaryOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the listener's summary loop to stop", done)
		})
	}
	testcleanup.Add(t, r.stopSummary)
}

func (r *ciSettlementRig) awaitDueMark(t *testing.T, issue string) {
	t.Helper()
	testwait.Until(t, "a due mark of "+issue, func() (int, bool) {
		marks := dueMarksHeld(t, r.Database, issue)
		return marks, marks > 0
	})
}

func (r *ciSettlementRig) awaitDueMarks(t *testing.T, issue string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d due marks of %s", want, issue), func() (int, bool) {
		marks := dueMarksHeld(t, r.Database, issue)
		return marks, marks >= want
	})
}

func (r *ciSettlementRig) Record(number int, sha, name string, id uint64, status, conclusion string) {
	r.t().Helper()
	observed := ""
	if status == "completed" {
		observed = apitest.CiRunCompletedAt
	}
	r.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, name, id, status, conclusion, observed)
}

func (r *ciSettlementRig) recordSuccess(number int, sha, name string, id uint64, taken func()) {
	r.t().Helper()
	r.Listener.RunWebhook(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, name, id, "completed", "success", apitest.CiRunCompletedAt)
	taken()
	r.Listener.SuiteEnds(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, id, "success", apitest.CiRunCompletedAt)
}

func (r *ciSettlementRig) t() *testing.T { return r.Listener.T }

func (r *ciSettlementRig) startIntake(t *testing.T, holder string) {
	t.Helper()
	testserver.SettleOwed(t, r.CheckStatesRig)
	if left := dueMarks(t, r.Database); left != 0 {
		t.Fatalf("%d marks are left before the intake starts, want none", left)
	}
	r.runIntake(t)
	testwait.Until(t, "the take-over's mark and the record watch's mark of "+holder, func() (int, bool) {
		marks := dueMarksHeld(t, r.Database, holder)
		return marks, marks >= 2
	})
	if events := testserver.SettleOwed(t, r.CheckStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the startup marks published %v, want nothing: no state changed", apitest.EventLines(events))
	}
	if left := dueMarks(t, r.Database); left != 0 {
		t.Fatalf("%d marks are left once the startup marks are settled, want none", left)
	}
}

func (r *ciSettlementRig) awaitSettlement(t *testing.T, number int, count uint64) {
	t.Helper()
	subject := contracts.GithubSubject(apitest.CiSettlementOwner, apitest.CiSettlementName, fmt.Sprintf("pr.%d.checks", number))
	last := testwait.Until(t, fmt.Sprintf("%d settlements of #%d on %s", count, number, subject), func() (uint64, bool) {
		info, err := r.publisher.JS().StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			return 0, false
		}
		return info.State.LastSeq, info.State.Subjects[subject] >= count
	})
	r.awaitAcked(t, last, fmt.Sprintf("the delivery intake acknowledging the settlement of #%d", number))
}

// TestASettledCIRunPublishesTheStateOfItsCheckInLegacyMode: #70 is open at H1 and attributed to ACME-1, whose
// k3 CI proves, while the run of k3's job goes on, and the settler publishes k3 at H1 no for
// not_completed. Dispatch's delivery intake runs on the NATS server of the listener's record, and
// the marks it makes at its start are settled first. The run concludes with success in the
// listener's record before its suite completes, and the record watch marks ACME-1 for that write,
// which leaves the record held for the suite; the suite completes, the listener's summary loop
// publishes its settlement of #70, and the intake leaves a second mark of ACME-1
// (eventApply.settlement). The settle that follows publishes k3 at H1 yes, from ci, with the CI
// case success, and leaves no mark; a settle whose transaction fails keeps the marks. A settlement of
// a pull request no issue holds, or of one that is not open, leaves no mark. The server's GitHub
// stand-in logs no request. Its cases that publish a state fail at a settler that appends no
// check.state_changed; with eventApply.settlement marking nothing, it fails at the settlement's mark.
func TestASettledCIRunPublishesTheStateOfItsCheckInLegacyMode(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *ciSettlementRig {
		t.Helper()
		rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WantEvents(t, "k3 at H1 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		rig.startIntake(t, rig.Issue)
		return rig
	}
	settled := func(t *testing.T, rig *ciSettlementRig) {
		t.Helper()
		rig.Listener.RecordRun(contracts.CIObservation{Owner: apitest.CiSettlementOwner, Repo: apitest.CiSettlementName, Number: "70", SHA: apitest.EachHeadH1,
			CheckName: contracts.CheckNameKey(apitest.CheckStatesJob), CheckRunID: 901, URL: fmt.Sprintf("https://github.com/%s/runs/901", apitest.CiJobRepository),
			Status: "completed", Conclusion: "success", ObservedAt: apitest.CiRunCompletedAt, CompletedAt: apitest.CiRunCompletedAt,
			AppID: contracts.GithubActionsAppID, SuiteID: "901"})
		rig.awaitRecordProcessed(t, 70, apitest.EachHeadH1)
		if _, err := rig.Listener.Store.RecordSuite(testnats.Context(t), apitest.CiSuiteCompleted(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, 901, "success", apitest.CiRunCompletedAt)); err != nil {
			t.Fatalf("fold #70's check suite 901: %v", err)
		}
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, apitest.EachHeadH1)
		rig.awaitRecordProcessed(t, 70, apitest.EachHeadH1)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 2 {
			t.Fatalf("the run's write of #70, which left its record held for its suite's completion, and its settlement left %d marks of %s, want 2", marks, rig.Issue)
		}
	}
	t.Run("the run concluded", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		wantCISuccess(t, "k3's run concluded", testserver.SettleOwed(t, rig.CheckStatesRig), apitest.EachHeadH1)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 0 {
			t.Fatalf("the settle left %d marks of %s, want none", marks, rig.Issue)
		}
	})
	t.Run("the settle's transaction failed", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		before := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
		after := apitest.LastEventID(t, rig.Database)
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
		defer cancel()
		(*core.CheckStatesHooksAfterComputeForTest(apiMoveDelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) { cancel() }
		apiMoveDelivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
		(*core.CheckStatesHooksAfterComputeForTest(apiMoveDelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = nil
		if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
			t.Fatalf("a settle whose transaction failed published %v, want nothing", apitest.EventLines(events))
		}
		if kept := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue)); !slices.Equal(kept, before) {
			t.Fatalf("after a settle whose transaction failed %s holds the marks %v, want them as they were: %v", rig.Issue, kept, before)
		}
		wantCISuccess(t, "the kept mark's next settle", testserver.SettleOwed(t, rig.CheckStatesRig), apitest.EachHeadH1)
	})
	t.Run("a pull request that no issue holds, or that is not open", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 99, eachHeadH2, "open", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "closed", rig.Issue)
		rig.startIntake(t, rig.Issue)
		rig.Record(99, eachHeadH2, apitest.CheckStatesJob, 991, "completed", "success")
		rig.Record(71, eachHeadH3, apitest.CheckStatesJob, 711, "completed", "success")
		rig.awaitSettlement(t, 99, 1)
		rig.awaitSettlement(t, 71, 1)
		rig.awaitSettled(t, 99, eachHeadH2)
		rig.awaitSettled(t, 71, eachHeadH3)
		rig.Record(99, eachHeadH2, "barrier-job", 992, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, eachHeadH2)
		if marks := dueMarks(t, rig.Database); marks != 0 {
			t.Fatalf("the settlements of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
}

// TestOneJobsResultIsPublishedWhileAnotherJobRunsInLegacyMode: k3 and k4 are checks CI proves, k3 naming job
// A and k4 job B, and #70 is open at H1, attributed to ACME-1, with the intake and the listener
// running and the startup marks settled. While job B still runs, job A's terminal success brings
// no settlement, so nothing but the record watch marks ACME-1 for it: at the current head, one
// settle publishes k3 yes while k4 stays no for not_completed; at a former head, once
// synchronize(before=H1, head=H2) has moved #70, A's late success at H1 beside B still running is
// published yes at H1 the same way. No mark is made by hand, and the server's GitHub stand-in logs
// no request. It fails at a settler that appends no check.state_changed; with the record watch's
// mark off, k3 stays no in both rows.
func TestOneJobsResultIsPublishedWhileAnotherJobRunsInLegacyMode(t *testing.T) {
	t.Parallel()
	const jobB = checkStatesJobB
	verification := checkStatesWithTwoJobs
	for _, former := range []bool{false, true} {
		name := "at the current head"
		if former {
			name = "at a former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRig(t, verification)
			rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "")
			rig.Record(70, apitest.EachHeadH1, jobB, 902, "in_progress", "")
			pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
			if former {
				pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
			}
			testserver.SettleOwed(t, rig.CheckStatesRig)
			rig.startIntake(t, rig.Issue)
			rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
			testwait.Until(t, "the record watch's mark of "+rig.Issue+" for job A's success", func() (int, bool) {
				marks := dueMarksHeld(t, rig.Database, rig.Issue)
				return marks, marks >= 1
			})
			events := testserver.SettleOwed(t, rig.CheckStatesRig)
			wantCISuccess(t, "job A's success at H1 beside job B running", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
			if k4 := apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", apitest.EventLines(k4))
			}
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != core.CiCaseNotCompletedForTest {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no for not_completed", row, held)
			}
		})
	}
}

type reconcileStandIn struct {
	mu       sync.Mutex
	runs     map[string][]map[string]any
	statuses map[string]int
	holds    map[string]chan struct{}
	arrived  map[string]chan struct{}
	requests []string
}

func newReconcileStandIn(t *testing.T) (*reconcileStandIn, *githubapp.Client) {
	t.Helper()
	g := &reconcileStandIn{runs: map[string][]map[string]any{}, statuses: map[string]int{},
		holds: map[string]chan struct{}{}, arrived: map[string]chan struct{}{}}
	granted := map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	mux := http.NewServeMux()
	encode := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the reconcile stand-in's answer: %v", err)
		}
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"id": 1, "app_slug": "check-states-reconcile", "permissions": granted})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "ghs_check_states_reconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano), "permissions": granted}); err != nil {
			t.Errorf("encode the reconcile stand-in's token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"full_name": r.PathValue("owner") + "/" + r.PathValue("repo"), "id": 4242})
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			encode(w, []any{})
			return
		}
		encode(w, []any{map[string]any{"id": 1, "app_id": 1, "app_slug": "check-states-reconcile",
			"account": map[string]any{"login": apitest.CiSettlementOwner}, "permissions": granted}})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repositories := []any{map[string]any{"full_name": apitest.CiJobRepository}}
		if r.URL.Query().Get("page") != "1" {
			repositories = nil
		}
		encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		g.mu.Lock()
		runs, status, hold, arrived := g.runs[sha], g.statuses[sha], g.holds[sha], g.arrived[sha]
		delete(g.arrived, sha)
		g.mu.Unlock()
		if arrived != nil {
			close(arrived)
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		}
		if status != 0 {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, http.StatusText(status)), status)
			return
		}
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			runs = nil
		}
		encode(w, map[string]any{"total_count": len(runs), "check_runs": runs})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		g.mu.Lock()
		runs := g.runs[sha]
		g.mu.Unlock()
		suites := []any{}
		if page := r.URL.Query().Get("page"); page == "" || page == "1" {
			suites = standInSuites(sha, runs)
		}
		encode(w, map[string]any{"total_count": len(suites), "check_suites": suites})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		checkRuns := g.runs[r.URL.Query().Get("head_sha")]
		g.mu.Unlock()
		runs := []any{}
		listed := map[any]bool{}
		for _, run := range checkRuns {
			suite := run["check_suite"].(map[string]any)["id"]
			if page := r.URL.Query().Get("page"); listed[suite] || (page != "" && page != "1") {
				continue
			}
			listed[suite] = true
			runs = append(runs, map[string]any{"id": suite, "check_suite_id": suite, "event": "pull_request",
				"path": apitest.CiWorkflowPath, "run_attempt": 1, "run_started_at": apitest.CiAttemptStartedAt})
		}
		encode(w, map[string]any{"total_count": len(runs), "workflow_runs": runs})
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		if _, pattern := mux.Handler(r); pattern == "" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, g.releaseAll)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: apitest.FixtureAppPEM(t)}, server.URL)
	if err != nil {
		t.Fatalf("the reconcile's GitHub client: %v", err)
	}
	return g, client
}

func (g *reconcileStandIn) runsRead(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := 0
	for _, request := range g.requests {
		if strings.HasSuffix(request, "/commits/"+sha+"/check-runs") {
			reads++
		}
	}
	return reads
}

func (g *reconcileStandIn) concluded(sha string, id int64, conclusion string) {
	g.Set(sha, checkRunAnswer(sha, apitest.CheckStatesJob, id, "completed", conclusion))
}

func (g *reconcileStandIn) running(sha string, id int64) {
	g.Set(sha, checkRunAnswer(sha, apitest.CheckStatesJob, id, "in_progress", ""))
}

func (g *reconcileStandIn) Set(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = runs
	delete(g.statuses, sha)
}

func (g *reconcileStandIn) Answer(sha string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[sha] = status
}

func (g *reconcileStandIn) Hold(sha string) (arrived <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, reached := make(chan struct{}), make(chan struct{})
	g.holds[sha], g.arrived[sha] = held, reached
	return reached, sync.OnceFunc(func() {
		g.mu.Lock()
		delete(g.holds, sha)
		g.mu.Unlock()
		close(held)
	})
}

func (g *reconcileStandIn) releaseAll() {
	g.mu.Lock()
	holds := g.holds
	g.holds = map[string]chan struct{}{}
	g.mu.Unlock()
	for _, held := range holds {
		close(held)
	}
}

func checkRunAnswer(sha, name string, id int64, status, conclusion string) map[string]any {
	completed := any(nil)
	if status == "completed" {
		completed = apitest.CiRunCompletedAt
	}
	return map[string]any{
		"id": id, "name": name, "status": status, "conclusion": conclusion, "head_sha": sha,
		"started_at": apitest.CiRunCompletedAt, "completed_at": completed,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", apitest.CiJobRepository, id),
		"app":      map[string]any{"id": 15368}, "check_suite": map[string]any{"id": id, "head_branch": "legion/work"},
	}
}

func standInSuites(sha string, runs []map[string]any) []any {
	var order []any
	byID := map[any]map[string]any{}
	for _, run := range runs {
		id := run["check_suite"].(map[string]any)["id"]
		suite, held := byID[id]
		if !held {
			app := run["app"]
			if app == nil {
				app = map[string]any{"id": 15368}
			}
			suite = map[string]any{"id": id, "head_sha": sha, "status": "completed", "conclusion": "success",
				"app": app, "latest_check_runs_count": 0, "updated_at": apitest.CiRunCompletedAt}
			byID[id] = suite
			order = append(order, id)
		}
		suite["latest_check_runs_count"] = suite["latest_check_runs_count"].(int) + 1
		switch {
		case run["status"] != "completed":
			suite["status"], suite["conclusion"] = "in_progress", nil
		case suite["status"] == "completed" && run["conclusion"] != "success":
			suite["conclusion"] = run["conclusion"]
		}
	}
	suites := make([]any, 0, len(order))
	for _, id := range order {
		suites = append(suites, byID[id])
	}
	return suites
}

func (r *ciSettlementRig) reconcilePass(t *testing.T, client *githubapp.Client) {
	t.Helper()
	r.Reconciler(t, client, nil).Pass(t.Context())
}

func (r *ciSettlementRig) writeUnmarked(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	r.Listener.Unmarked(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, apitest.CheckStatesJob, id, status, conclusion)
}

// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: the settler reads each CI job's result
// from the listener's record of the head (cistore.Reader), with Dispatch's delivery intake on the
// record's NATS server and the server's GitHub client a stand-in that logs every request, answers
// 500 and fails the test on any; the CI reconcile, where a case runs it, has a stand-in of its own.
//
//  1. The record of H1 holds the run of k3's job concluded with success before the settler's first
//     settle, as at the deploy: that settle publishes k3 at H1 yes, from ci, with CI case success.
//  3. #70 at H5 holds k3's run in progress in a record no webhook marked, and its terminal event
//     never comes: one CI reconcile pass reads the concluded run from its stand-in and writes it
//     into the record, the listener settles the head, the intake marks the issue, and the settle
//     publishes yes.
//  4. (4a) #70 at H6 holds k3's run in progress in a record a webhook marked: a reconcile pass
//     stamps the head, which the record carries, and keeps when the record expires; the key then
//     expires with no other write, and once its deadline has passed one pass finds the record
//     gone, reads H6 again and writes the concluded run, the listener settles it, the intake marks
//     the issue, and the settle publishes yes. The rows after it hold every other way a record
//     that is gone, or that the listener will not settle, reaches the settler: the recovered record
//     expiring again (4a(i)-(iv)), a webhook's published yes expiring (4b, 4c), one key of a head
//     expiring beside another (4d), an overflowed key (4e), an App-wide rate limit in force before
//     the pass (4f), a process with no GitHub App key, where the record watch alone marks (4g), a
//     head GitHub refused for good (4h), and two pull requests sharing a head, each with its own
//     deadline (4i). The bucket keeps its hour in each of them, so no record leaves it on its own
//     however slow the machine, and each key expires where the row's story says, as the hour
//     would leave it (expireRecord, expireKey).
//  5. Case 5 is TestAFormerHeadOfAnOpenPullRequestKeepsItsStates's 5a and 5b.
//  6. A run of job B GitHub never delivered, on a head a webhook of job A carries, is no read
//     trigger of its own: beside a listener that marks records, with verification off (a) or with
//     job B's run created after the verify read (b), k4 stays no, absent; beside the older
//     listener, whose pass reads every open head, the pass recovers it and k4 is yes (c).
//
// In every case the server's stand-in logs no request. Its cases that publish a state fail at a
// settler that appends no check.state_changed; with eventApply.settlement marking nothing, cases 3
// to 4a fail at their settlement's mark.
// If this test fails because it is brittle, delete it.
func TestTheSettlerTakesCIResultsFromTheListenersRecordAlone(t *testing.T) {
	t.Parallel()
	t.Run("1 a result the record holds before the first settle", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		after := apitest.LastEventID(t, rig.Database)
		passed := make(chan struct{})
		waits := 0
		(*core.CheckStatesHooksWaitingForTest(api.ServerCheckStatesHooksForTest(rig.Served))) = func(time.Time, bool) {
			waits++
			if waits == 2 {
				close(passed)
			}
		}
		leases, err := rig.Callers.For("startup check states")
		if err != nil {
			t.Fatalf("reserve the startup loop's lease connection: %v", err)
		}
		background := api.ServerBackgroundForTest(rig.Served)
		stop := apitest.RunCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) {
			background.RunCheckStates(ctx, leases, wake)
		}, nil)
		testwait.Receive(t, "the initial background pass to end with no wake", passed)
		stop()
		wantCISuccess(t, "the initial background pass", apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, rig.Database, after), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	})
	t.Run("1a two keys of one head under the row's lower-cased name", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			write  func(rig *testserver.CheckStatesRig)
			want   apitest.StateWant
			ciCase string
		}{
			{
				name: "an unmarked status-only record beside a webhook's success under GitHub's case",
				write: func(rig *testserver.CheckStatesRig) {
					rig.Listener.Status("acme", "widgets", 70, apitest.EachHeadH1, "lint", "success")
					rig.Listener.Webhook("Acme", "Widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
				},
				want: apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, ciCase: "success",
			},
			{
				name: "an unmarked status-only record beside an unmarked success the reconcile recovered under GitHub's case",
				write: func(rig *testserver.CheckStatesRig) {
					rig.Listener.Status("acme", "widgets", 70, apitest.EachHeadH1, "lint", "success")
					rig.Listener.Unmarked("Acme", "Widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success")
				},
				want: apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, ciCase: "success",
			},
			{
				name: "a webhook's success settled after a newer run's webhook failure under GitHub's case",
				write: func(rig *testserver.CheckStatesRig) {
					rig.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
					rig.Listener.Webhook("Acme", "Widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 702, "completed", "failure", "2026-12-01T09:05:00Z")
					rig.Listener.SettleRecord("acme", "widgets", 70, apitest.EachHeadH1)
					if lower, upper := rig.Listener.Revision("acme", "widgets", 70, apitest.EachHeadH1), rig.Listener.Revision("Acme", "Widgets", 70, apitest.EachHeadH1); lower <= upper {
						t.Fatalf("the settled success's key is at revision %d and the failure's at %d, want the success's later", lower, upper)
					}
				},
				want: apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}, ciCase: "failure",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
				row.write(rig)
				apitest.WriteHead(t, rig.Database, "acme/widgets", 70, apitest.EachHeadH1, "open", rig.Issue)
				events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
				apitest.WantEvents(t, row.name, events, row.want)
				if events[0].Payload.CICase != row.ciCase {
					t.Fatalf("%s: k3 at H1 has ci_case %q, want %q", row.name, events[0].Payload.CICase, row.ciCase)
				}
			})
		}
	})
	t.Run("3 a terminal event that never comes, written by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
		standIn, client := newReconcileStandIn(t)
		rig.writeUnmarked(t, 70, settledH5, 951, "in_progress", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH5, "open", rig.Issue)
		rig.ageHead(t, 70)
		apitest.WantEvents(t, "k3 at H5 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH5),
			apitest.StateWant{Check: "k3", Head: settledH5, State: "no", Reason: "no_result"})
		rig.startIntake(t, rig.Issue)
		standIn.concluded(settledH5, 951, "success")
		rig.Reconciler(t, client, rig.markedWrites(t)).Pass(t.Context())
		if reads := standIn.runsRead(settledH5); reads == 0 {
			t.Fatal("the reconcile pass read nothing of H5 from GitHub")
		}
		rig.awaitSettlement(t, 70, 1)
		rig.awaitDueMarks(t, rig.Issue, 2)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 2 {
			t.Fatalf("the reconcile's write of #70's run at H5, its suite's completion and its settlement left %d marks of %s, want 2", marks, rig.Issue)
		}
		wantCISuccess(t, "the settle after the reconcile pass", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH5), settledH5)
	})
	t.Run("4a an expired current head, written again by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		expiredAndRecovered(t)
	})
	t.Run("4a(i) the recovered record expires again with a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the rerun the pass wrote", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
	})
	t.Run("4a(ii) the recovered record expires again and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.Answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a pass whose read failed, with no record left", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4a(iii) the recovered record expires again and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.Set(settledH6)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a pass GitHub answered with nothing", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4a(iii) a stamped head's record expires and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		standIn.Set(settledH6)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a pass GitHub answered with nothing, its stamp cleared", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4a(iv) the recovered record expires during the head's wait", func(t *testing.T) {
		t.Parallel()
		rig, standIn, _, reconciler := expiredAndRecovered(t)
		reads := standIn.runsRead(settledH6)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		reconciler.Pass(t.Context())
		if standIn.runsRead(settledH6) == reads {
			t.Fatal("the pass after the record expired during the head's wait read nothing of H6: the wait held it back")
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the rerun the pass wrote at once", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
	})
	t.Run("4b a webhook's published yes expires and the pass writes a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the rerun the pass wrote", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
	})
	t.Run("4c(i) a webhook's published yes expires and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.Answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a pass whose read failed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4c(ii) a stamped head's probe of its expired record fails", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		probes := &writerProbes{carriesErr: errors.New("the CI bucket answered no probe")}
		rig.Reconciler(t, client, probes.Wrap).Pass(t.Context())
		if probes.carried("70") == 0 {
			t.Fatal("the pass probed nothing of #70's expired record")
		}
		rig.awaitDueMark(t, rig.Issue)
		if moved := rig.deadlinePassed(t, 70); moved {
			t.Fatal("#70's deadline is still passed after a probe that failed, want it moved on")
		}
		apitest.WantEvents(t, "a probe that failed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4c(iii) a stamped head's deadline passes while the bucket cannot be bound", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		unbound := rig.Reconciler(t, client, nil)
		unbound.Open = func() (cireconcile.Writer, error) { return nil, errors.New("the CI bucket is not there") }
		unbound.Pass(t.Context())
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a pass that could not bind the bucket", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4d one key of a current head expires while the other survives", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		upper, upperName := strings.ToUpper(apitest.CiSettlementOwner[:1])+apitest.CiSettlementOwner[1:], strings.ToUpper(apitest.CiSettlementName[:1])+apitest.CiSettlementName[1:]
		rig.Listener.Webhook(upper, upperName, 70, settledH6, apitest.CheckStatesJob, 961, "completed", "success", apitest.CiRunCompletedAt)
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6, "other-job", 962, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
		wantCISuccess(t, "k3 at H6 from the key under GitHub's case", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", settledH6), settledH6)
		first, last := rig.Listener.ExpiresAt(upper, upperName, 70, settledH6), rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		wantExpiresBefore(t, "#70's key under GitHub's case", first, "its key in the repository's case", last)
		if stored := rig.StoredExpiry(t, 70); !stored.Equal(last.Truncate(time.Microsecond)) {
			t.Fatalf("#70's ci_record_expires_at is %s, want the later key's expiry %s", stored, last)
		}
		wantFutureMark(t, rig, first.Add(time.Second))
		rig.ExpireKey(t, upper, upperName, 70, settledH6)
		apitest.WantEvents(t, "k3 at H6 once the key that held its run expired", apitest.EventsOfCheck(settleWhenDue(t, rig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
		if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, settledH6, "k3"); row.CiCase != "absent" {
			t.Fatalf("k3 at H6 has ci_case %q, want absent", row.CiCase)
		}
	})
	t.Run("4e an overflowed key expires beside a key that holds the success", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		upper, upperName := strings.ToUpper(apitest.CiSettlementOwner[:1])+apitest.CiSettlementOwner[1:], strings.ToUpper(apitest.CiSettlementName[:1])+apitest.CiSettlementName[1:]
		rig.Listener.Overflow(upper, upperName, 70, settledH6)
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6, apitest.CheckStatesJob, 961, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
		apitest.WantEvents(t, "k3 at H6 beside the overflowed key", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
		overflowed := rig.Listener.ExpiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.ExpireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at H6 once the overflowed key expired", apitest.EventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	t.Run("4e the same overflow at a former head schedules the same mark", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		upper, upperName := strings.ToUpper(apitest.CiSettlementOwner[:1])+apitest.CiSettlementOwner[1:], strings.ToUpper(apitest.CiSettlementName[:1])+apitest.CiSettlementName[1:]
		rig.Listener.Overflow(upper, upperName, 70, settledH6)
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6, apitest.CheckStatesJob, 961, "completed", "success", apitest.CiRunCompletedAt)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", settledH6, rig.Issue, apitest.FormerSecond(0))
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(10))
		apitest.WantEvents(t, "k3 at the former head H6 beside the overflowed key", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
		overflowed := rig.Listener.ExpiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.ExpireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at the former head H6 once the overflowed key expired", apitest.EventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	t.Run("4f(i) a stamped head's expired record under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		asked := standIn.RequestCount()
		limited := rig.limitedReconciler(t, client, nil)
		limited.Pass(t.Context())
		if stamped := rig.stampedAt(t, 70); stamped != "" {
			t.Fatalf("the limited pass left #70 stamped at %q, want its stamp cleared", stamped)
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "a limited pass over an expired stamped head", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
		limited.Pass(t.Context())
		if marks := dueMarks(t, rig.Database); marks != 0 {
			t.Fatalf("a second limited pass left %d marks, want none", marks)
		}
		if after := standIn.RequestCount(); after != asked {
			t.Fatalf("the limited passes asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(ii) 500 healthy heads before an expired one under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.Exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, ci_record_expires_at)
			select 'example-org/healthy', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open',
				now() - interval '1 hour', now(), now() + interval '1 hour'
			from generate_series(1001, 1500) as n`)
		rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
		asked := standIn.RequestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.Wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 healthy heads, want none", others)
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the 501st head, expired, in one limited pass", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
		if after := standIn.RequestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(iii) one repository's failure expires beside another's success under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		const widgets, gadgets = apitest.CiJobRepository, "example-org/gadgets"
		rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		apitest.WriteHead(t, rig.Database, widgets, 70, settledH6, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, gadgets, 80, settledH6, "open", rig.Issue)
		rig.Listener.Webhook("example-org", "gadgets", 80, settledH6, apitest.CheckStatesJob, 962, "completed", "failure", apitest.CiRunCompletedAt)
		rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
		testserver.SettleOwed(t, rig.CheckStatesRig)
		wantStateIn(t, "a success beside a failure", rig.CheckStatesRig, widgets, settledH6, "unknown", "pass_and_fail")
		wantStateIn(t, "a failure beside a success", rig.CheckStatesRig, gadgets, settledH6, "unknown", "pass_and_fail")
		rig.expireRecord(t, gadgets, 80, settledH6)
		rig.limitedReconciler(t, client, nil).Pass(t.Context())
		rig.awaitDueMark(t, rig.Issue)
		testserver.SettleOwed(t, rig.CheckStatesRig)
		wantStateIn(t, "the success once the failure expired", rig.CheckStatesRig, widgets, settledH6, "yes", "")
		wantStateIn(t, "the expired failure", rig.CheckStatesRig, gadgets, settledH6, "unknown", "read_failed")
		if asked := standIn.RequestCount(); asked != 0 {
			t.Fatalf("the limited pass asked GitHub %d times, want none", asked)
		}
	})
	t.Run("4f(iv) 500 refreshed keys before an expired one under an App-wide limit", func(t *testing.T) {
		// Not parallel: the longest case of this test; in its parent's slot it starts with its parent and does not end the shard.
		rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
		rig.ageHead(t, 70)
		wantCISuccess(t, "the webhook's success", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
		rig.startIntake(t, rig.Issue)
		const first, count = 1001, 500
		rig.Exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
			select 'example-org/refreshed', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open', now() - interval '1 hour', now()
			from generate_series($1::int, $2::int) as n`, first, first+count-1)
		ctx, bucket := testnats.Context(t), rig.Listener.Bucket()
		read := func(n int, sha string) (jetstream.KeyValueEntry, error) {
			entry, err := bucket.Get(ctx, cirecord.Key("example-org", "refreshed", strconv.Itoa(n), sha))
			if err != nil {
				return nil, fmt.Errorf("read the record of example-org/refreshed#%d at %.7s: %w", n, sha, err)
			}
			return entry, nil
		}
		claims, claimExpiries := make([]cirecord.State, count), make([]time.Time, count)
		eachRefreshedHead(t, first, count, func(n int, sha string) error {
			if err := rig.Listener.TryWebhook(ctx, "example-org", "refreshed", n, sha, apitest.CheckStatesJob, uint64(n), "completed", "success", apitest.CiRunCompletedAt); err != nil {
				return err
			}
			entry, err := read(n, sha)
			if err != nil {
				return err
			}
			var st cirecord.State
			if err := json.Unmarshal(entry.Value(), &st); err != nil {
				return fmt.Errorf("decode the record of example-org/refreshed#%d: %w", n, err)
			}
			claimed, ok, err := rig.Listener.Store.ClaimSettlement(cirecord.Key("example-org", "refreshed", strconv.Itoa(n), sha), st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
			if err != nil || !ok {
				return fmt.Errorf("claim the settlement of #%d = %t, %v; want it claimed", n, ok, err)
			}
			claims[n-first] = claimed
			if entry, err = read(n, sha); err != nil {
				return err
			}
			claimExpiries[n-first] = entry.Created().Add(rig.Listener.Ttl).Truncate(time.Microsecond)
			return nil
		})
		const refreshMargin = 5 * time.Second
		testwait.Until(t, "the record watch to write the 500 first deadlines, each from its claim", func() (int, bool) {
			written := rig.CountRows(t, `select count(*) from pull_request_heads h
				join unnest($1::timestamptz[]) with ordinality as claimed(expires, i) on h.number = $2::int + claimed.i::int - 1
				where h.repo = 'example-org/refreshed' and h.ci_record_expires_at >= claimed.expires`, claimExpiries, first)
			return written, written == count
		})
		rig.awaitRecordProcessed(t, 70, settledH6)
		deadlines := make([]time.Time, count)
		eachRefreshedHead(t, first, count, func(n int, sha string) error {
			deadline := &deadlines[n-first]
			if err := rig.Database.Pool.QueryRow(t.Context(), `update pull_request_heads set ci_record_expires_at = now() + make_interval(secs => $2)
				where repo = 'example-org/refreshed' and number = $1 returning ci_record_expires_at`, n, refreshMargin.Seconds()).Scan(deadline); err != nil {
				return fmt.Errorf("set the first deadline of #%d: %w", n, err)
			}
			before, err := read(n, sha)
			if err != nil {
				return err
			}
			marked, err := rig.Listener.Store.MarkSettled(cirecord.Key("example-org", "refreshed", strconv.Itoa(n), sha), claims[n-first])
			if err != nil || !marked {
				return fmt.Errorf("mark the settlement of #%d = %t, %v; want it marked", n, marked, err)
			}
			after, err := read(n, sha)
			if err != nil {
				return err
			}
			if after.Revision() <= before.Revision() {
				return fmt.Errorf("the settlement of #%d left its key at revision %d, want past %d", n, after.Revision(), before.Revision())
			}
			if put := after.Created(); !put.Before(*deadline) {
				return fmt.Errorf("the settlement of #%d was put at %s, not before the deadline %s set %s before it", n, put, *deadline, refreshMargin)
			}
			return nil
		})
		last := slices.MaxFunc(deadlines, time.Time.Compare)
		rig.Exec(t, `update pull_request_heads set ci_record_expires_at = $2 where repo = $1 and number = 70`, apitest.CiJobRepository, last.Add(time.Second))
		testwait.Until(t, "the record watch to move the 500 deadlines past #70's", func() (int, bool) {
			moved := rig.CountRows(t, `select count(*) from pull_request_heads h where h.repo = 'example-org/refreshed'
				and h.ci_record_expires_at > (select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70)`, apitest.CiJobRepository)
			return moved, moved == count
		})
		rig.Listener.Expire(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		rig.awaitExpired(t, 70, settledH6)
		if due := rig.CountRows(t, `select count(*) from pull_request_heads where repo = 'example-org/refreshed' and ci_record_expires_at <= now()`); due != 0 {
			t.Fatalf("%d of the refreshed heads are due once #70's record expired, want none", due)
		}
		asked := standIn.RequestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.Wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 refreshed heads, want none", others)
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the expired head behind 500 refreshed ones, in one limited pass", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
		if after := standIn.RequestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4g(i) a success after the start, then its quiet expiry", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{CurrentHeadExpiry: true, NoSummaryLoop: true})
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
		testserver.SettleOwed(t, rig.CheckStatesRig)
		if marks := rig.CountRows(t, `select count(*) from check_states_owed`); marks != 0 {
			t.Fatalf("%d marks are left with no CI record, want none: no expiry is scheduled", marks)
		}
		rig.runWatchOnly(t, rig.Listener.Uri)
		rig.settleAttach(t)
		rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
		rig.awaitRecordProcessed(t, 70, settledH6)
		rig.awaitDueMark(t, rig.Issue)
		wantCISuccess(t, "the success after the start", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
		wantFutureMark(t, rig.CheckStatesRig, rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6).Add(time.Second))
		rig.ExpireKey(t, apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		apitest.WantEvents(t, "k3 at H6 once its record expired", apitest.EventsOfCheck(settleWhenDue(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4g(ii) an overflow after the settlement", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		rig.Listener.SettleRecord(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.Database); marks != 0 {
			t.Fatalf("the claim and the settlement of #70 left %d marks, want none", marks)
		}
		overflowed := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		if !overflowed.SettledEmitted {
			t.Fatalf("the record of #70 is not settled before its overflow: %+v", overflowed)
		}
		var runs []contracts.CIObservation
		longName := strings.Repeat("<", 2044)
		for i := range 60 {
			runs = append(runs, contracts.CIObservation{Owner: apitest.CiSettlementOwner, Repo: apitest.CiSettlementName,
				Number: "70", SHA: settledH6, CheckName: fmt.Sprintf("%s%04d", longName, i),
				CheckRunID: uint64(1000 + i), Status: "completed", Conclusion: "success", ObservedAt: apitest.CiRunCompletedAt})
		}
		head := contracts.CIHead{Owner: apitest.CiSettlementOwner, Repo: apitest.CiSettlementName, Number: "70", SHA: settledH6}
		if _, err := rig.Listener.Writer().RecordHeadRuns(testwait.Context(t), head, runs); !errors.Is(err, envoybustest.ErrTooLarge) {
			t.Fatalf("write an oversized batch into the settled record: %v, want ErrTooLarge", err)
		}
		if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6); !st.Overflowed || !st.SettledEmitted {
			t.Fatalf("the refused batch left %+v, want the settled snapshot kept and marked overflowed", st)
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the overflow after the settlement", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	})
	t.Run("4g(iv) a rerun while the claim of the published settlement is attached", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		key := cirecord.Key(apitest.CiSettlementOwner, apitest.CiSettlementName, "70", settledH6)
		st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		claimed, ok, err := rig.Listener.Store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
		if err != nil || !ok {
			t.Fatalf("claim the settlement of #70 = %t, %v; want it claimed", ok, err)
		}
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.Database); marks != 0 {
			t.Fatalf("the claim of the current generation left %d marks, want none", marks)
		}
		rig.Record(70, settledH6, apitest.CheckStatesJob, 962, "in_progress", "")
		if rerun := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6); rerun.Claim == nil || rerun.Claim.Generation != claimed.Generation || rerun.Generation == claimed.Generation {
			t.Fatalf("the rerun left the record at generation %d with the claim %+v, want the claim of generation %d attached", rerun.Generation, rerun.Claim, claimed.Generation)
		}
		rig.awaitDueMark(t, rig.Issue)
		apitest.WantEvents(t, "the rerun under the old claim", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
			apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
		if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, settledH6, "k3"); row.CiCase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H6 has ci_case %q, want %s", row.CiCase, core.CiCaseNotCompletedForTest)
		}
	})
	t.Run("4h(i) the refusal before the webhook's success", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, false)
	})
	t.Run("4h(ii) the webhook's success settles while the refused read is in flight", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, true)
	})
	for _, order := range []struct {
		name     string
		inFlight bool
	}{{"4h(iii) after (i)", false}, {"4h(iii) after (ii)", true}} {
		for _, marked := range []bool{true, false} {
			mode := "beside a listener that marks records"
			if !marked {
				mode = "beside the older listener"
			}
			t.Run(order.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				rig, standIn, client := refusedThenExpired(t, order.inFlight)
				refused, stamped := standIn.runsRead(settledH6), standIn.runsRead(settledH7)
				standIn.concluded(settledH7, 971, "success")
				if marked {
					rig.expireRecord(t, apitest.CiJobRepository, 71, settledH7)
					rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 72, settledH8, apitest.CheckStatesJob, 981, "in_progress", "", "")
				} else {
					rig.Listener.Expire(apitest.CiSettlementOwner, apitest.CiSettlementName, 71, settledH7)
					rig.oldWebhook(t, 71, settledH7, 971, "in_progress", "")
					rig.awaitRecordProcessed(t, 71, settledH7)
					rig.wantFallbackOnly(t, 71, settledH7)
				}
				rig.reconcilePass(t, client)
				if reads := standIn.runsRead(settledH6); reads != refused {
					t.Fatalf("the pass read the refused H6 %d more times, want none", reads-refused)
				}
				if reads := standIn.runsRead(settledH7); reads == stamped {
					t.Fatal("the pass did not read the stamped H7 whose record expired")
				}
				if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 71, settledH7); len(st.Checks) == 0 {
					t.Fatalf("the pass wrote H7 no record: %+v", st)
				}
			})
		}
	}
	for _, stamped71 := range []bool{true, false} {
		name := "4i(i) both stamped, the earlier key expires"
		if !stamped71 {
			name = "4i(ii) the healthy key's head unstamped, the earlier key expires"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
			standIn, client := newReconcileStandIn(t)
			rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
			rig.Record(71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success")
			wantExpiresBefore(t, "#70's key", rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1),
				"#71's", rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 71, apitest.EachHeadH1))
			for _, number := range []int{70, 71} {
				apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, number, apitest.EachHeadH1, "open", rig.Issue)
				rig.ageHead(t, number)
			}
			testserver.SettleOwed(t, rig.CheckStatesRig)
			for _, number := range []int{70, 71} {
				if stored, want := rig.StoredExpiry(t, number), rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, number, apitest.EachHeadH1); !stored.Equal(want.Truncate(time.Microsecond)) {
					t.Fatalf("#%d's ci_record_expires_at is %s, want its own key's expiry %s", number, stored, want)
				}
			}
			rig.reconcilePass(t, client)
			for _, number := range []int{70, 71} {
				if stamped := rig.stampedAt(t, number); stamped != apitest.EachHeadH1 {
					t.Fatalf("the pass stamped #%d at %q, want H1", number, stamped)
				}
			}
			if !stamped71 {
				rig.Exec(t, `update pull_request_heads set ci_read_sha = null where repo = $1 and number = 71`, apitest.CiJobRepository)
			}
			healthy := rig.StoredExpiry(t, 71)
			rig.expireRecord(t, apitest.CiJobRepository, 70, apitest.EachHeadH1)
			standIn.concluded(apitest.EachHeadH1, 901, "success")
			probes := &writerProbes{}
			rig.Reconciler(t, client, probes.Wrap).Pass(t.Context())
			if stamped71 && probes.carried("71")+probes.had("71") != 0 {
				t.Fatalf("the pass probed the stamped, healthy #71 %d times, want none", probes.carried("71")+probes.had("71"))
			}
			if !stamped71 {
				if had := probes.had("71"); had != 0 {
					t.Fatalf("the check of expired heads probed the healthy #71 %d times, want none", had)
				}
				if probes.carried("71") == 0 {
					t.Fatal("the pass did not take up the unstamped #71")
				}
			}
			if after := rig.StoredExpiry(t, 71); !after.Equal(healthy) {
				t.Fatalf("#71's deadline moved from %s to %s, want it untouched", healthy, after)
			}
			if reads := standIn.runsRead(apitest.EachHeadH1); reads == 0 {
				t.Fatal("the pass did not read #70's expired head from GitHub")
			}
			if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); len(st.Checks) == 0 {
				t.Fatalf("the pass wrote #70 no record: %+v", st)
			}
		})
	}
	t.Run("6(a) beside a listener that marks records, with verification off", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, false)
		revision := rig.Listener.Revision(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(apitest.EachHeadH1); reads != 0 {
			t.Fatalf("the pass read H1 %d times, want none: its record carries it", reads)
		}
		if after := rig.Listener.Revision(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); after != revision {
			t.Fatalf("the pass wrote H1's record (revision %d to %d), want it unchanged", revision, after)
		}
		rig.Owe(t, rig.Issue)
		if events := testserver.SettleOwed(t, rig.CheckStatesRig); len(events) != 0 {
			t.Fatalf("a settle after the pass published %v, want nothing", apitest.EventLines(events))
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(b) with verification on, job B's run created after the verify read", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, true)
		reads := standIn.runsRead(apitest.EachHeadH1)
		if reads == 0 {
			t.Fatal("the verify pass read nothing of H1")
		}
		reconciler := rig.Reconciler(t, client, nil)
		reconciler.Pass(t.Context())
		reconciler.Verify(t.Context())
		if after := standIn.runsRead(apitest.EachHeadH1); after != reads {
			t.Fatalf("the passes after the verify read H1 %d more times, want none", after-reads)
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(c) beside the older listener, the pass reads the carried head", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithTwoJobs)
		standIn, client := newReconcileStandIn(t)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.ageHead(t, 70)
		rig.startIntake(t, rig.Issue)
		rig.oldWebhook(t, 70, apitest.EachHeadH1, 901, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		wantCISuccess(t, "job A's success", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		rig.Exec(t, `update pull_request_heads set ci_read_sha = head_sha where repo = $1 and number = 70`, apitest.CiJobRepository)
		rig.awaitRecordProcessed(t, 70, apitest.EachHeadH1)
		rig.wantFallbackOnly(t, 70, apitest.EachHeadH1)
		standIn.Set(apitest.EachHeadH1, checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success"),
			checkRunAnswer(apitest.EachHeadH1, checkStatesJobB, 902, "completed", "success"))
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(apitest.EachHeadH1); reads == 0 {
			t.Fatal("the pass beside the older listener read nothing of H1")
		}
		rig.awaitSettlement(t, 70, 2)
		events := testserver.SettleOwed(t, rig.CheckStatesRig)
		apitest.WantEvents(t, "job B's run the pass recovered", apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1), apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	})
}

func eachRefreshedHead(t *testing.T, first, count int, write func(n int, sha string) error) {
	t.Helper()
	const goroutines = 8
	failures := make([]error, count)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for n := first + g; n < first+count; n += goroutines {
				if failures[n-first] = write(n, fmt.Sprintf("%040x", n)); failures[n-first] != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles is case 4g(iii) of
// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: in a process with no GitHub App key,
// where the record watch alone marks, a record written while the watch's NATS connection is cut and
// replaced still marks the issue, and the settle publishes k3 at H6 yes; the watch keeps the shared
// hold it took once, across both connections, with no new take-over.
func TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
	proxy := testnats.StartProxy(t, rig.Listener.Uri)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	testserver.SettleOwed(t, rig.CheckStatesRig)
	clients := rig.runWatchOnly(t, proxy.URL())
	rig.settleAttach(t)
	holder := rig.watchHolder(t)
	proxy.Cut()
	for _, client := range clients() {
		client.Connection().Close()
	}
	rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
	proxy.Restore()
	rig.awaitDueMark(t, rig.Issue)
	wantCISuccess(t, "the write in the gap", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	if again := rig.watchHolder(t); again != holder {
		t.Fatalf("the CI record watch's hold is %q after the replaced connection, want %q still: no new take-over", again, holder)
	}
}

// TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass: with no CI record watch running,
// as in a process whose watch is detached, #70 of ACME-1 is open at H6 and stamped read, the record
// of k3's job's success that the settler published yes has expired with the deadline the row
// holds, and a webhook of job B makes the record again, whole and holding job B's run alone with
// its suite's facts. The settle reads k3 no, its CI case absent, and leaves the passed deadline as
// it is; the next reconcile pass, though that record carries the head, reads the head whole from
// GitHub, which lists both jobs' runs, and writes k3's job's run; and the settle after it
// publishes k3 yes. It fails where the settle moves a passed deadline on, where the pass moves on
// the deadline of a record still there with no read, and where the pass stamps a carried head
// whose deadline had passed with no read.
func TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	rig.ageHead(t, 70)
	rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
	wantCISuccess(t, "the record before it expired", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	rig.Exec(t, `update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, apitest.CiJobRepository)
	rig.Listener.Expire(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
	rig.Record(70, settledH6, checkStatesJobB, 962, "completed", "success")
	if again := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6); !again.RunsWhole || len(again.Checks) != 1 || len(again.Runs) != 0 {
		t.Fatalf("the record made again is %+v, want it whole and holding job B's run alone", again)
	}
	standIn.Set(settledH6, checkRunAnswer(settledH6, apitest.CheckStatesJob, 961, "completed", "success"),
		checkRunAnswer(settledH6, checkStatesJobB, 962, "completed", "success"))

	rig.Owe(t, rig.Issue)
	apitest.WantEvents(t, "k3 at H6 in the record made again", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
		apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
	if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, settledH6, "k3"); row.CiCase != core.CiCaseAbsentForTest {
		t.Fatalf("k3 at H6 has ci_case %q in the record made again, want %s", row.CiCase, core.CiCaseAbsentForTest)
	}
	if !rig.deadlinePassed(t, 70) {
		t.Fatal("the settle moved #70's passed deadline on, so no pass finds the record made again")
	}

	rig.reconcilePass(t, client)
	if reads := standIn.runsRead(settledH6); reads != 1 {
		t.Fatalf("the pass read H6's check runs %d times, want once: a record that carries its head past the row's deadline is read whole", reads)
	}
	if run := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6).Checks[contracts.CheckNameKey(apitest.CheckStatesJob)]; run.CheckRunID != 961 {
		t.Fatalf("the record after the pass holds k3's job's run %+v, want run 961", run)
	}

	rig.Owe(t, rig.Issue)
	wantCISuccess(t, "the settle after the pass", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
}

func expiredAndRecovered(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client, *cireconcile.Reconciler) {
	t.Helper()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.Issue)
	rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "in_progress", "")
	rig.awaitRecordProcessed(t, 70, settledH6)
	apitest.WantEvents(t, "k3 at H6 while its run goes on", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6),
		apitest.StateWant{Check: "k3", Head: settledH6, State: "no", Reason: "no_result"})
	reconciler := rig.Reconciler(t, client, rig.markedWrites(t))
	reconciler.Pass(t.Context())
	if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
		t.Fatalf("the first pass stamped #70 at %q, want H6, which the webhook's record carries", stamped)
	}
	rig.expireRecord(t, apitest.CiJobRepository, 70, settledH6)
	if left := dueMarks(t, rig.Database); left != 0 {
		t.Fatalf("the record's expiry left %d marks, want none: no write marks it", left)
	}
	standIn.concluded(settledH6, 961, "success")
	reconciler.Pass(t.Context())
	rig.startSummaryLoop(t)
	rig.awaitSettlement(t, 70, 1)
	rig.awaitDueMarks(t, rig.Issue, 3)
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 3 {
		t.Fatalf("the reconcile's write of #70's run at H6, the suite it added, the suite's completion and the settlement left %d marks of %s, want 3", marks, rig.Issue)
	}
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the settle after the reconcile pass", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client, reconciler
}

func publishedWebhookYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.Issue)
	rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
	rig.awaitSettlement(t, 70, 1)
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the webhook's success", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client
}

type writerProbes struct {
	mu         sync.Mutex
	carries    map[string]int
	has        map[string]int
	carriesErr error
}

func (p *writerProbes) Wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &probedWriter{Writer: writer, probes: p}
}

func (p *writerProbes) carried(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.carries[number]
}

func (p *writerProbes) had(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.has[number]
}

type probedWriter struct {
	cireconcile.Writer
	probes *writerProbes
}

func (w *probedWriter) CarriesHead(owner, repo, number, sha string) (cirecord.Carriage, error) {
	w.probes.mu.Lock()
	if w.probes.carries == nil {
		w.probes.carries = map[string]int{}
	}
	w.probes.carries[number]++
	err := w.probes.carriesErr
	w.probes.mu.Unlock()
	if err != nil {
		return cirecord.Carriage{}, err
	}
	return w.Writer.CarriesHead(owner, repo, number, sha)
}

func (w *probedWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	w.probes.mu.Lock()
	if w.probes.has == nil {
		w.probes.has = map[string]int{}
	}
	w.probes.has[number]++
	w.probes.mu.Unlock()
	return w.Writer.HasRecord(ctx, owner, repo, number, sha)
}

func (r *ciSettlementRig) deadlinePassed(t *testing.T, number int) bool {
	t.Helper()
	var passed bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select coalesce(ci_record_expires_at <= now(), false) from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&passed); err != nil {
		t.Fatalf("read the deadline of #%d: %v", number, err)
	}
	return passed
}

func wantExpiresBefore(t *testing.T, firstName string, first time.Time, laterName string, later time.Time) {
	t.Helper()
	if !first.Before(later) {
		t.Fatalf("%s expires at %s and %s at %s, want %s first: it is put first", firstName, first, laterName, later, firstName)
	}
}

func wantFutureMark(t *testing.T, rig *testserver.CheckStatesRig, due time.Time) {
	t.Helper()
	var marks, dueNow int
	var at time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where due_at <= now()), coalesce(max(due_at), 'epoch')
		from check_states_owed where issue_key = $1`, rig.Issue).Scan(&marks, &dueNow, &at); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.Issue, err)
	}
	if marks != 1 || dueNow != 0 || at.Sub(due).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, %d due now, the last due at %s; want one, due at %s", rig.Issue, marks, dueNow, at, due)
	}
}

func settleWhenDue(t *testing.T, rig *testserver.CheckStatesRig) []apitest.CheckStatesEvent {
	t.Helper()
	testwait.Until(t, "a mark of "+rig.Issue+" to fall due", func() (int, bool) {
		due := apitest.DueCheckStateMarks(t, rig.Database)
		return due, due > 0
	})
	return testserver.SettleOwed(t, rig)
}

func (r *ciSettlementRig) ageHead(t *testing.T, number int) {
	t.Helper()
	r.Exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number = $2`, apitest.CiJobRepository, number)
}

func (r *ciSettlementRig) stampedAt(t *testing.T, number int) string {
	t.Helper()
	var stamped *string
	if err := r.Database.Pool.QueryRow(t.Context(), `select ci_read_sha from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&stamped); err != nil {
		t.Fatalf("read the stamp of #%d: %v", number, err)
	}
	if stamped == nil {
		return ""
	}
	return *stamped
}

func (r *ciSettlementRig) expireRecord(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	r.awaitRecordProcessedOf(t, repo, number, sha)
	r.Listener.Expire(owner, name, number, sha)
	r.Exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = $2`, repo, number)
	r.awaitExpiredOf(t, repo, number, sha)
}

func (r *ciSettlementRig) awaitExpired(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitExpiredOf(t, apitest.CiJobRepository, number, sha)
}

func (r *ciSettlementRig) awaitExpiredOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	key := cirecord.Key(owner, name, strconv.Itoa(number), sha)
	bucket := r.Listener.Bucket()
	testwait.Until(t, fmt.Sprintf("the record of %s#%d at %.6s to expire and its deadline to pass", repo, number, sha), func() (bool, bool) {
		_, err := bucket.Get(t.Context(), key)
		if !errors.Is(err, jetstream.ErrKeyNotFound) {
			return false, false
		}
		passed := r.CountRows(t, `select count(*) from pull_request_heads where repo = $1 and number = $2 and ci_record_expires_at <= now()`, repo, number) == 1
		return passed, passed
	})
}

func (g *reconcileStandIn) RequestCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (p *writerProbes) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, count := range p.carries {
		total += count
	}
	for _, count := range p.has {
		total += count
	}
	return total
}

func (r *ciSettlementRig) limitedReconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	reconciler := r.Reconciler(t, client, wrap)
	reconciler.Limits = ratelimit.New(r.Database.Pool)
	if _, err := reconciler.Limits.Record(t.Context(), githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record an App-wide rate limit: %v", err)
	}
	return reconciler
}

func wantStateIn(t *testing.T, what string, rig *testserver.CheckStatesRig, repo, head, state, reason string) {
	t.Helper()
	row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, repo, head, "k3")
	if !held || row.State != state || row.Reason != reason {
		t.Fatalf("%s: k3 at %s@%.7s is published %+v (held %v), want %s for %q", what, repo, head, row, held, state, reason)
	}
}

func (r *ciSettlementRig) awaitSettled(t *testing.T, number int, sha string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener marking the record of #%d at %.7s settled", number, sha), func() (bool, bool) {
		settled := r.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha).SettledEmitted
		return settled, settled
	})
}

func (r *ciSettlementRig) runWatchOnly(t *testing.T, url string) (clients func() []*envoybustest.Client) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.Callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	var mu sync.Mutex
	var connected []*envoybustest.Client
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			client, err := envoybustest.Connect([]string{url}, envoybustest.WithName(name))
			if err == nil {
				mu.Lock()
				connected = append(connected, client)
				mu.Unlock()
			}
			return client, err
		},
		Pool:       r.Database.Pool,
		Leases:     leases,
		Broker:     api.ServerDepsForTest(r.Served).Events,
		Attributor: api.ServerDepsForTest(r.Served).Attributor,
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with no GitHub App key: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	return func() []*envoybustest.Client {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(connected)
	}
}

func (r *ciSettlementRig) settleAttach(t *testing.T) {
	t.Helper()
	r.awaitDueMark(t, r.Issue)
	if events := testserver.SettleOwed(t, r.CheckStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the watch's attach mark published %v, want nothing: no state changed", apitest.EventLines(events))
	}
	if left := dueMarks(t, r.Database); left != 0 {
		t.Fatalf("%d marks are left once the attach mark is settled, want none", left)
	}
}

func (r *ciSettlementRig) watchHolder(t *testing.T) string {
	t.Helper()
	var holder string
	if err := r.Database.Pool.QueryRow(t.Context(),
		`select holder::text from duty_holds where name = 'dispatch-ci-record-watch' and expires_at > now()`).Scan(&holder); errors.Is(err, pgx.ErrNoRows) {
		return ""
	} else if err != nil {
		t.Fatalf("read the CI record watch's hold: %v", err)
	}
	return holder
}

func rig4g(t *testing.T) *ciSettlementRig {
	t.Helper()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{NoSummaryLoop: true})
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	testserver.SettleOwed(t, rig.CheckStatesRig)
	rig.runWatchOnly(t, rig.Listener.Uri)
	rig.settleAttach(t)
	rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
	rig.awaitRecordProcessed(t, 70, settledH6)
	rig.awaitDueMark(t, rig.Issue)
	wantCISuccess(t, "the success after the start", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	return rig
}

func refusedThenExpired(t *testing.T, inFlight bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, settledH6, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, settledH7, "open", "")
	rig.ageHead(t, 70)
	rig.ageHead(t, 71)
	rig.startIntake(t, rig.Issue)
	rig.Record(71, settledH7, apitest.CheckStatesJob, 971, "completed", "success")
	rig.awaitSettlement(t, 71, 1)
	rig.awaitSettled(t, 71, settledH7)
	rig.awaitRecordProcessed(t, 71, settledH7)
	standIn.Answer(settledH6, http.StatusNotFound)
	settle := func() {
		rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, settledH6)
		rig.awaitRecordProcessed(t, 70, settledH6)
		wantCISuccess(t, "the webhook's success at H6", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", settledH6), settledH6)
	}
	gaveUp := func() {
		t.Helper()
		if given := rig.CountRows(t, `select count(*) from pull_request_heads where repo = $1 and number = 70 and ci_gave_up_sha = head_sha`, apitest.CiJobRepository); given != 1 {
			t.Fatal("the pass did not give up #70 at H6, which GitHub refused")
		}
		if stamped := rig.stampedAt(t, 71); stamped != settledH7 {
			t.Fatalf("the pass stamped #71 at %q, want H7", stamped)
		}
	}
	if !inFlight {
		rig.reconcilePass(t, client)
		gaveUp()
		rig.awaitDueMark(t, rig.Issue)
		testserver.SettleOwed(t, rig.CheckStatesRig)
		settle()
	} else {
		arrived, release := standIn.Hold(settledH6)
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			rig.reconcilePass(t, client)
		}()
		testwait.Until(t, "the pass's read of H6", func() (bool, bool) {
			select {
			case <-arrived:
				return true, true
			default:
				return false, false
			}
		})
		settle()
		if marks := rig.CountRows(t, `select count(*) from check_states_owed where issue_key = $1`, rig.Issue); marks != 0 {
			t.Fatalf("the settle before the refusal left %d marks of %s, want none: the head was not given up then", marks, rig.Issue)
		}
		release()
		testwait.Until(t, "the pass to end", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
				return false, false
			}
		})
		gaveUp()
		rig.awaitDueMark(t, rig.Issue)
		if events := testserver.SettleOwed(t, rig.CheckStatesRig); len(events) != 0 {
			t.Fatalf("the settle of the refusal's mark published %v, want nothing: k3 at H6 stays yes", apitest.EventLines(events))
		}
	}
	wantFutureMark(t, rig.CheckStatesRig, rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6).Add(time.Second))
	rig.ExpireKey(t, apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
	rig.Exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, apitest.CiJobRepository)
	apitest.WantEvents(t, "k3 at the given-up H6 once its record expired", apitest.EventsOfCheck(settleWhenDue(t, rig.CheckStatesRig), "k3", settledH6),
		apitest.StateWant{Check: "k3", Head: settledH6, State: "unknown", Reason: "read_failed"})
	return rig, standIn, client
}

func jobBNeverDelivered(t *testing.T, verify bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithTwoJobs, apitest.CheckStatesRigOptions{CiVerify: verify})
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.Issue)
	rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "")
	rig.awaitDueMark(t, rig.Issue)
	testserver.SettleOwed(t, rig.CheckStatesRig)
	jobA := checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
	jobB := checkRunAnswer(apitest.EachHeadH1, checkStatesJobB, 902, "completed", "success")
	if verify {
		standIn.Set(apitest.EachHeadH1, jobA)
	} else {
		standIn.Set(apitest.EachHeadH1, jobA, jobB)
	}
	rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
	if verify {
		verifyRead(t, rig.Reconciler(t, client, nil), standIn, apitest.EachHeadH1, 0)
		standIn.Set(apitest.EachHeadH1, jobA, jobB)
	}
	rig.awaitSettlement(t, 70, 1)
	wantCISuccess(t, "job A's late success", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	wantJobBAbsent(t, rig)
	return rig, standIn, client
}

func wantJobBAbsent(t *testing.T, rig *ciSettlementRig) {
	t.Helper()
	row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4")
	if !held || row.State != "no" || row.CiCase != "absent" {
		t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent: job B's run was never recovered", row, held)
	}
}

// TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState: with the listener's
// verification on (ENVOY_CI_VERIFY), #70 of ACME-1 is open at H1, whose success of k3's job a verify
// pass read, the listener settled and the settler published yes. A rerun starts in a suite of its
// own: its workflow_run delivery lands first, and the mark the record watch leaves for the suite's
// facts is settled with nothing to publish (suiteRequested). The rerun's first check-run webhook is
// its terminal failure: the record stays settlement-ready, and the record watch marks ACME-1 once
// for that write, which moves the success into the record's other runs (cistore.State.Runs) that
// the selection reads; the listener asks Dispatch to verify the new snapshot.
//
//   - (a) GitHub refuses the read for good (404): the verify pass marks ACME-1 before it deletes
//     the request, a mark beside the rerun's, and never marks the record verified, and the settle
//     publishes k3 no for fail.
//   - (b) GitHub answers 500 to every read, the request is then deleted unanswered, as Dispatch
//     deletes one whose read it gives up, and the listener gives the episode up at the request's
//     next timeout: its record holds the give-up (VerifyStopped, the snapshot's hash, with no
//     claim) and no settlement. The record watch marks ACME-1 for that write, beside the rerun's
//     mark, and the settle publishes k3 no for fail while GitHub still answers 500.
//   - (c) GitHub answers the failure: the verify pass marks the record verified and the listener
//     settles it. Neither the verify pass nor the record watch marks beyond the rerun's write, so
//     ACME-1's two marks are the rerun's and the settlement's (eventApply.settlement), and the
//     settle publishes k3 no for fail.
//
// The server's stand-in logs no request. It fails at a settler that appends no
// check.state_changed; with the verify pass's mark of a refusal off, (a) publishes nothing.
func TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState(t *testing.T) {
	t.Parallel()
	t.Run("(a) GitHub refuses the read for good", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, apitest.EachHeadH1, 902)
		before := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
		standIn.Answer(apitest.EachHeadH1, http.StatusNotFound)
		reads := standIn.runsRead(apitest.EachHeadH1)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, apitest.EachHeadH1, reads)
		rig.awaitDueMarks(t, rig.Issue, 2)
		if after := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); after.VerifiedRev != before.VerifiedRev {
			t.Fatalf("the refused verify marked the record verified (revision %d to %d), want it left", before.VerifiedRev, after.VerifiedRev)
		}
		apitest.WantEvents(t, "the refused rerun", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	})
	t.Run("(b) the listener gives the episode up while GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, apitest.EachHeadH1, 902)
		rig.stopSummary()
		fake, passes := rig.summaryOnFakeClock(t)
		standIn.Answer(apitest.EachHeadH1, http.StatusInternalServerError)
		reads := standIn.runsRead(apitest.EachHeadH1)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure")
		passes.awaitRecord(t, fake, rig.Listener, 70, apitest.EachHeadH1)
		writer := rig.Listener.Writer()
		request := testwait.Until(t, "the listener's first verify request for the rerun", func() (contracts.CIVerifyRequest, bool) {
			fake.Advance(20 * time.Millisecond)
			requests, err := writer.VerifyRequests(testwait.Context(t))
			if err != nil {
				t.Fatalf("read verify requests: %v", err)
			}
			if len(requests) == 1 {
				return requests[0], true
			}
			return contracts.CIVerifyRequest{}, false
		})
		verifyRead(t, reconciler, standIn, apitest.EachHeadH1, reads)
		rig.awaitRecordProcessed(t, 70, apitest.EachHeadH1)
		if marks := dueMarks(t, rig.Database); marks != 1 {
			t.Fatalf("the rerun and a verify read that failed left %d marks, want the rerun's alone", marks)
		}
		if err := writer.DoneVerifying(testwait.Context(t), request); err != nil {
			t.Fatalf("delete the unanswered verify request as Dispatch does when it gives its read up: %v", err)
		}
		passes.awaitRecord(t, fake, rig.Listener, 70, apitest.EachHeadH1)
		passes.advance(t, fake, 2*time.Minute+20*time.Millisecond)
		stopped := testwait.Until(t, "the listener giving the episode up", func() (cirecord.State, bool) {
			fake.Advance(20 * time.Millisecond)
			st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
			return st, st.VerifyStops > 0
		})
		if stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 || stopped.SettledEmitted {
			t.Fatalf("the listener's give-up of its deleted request left %+v, want the episode stopped once without a claim or settlement", stopped)
		}
		rig.awaitDueMarks(t, rig.Issue, 2)
		apitest.WantEvents(t, "the given-up rerun", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	})
	t.Run("(c) GitHub answers the failure", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, apitest.EachHeadH1, 902)
		standIn.Set(apitest.EachHeadH1, checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success"),
			checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure"))
		reads := standIn.runsRead(apitest.EachHeadH1)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, apitest.EachHeadH1, reads)
		rig.awaitSettlement(t, 70, 2)
		rig.awaitSettled(t, 70, apitest.EachHeadH1)
		rig.awaitRecordProcessed(t, 70, apitest.EachHeadH1)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 2 {
			t.Fatalf("the verified failure left %d marks of %s, want 2: the rerun's and the settlement's", marks, rig.Issue)
		}
		apitest.WantEvents(t, "the verified rerun", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	})
}

func (r *ciSettlementRig) suiteRequested(t *testing.T, number int, sha string, id uint64) {
	t.Helper()
	r.Listener.WorkflowRun(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, id, apitest.CiWorkflowPath, "pull_request", id, 1, apitest.CiAttemptStartedAt)
	r.awaitRecordProcessed(t, number, sha)
	testserver.SettleOwed(t, r.CheckStatesRig)
}

func TestAReadWithoutAnAppKeepsTheWebhookRunApp(t *testing.T) {
	t.Parallel()
	rig, standIn, reconciler := verifiedYes(t)
	failed := checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure")
	failed["app"] = nil
	standIn.Set(apitest.EachHeadH1, checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success"), failed)
	reads := standIn.runsRead(apitest.EachHeadH1)
	rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure")
	verifyRead(t, reconciler, standIn, apitest.EachHeadH1, reads)
	st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
	if got := st.Checks[apitest.CheckStatesJob]; got.CheckRunID != 902 || got.AppID != contracts.GithubActionsAppID {
		t.Fatalf("the verify read left check %+v, want run 902 from App %s", got, contracts.GithubActionsAppID)
	}
	rig.awaitSettlement(t, 70, 2)
	rig.awaitSettled(t, 70, apitest.EachHeadH1)
	apitest.WantEvents(t, "the verified rerun", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
}

func verifiedYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *cireconcile.Reconciler) {
	t.Helper()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{CiVerify: true})
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.startIntake(t, rig.Issue)
	standIn.concluded(apitest.EachHeadH1, 901, "success")
	rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
	reconciler := rig.Reconciler(t, client, nil)
	verifyRead(t, reconciler, standIn, apitest.EachHeadH1, 0)
	rig.awaitSettlement(t, 70, 1)
	rig.awaitSettled(t, 70, apitest.EachHeadH1)
	wantCISuccess(t, "the verified success", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	return rig, standIn, reconciler
}

func verifyRead(t *testing.T, reconciler *cireconcile.Reconciler, standIn *reconcileStandIn, sha string, reads int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a verify pass reading %.7s", sha), func() (int, bool) {
		reconciler.Verify(t.Context())
		read := standIn.runsRead(sha)
		return read, read > reads
	})
}

func formerHeadsRig(t *testing.T, options apitest.CheckStatesRigOptions) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, options)
	standIn, client := newReconcileStandIn(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.Issue)
	standIn.concluded(apitest.EachHeadH1, 701, "success")
	return rig, standIn, client
}

func goPass(t *testing.T, reconciler *cireconcile.Reconciler) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		reconciler.Pass(t.Context())
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the reconcile pass to stop", done) })
	return done
}

func goVerify(t *testing.T, reconciler *cireconcile.Reconciler, arrived <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			reconciler.Verify(t.Context())
			select {
			case <-arrived:
				return
			case <-t.Context().Done():
				return
			default:
			}
			if _, reached := testwait.Within(arrived, 20*time.Millisecond); reached {
				return
			}
		}
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the verify pass to stop", done) })
	return done
}

func awaitClosed(t *testing.T, what string, closed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, what, closed)
}

func wantNoRecord(t *testing.T, rig *ciSettlementRig, number int, sha string) {
	t.Helper()
	if key := cirecord.Key(apitest.CiSettlementOwner, apitest.CiSettlementName, strconv.Itoa(number), sha); rig.Listener.Holds(key) {
		t.Fatalf("the bucket holds a record of #%d at %.7s, want none: the read the move overtook wrote nothing", number, sha)
	}
}

func (r *ciSettlementRig) readRequest(t *testing.T, number int, sha string) string {
	t.Helper()
	value, err := json.Marshal(map[string]string{"kind": "read", "owner": apitest.CiSettlementOwner, "repo": apitest.CiSettlementName,
		"number": strconv.Itoa(number), "sha": sha})
	if err != nil {
		t.Fatalf("encode the read request: %v", err)
	}
	key := "read." + cirecord.Key(apitest.CiSettlementOwner, apitest.CiSettlementName, strconv.Itoa(number), sha)
	if _, err := r.Listener.Bucket().Create(testnats.Context(t), key, value); err != nil {
		t.Fatalf("write the read request of #%d: %v", number, err)
	}
	return key
}

func (g *reconcileStandIn) askedAbout(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := 0
	for _, request := range g.requests {
		if strings.Contains(request, sha) {
			asked++
		}
	}
	return asked
}

func (r *ciSettlementRig) headOf(t *testing.T, number int) string {
	t.Helper()
	var head string
	if err := r.Database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&head); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	return head
}

func (r *ciSettlementRig) markedWrites(t *testing.T) func(cireconcile.Writer) cireconcile.Writer {
	return func(writer cireconcile.Writer) cireconcile.Writer { return &markedWriter{Writer: writer, t: t, rig: r} }
}

type markedWriter struct {
	cireconcile.Writer
	t   *testing.T
	rig *ciSettlementRig
}

func (w *markedWriter) marked(write func() (bool, error)) (bool, error) {
	w.t.Helper()
	before := dueMarksHeld(w.t, w.rig.Database, w.rig.Issue)
	changed, err := write()
	if changed {
		w.rig.awaitDueMarks(w.t, w.rig.Issue, before+1)
	}
	return changed, err
}

func (w *markedWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	return w.marked(func() (bool, error) { return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites) })
}

func (w *markedWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	return w.marked(func() (bool, error) { return w.Writer.RecordHeadRuns(ctx, head, observations) })
}

type gatedWriter struct {
	entered, release chan struct{}
	once             sync.Once
	letGo            func()
}

func (g *gatedWriter) Wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &gatedRecordWriter{Writer: writer, gate: g}
}

type gatedRecordWriter struct {
	cireconcile.Writer
	gate *gatedWriter
}

func (w *gatedRecordWriter) Hold() {
	w.gate.once.Do(func() {
		close(w.gate.entered)
		<-w.gate.release
	})
}

func (w *gatedRecordWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	w.Hold()
	return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites)
}

func (w *gatedRecordWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	w.Hold()
	return w.Writer.RecordHeadRuns(ctx, head, observations)
}

func (r *ciSettlementRig) awaitRecordProcessed(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitRecordProcessedOf(t, apitest.CiJobRepository, number, sha)
}

func (r *ciSettlementRig) awaitRecordProcessedOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	want := r.Listener.ExpiresAt(owner, name, number, sha).Truncate(time.Microsecond)
	testwait.Until(t, "the record watch applying the latest put", func() (bool, bool) {
		var applied bool
		if err := r.Database.Pool.QueryRow(testwait.Context(t), `select coalesce(ci_record_expires_at >= $3, false)
			from pull_request_heads where repo = $1 and number = $2`, repo, number, want).Scan(&applied); err != nil {
			t.Fatalf("read the record watch's deadline: %v", err)
		}
		return applied, applied
	})
}

type ciSummaryPasses struct {
	ended               atomic.Int64
	scheduled, revision atomic.Uint64
}

func (p *ciSummaryPasses) SummaryScheduled(_ string, revision uint64, _ string) {
	p.scheduled.Store(revision)
}
func (p *ciSummaryPasses) SummaryPassEnded() {
	p.revision.Store(p.scheduled.Load())
	p.ended.Add(1)
}

func (p *ciSummaryPasses) advance(t *testing.T, fake *clocktest.Fake, by time.Duration) {
	t.Helper()
	before := p.ended.Load()
	fake.Advance(by)
	testwait.Until(t, "the natural summary pass to finish and arm its next timer", func() (int64, bool) {
		ended := p.ended.Load()
		return ended, ended > before
	})
}

func (r *ciSettlementRig) summaryOnFakeClock(t *testing.T) (*clocktest.Fake, *ciSummaryPasses) {
	t.Helper()
	fake, passes := clocktest.New(time.Now()), &ciSummaryPasses{}
	listener, err := cirecordtest.Open(testwait.Context(t), r.Listener.Conn, logging.New("timed-listener"),
		cirecordtest.WithReplicas(1), cirecordtest.WithTTL(r.Listener.Ttl), cirecordtest.WithVerify(true),
		cirecordtest.WithClock(fake), cirecordtest.WithSummaryObserver(passes))
	if err != nil {
		t.Fatalf("open the listener on its fake clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	if err := listener.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the timed listener's cache: %v", err)
	}
	r.Listener.Store = listener
	ctx, cancel := context.WithCancel(t.Context())
	done := cirecordtest.StartSummaryLoop(ctx, listener, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_timed_held", "held"), logging.New("timed-listener"))
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the timed listener to stop", done)
	})
	return fake, passes
}

func (p *ciSummaryPasses) awaitRecord(t *testing.T, fake *clocktest.Fake, ci *apitest.ListenerCIRig, number int, sha string) {
	t.Helper()
	revision := ci.Revision(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha)
	testwait.Until(t, "a completed summary decision on the latest record revision", func() (uint64, bool) {
		fake.Advance(20 * time.Millisecond)
		seen := p.revision.Load()
		return seen, seen >= revision
	})
}

func (r *ciSettlementRig) oldWebhook(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	fake := clocktest.New(time.Now().Add(-cireconcile.MarkWindow - time.Hour))
	listener, err := cirecordtest.Open(testwait.Context(t), r.Listener.Conn, logging.New("older-listener"),
		cirecordtest.WithTTL(r.Listener.Ttl), cirecordtest.WithClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("open a listener with an old webhook clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	completedAt := ""
	if status == "completed" {
		completedAt = apitest.CiRunCompletedAt
	}
	suite := strconv.FormatUint(id, 10)
	if _, err := listener.Record(testwait.Context(t), contracts.CIObservation{
		Owner: apitest.CiSettlementOwner, Repo: apitest.CiSettlementName, Number: strconv.Itoa(number), SHA: sha,
		CheckName: apitest.CheckStatesJob, CheckRunID: id, Status: status, Conclusion: conclusion, ObservedAt: apitest.CiRunCompletedAt,
		CompletedAt: completedAt, AppID: contracts.GithubActionsAppID, SuiteID: suite,
	}); err != nil {
		t.Fatalf("record the old-clock webhook: %v", err)
	}
	if _, err := listener.RecordSuiteEvent(testwait.Context(t), contracts.SuiteEventObservation{
		Owner: apitest.CiSettlementOwner, Repo: apitest.CiSettlementName, Number: strconv.Itoa(number), SHA: sha,
		SuiteID: suite, Event: "pull_request", Path: apitest.CiWorkflowPath, RunID: suite, Attempt: 1, RunStartedAt: apitest.CiAttemptStartedAt,
	}); err != nil {
		t.Fatalf("fold the old-clock workflow run: %v", err)
	}
	if status == "completed" {
		if _, err := listener.RecordSuite(testwait.Context(t), apitest.CiSuiteCompleted(apitest.CiSettlementOwner, apitest.CiSettlementName, number, sha, id, conclusion, apitest.CiRunCompletedAt)); err != nil {
			t.Fatalf("fold the old-clock check suite: %v", err)
		}
	}
}

func (r *ciSettlementRig) wantFallbackOnly(t *testing.T, number int, sha string) {
	t.Helper()
	writer := r.Listener.Writer()
	carriage, err := writer.CarriesHead(apitest.CiSettlementOwner, apitest.CiSettlementName, strconv.Itoa(number), sha)
	if err != nil || !carriage.Carried || carriage.Overflowed {
		t.Fatalf("the old-clock webhook carries #%d: %+v, %v; want carried, not overflowed", number, carriage, err)
	}
	marks, err := writer.ReadMarks(testwait.Context(t), time.Now(), time.Now().Add(-cireconcile.MarkWindow), cirecord.MarksCursor{})
	if err != nil || marks.Cursor.At.IsZero() || (!marks.Newest.IsZero() && time.Since(marks.Newest) < cireconcile.MarkWindow) {
		t.Fatalf("the read of the last hour's marks is %+v, %v; want a successful read with no recent webhook", marks, err)
	}
	var onlyFallback bool
	if err := r.Database.Pool.QueryRow(testwait.Context(t), `select ci_read_sha = head_sha and ci_gave_up_sha is distinct from head_sha
		and ci_record_expires_at > now() from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`,
		apitest.CiJobRepository, number, sha).Scan(&onlyFallback); err != nil || !onlyFallback {
		t.Fatalf("#%d is selectable only by the stamped-head fallback: %t, %v", number, onlyFallback, err)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// and reads as the commit of the fork it was learned through (read_via, the rig's repository) is
// settled by the row's own key, while its CI record is the fork's, under the commit's repository:
//
//   - a: a head the CI reconcile gave up for good (ci_gave_up_sha): the fork's webhook success at it
//     settles (the listener's settlement marks the issue, through read_via), the settle stores when
//     its record expires on the parent's row (ci_record_expires_at), and schedules the mark a second
//     after that expiry that case 4h schedules for a given-up head of the issue's own repository;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the expiry's update reads the subject's repository (no deadline, no mark); the former
// heads' statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); the settlement's mark reads no read_via (no
// settle).
func TestAParentHeadsSettleReadsItsRowByItsOwnKeyInLegacyMode(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCISettlementRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, parent, 70, settledH6, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $2, ci_gave_up_sha = $3, event_at = now() - interval '1 hour'
		where repo = $1 and number = 70`, parent, apitest.CiJobRepository, settledH6)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 99, settledH7, "open", "")

	t.Run("a the expiry of a given-up parent head", func(t *testing.T) {
		rig.startIntake(t, rig.Issue)
		rig.Record(70, settledH6, apitest.CheckStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, settledH6)
		rig.Record(99, settledH7, apitest.CheckStatesJob, 991, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, settledH7)

		testserver.SettleOwed(t, rig.CheckStatesRig)

		want := rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, settledH6)
		var stored *time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70`,
			parent).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", parent, err)
		}
		if stored == nil || !stored.Equal(want.Truncate(time.Microsecond)) {
			t.Fatalf("%s#70's ci_record_expires_at = %v, want the record's expiry %s", parent, stored, want)
		}
		wantFutureMark(t, rig.CheckStatesRig, want.Add(time.Second))
	})

	t.Run("b the former heads of an open parent pull request", func(t *testing.T) {
		const formerH5 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
		rig.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, parent, formerH5)

		subjects, err := core.CheckStateSubjectsForTest(t.Context(), rig.Database.Pool, []delivery.AttributedHead{{
			Repo: parent, HeadRepo: apitest.CiJobRepository, Number: 70, HeadSHA: settledH6, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		want := map[string]struct {
			pull    core.CheckStatePullRequestForTest
			current bool
		}{
			formerH5:  {*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: true, RowRepo: parent}), false},
			settledH6: {*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: false, RowRepo: parent, OrdinaryRepo: parent}), true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[core.CheckStateSubjectHeadForTest(&subject)]
			if !held || seen[core.CheckStateSubjectHeadForTest(&subject)] || core.CheckStateSubjectRepoForTest(&subject) != apitest.CiJobRepository || core.CheckStateSubjectCurrentForTest(&subject) != wanted.current ||
				len(core.CheckStateSubjectPullRequestsForTest(&subject)) != 1 || core.CheckStateSubjectPullRequestsForTest(&subject)[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, settledH6, formerH5, apitest.CiJobRepository, wanted.pull, wanted.current)
			}
			seen[core.CheckStateSubjectHeadForTest(&subject)] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, settledH6, formerH5)
		}
	})
}

func TestTheSettlerReadsSharedCIOnceAndStoresExpiryOnBothPullRequestRows(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, parent, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, apitest.CiJobRepository, parent)

	owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	want := rig.Listener.ExpiresAt(owner, name, 70, apitest.EachHeadH1).Truncate(time.Microsecond)
	counting := &countingCIRecords{records: rig.Listener.Reader}
	(*apiMoveDelivery.CheckStatesSettlerCiRecordsForTest(rig.Settler)) = counting
	testserver.SettleOwed(t, rig)

	// k3 names no ci_repo, and the parent's row is read through the fork (read_via), so k3 reads the
	// fork's record of #70, which both rows share, once, as main read it; the settle asks the
	// listener nothing of the parent.
	if reads := counting.reads.Load(); reads != 1 {
		t.Errorf("settling the shared head read %d CI records, want 1", reads)
	}
	for _, repo := range []string{parent, apitest.CiJobRepository} {
		var stored *time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
			where repo = $1 and number = 70 and head_sha = $2`, repo, apitest.EachHeadH1).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", repo, err)
		}
		if stored == nil || !stored.Equal(want) {
			t.Errorf("%s#70's ci_record_expires_at = %v, want the shared record's expiry %s", repo, stored, want)
		}
	}
}

func TestScopedCIRecordsKeepTheirOwnPullRequestExpiries(t *testing.T) {
	t.Parallel()
	r := apitest.NewListenerCIRig(t)
	const fork, parent = "acme/widgets", "upstream/widgets"
	const number = 5
	sha := apitest.CiRecordSHA(406)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	r.Webhook("acme", "widgets", number, sha, "acme-unit", 4060, "completed", "success", at)
	r.Webhook("upstream", "widgets", number, sha, "upstream-unit", 4061, "completed", "success", at)
	forkExpiry := r.ExpiresAt("acme", "widgets", number, sha)
	parentExpiry := r.ExpiresAt("upstream", "widgets", number, sha)
	if !forkExpiry.Before(parentExpiry) {
		t.Fatalf("the fixture needs the fork record to expire before the upstream record: fork %s, upstream %s", forkExpiry, parentExpiry)
	}
	forkCheck := apitest.StateCheckBlock("k-fork", "acme-unit")
	forkCheck.CIRepo = fork
	parentCheck := apitest.StateCheckBlock("k-upstream", "upstream-unit")
	parentCheck.CIRepo = parent
	head := *core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{
		Repo: fork, Sha: sha, Checks: []displaymodel.CheckBlock{forkCheck, parentCheck},
		PullRequests: []core.CheckStatePullRequestForTest{
			*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number}),
			*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number, RowRepo: parent, IsFormer: true}),
		},
	})
	head.PullChecks = []workflowstore.PullCheckScope{
		{Number: number, Checks: []string{forkCheck.BlockID}},
		{Repository: parent, Number: number, Checks: []string{parentCheck.BlockID}},
	}
	answers, expiry, _, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), r.Reader, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range head.Checks {
		answer, proved := answers[check.BlockID]
		if got := stateOfCheck(check, head, answer, proved); got.state != model.PassStandsYes || !got.proved {
			t.Errorf("%s is %+v, want a proved CI pass", check.BlockID, got)
		}
	}
	want := map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{
		*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Number: number}):               *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: forkExpiry, Latest: forkExpiry}),
		*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: parent, Number: number}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: parentExpiry, Latest: parentExpiry, IsFormer: true}),
	}
	if got := apiMoveDelivery.CiExpiryByPRForTest(&expiry); !sameExpiry(got, want) {
		t.Errorf("explicitly scoped rows have expiry %+v, want each row's own record expiry %+v", got, want)
	}
}

func TestAReadErrorKeepsExpiryForEveryRowOfTheSameListenerKey(t *testing.T) {
	t.Parallel()
	r := apitest.NewListenerCIRig(t)
	const fork = "acme/widgets"
	sha := apitest.CiRecordSHA(407)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	r.Put("acme", "widgets", 3, sha, "not a record")
	r.Webhook("acme", "widgets", 5, sha, "acme-unit", 4070, "completed", "success", at)
	expires := r.ExpiresAt("acme", "widgets", 5, sha)
	checks := []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", "acme-unit"), apitest.StateCheckBlock("k4", "acme-unit")}
	head := *core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{
		Repo: fork, Sha: sha, Checks: checks,
		PullRequests: []core.CheckStatePullRequestForTest{
			*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 3, RowRepo: "parent-a/widgets"}),
			*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5, RowRepo: "parent-b/widgets", IsFormer: true}),
			*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5, RowRepo: "parent-c/widgets"}),
		},
	})
	head.PullChecks = []workflowstore.PullCheckScope{
		{Repository: "parent-a/widgets", Number: 3, Checks: []string{"k3"}},
		{Repository: "parent-b/widgets", Number: 5, Checks: []string{"k3"}},
		{Repository: "parent-c/widgets", Number: 5, Checks: []string{"k4"}},
	}
	_, expiry, _, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), r.Reader, head)
	if err == nil || apiMoveDelivery.CiReadSettlesForTest(err) {
		t.Fatalf("the read of #3 returned %v, want a hard read error", err)
	}
	want := map[apiMoveDelivery.CheckStatePRRowForTest]apiMoveDelivery.PrExpiryForTest{
		*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: "parent-b/widgets", Number: 5}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires, IsFormer: true}),
		*apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: "parent-c/widgets", Number: 5}): *apiMoveDelivery.NewPrExpiryForTest(apiMoveDelivery.PrExpiryFieldsForTest{Earliest: expires, Latest: expires}),
	}
	if got := apiMoveDelivery.CiExpiryByPRForTest(&expiry); !sameExpiry(got, want) {
		t.Errorf("the read's expiry is %+v, want the shared #5 record's expiry for both rows %+v", got, want)
	}
}
