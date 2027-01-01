//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// historyPull is a pull request of an issue with histories: merged as merge on base, or open where
// base is empty.
type historyPull struct{ head, base, merge string }

type historyRow struct {
	ID         string     `json:"id"`
	Block      string     `json:"block"`
	Wording    int        `json:"wording"`
	Role       string     `json:"role"`
	Commit     string     `json:"commit"`
	Repo       *string    `json:"repo"`
	Verdict    string     `json:"verdict"`
	Absent     bool       `json:"absent"`
	Created    time.Time  `json:"created"`
	Recorded   *time.Time `json:"recorded"`
	Retracted  bool       `json:"retracted"`
	Supersedes *string    `json:"supersedes"`
}

const historyChecks, historyWordings = 200, 3

var historyKinds = []string{"", `ci_check="go-test"`, `when="after_merge"`, `when="default_branch"`,
	`when="after_merge" subject="production" program="gateway"`}

// The results of a check in every order of commits, verdicts, wordings, retractions and replacements,
// with the times of two writers that overlapped.
func TestTheLinesOfAThousandHistoriesAreTodaysReads(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	sideMerge, olderHead := strings.Repeat("c0", 20), strings.Repeat("d5", 20)
	r.Github.Carry("side", sideMerge)
	testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "The first issue")
	apitest.PostDeploy(t, r.Handler, apitest.DeployBody("gateway", linesLanded), http.StatusCreated)
	deployed := time.Now().UTC().Truncate(time.Microsecond)
	commits := []string{olderHead, linesSideHead, apitest.FormerB, linesLanded, linesLater, linesUnread, sideMerge, strings.Repeat("7", 40), strings.Repeat("8", 40)}
	for number, pulls := range [][]historyPull{
		{{head: olderHead, base: "main", merge: linesMerge}, {head: linesSideHead, base: "main", merge: linesLanded}},
		{{head: olderHead, base: "main", merge: linesMerge}, {head: apitest.FormerB}},
		{{head: olderHead, base: "side", merge: sideMerge}},
		{{head: linesSideHead}, {head: apitest.FormerB}},
		{{head: olderHead, base: "side", merge: sideMerge}, {head: linesSideHead, base: "main", merge: linesMerge}},
	} {
		t.Run(fmt.Sprintf("issue %d", number), func(t *testing.T) {
			t.Parallel()
			issue := historiesIssue(t, r, number, pulls)
			rows := historyRows(t, rand.New(rand.NewPCG(10471, uint64(number))), commits, deployed)
			for _, statement := range []string{historyResultsSQL, historyRetractionsSQL, historyReplacementsSQL} {
				apitest.SeedExec(t, r.Database, "the results of "+issue, statement, issue, rows)
			}
			for _, read := range []struct {
				at    string
				heads bool
			}{{"", true}, {"", false}, {pulls[len(pulls)-1].head, false}} {
				if lines := r.beside(t, issue, read.at, read.heads, false, nil); len(lines) != historyChecks {
					t.Errorf("%d lines of %s, want %d", len(lines), issue, historyChecks)
				}
			}
		})
	}
}

func historiesIssue(t *testing.T, r linesRig, number int, pulls []historyPull) string {
	t.Helper()
	var issue string
	for wording := range historyWordings {
		var document strings.Builder
		for index := range historyChecks {
			check := historyCheck(index)
			document.WriteString(apitest.CheckStatesBlock(check, strings.TrimSpace(apitest.CiCheckOrdinary+" "+historyKinds[index%len(historyKinds)]),
				fmt.Sprintf("The server shows %s in wording %d.", check, wording)) + "\n")
		}
		if wording == 0 {
			issue = apitest.IssueOfProject(t, r.Handler, apitest.AfterMergeProject, fmt.Sprintf("Histories %d", number), document.String())
		} else {
			apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", document.String())
		}
		testserver.AwaitSettledDocuments(t, r.Database)
	}
	for index, pull := range pulls {
		row := 300 + 10*number + index
		if pull.base == "" {
			apitest.WriteHead(t, r.Database, linesRepo, row, pull.head, "open", issue)
			continue
		}
		apitest.WriteKnownMergeOnBase(t, r.Database, linesRepo, row, pull.head, issue, pull.base, pull.merge)
		apitest.SeedExec(t, r.Database, "merge the pull requests one after another",
			`update pull_request_heads set merged_at = merged_at + $1 * interval '1 day' where number = $2`, index, row)
	}
	return issue
}

func historyCheck(index int) string { return fmt.Sprintf("h-%03d", index) }

func historyRows(t *testing.T, random *rand.Rand, commits []string, deployed time.Time) string {
	t.Helper()
	oneIn := func(count int) bool { return random.IntN(count) == 0 }
	repo := linesRepo
	var rows []historyRow
	for index := range historyChecks {
		byJob, absentAlone := index%len(historyKinds) == 1, !oneIn(4)
		first := len(rows)
		for number := range 8 {
			recorded := deployed.Add(time.Duration(number-4) * time.Second)
			row := historyRow{ID: fmt.Sprintf("%016x%016x", random.Uint64(), random.Uint64()), Block: historyCheck(index), Wording: random.IntN(historyWordings), Commit: commits[random.IntN(len(commits))],
				Role: []string{"", "tester", "reviewer"}[random.IntN(3)], Verdict: []string{"pass", "fail"}[random.IntN(2)],
				Absent: byJob && absentAlone || oneIn(16), Created: recorded, Recorded: &recorded, Retracted: oneIn(5)}
			if row.Absent || oneIn(8) {
				row.Repo = &repo
			}
			if oneIn(3) {
				row.Created = recorded.Add(-time.Duration(random.IntN(4)) * time.Second)
			}
			if oneIn(6) {
				row.Recorded = nil
			}
			if number > 0 && oneIn(10) {
				row.Created, row.Recorded = rows[len(rows)-1].Created, rows[len(rows)-1].Recorded
			}
			if earlier := rows[first:]; len(earlier) != 0 && oneIn(5) {
				replaced := earlier[random.IntN(len(earlier))]
				row.Supersedes, row.Commit, row.Wording, row.Repo = &replaced.ID, replaced.Commit, replaced.Wording, replaced.Repo
			}
			rows = append(rows, row)
		}
	}
	body, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

const historyRowsGivenSQL = `
	with row as (
		select * from jsonb_to_recordset($2::jsonb) as row (id uuid, block text, wording int, role text, commit text, repo text, verdict text,
			absent boolean, created timestamptz, recorded timestamptz, retracted boolean, supersedes uuid)
	)`

const historyResultsSQL = historyRowsGivenSQL + `, stamped as (
		select h.artifact_id, h.block_id, h.version, h.text_sha256, row_number() over (partition by h.block_id order by h.version) - 1 as wording
		from document_block_history h join artifacts a on a.id = h.artifact_id
		where a.issue_key = $1 and h.block_id like 'h-%' and h.present
	)
	insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha,
		commit_repo, verdict, failed, actor, ci_absent, created_at, recorded_at, run_branch, observed)
	select row.id, $1, $1, stamped.artifact_id, row.block, stamped.version, stamped.text_sha256, row.role, row.commit, row.repo, row.verdict,
		case row.verdict when 'fail' then 1 else 0 end, '{"kind":"user","id":"alice","proven":true}', row.absent, row.created, row.recorded, 'main', 'What the run showed.'
	from row join stamped on stamped.block_id = row.block and stamped.wording = row.wording`

const historyRetractionsSQL = historyRowsGivenSQL + `
	insert into check_result_retractions (result_id, reason, actor)
	select id, 'It ran on the wrong host.', '{"kind":"user","id":"bob"}' from row where retracted and $1 <> ''`

const historyReplacementsSQL = historyRowsGivenSQL + `
	insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
	select id, supersedes, 'The gateway was repaired.', '{"branch":"main","environment":"old"}', '{"branch":"main","environment":"new"}',
		'{"kind":"user","id":"bob","proven":true}'
	from row where supersedes is not null and $1 <> ''`
