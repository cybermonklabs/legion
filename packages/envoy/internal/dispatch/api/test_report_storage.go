package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testreport"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const testReportRecorded = "test_report.recorded"

type testReportRecordedPayload struct {
	ReportID   int64  `json:"report_id"`
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	RunKind    string `json:"run_kind"`
}

type testReportSubject struct {
	issue string
	head  delivery.AttributedHead
}

type testReportCheckSet struct {
	blocks  map[string]displaymodel.CheckBlock
	scope   checkapply.Doc
	project string
}

type testReportSnapshot struct {
	declarations map[string][]string
	answers      map[string]testreport.Answer
}

func (s *server) storeTestReport(ctx context.Context, project string, identity testReportIdentity, input testReportInput) (testReportReceipt, error) {
	for _, test := range input.Tests {
		slices.SortFunc(test.Checks, func(a, b testReportCheck) int {
			return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Block, b.Block), cmp.Compare(a.Revision, b.Revision))
		})
	}
	slices.SortFunc(input.Tests, func(a, b testReportTest) int { return cmp.Compare(a.TestID, b.TestID) })
	payload, err := json.Marshal(input)
	if err != nil {
		return testReportReceipt{}, err
	}
	report := testreport.Report{
		Project: project, Repository: identity.Repository, RepositoryID: identity.RepositoryID,
		RepositoryOwnerID: identity.RepositoryOwnerID,
		Commit:            identity.Commit, RunID: identity.RunID, RunAttempt: identity.RunAttempt, RunKind: identity.RunKind,
		DispatchMode: identity.DispatchMode, Branch: identity.Branch, PayloadSHA256: fmt.Sprintf("%x", sha256.Sum256(payload)),
	}
	answer := testReportReceipt{Refused: []testReportRefusal{}}
	var committed []model.Event
	err = pgx.BeginFunc(ctx, s.deps.Store.Pool, func(tx pgx.Tx) error {
		// Two reports for one repository can affect the same head even when they test different commits.
		if err := lockTestReportRepository(ctx, tx, report.Repository); err != nil {
			return err
		}
		replayedID, previous, err := testreport.ReplayReceipt(ctx, tx, report)
		if err != nil {
			return err
		}
		if replayedID != 0 {
			if err := json.Unmarshal(previous, &answer); err != nil {
				return fmt.Errorf("read receipt of test report %d: %w", replayedID, err)
			}
			answer.ReportID = replayedID
			return nil
		}
		pulls, subjects, merged, err := testReportConsumers(ctx, tx, identity)
		if err != nil {
			return err
		}
		owners := make(map[string]struct{})
		for _, test := range input.Tests {
			for _, binding := range test.Checks {
				owners[binding.Issue] = struct{}{}
			}
		}
		for _, subject := range subjects {
			owners[subject.issue] = struct{}{}
		}
		for _, issue := range merged.issues {
			owners[issue] = struct{}{}
		}
		locks := make([]store.Owner, 0, len(owners))
		for issue := range owners {
			locks = append(locks, store.IssueOwner(issue))
		}
		if err := store.LockOwners(ctx, tx, locks...); err != nil {
			return err
		}
		checks := make(map[string]testReportCheckSet, len(owners))
		for issue := range owners {
			set, err := testReportChecks(ctx, tx, issue, project)
			if err != nil {
				return err
			}
			checks[issue] = set
		}
		bindings, err := s.testReportBindings(ctx, tx, identity, merged.heads, input.Tests, checks, &answer)
		if err != nil {
			return err
		}
		heads, err := testReportAttribution(ctx, tx, s.deps.Attributor, subjects, checks)
		if err != nil {
			return err
		}
		before, err := readTestReportEvidence(ctx, tx, subjects, checks, heads)
		if err != nil {
			return err
		}
		report.Receipt, err = json.Marshal(answer)
		if err != nil {
			return err
		}
		id, inserted, err := testreport.Insert(ctx, tx, report, bindings)
		if err != nil {
			return err
		}
		answer.ReportID = id
		if !inserted {
			return nil
		}
		if _, err := tx.Exec(ctx, `select check_states_owe_pull_request(target.repo, target.number)
			from (select distinct repo, number from unnest($1::text[], $2::integer[]) as p(repo, number)) target`,
			pulls.repos, pulls.numbers); err != nil {
			return err
		}
		after, err := readTestReportEvidence(ctx, tx, subjects, checks, heads)
		if err != nil {
			return err
		}
		if len(merged.issues) != 0 {
			if _, err := tx.Exec(ctx, `select check_states_owe(target.issue) from unnest($1::text[]) as target(issue)`, merged.issues); err != nil {
				return err
			}
		}
		payload := testReportRecordedPayload{id, report.Repository, report.Commit, report.RunID, report.RunAttempt, report.RunKind}
		actor := model.Actor{Kind: "system", ID: "test-report"}
		emitted := make(map[[2]string]bool)
		for i, subject := range subjects {
			key := [2]string{subject.issue, subject.head.HeadSHA}
			if emitted[key] || reflect.DeepEqual(before[i], after[i]) {
				continue
			}
			payload.Commit = subject.head.HeadSHA
			event, err := s.appendEvent(ctx, tx, issueOwner(subject.issue).event(testReportRecorded, actor, payload))
			if err != nil {
				return err
			}
			committed = append(committed, event)
			emitted[key] = true
		}
		payload.Commit = report.Commit
		for _, issue := range merged.issues {
			event, err := s.appendEvent(ctx, tx, issueOwner(issue).event(testReportRecorded, actor, payload))
			if err != nil {
				return err
			}
			committed = append(committed, event)
		}
		return nil
	})
	if err == nil && len(committed) != 0 {
		s.publish(ctx, committed...)
	}
	return answer, err
}

func lockTestReportRepository(ctx context.Context, tx pgx.Tx, repository string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('test-report:' || lower($1), 0))`, repository)
}

type testReportPullRows struct {
	repos   []string
	numbers []int
}

func (rows *testReportPullRows) add(repo string, number int) {
	rows.repos = append(rows.repos, repo)
	rows.numbers = append(rows.numbers, number)
}

type testReportMergedHeads struct {
	heads  map[testReportHeadKey]struct{}
	issues []string
}

func testReportConsumers(ctx context.Context, q queryer, identity testReportIdentity) (testReportPullRows, []testReportSubject, testReportMergedHeads, error) {
	rows, err := q.Query(ctx, `
		select distinct h.repo, coalesce(nullif(h.read_via, ''), h.repo), h.number, h.head_sha, coalesce(holder.issue, '')
		from pull_request_heads h
		left join lateral check_states_head_holders(check_states_repo_spellings(h.repo), h.number, true) as holder(issue) on true
		where h.state = 'open'
		and (lower(h.repo) = any(check_states_repo_spellings($1)) or lower(h.read_via) = any(check_states_repo_spellings($1)))
		and (h.head_sha = $2 or (lower(h.repo) = any(check_states_repo_spellings($1)) and h.number = any($3::integer[])) or exists (
			select 1 from pull_request_former_heads f
			where lower(f.repo) = lower(h.repo) and f.number = h.number and f.head_sha = $2))
		order by 1, 2, 3, 4, 5`, identity.Repository, identity.Commit, identity.Members)
	if err != nil {
		return testReportPullRows{}, nil, testReportMergedHeads{}, err
	}
	defer rows.Close()
	var pulls testReportPullRows
	for _, member := range identity.Members {
		pulls.add(identity.Repository, member)
	}
	var subjects []testReportSubject
	for rows.Next() {
		var row testReportSubject
		var repo string
		if err := rows.Scan(&repo, &row.head.Repo, &row.head.Number, &row.head.HeadSHA, &row.issue); err != nil {
			return testReportPullRows{}, nil, testReportMergedHeads{}, err
		}
		if !strings.EqualFold(repo, row.head.Repo) {
			row.head.PullRepo = repo
		}
		pulls.add(repo, row.head.Number)
		if row.issue != "" {
			subjects = append(subjects, row)
		}
	}
	if err := rows.Err(); err != nil {
		return testReportPullRows{}, nil, testReportMergedHeads{}, err
	}
	var merged testReportMergedHeads
	if identity.RunKind == "main" {
		rows, err := q.Query(ctx, `
			select distinct h.repo, coalesce(h.read_via, h.repo), h.number, h.head_sha, coalesce(holder.issue, '')
			from pull_request_heads h
			left join lateral check_states_head_holders(check_states_repo_spellings(h.repo), h.number, h.read_via is null) as holder(issue) on true
			where h.state = 'merged' and h.merge_commit_sha = $2 and
				lower(coalesce(h.read_via, h.repo)) = any(check_states_repo_spellings($1))
				and `+delivery.HeadWinsItsSpellings+`
			order by 1, 2, 3, 4, 5`, identity.Repository, identity.Commit)
		if err != nil {
			return testReportPullRows{}, nil, merged, err
		}
		defer rows.Close()
		merged.heads = make(map[testReportHeadKey]struct{})
		for rows.Next() {
			var head testReportHeadKey
			var issue string
			if err := rows.Scan(&head.rowRepo, &head.repo, &head.number, &head.commit, &issue); err != nil {
				return testReportPullRows{}, nil, merged, err
			}
			head.rowRepo, head.repo = strings.ToLower(head.rowRepo), strings.ToLower(head.repo)
			merged.heads[head] = struct{}{}
			if issue != "" {
				merged.issues = append(merged.issues, issue)
			}
		}
		if err := rows.Err(); err != nil {
			return testReportPullRows{}, nil, merged, err
		}
		slices.Sort(merged.issues)
		merged.issues = slices.Compact(merged.issues)
	}
	return pulls, subjects, merged, nil
}

func testReportChecks(ctx context.Context, q queryer, issue, project string) (testReportCheckSet, error) {
	var issueProject string
	var private bool
	if err := q.QueryRow(ctx, `select p.key, p.visibility = 'private' from issues i join projects p on p.key = i.project_key
		where i.key = $1 and (p.key = $2 or p.visibility <> 'private')`, issue, project).Scan(&issueProject, &private); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return testReportCheckSet{}, nil
		}
		return testReportCheckSet{}, err
	}
	artifact, held, err := verificationOf(ctx, q, issue)
	if err != nil || !held {
		return testReportCheckSet{}, err
	}
	// Read the document version and its block index through the same transaction, not the live room.
	var stored versions.Stored
	var settled bool
	if err := q.QueryRow(ctx, `select coalesce(`+versions.TextOf("v")+`, ''), coalesce(`+versions.SchemaVersionOf("v")+`, 0),
		exists (select 1 from document_indexed_versions d where d.artifact_id = v.artifact_id and d.version = v.number)
		from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1`, artifact.ID).
		Scan(&stored.Text, &stored.SchemaVersion, &settled); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return testReportCheckSet{}, nil
		}
		return testReportCheckSet{}, err
	}
	if !settled {
		return testReportCheckSet{}, fmt.Errorf("verification document of %s is not indexed yet", issue)
	}
	tree, err := stored.Tree()
	if err != nil {
		return testReportCheckSet{}, err
	}
	var scope []displaymodel.CheckBlock
	blocks := make(map[string]displaymodel.CheckBlock)
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "check" || node.ID() == "" {
			return true
		}
		block := docs.CheckBlockOf(node)
		if _, duplicate := blocks[block.BlockID]; duplicate {
			return true
		}
		blocks[block.BlockID] = block
		scope = append(scope, block)
		return true
	})
	rows, err := q.Query(ctx, `select block_id, changed_version from document_blocks where artifact_id = $1 and type = 'check'`, artifact.ID)
	if err != nil {
		return testReportCheckSet{}, err
	}
	defer rows.Close()
	indexed := make(map[string]displaymodel.CheckBlock, len(blocks))
	for rows.Next() {
		var id string
		var revision int
		if err := rows.Scan(&id, &revision); err != nil {
			return testReportCheckSet{}, err
		}
		if block, ok := blocks[id]; ok {
			block.IssueKey, block.Version = issue, revision
			indexed[id] = block
		}
	}
	scopeProject := ""
	if private {
		scopeProject = issueProject
	}
	return testReportCheckSet{blocks: indexed, scope: reportCheckDoc(scope), project: scopeProject}, rows.Err()
}

func (s *server) testReportBindings(ctx context.Context, q queryer, identity testReportIdentity, merged map[testReportHeadKey]struct{}, tests []testReportTest,
	checks map[string]testReportCheckSet, receipt *testReportReceipt) ([]testreport.Binding, error) {
	var accepted []testreport.Binding
	branches := make(map[string][]string)
	for _, test := range tests {
		for _, ref := range test.Checks {
			set := checks[ref.Issue]
			block, exists := set.blocks[ref.Block]
			_, validRepo := checkapply.RepoScope(block.CIRepo)
			if !exists || !validRepo || docs.CarriesCICheck(docs.CheckAttributesOfBlock(block)) {
				receipt.Refused = append(receipt.Refused, testReportRefusal{Issue: ref.Issue, Block: ref.Block, TestID: test.TestID})
				continue
			}
			refs, loaded := branches[ref.Issue]
			if !loaded {
				var err error
				refs, err = s.testReportBranches(ctx, q, identity, merged, ref.Issue)
				if err != nil {
					return nil, err
				}
				branches[ref.Issue] = refs
			}
			start := len(accepted)
			if identity.RunKind == "group" && len(refs) == 0 && reportRepositoryInCheckScope(block, identity.Repository) {
				// Full staging inventories can name checks outside the group's members. Keep
				// the tested branch, not an unrelated pull request's branch, for later scope reads.
				accepted = append(accepted, testreport.Binding{Issue: ref.Issue, Block: ref.Block, Revision: ref.Revision,
					TestID: test.TestID, Outcome: test.Outcome, Branch: identity.Branch})
			}
			for _, branch := range refs {
				if testReportBranchScope(set.scope, ref.Block, identity.Repository)(branch) {
					accepted = append(accepted, testreport.Binding{Issue: ref.Issue, Block: ref.Block, Revision: ref.Revision,
						TestID: test.TestID, Outcome: test.Outcome, Branch: branch})
				}
			}
			if len(accepted) == start {
				receipt.Refused = append(receipt.Refused, testReportRefusal{Issue: ref.Issue, Block: ref.Block, TestID: test.TestID})
			} else if ref.Revision != block.Version {
				receipt.Stale = append(receipt.Stale, testReportStale{Issue: ref.Issue, Block: ref.Block, TestID: test.TestID,
					Revision: ref.Revision, CurrentRevision: block.Version})
			}
		}
	}
	return accepted, nil
}

func reportRepositoryInCheckScope(block displaymodel.CheckBlock, repository string) bool {
	repo, valid := checkapply.RepoScope(block.CIRepo)
	if !valid || (repo != "" && !strings.EqualFold(repo, repository)) {
		return false
	}
	if len(block.Branches) == 0 {
		return true
	}
	for branch := range docs.CheckBranchScope(block.Branches) {
		if branch.Repo == "" || strings.EqualFold(branch.Repo, repository) {
			return true
		}
	}
	return false
}

func (s *server) testReportBranches(ctx context.Context, q queryer, identity testReportIdentity, merged map[testReportHeadKey]struct{}, issue string) ([]string, error) {
	if identity.RunKind == "pull_request" {
		return []string{identity.Branch}, nil
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, issue, delivery.HeadAnswers{}, nil)
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, head := range heads {
		_, mergedHead := merged[reportHeadKey(head)]
		groupMember := identity.RunKind == "group" && strings.EqualFold(head.RowRepo(), identity.Repository) &&
			strings.EqualFold(head.Repo, identity.Repository) && slices.Contains(identity.Members, head.Number)
		if (mergedHead && !head.Open) || groupMember {
			branches = append(branches, head.ApplicabilityBranch())
		}
	}
	if identity.RunKind == "main" && len(branches) == 0 {
		branches = append(branches, identity.Branch)
	}
	slices.Sort(branches)
	return slices.Compact(branches), nil
}

func testReportAttribution(ctx context.Context, q queryer, attributor *delivery.Attributor, subjects []testReportSubject, checks map[string]testReportCheckSet) (map[string][]delivery.AttributedHead, error) {
	heads := make(map[string][]delivery.AttributedHead)
	for _, subject := range subjects {
		if _, held := heads[subject.issue]; held {
			continue
		}
		heads[subject.issue] = nil
		for _, block := range checks[subject.issue].blocks {
			if !mayUseTestReports(block) {
				continue
			}
			// Both reads must use the same attribution, including every pull request that
			// shares this head, whether or not this report named that pull request.
			attributed, err := attributor.HeadsAttributedTo(ctx, q, subject.issue, delivery.HeadAnswers{}, nil)
			if err != nil {
				return nil, err
			}
			heads[subject.issue] = attributed
			break
		}
	}
	return heads, nil
}

func readTestReportEvidence(ctx context.Context, q queryer, subjects []testReportSubject, checks map[string]testReportCheckSet,
	heads map[string][]delivery.AttributedHead,
) ([]testReportSnapshot, error) {
	out := make([]testReportSnapshot, len(subjects))
	readers := make(map[string]testReportRead)
	seen := make(map[[2]string]int)
	for i, subject := range subjects {
		key := [2]string{subject.issue, subject.head.HeadSHA}
		if previous, held := seen[key]; held {
			out[i] = out[previous]
			continue
		}
		seen[key] = i
		set := checks[subject.issue]
		read, held := readers[subject.issue]
		if !held {
			attributed := heads[subject.issue]
			candidates, err := loadTestReportHeads(ctx, q, attributed, subject.issue, set.project)
			if err != nil {
				return nil, err
			}
			read = testReportRead{heads: attributed, candidates: candidates, doc: set.scope, project: set.project}
			readers[subject.issue] = read
		}
		if len(read.candidates) == 0 {
			continue
		}
		target := reportTarget{repo: subject.head.Repo, commit: subject.head.HeadSHA, open: true}
		for id, block := range set.blocks {
			evidence, err := read.decide(ctx, q, block, target)
			if err != nil {
				return nil, err
			}
			if len(evidence.declared) == 0 {
				continue
			}
			if out[i].declarations == nil {
				out[i] = testReportSnapshot{declarations: map[string][]string{}, answers: map[string]testreport.Answer{}}
			}
			out[i].declarations[id] = evidence.declared
			evidence.answer.Observations = nil
			out[i].answers[id] = evidence.answer
		}
	}
	return out, nil
}
