package cireport

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// Basis pins the commits and runs that can authorize a check. Its project and branch scope also limit vetoes.
type Basis struct {
	repository, commit, kind, project string
	repositoryID, repositoryOwnerID   int64
	runID, pullRequest                int64
	attempt                           int
	branchApplies                     func(string) bool
}

// PullRequestHead is the basis of pull request number at its head commit.
func PullRequestHead(repository string, number int64, head string) Basis {
	return Basis{repository: repository, commit: head, kind: "pull_request", pullRequest: number}
}

// WithProject restricts the reports, including empty inventories, to one project.
// An empty project leaves the basis unrestricted.
func (basis Basis) WithProject(project string) Basis {
	basis.project = project
	return basis
}

func (basis Basis) matches(o Observation) bool {
	return o.RunKind == basis.kind && (basis.kind != "group" || (o.RunID == basis.runID && o.RunAttempt == basis.attempt))
}

type Test struct {
	TestID    string `json:"test_id"`
	Outcome   string `json:"outcome"`
	Revision  int    `json:"revision"`
	Freshness string `json:"freshness"`
}

type Answer struct {
	State        string
	RunID        int64
	RunAttempt   int
	RunKind      string
	Repository   string
	TestedCommit string
	Workflow     string
	Publisher    string
	Tests        []Test
	MissingTests []string
	Reason       string
	Observations []Observation
}

// Observation preserves reported outcomes, including stale or out-of-scope failures and both
// payloads of a conflicted attempt. State describes its tests, not its authority to decide.
type Observation struct {
	ReportID          int64
	RepositoryID      int64
	RepositoryOwnerID int64
	RunID             int64
	RunAttempt        int
	RunKind           string
	TestedCommit      string
	Workflow          string
	Publisher         string
	Branch            string
	State             string
	Tests             []Test
	AttemptConflict   bool
	Applicable        bool
}

const reportsAt = `
select r.id, r.repository_id, r.repository_owner_id, r.run_id, r.run_attempt, r.run_kind,
       r.tested_sha, r.workflow, r.publisher, r.branch, r.project, r.repository, r.payload->'inventory',
       scope.compatible, scope.compatible and exists (select 1 from test_reports other
               where other.project = r.project and lower(other.repository) = lower(r.repository)
                 and (other.repository_id, other.repository_owner_id) = (r.repository_id, r.repository_owner_id)
                 and other.workflow = r.workflow and other.run_id = r.run_id and other.run_attempt = r.run_attempt
                 and other.payload_sha256 <> r.payload_sha256)
from test_reports r
cross join lateral (
    select ($4::bigint = 0 or r.repository_id = $4) and ($5::bigint = 0 or r.repository_owner_id = $5) as compatible
) scope
where lower(r.repository) = lower($1) and r.commit_sha = $2
  and ($3 = '' or r.project = $3)
  and (r.run_kind <> 'pull_request' or $6::bigint = 0 or r.pull_request = $6)
order by r.run_id desc, r.run_attempt desc, r.id desc`

const bindingsAt = `
select b.report_id, b.block_id, b.test_id, b.outcome, b.revision, b.branch
from test_report_bindings b
where b.report_id = any($1::bigint[]) and b.issue_key = $2
order by b.report_id, b.block_id, b.test_id, b.revision, b.outcome, b.branch`

type attemptKey struct {
	project           string
	repositoryID      int64
	repositoryOwnerID int64
	workflow          string
	runID             int64
	attempt           int
}

// Evidence is one read of the test reports at a basis's commit, with each report's declaration
// list read once, and of their bindings to the checks of one issue. Its Decide and Declarations
// answer every check of that issue from the one read.
type Evidence struct {
	basis   Basis
	reports []reportAt
}

type reportAt struct {
	Observation
	key        attemptKey
	compatible bool
	repository string
	files      declaringFiles
	bound      map[string][]boundTest
}

type boundTest struct {
	testID, outcome, branch string
	revision                int
}

// ReadEvidence reads the reports at basis's commit that its project and pull request admit, newest
// run first, and their bindings to issueKey's checks.
func ReadEvidence(ctx context.Context, q Querier, issueKey string, basis Basis) (Evidence, error) {
	reports, err := readReports(ctx, q, basis)
	if err == nil && len(reports) != 0 {
		err = readBindings(ctx, q, issueKey, reports)
	}
	if err != nil {
		return Evidence{}, fmt.Errorf("read test reports at %s: %w", basis.commit, err)
	}
	return Evidence{basis: basis, reports: reports}, nil
}

func readReports(ctx context.Context, q Querier, basis Basis) ([]reportAt, error) {
	rows, err := q.Query(ctx, reportsAt, basis.repository, basis.commit, basis.project,
		basis.repositoryID, basis.repositoryOwnerID, basis.pullRequest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []reportAt
	for rows.Next() {
		var r reportAt
		var project string
		var inventory []byte
		if err := rows.Scan(&r.ReportID, &r.RepositoryID, &r.RepositoryOwnerID, &r.RunID, &r.RunAttempt, &r.RunKind,
			&r.TestedCommit, &r.Workflow, &r.Publisher, &r.Branch, &project, &r.repository, &inventory,
			&r.compatible, &r.AttemptConflict); err != nil {
			return nil, err
		}
		if r.files, err = readDeclaringFiles(inventory); err != nil {
			return nil, fmt.Errorf("read the declaration list of test report %d: %w", r.ReportID, err)
		}
		r.key = attemptKey{project, r.RepositoryID, r.RepositoryOwnerID, r.Workflow, r.RunID, r.RunAttempt}
		reports = append(reports, r)
	}
	return reports, rows.Err()
}

func readBindings(ctx context.Context, q Querier, issueKey string, reports []reportAt) error {
	index := make(map[int64]int, len(reports))
	for i, r := range reports {
		index[r.ReportID] = i
	}
	rows, err := q.Query(ctx, bindingsAt, slices.Collect(maps.Keys(index)), issueKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var block string
		var b boundTest
		if err := rows.Scan(&id, &block, &b.testID, &b.outcome, &b.revision, &b.branch); err != nil {
			return err
		}
		r := &reports[index[id]]
		if r.bound == nil {
			r.bound = map[string][]boundTest{}
		}
		r.bound[block] = append(r.bound[block], b)
	}
	return rows.Err()
}

// Decide answers checkID at revision from the reports of basis, reading them once (ReadEvidence).
func Decide(ctx context.Context, q Querier, issueKey, checkID string, revision int, basis Basis) (Answer, error) {
	evidence, err := ReadEvidence(ctx, q, issueKey, basis)
	if err != nil {
		return Answer{}, err
	}
	return evidence.Decide(checkID, revision), nil
}

// Decide answers from one report at a time. A report passes only where it holds every test that
// the basis's declaration list gives the check (Declarations), and each of them passed at
// revision. Stale declarations stay in the list, but their failures cannot veto another report.
// Two reports at the commit whose lists of the check differ, where the two lists do not show that
// the declaring file changed, conflict: neither gives the check a pass.
func (e Evidence) Decide(checkID string, revision int) Answer {
	declared, _ := e.follow(nil, checkID)
	expected := slices.Sorted(maps.Keys(declared[checkID]))
	conflicted := e.listConflicts(checkID)

	type view struct {
		Observation
		scoped []Test
	}
	views := make([]view, len(e.reports))
	conflictsWithCheck := map[attemptKey]struct{}{}
	for i, r := range e.reports {
		v := view{Observation: r.Observation}
		for _, b := range r.bound[checkID] {
			test := Test{TestID: b.testID, Outcome: b.outcome, Revision: b.revision, Freshness: "fresh"}
			if test.Revision != revision {
				test.Freshness = "stale"
			}
			v.Tests = appendTest(v.Tests, test)
			if r.compatible && (e.basis.branchApplies == nil || e.basis.branchApplies(b.branch)) {
				v.scoped = appendTest(v.scoped, test)
			}
		}
		if r.AttemptConflict && len(v.Tests) != 0 {
			conflictsWithCheck[r.key] = struct{}{}
		}
		views[i] = v
	}

	var answer Answer
	var failedAtRevision bool
	for i, v := range views {
		r := e.reports[i]
		v.State, _ = testState(v.Tests, nil)
		v.Applicable = len(v.scoped) != 0
		if _, conflict := conflictsWithCheck[r.key]; len(v.Tests) != 0 || conflict {
			answer.Observations = append(answer.Observations, v.Observation)
		}
		if !v.Applicable {
			continue
		}
		state, freshFailure := testState(v.scoped, expected)
		failedAtRevision = failedAtRevision || freshFailure
		if !e.basis.matches(v.Observation) || len(expected) == 0 {
			continue
		}
		reason := stateReason(state)
		if v.AttemptConflict {
			state, reason = "unknown", "different reports were received for the same run attempt"
		} else if state == "pass" && conflicted[v.ReportID] {
			state, reason = "unknown", "another report at this commit lists the check's declarations differently, and the two lists do not show that the declaring file changed"
		}
		if stateOrder(state) > stateOrder(answer.State) {
			answer.State, answer.Reason = state, reason
			answer.RunID, answer.RunAttempt, answer.RunKind = v.RunID, v.RunAttempt, v.RunKind
			answer.Repository = r.repository
			answer.TestedCommit, answer.Workflow, answer.Publisher = v.TestedCommit, v.Workflow, v.Publisher
			answer.Tests = v.scoped
		}
	}
	if answer.State == "" {
		answer.State, answer.Reason = "none", "no report in this basis declares the check"
	}
	if answer.State == "pass" && failedAtRevision {
		answer.State, answer.Reason = "unknown", "an applicable report at the same commit failed the current check revision"
	} else if answer.State != "pass" && answer.RunID != 0 {
		for _, id := range expected {
			if !slices.ContainsFunc(answer.Tests, func(test Test) bool { return test.TestID == id }) {
				answer.MissingTests = append(answer.MissingTests, id)
			}
		}
	}
	return answer
}

func (e Evidence) listConflicts(checkID string) map[int64]bool {
	conflicted := map[int64]bool{}
	for i, a := range e.reports {
		if !a.compatible {
			continue
		}
		for _, b := range e.reports[i+1:] {
			if b.compatible && (a.bindsUnshown(b, checkID) || b.bindsUnshown(a, checkID)) {
				conflicted[a.ReportID], conflicted[b.ReportID] = true, true
			}
		}
	}
	return conflicted
}

func (r reportAt) bindsUnshown(other reportAt, checkID string) bool {
	for _, b := range r.bound[checkID] {
		held := slices.ContainsFunc(other.bound[checkID], func(o boundTest) bool { return o.testID == b.testID && o.revision == b.revision })
		if !held && !fileChanged(r.files, other.files, b.testID) {
			return true
		}
	}
	return false
}

func appendTest(tests []Test, test Test) []Test {
	if len(tests) == 0 || tests[len(tests)-1] != test {
		return append(tests, test)
	}
	return tests
}

func testState(tests []Test, expected []string) (state string, freshFailure bool) {
	var failure, stale, notRun bool
	for _, test := range tests {
		switch test.Outcome {
		case "fail":
			failure = true
			freshFailure = freshFailure || test.Freshness == "fresh"
		case "not_run":
			notRun = true
		}
		stale = stale || test.Freshness == "stale"
	}
	holdsEvery := !slices.ContainsFunc(expected, func(id string) bool {
		return !slices.ContainsFunc(tests, func(test Test) bool { return test.TestID == id })
	})
	switch {
	case len(tests) == 0:
		return "none", false
	case failure:
		return "fail", freshFailure
	case stale:
		return "stale", false
	case notRun || !holdsEvery:
		return "not_run", false
	default:
		return "pass", false
	}
}

func stateOrder(state string) int {
	switch state {
	case "pass":
		return 5
	case "unknown":
		return 4
	case "fail":
		return 3
	case "stale":
		return 2
	case "not_run":
		return 1
	default:
		return 0
	}
}

func stateReason(state string) string {
	switch state {
	case "fail":
		return "at least one declaring test failed"
	case "stale":
		return "at least one test names a different check revision"
	case "not_run":
		return "at least one declaring test is missing or did not run"
	default:
		return ""
	}
}
