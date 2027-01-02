//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func stateOfCheck(check displaymodel.CheckBlock, head checkkit.CheckStateHeadForTest, answer checkkit.CheckStateCIForTest, proved bool) ciStateWant {
	placed := check
	placed.Results = slices.Clone(check.Results)
	var ci *model.CheckCI
	if proved {
		ci = checkkit.CheckStateCICiForTest(&answer)
		if checkkit.CheckStateCIResultForTest(&answer) != nil {
			derived := *checkkit.CheckStateCIResultForTest(&answer)
			moved := false
			derived.CommitStands, derived.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
			placed.Results = append(placed.Results, derived)
		}
	}
	number := checkkit.CheckStatePullRequestNumberForTest(&checkkit.CheckStateHeadPullRequestsForTest(&head)[0])
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: checkkit.CheckStateHeadRepoForTest(&head), Commit: checkkit.CheckStateHeadShaForTest(&head), PullRequest: &number}
	subject := checkkit.SubjectStateForTest(placed, basis, checkkit.CheckStateHeadRepoForTest(&head), checkkit.CheckStateCIFallbackForTest(&answer), checkkit.PassAndFailCommitsForTest(placed), ci)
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
	current := func(numbers ...int) []checkkit.CheckStatePullRequestForTest {
		prs := make([]checkkit.CheckStatePullRequestForTest, len(numbers))
		for index, number := range numbers {
			prs[index] = *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})
		}
		return prs
	}
	type row struct {
		name   string
		sha    string
		prs    []checkkit.CheckStatePullRequestForTest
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
		{name: "no row at a former head", prs: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 8, IsFormer: true})}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, detail: "the record holds no row of the head"},
		{name: "a success at a former head", prs: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 9, IsFormer: true})}, write: func(sha string) {
			r.Webhook(repo, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.Webhook(repo, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}},
		{name: "a read that fails at a commit one number's current and former rows share",
			prs:    []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5}), *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 5, RowRepo: "upstream/widgets", IsFormer: true})},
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
		prs            []checkkit.CheckStatePullRequestForTest
	}{
		{"delivered in progress, then completed, read #40 first", false, []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"delivered in progress, then completed, read #41 first", false, []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
		{"delivered completed, then in progress, read #40 first", true, []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true}), *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41})}},
		{"delivered completed, then in progress, read #41 first", true, []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 41}), *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 40, IsFormer: true})}},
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
			sha = apitest.CiRecordSHA(checkkit.CheckStatePullRequestNumberForTest(&row.prs[0]))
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
		head := *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: repo, Sha: sha, Checks: checks, PullRequests: row.prs})
		answers, err := apidelivery.CheckStatesCIAtForTest(t.Context(), read, cievents.DispatchChecks{}, head)
		if failed := err != nil; failed != row.failed {
			t.Fatalf("%s: the read answered %v, want failed %t", row.name, err, row.failed)
		}
		if err != nil {
			if len(answers) != 0 || !errors.Is(err, readErr) {
				t.Fatalf("%s: the read answered %d states and %v, want no states and the injected read error", row.name, len(answers), err)
			}
			pullRequest := "#" + strconv.Itoa(checkkit.CheckStatePullRequestNumberForTest(&row.prs[0]))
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
				t.Fatalf("%s: %s is %+v, want %+v (the read: %+v)", row.name, check.BlockID, got, want, checkkit.CheckStateCICiForTest(&answer))
			}
		}
		if row.detail != "" {
			if answer := answers["k3"]; checkkit.CheckStateCICiForTest(&answer) == nil || !strings.Contains(checkkit.CheckStateCICiForTest(&answer).Detail, row.detail) {
				t.Fatalf("%s: k3 reads %+v, want a detail holding %q", row.name, checkkit.CheckStateCICiForTest(&answer), row.detail)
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
	evidence := (*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler))
	(*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = failingCIReader{err: errors.New("the CI record's tables do not answer")}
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
	apitest.WantRetryDuring(t, left, began, ended, (*core.CheckStatesScheduleRetryForTest(apidelivery.CheckStatesSettlerScheduleForTest(rig.Settler))))
	if len(failed) != 0 {
		t.Errorf("the first, failed CI read published %v, want no events", apitest.EventLines(failed))
	}
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); held {
		t.Errorf("the first, failed CI read stored %+v, want no published state", row)
	}

	(*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = evidence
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
	apitest.WantRetryDuring(t, retry, began, ended, (*core.CheckStatesScheduleRetryForTest(apidelivery.CheckStatesSettlerScheduleForTest(rig.Settler))))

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
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != checkkit.CiCaseReadFailedForTest || check.CI.Commit != apitest.EachHeadH1 ||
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
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}},
			routeG:         stateAt{state: "yes", ciCase: checkkit.CiCaseNotCompletedForTest, roles: []string{core.CiResultRoleForTest}},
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
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: checkkit.CiCaseNotCompletedForTest},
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
				(*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: (*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)), repo: row.unreadRepo}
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
	publisher, err := envoybustest.ConnectOwningStream([]string{uri}, envoybustest.WithName("listener-publisher"), envoybustest.WithLogger(envoybustest.Logger(t)))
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
	intakeLog := envoybustest.Logger(t)
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{r.uri}, envoybustest.WithName(name), envoybustest.WithLogger(intakeLog))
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
		(*core.CheckStatesHooksAfterComputeForTest(apidelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) { cancel() }
		apidelivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
		(*core.CheckStatesHooksAfterComputeForTest(apidelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = nil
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
		stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest})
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
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != checkkit.CiCaseNotCompletedForTest {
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
			if event.Payload.CICase == apidelivery.CiCaseFailureForTest {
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
			if len(failed) != 1 || failed[0].Payload.CICase != apidelivery.CiCaseFailureForTest ||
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
			if len(got) != 1 || got[0].Payload.CICase != apidelivery.CiCaseFailureForTest {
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
	if !held || failed.State != "no" || failed.CiCase != apidelivery.CiCaseFailureForTest {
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

func TestEventFedCIQueuesAndSupersedesAnOpenHeadWithoutAResultsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.Handler, rig)

	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, 902, "queued", "", apitest.CiRunStartedAt, "")
	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 902, apitest.CiWorkflowPath, "schedule", 902, 1, apitest.CiAttemptStartedAt)
	recorded, err := (*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)).Read(t.Context(), apitest.CiJobRepository, apitest.EachHeadH1)
	if err != nil {
		t.Fatal(err)
	}
	at := delivery.NewestHead{Repo: apitest.CiJobRepository, HeadSHA: apitest.EachHeadH1, Number: 70}
	selected, _ := checkkit.CiSelectForTest(recorded, apidelivery.CheckStatesSettlerDispatchForTest(rig.Settler), cichecks.Map{}, []string{checkStatesJobB}, true, at)
	if !checkkit.EventAbsenceVerifiedForTest(recorded) || selected[checkStatesJobB].Case != cichecks.CaseAbsent {
		t.Fatalf("ordinary selection with the filtered queued run: %+v, want absent from a complete record", selected[checkStatesJobB])
	}
	testserver.SettleOwed(t, rig)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State == "yes" || row.CiCase == checkkit.CiCaseAbsentForTest {
		t.Fatalf("published state while job B is queued: %+v (held=%t), want the fallback not to count", row, held)
	}
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 903, "completed", "failure", apitest.CiRunCompletedAt)
	requireCheckStatesCIFailure(t, rig, id)
}

// TestOneAuthorityThatFailsLeavesTheOtherChecksSuperseded: agents answered k3 and k4 while neither
// job had run, and then both jobs fail. While the write that marks k3's agent result superseded is
// refused, the settle still marks k4's, publishes nothing, and keeps both states. Once the write
// works, both failures are published.
func TestOneAuthorityThatFailsLeavesTheOtherChecksSuperseded(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, "lint", 901, "completed", "success", apitest.CiRunCompletedAt)
	fallback := map[string]string{}
	for _, check := range []string{"k3", "k4"} {
		response := testserver.RecordResultAsRole(t, rig.Handler, rig.Issue, "tester", apitest.ResultBody(check, "pass", apitest.EachHeadH1, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s's result while its job is absent: %d %s", check, response.Code, response.Body.String())
		}
		fallback[check] = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	testserver.SettleOwed(t, rig)
	wantState := func(what, state string) {
		t.Helper()
		for _, check := range []string{"k3", "k4"} {
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != state {
				t.Fatalf("%s: %s is published as %+v (held=%t), want %s", what, check, row, held, state)
			}
		}
	}
	wantState("while neither job ran", "yes")

	rig.Exec(t, `create function refuse_k3() returns trigger language plpgsql as $$
		begin
			raise exception 'the mark of k3 is refused';
		end $$`)
	rig.Exec(t, `create trigger refuse_k3_superseded before update of ci_superseded on check_results for each row
		when (new.check_block_id = 'k3') execute function refuse_k3()`)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 903, "completed", "failure", apitest.CiRunCompletedAt)
	if events := testserver.SettleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle with one failed authority published %v, want nothing", events)
	}
	wantState("while k3's authority fails", "yes")
	wantCheckStatesSupersession(t, rig, fallback["k3"], checkkit.CiNeverSupersededForTest)
	wantCheckStatesSupersession(t, rig, fallback["k4"], checkkit.CiSupersededFailureForTest)

	rig.Exec(t, `drop trigger refuse_k3_superseded on check_results`)
	rig.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.Issue)
	events := testserver.SettleOwed(t, rig)
	if len(events) != 2 || len(apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1)) != 1 || len(apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1)) != 1 {
		t.Fatalf("the settle once both authorities are read published %v, want one event of k3 and one of k4", events)
	}
	wantState("once both authorities are read", "no")
}

func TestACISupersessionOfAHolderThatLostItsLeaseIsNotStored(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.Handler, rig)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 902, "completed", "failure", apitest.CiRunCompletedAt)

	held := newHoldOnce(t)
	(*core.CheckStatesHooksAfterMarksForTest(apidelivery.CheckStatesSettlerHooksForTest(rig.Settler))) = held.Hook
	settled := make(chan [3]bool, 1)
	ctx := poolguard.WithTransactionTracking(t.Context())
	go func() {
		ran, failed, owed := apidelivery.CheckStatesSettlerSettleForTest(rig.Settler, ctx, rig.Issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	held.await(t, "the former holder's settle")
	pool, lease := rig.Database.Pool, apidelivery.CheckStatesLeasePrefixForTest+rig.Issue
	dutytest.LoseLease(t, pool, lease)
	if _, err := duty.AdvanceGeneration(t.Context(), pool, lease); err != nil {
		t.Fatalf("the successor's take of the lease: %v", err)
	}
	held.Release()
	if outcome := testwait.Receive(t, "the former holder's settle", settled); outcome != [3]bool{false, true, false} {
		t.Fatalf("the former holder's settle answered ran, failed, owed = %v, want a settle its refused write ended", outcome)
	}
	wantCheckStatesSupersession(t, rig, id, checkkit.CiNeverSupersededForTest)
	requireCheckStatesCIFailure(t, rig, id)
}

func recordCheckStatesFallback(t *testing.T, handler http.Handler, rig *testserver.CheckStatesRig) string {
	t.Helper()
	response := testserver.RecordResultAsRole(t, handler, rig.Issue, "tester", apitest.ResultBody("k4", "pass", apitest.EachHeadH1, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result while job B is absent: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	testserver.SettleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, checkkit.CiNeverSupersededForTest)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "yes" || row.CiCase != "" {
		t.Fatalf("published state before job B appears: %+v (held=%t), want a pass from the verified absence", row, held)
	}
	return id
}

func wantCheckStatesSupersession(t *testing.T, rig *testserver.CheckStatesRig, id string, want checkkit.CiSupersessionForTest) {
	t.Helper()
	var value int16
	if err := rig.Database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id=$1::uuid`, id).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if got := checkkit.CiSupersessionForTest(value); got != want {
		t.Fatalf("stored supersession=%d, want %d", got, want)
	}
}

func requireCheckStatesCIFailure(t *testing.T, rig *testserver.CheckStatesRig, id string) {
	t.Helper()
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatal("the CI delivery left no mark for the open head")
	}
	testserver.SettleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, checkkit.CiSupersededFailureForTest)
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != apidelivery.CiCaseFailureForTest {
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
	answers, err := apidelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
		*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: apitest.EachHeadH1, PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob), apitest.StateCheckBlock("k4", checkStatesJobB)}}))
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	if ci := checkkit.CheckStateCICiOfForTest(answers["k3"]); ci.Case != "success" {
		t.Fatalf("k3 reads %s/%s %q, want job A's success", ci.State, ci.Case, ci.Detail)
	}
	if ci := checkkit.CheckStateCICiOfForTest(answers["k4"]); ci.State != model.CIStateUnread || ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "9002") {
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
		if at[0].Payload.CICase != checkkit.CiCaseReadFailedForTest {
			t.Fatalf("%s at a head with no row has ci_case %q, want %s", check, at[0].Payload.CICase, checkkit.CiCaseReadFailedForTest)
		}
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("the settle of a head with no row left %d marks of %s, want none: no read failed", left, rig.Issue)
	}
	answers, err := apidelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
		*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: apitest.EachHeadH1, PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob), apitest.StateCheckBlock("k4", checkStatesJobB)}}))
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	for _, check := range []string{"k3", "k4"} {
		if ci := checkkit.CheckStateCICiOfForTest(answers[check]); ci.State != model.CIStateUnread || ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "no row") {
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
	if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); row.CiCase != checkkit.CiCaseAbsentForTest {
		t.Fatalf("k4 at H1 has ci_case %q once the head holds a row, want %s", row.CiCase, checkkit.CiCaseAbsentForTest)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// and reads as the commit of the fork it was learned through (read_via, the rig's repository) is
// settled by the row's own key, while its CI record is the fork's, under the commit's repository:
//
//   - a: a batch of the CI lane at the fork's commit marks the issue the parent's row is attributed
//     to, through the row's read_via (check_states_owe_commit), and the settle publishes k3 yes at
//     the subject, the fork's commit, naming the parent's pull request;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the batch's mark reads no read_via (no mark, k3 stays unknown); the former heads'
// statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); a subject's pull request carries no row key (b).
func TestAParentHeadsSettleReadsItsRowByItsOwnKey(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, parent, 70, eachHeadH3, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $2 where repo = $1 and number = 70`, parent, apitest.CiJobRepository)
	apitest.WantEvents(t, "the fork's commit with no row", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", eachHeadH3), apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "unknown", Reason: "read_failed"})

	t.Run("a a batch at the fork's commit", func(t *testing.T) {
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 961, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
			t.Fatalf("the batch at %s's commit left no mark of %s, whose %s#70 reads it through read_via", apitest.CiJobRepository, rig.Issue, parent)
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

		subjects, err := checkkit.CheckStateSubjectsForTest(t.Context(), apidelivery.CheckStatesSettlerPoolForTest(rig.Settler), []delivery.AttributedHead{{
			Repo: apitest.CiJobRepository, PullRepo: parent, Number: 70, HeadSHA: eachHeadH3, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		want := map[string]struct {
			pull    checkkit.CheckStatePullRequestForTest
			current bool
		}{
			formerH5:   {*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: true, RowRepo: parent}), false},
			eachHeadH3: {*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, IsFormer: false, RowRepo: parent}), true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[checkkit.CheckStateSubjectHeadForTest(&subject)]
			if !held || seen[checkkit.CheckStateSubjectHeadForTest(&subject)] || checkkit.CheckStateSubjectRepoForTest(&subject) != apitest.CiJobRepository || checkkit.CheckStateSubjectCurrentForTest(&subject) != wanted.current ||
				len(checkkit.CheckStateSubjectPullRequestsForTest(&subject)) != 1 || checkkit.CheckStateSubjectPullRequestsForTest(&subject)[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, eachHeadH3, formerH5, apitest.CiJobRepository, wanted.pull, wanted.current)
			}
			seen[checkkit.CheckStateSubjectHeadForTest(&subject)] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, eachHeadH3, formerH5)
		}
	})
}

// TestTheSettlerReadsSharedCIOnce: #70 of the rig's repository and #70 of its parent,
// acme-upstream/widgets, which Dispatch reads through the fork (read_via), are open at one commit
// H1 and attributed to ACME-1, so one subject holds two pull request rows of one number. The settle
// reads Dispatch's CI record of H1 once and publishes k3 at H1 yes, naming #70 once. Mutants: a
// read for each pull request row (two reads); a head's pull requests not folded by number ([70 70]).
func TestTheSettlerReadsSharedCIOnce(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, parent, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, apitest.CiJobRepository, parent)

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	counting := &apitest.CountingCIReader{Reader: cievents.StoreReader{Queryer: rig.Database.Pool}}
	(*apidelivery.CheckStatesSettlerEvidenceForTest(rig.Settler)) = counting
	events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)

	if reads := counting.Reads.Load(); reads != 1 {
		t.Errorf("settling the shared head read %d CI records, want 1", reads)
	}
	wantCISuccess(t, "k3 at the shared head", events, apitest.EachHeadH1)
	if !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
		t.Errorf("k3's event at the shared head names the pull requests %v, want [70]", events[0].Payload.PullRequests)
	}
}
