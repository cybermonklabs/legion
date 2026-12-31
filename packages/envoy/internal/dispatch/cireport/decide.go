package cireport

import (
	"context"
	"fmt"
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

func Staging(repository, commit string, runID int64, attempt int) Basis {
	return Basis{repository: repository, commit: commit, kind: "group", runID: runID, attempt: attempt}
}

func MainAt(repository, commit string) Basis {
	return Basis{repository: repository, commit: commit, kind: "main"}
}

// WithBranchScope restricts accepted bindings to the check's current scope. The caller resolves
// scope because it depends on the issue's entire set of checks, not just the check being read.
func (basis Basis) WithBranchScope(applies func(branch string) bool) Basis {
	basis.branchApplies = applies
	return basis
}

// WithProject restricts the reports, including empty inventories, to one project.
// An empty project leaves the basis unrestricted.
func (basis Basis) WithProject(project string) Basis {
	basis.project = project
	return basis
}

// WithRepositoryIdentity pins evidence to the repository's numeric GitHub ID that its settings
// name, and to its owner's where ownerID is not zero. Older identities with the same name stay in
// history. A zero id pins nothing.
func (basis Basis) WithRepositoryIdentity(id, ownerID int64) Basis {
	basis.repositoryID, basis.repositoryOwnerID = id, ownerID
	return basis
}

func (basis Basis) matches(o Observation) bool {
	return o.RunKind == basis.kind &&
		(basis.kind != "main" || o.DispatchMode == "" || o.DispatchMode == "full") &&
		(basis.kind != "group" || (o.RunID == basis.runID && o.RunAttempt == basis.attempt))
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
	DispatchMode      string
	TestedCommit      string
	Workflow          string
	Publisher         string
	Branch            string
	State             string
	Tests             []Test
	AttemptConflict   bool
	Applicable        bool
}

const observationsAt = `
select r.id, r.repository_id, r.repository_owner_id, r.run_id, r.run_attempt, r.run_kind,
       coalesce(r.dispatch_mode, ''), r.tested_sha, r.workflow, r.publisher, r.branch, r.project, r.repository, r.payload->'inventory',
       scope.compatible, scope.compatible and exists (select 1 from test_reports other
               where other.project = r.project and lower(other.repository) = lower(r.repository)
                 and (other.repository_id, other.repository_owner_id) = (r.repository_id, r.repository_owner_id)
                 and other.workflow = r.workflow and other.run_id = r.run_id and other.run_attempt = r.run_attempt
                 and other.payload_sha256 <> r.payload_sha256),
       b.test_id, b.outcome, b.revision, b.branch
from test_reports r
left join test_report_bindings b on b.report_id = r.id and b.issue_key = $3 and b.block_id = $4
cross join lateral (
    select ($6::bigint = 0 or r.repository_id = $6) and ($7::bigint = 0 or r.repository_owner_id = $7) as compatible
) scope
where lower(r.repository) = lower($1) and r.commit_sha = $2
  and ($5 = '' or r.project = $5)
  and (r.run_kind <> 'pull_request' or $8::bigint = 0 or r.pull_request = $8)
order by r.run_id desc, r.run_attempt desc, r.id desc, b.test_id, b.revision, b.outcome, b.branch`

type attemptKey struct {
	project           string
	repositoryID      int64
	repositoryOwnerID int64
	workflow          string
	runID             int64
	attempt           int
}

type observedReport struct {
	Observation
	key        attemptKey
	compatible bool
	scoped     []Test
	repository string
	files      declaringFiles
}

func readObservations(ctx context.Context, q Querier, issueKey, checkID string, revision int, basis Basis) ([]observedReport, error) {
	rows, err := q.Query(ctx, observationsAt, basis.repository, basis.commit, issueKey, checkID, basis.project,
		basis.repositoryID, basis.repositoryOwnerID, basis.pullRequest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []observedReport
	var current *observedReport
	for rows.Next() {
		var header Observation
		var project, repository string
		var inventory []byte
		var testID, outcome, branch *string
		var taggedRevision *int
		var compatible bool
		if err := rows.Scan(&header.ReportID, &header.RepositoryID, &header.RepositoryOwnerID, &header.RunID, &header.RunAttempt, &header.RunKind,
			&header.DispatchMode, &header.TestedCommit, &header.Workflow, &header.Publisher,
			&header.Branch, &project, &repository, &inventory, &compatible, &header.AttemptConflict, &testID, &outcome, &taggedRevision, &branch); err != nil {
			return nil, err
		}
		if current == nil || current.ReportID != header.ReportID {
			files, err := readDeclaringFiles(inventory)
			if err != nil {
				return nil, fmt.Errorf("read the declaration list of test report %d: %w", header.ReportID, err)
			}
			reports = append(reports, observedReport{
				Observation: header,
				key:         attemptKey{project, header.RepositoryID, header.RepositoryOwnerID, header.Workflow, header.RunID, header.RunAttempt},
				compatible:  compatible,
				repository:  repository,
				files:       files,
			})
			current = &reports[len(reports)-1]
		}
		if testID == nil {
			continue
		}
		test := Test{TestID: *testID, Outcome: *outcome, Revision: *taggedRevision, Freshness: "fresh"}
		if test.Revision != revision {
			test.Freshness = "stale"
		}
		current.Tests = appendTest(current.Tests, test)
		if basis.branchApplies != nil && current.compatible && basis.branchApplies(*branch) {
			current.scoped = appendTest(current.scoped, test)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if basis.branchApplies == nil {
		for i := range reports {
			if reports[i].compatible {
				reports[i].scoped = reports[i].Tests
			}
		}
	}
	return reports, nil
}

func appendTest(tests []Test, test Test) []Test {
	if len(tests) == 0 || tests[len(tests)-1] != test {
		return append(tests, test)
	}
	return tests
}

// Decide answers from one report at a time. The inventory belongs to the exact checkout, so
// another report can expose a missing declaration, but only a single complete report can pass.
// Stale declarations stay in the inventory, but their failures cannot veto another report. A
// report that a later list of the same basis contradicts by leaving out one of its declarations
// passes nothing, and neither does that later report.
func Decide(ctx context.Context, q Querier, issueKey, checkID string, revision int, basis Basis) (Answer, error) {
	reports, err := readObservations(ctx, q, issueKey, checkID, revision, basis)
	if err != nil {
		return Answer{}, fmt.Errorf("read test reports at %s: %w", basis.commit, err)
	}

	omitted := omissionConflicts(reports, basis)
	expected := map[string]struct{}{}
	conflictsWithCheck := map[attemptKey]struct{}{}
	for _, r := range reports {
		for _, test := range r.scoped {
			expected[test.TestID] = struct{}{}
		}
		if r.AttemptConflict && len(r.Tests) != 0 {
			conflictsWithCheck[r.key] = struct{}{}
		}
	}

	var answer Answer
	var failedAtRevision bool
	for i := range reports {
		r := &reports[i]
		r.State, _ = testState(r.Tests, 0)
		r.Applicable = len(r.scoped) != 0
		if _, conflict := conflictsWithCheck[r.key]; len(r.Tests) != 0 || conflict {
			answer.Observations = append(answer.Observations, r.Observation)
		}
		if !r.Applicable {
			continue
		}
		state, freshFailure := testState(r.scoped, len(expected))
		failedAtRevision = failedAtRevision || freshFailure
		if !basis.matches(r.Observation) {
			continue
		}
		reason := stateReason(state)
		if r.AttemptConflict {
			state, reason = "unknown", "different reports were received for the same run attempt"
		} else if state == "pass" && omitted[r.ReportID] {
			state, reason = "unknown", "a later declaration list of this basis leaves out a declaring test of the check and does not show that its declaring file changed"
		}
		if stateOrder(state) > stateOrder(answer.State) {
			answer.State, answer.Reason = state, reason
			answer.RunID, answer.RunAttempt, answer.RunKind = r.RunID, r.RunAttempt, r.RunKind
			answer.Repository = r.repository
			answer.TestedCommit, answer.Workflow, answer.Publisher = r.TestedCommit, r.Workflow, r.Publisher
			answer.Tests = r.scoped
		}
	}
	if answer.State == "" {
		answer.State, answer.Reason = "none", "no report in this basis declares the check"
	}
	if answer.State == "pass" && failedAtRevision {
		answer.State, answer.Reason = "unknown", "an applicable report at the same commit failed the current check revision"
	} else if answer.State != "pass" && answer.RunID != 0 {
		for _, test := range answer.Tests {
			delete(expected, test.TestID)
		}
		if len(expected) != 0 {
			answer.MissingTests = make([]string, 0, len(expected))
			for id := range expected {
				answer.MissingTests = append(answer.MissingTests, id)
			}
			slices.Sort(answer.MissingTests)
		}
	}
	return answer, nil
}

// omissionConflicts names each report of the basis that a later one contradicts, and that later
// one: the earlier report holds an applicable declaration of the check that the later list leaves
// out, and the later list does not show that the declaring file changed. Two payloads of one
// attempt are the attempt conflict instead.
func omissionConflicts(reports []observedReport, basis Basis) map[int64]bool {
	conflicted := map[int64]bool{}
	for _, earlier := range reports {
		if !earlier.compatible || !basis.matches(earlier.Observation) {
			continue
		}
		for _, later := range reports {
			if !later.compatible || !basis.matches(later.Observation) || !later.after(earlier.Observation) {
				continue
			}
			for _, test := range earlier.scoped {
				held := slices.ContainsFunc(later.Tests, func(other Test) bool { return other.TestID == test.TestID })
				if !held && !fileChanged(earlier.files, later.files, test.TestID) {
					conflicted[earlier.ReportID], conflicted[later.ReportID] = true, true
					break
				}
			}
		}
	}
	return conflicted
}

// after answers whether o is of a later run, or a later attempt of the same run, than earlier.
func (o Observation) after(earlier Observation) bool {
	return o.RunID > earlier.RunID || o.RunID == earlier.RunID && o.RunAttempt > earlier.RunAttempt
}

func testState(tests []Test, expected int) (state string, freshFailure bool) {
	var failure, stale, notRun bool
	var previous string
	var declared int
	for _, test := range tests {
		if declared == 0 || test.TestID != previous {
			declared++
			previous = test.TestID
		}
		switch test.Outcome {
		case "fail":
			failure = true
			freshFailure = freshFailure || test.Freshness == "fresh"
		case "not_run":
			notRun = true
		}
		stale = stale || test.Freshness == "stale"
	}
	switch {
	case declared == 0:
		return "none", false
	case failure:
		return "fail", freshFailure
	case stale:
		return "stale", false
	case notRun || declared < expected:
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
