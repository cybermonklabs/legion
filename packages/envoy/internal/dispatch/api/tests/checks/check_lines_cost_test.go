//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// linesShape is how many checks of each kind an issue holds, its results in all, the commits that
// they were recorded at and the wordings that the checks had before.
type linesShape struct {
	name                                 string
	before, job, live, landed, trunk     int
	results, commits, wordings, reworded int
}

// linesJob is the job that proves a check of the seed. Its first words have a recorded result.
const linesJob = `ci_check="go-test"`

func (s linesShape) checks() int { return s.before + s.job + s.live + s.landed + s.trunk }

func seedLinesShape(t *testing.T, r linesRig, number int, shape linesShape) string {
	t.Helper()
	document := func(wording int) string {
		var kinds [][2]string
		for _, kind := range []struct {
			name, attributes string
			count            int
		}{
			{"before", "", shape.before}, {"job", linesJob, shape.job}, {"live", `when="after_merge" subject="production" program="gateway"`, shape.live},
			{"landed", `when="after_merge"`, shape.landed}, {"trunk", `when="default_branch"`, shape.trunk},
		} {
			for index := range kind.count {
				kinds = append(kinds, [2]string{fmt.Sprintf("%s-%d", kind.name, index), kind.attributes})
			}
		}
		text := linesDocument(kinds...)
		for index, kind := range kinds {
			if index < shape.reworded && wording < shape.wordings || kind[1] == linesJob && wording == 0 {
				text = strings.Replace(text, "The server shows "+kind[0]+".", fmt.Sprintf("The server shows %s in wording %d.", kind[0], wording), 1)
			}
		}
		return text
	}
	title := fmt.Sprintf("Work of the shape %s", shape.name)
	issue := apitest.IssueOfProject(t, r.Handler, apitest.AfterMergeProject, title, document(0))
	for wording := 1; wording <= shape.wordings; wording++ {
		testserver.AwaitSettledDocuments(t, r.Database)
		apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", document(wording))
	}
	testserver.AwaitSettledDocuments(t, r.Database)
	head := fmt.Sprintf("%02x%s", number, strings.Repeat("e", 38))
	apitest.WriteKnownMergeOnBase(t, r.Database, linesRepo, 200+number, head, issue, "main", linesMerge)
	r.record.Webhook(linesRepo, head, "go-test", int64(900+number), "completed", "success", "2026-12-20T10:00:00Z")
	// The results of a check go from the oldest wording to the present one and end at the commit
	// that decides the check.
	apitest.SeedExec(t, r.Database, "the results of "+title, `
		with blocks as (
			select b.artifact_id, b.block_id, row_number() over (order by b.block_id) - 1 as place
			from document_blocks b join artifacts a on a.id = b.artifact_id
			where a.issue_key = $1 and b.type = 'check' and b.block_id not like 'job-%'
		), planned as (
			select blocks.*, number / (select count(*) from blocks) as round, number,
				number + (select count(*) from blocks) >= $2::int as last
			from generate_series(0, $2::int - 1) as number
			join blocks on blocks.place = number % (select count(*) from blocks)
		), stamped as (
			select planned.*, stamp.version, stamp.text_sha256
			from planned cross join lateral (
				select h.version, h.text_sha256, count(*) over () as held, row_number() over (order by h.version) - 1 as age
				from document_block_history h where h.artifact_id = planned.artifact_id and h.block_id = planned.block_id and h.present
			) stamp
			where stamp.age = case when planned.last then stamp.held - 1 else least(planned.round, stamp.held - 1) end
		)
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role,
			commit_sha, verdict, actor, negative_control, run, observed, recorded_at, failed)
		select $1, $1, artifact_id, block_id, version, text_sha256, 'tester',
			case when last and block_id like 'before-%' then $4 when last then $5 else lpad(to_hex(number % ($3::int - 2) + 4096), 40, 'f') end,
			case when last then 'pass' else 'fail' end, '{"kind":"user","id":"alice"}', repeat('The build without the change failed. ', 12),
			repeat('go test ./... ', 20), repeat('What the run showed. ', 50), now() + number * interval '1 millisecond', case when last then 0 else 1 end
		from stamped`, issue, shape.results, shape.commits, head, linesLanded)
	apitest.SeedExec(t, r.Database, "a result of the first words of each check that CI proves", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role,
			commit_sha, verdict, actor, negative_control, run, observed, recorded_at, failed)
		select $1, $1, artifact_id, block_id, version, text_sha256, 'tester', $2, 'fail', '{"kind":"user","id":"alice"}', 'none', 'go test ./...', '', now(), 1
		from (
			select distinct on (h.block_id) h.artifact_id, h.block_id, h.version, h.text_sha256
			from document_block_history h join artifacts a on a.id = h.artifact_id
			where a.issue_key = $1 and h.block_id like 'job-%' and h.present
			order by h.block_id, h.version
		) first`, issue, head)
	return issue
}

// One statement for each check would make the read of a large issue as slow as today's.
func TestTheStatementsOfCheckLinesDoNotGrowWithTheChecks(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	r := newLinesRig(t, trace)
	testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "The first issue")
	apitest.PostDeploy(t, r.Handler, apitest.DeployBody("gateway", linesLanded), http.StatusCreated)
	counts := map[string][]int{}
	for number, shape := range []linesShape{
		{name: "ten checks", before: 6, job: 1, live: 1, landed: 1, trunk: 1, results: 90, commits: 12, wordings: 3, reworded: 5},
		{name: "a hundred checks", before: 60, job: 10, live: 10, landed: 10, trunk: 10, results: 900, commits: 12, wordings: 3, reworded: 50},
	} {
		issue := seedLinesShape(t, r, number, shape)
		lines, _ := r.beside(t, issue, "", false, nil)
		for id, line := range lines {
			if line.PassStands.Answer != model.PassStandsYes {
				t.Errorf("check %s of %s stands %+v, want a seed whose every check passed", id, shape.name, line.PassStands)
			}
		}
		for form, count := range lineStatements(t, r, trace, issue, shape.checks()) {
			counts[form] = append(counts[form], count)
		}
	}
	t.Logf("the statements for ten checks and for a hundred: %v", counts)
	for form, count := range counts {
		if count[0] == 0 || count[0] != count[1] {
			t.Errorf("the lines %s of ten checks take %d statements and those of a hundred %d, want as many", form, count[0], count[1])
		}
	}
}

// A check that is rerun at every push must not make the read of its line slower each time.
func TestTheStatementsOfCheckLinesDoNotGrowWithTheResults(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	r := newLinesRig(t, trace)
	stamps := standingResultsClock(r.Served)
	r.Github.Carry("side", linesSideHead)
	testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "The first issue")
	apitest.PostDeploy(t, r.Handler, apitest.DeployBody("gateway", linesLanded), http.StatusCreated)
	number := 10
	for _, merge := range []struct {
		base, name string
		landed     bool
	}{{"main", "main", false}, {"side", "side", false}, {"main", "main that carries the commit of every result", true}} {
		base := merge.base
		if merge.landed {
			// These are the commits of the first round, whose no the store keeps for this long.
			stamps.Advance(delivery.BranchCommitStaleAfter)
		}
		counts := map[string][]int{}
		for _, results := range []int{10, 100} {
			shape := linesShape{name: fmt.Sprintf("%d results of each check after a merge on %s", results, merge.name), before: 1, live: 1, landed: 1, trunk: 1, results: 4 * results, commits: 4*results + 2}
			if merge.landed {
				landed := make([]string, shape.commits-2)
				for index := range landed {
					landed[index] = fmt.Sprintf("%s%x", strings.Repeat("f", 36), index+4096)
				}
				r.Github.Carry(base, landed...)
				r.Github.Hold(linesMerge, landed...)
			}
			issue := seedLinesShape(t, r, number, shape)
			apitest.SeedExec(t, r.Database, "merge it on "+base, `update pull_request_heads set base_ref = $1 where number = $2`, base, 200+number)
			number++
			r.beside(t, issue, "", false, nil)
			if merge.landed {
				// The three checks that wait for the merge end at one commit, and no other result shares its own.
				var held int
				want := 3*(results-1) + 1
				if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from commit_holds where merge_sha = $1 and holds and commit_sha in
					(select commit_sha from check_results where issue_key = $2)`, linesMerge, issue).Scan(&held); err != nil || held != want {
					t.Fatalf("after a merge on %s the store knows of %d commits with results that they hold the merge (%v), want %d", merge.name, held, err, want)
				}
			}
			for form, count := range lineStatements(t, r, trace, issue, shape.checks()) {
				counts[form] = append(counts[form], count)
			}
		}
		t.Logf("the statements for ten results of each check and for a hundred, after a merge on %s: %v", merge.name, counts)
		for form, count := range counts {
			if count[0] == 0 || count[0] != count[1] {
				t.Errorf("after a merge on %s the lines %s of ten results take %d statements and those of a hundred %d, want as many", merge.name, form, count[0], count[1])
			}
		}
	}
}

// lineStatements gives how many statements each form of the lines takes once the store holds what
// GitHub answered.
func lineStatements(t *testing.T, r linesRig, trace *apitest.ListReadStatements, issue string, checks int) map[string]int {
	t.Helper()
	counted := context.WithValue(t.Context(), apitest.CountedRead{}, true)
	counts := map[string]int{}
	for form, read := range map[string]struct {
		ctx context.Context
		at  string
	}{"now": {ctx: counted}, "at a commit": {counted, linesLanded}, "at a past time": {ctx: asof.WithCut(counted, asof.CutAt(time.Now()))}} {
		trace.Take()
		stored, err := checkkit.Of(r.Served.Server).ReadChecks(read.ctx, checkkit.ChecksAsk{Issue: issue, At: read.at})
		if lines := stored.Lines(read.ctx, "/checks"); err != nil || len(lines) != checks {
			t.Fatalf("%d lines of %s %s (%v), want %d", len(lines), issue, form, err, checks)
		}
		counts[form] = len(trace.Take())
	}
	return counts
}
