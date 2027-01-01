package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/cireportwire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// The run kinds of a test report (cireportwire.TestReportInput.RunKind).
const (
	testReportPullRequest = "pull_request"
	testReportGroup       = "group"
	testReportMain        = "main"
)

// mergeBotStagingRef is the branch prefix of the merge bot's staging pushes
// (automation/merge-bot/<staging>/<n>).
const mergeBotStagingRef = "refs/heads/automation/merge-bot/"

var pullRequestMergeRef = regexp.MustCompile(`^refs/pull/([1-9][0-9]{0,9})/merge$`)

// testReportSource is what Dispatch proved about the run that sent a report: the identity it
// stores, the commit the report is bound to and the branch its bindings apply to.
type testReportSource struct {
	project  string
	run      cipheroauth.Run
	settings reposettings.Repository
	producer reposettings.Producer
	kind     string
	// commit is the commit the report decides checks at: the pull request's head H for a
	// pull_request run, and the tested commit otherwise.
	commit string
	// branch is the branch of the repository the bindings apply to: the pull request's head
	// branch (none for a fork's) or the default branch.
	branch string
	// pullRequest is the number of a pull_request run's pull request, from its merge ref, and 0
	// for any other run.
	pullRequest int64
}

// resultKindTestReport is the kind of result that a CI run's test report is (resultInput.Kind).
const resultKindTestReport = "test_report"

// resultInput is the body of POST /api/v2/results: the kind of result, the project it is of, and
// the members of that kind. test_report is the one kind yet, so the other members are a test
// report's.
type resultInput struct {
	Kind    string `json:"kind" required:"true" enum:"test_report"`
	Project string `json:"project" required:"true"`
	cireportwire.TestReportInput
}

// resultHead is what POST /api/v2/results reads from a body before its kind's own members: the
// kind, the project and whether the body names dry_run.
type resultHead struct {
	kind, project string
	dryRun        bool
}

// readResultHead reads kind, project and dry_run from body, and answers the body's members other
// than kind and project: the kind's own, which its reader decodes strictly.
func readResultHead(body []byte) (resultHead, []byte, error) {
	var head resultHead
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return head, nil, core.Errorf(apicode.InvalidInput, "a result is a JSON object that names its kind and its project")
	}
	for name, into := range map[string]*string{"kind": &head.kind, "project": &head.project} {
		if raw, named := members[name]; named {
			if err := json.Unmarshal(raw, into); err != nil {
				return head, nil, core.Errorf(apicode.InvalidInput, "%s is a string: %v", name, err)
			}
		}
		delete(members, name)
	}
	_, head.dryRun = members["dry_run"]
	rest, err := json.Marshal(members)
	if err != nil {
		return head, nil, fmt.Errorf("encode the members of the result: %w", err)
	}
	return head, rest, nil
}

// resultKindRefused is the refusal of a body whose kind this operation does not take.
func resultKindRefused(kind string) error {
	switch {
	case kind == "":
		return core.Errorf(apicode.InvalidInput, "kind names the kind of result the body is, and this body names none: the one kind this operation takes yet is %s", resultKindTestReport)
	case len(kind) > 64:
		return core.Errorf(apicode.InvalidInput, "kind names a kind of %d bytes, and the one kind of result this operation takes yet is %s", len(kind), resultKindTestReport)
	}
	return core.Errorf(apicode.InvalidInput, "kind is %q, and the one kind of result this operation takes yet is %s", kind, resultKindTestReport)
}

// postResult takes one result, of the kind that its body names, from a CI job's results token.
// test_report is the one kind yet; each other kind, check and spec_check among them, is refused.
func (s *server) postResult(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !core.ProvesResultsToken(actor.Credential) {
		s.RefuseCaller(w, r, core.CallerRule{Kind: core.CallerResultsTokenForAPI})
		return
	}
	head, members, err := readResultHead(core.V2BodyBytes(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var take func(http.ResponseWriter, *http.Request, model.Actor, string, resultHead, []byte)
	switch head.kind {
	case resultKindTestReport:
		take = s.postTestReport
	default:
		s.WriteHandlerError(w, r, resultKindRefused(head.kind))
		return
	}
	r, project, err := s.resultProject(r, actor, head.project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	take(w, r, actor, project, head, members)
}

// resultProject holds the project that a result names to the results token that sends it, as
// usecases.WithinProjectScope holds a path's project to a credential that names one: a project
// that the token may not write is 403 PROJECT_SCOPE, and a project that does not exist, or a
// private one that the token's person does not read, is 404 PROJECT_NOT_FOUND. It answers the
// project's key, which a body may name in any case.
func (s *server) resultProject(r *http.Request, actor model.Actor, named string) (*http.Request, string, error) {
	project := strings.ToUpper(strings.TrimSpace(named))
	if project == "" {
		return r, "", core.Errorf(apicode.InvalidInput, "project names the project the result is of, and this body names none")
	}
	private, found, err := core.ProjectVisibility(r.Context(), s.Deps.Store.Pool, project)
	if err != nil {
		return r, "", err
	}
	if !found {
		return r, "", core.ErrProjectNotFound()
	}
	r, viewer, _, err := s.RequestViewerOf(r)
	if err != nil {
		return r, "", err
	}
	tie, token := core.TieOf(actor), actor.Credential
	if tie.Tied() {
		reader := viewer
		reader.Restricted = token.ResultsOnly || viewer.Restricted || token.Delegated
		if access.CredentialCovers(tie.Credential(reader, token), project, private) {
			return r, project, nil
		}
	} else if !private || viewer.Reads(project) {
		return r, project, nil
	}
	if private && !viewer.Reads(project) {
		return r, "", core.ErrProjectNotFound()
	}
	return r, "", core.OutsideScopeRefusal(tie, token.Delegated)
}

// postTestReport takes one test report of project from the publisher job of a CI run: a report
// sent with a results token, whose run's own identity decides what the report may say. It reads
// the report's identity from the results token's GitHub claims and from Dispatch's own records
// alone, refuses a report whose words differ from those claims, and stores nothing for any
// refusal. members are the body's members other than kind and project.
func (s *server) postTestReport(w http.ResponseWriter, r *http.Request, actor model.Actor, project string, head resultHead, members []byte) {
	if head.dryRun {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidInput,
			"dry_run: a %s has no dry run, so Dispatch refuses one and records nothing", resultKindTestReport))
		return
	}
	run := *actor.Credential.CI
	input, err := readTestReportInput(members)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tests, err := input.Tests()
	if err != nil {
		core.WriteError(w, r, apicode.ReportDeclarationsIncomplete, fmt.Sprintf(
			"the report's declaration list is incomplete or unreadable, so Dispatch stored nothing from it: %v", err))
		return
	}
	if err := testReportClaims(input, run); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	source, err := s.testReportSource(r, project, run, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// The same report sent again answers its first receipt before Dispatch reads its records of
	// the run's commit, which can change or be pruned after the first delivery.
	receipt, replayed, err := s.replayedTestReport(ctx, source, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !replayed {
		if err := s.bindTestReport(r, &source, input); err != nil {
			// A concurrent delivery of the same report can store it, and its head can be pruned,
			// between the first lookup and the binding: its receipt still answers.
			if stored, again, replayErr := s.replayedTestReport(ctx, source, input); replayErr == nil && again {
				core.WriteJSON(w, http.StatusCreated, stored)
				return
			}
			s.WriteHandlerError(w, r, err)
			return
		}
		if receipt, err = s.storeTestReport(ctx, actor, source, input, tests); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusCreated, receipt)
}

// readTestReportInput decodes the body strictly: a member that the report's schema does not
// declare, at any depth, is 400 INVALID_INPUT, since a report's words are its evidence.
func readTestReportInput(body []byte) (cireportwire.TestReportInput, error) {
	var input cireportwire.TestReportInput
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return input, core.Errorf(apicode.InvalidInput, "the test report does not hold to its schema: %v", err)
	}
	if _, _, err := refs.SplitGitHubRepo(input.Repository); err != nil {
		return input, core.Errorf(apicode.InvalidInput, "repository %q is not a GitHub owner/name", input.Repository)
	}
	if !commitid.Valid(input.Commit) {
		return input, core.Errorf(apicode.InvalidInput, "commit is the tested commit: %s", commitid.Words)
	}
	for _, parent := range input.Parents {
		if !commitid.Valid(parent) {
			return input, core.Errorf(apicode.InvalidInput, "each of parents is a parent of the tested commit: %s", commitid.Words)
		}
	}
	if input.RunID <= 0 || input.RunAttempt <= 0 || input.RunAttempt > math.MaxInt32 {
		return input, core.Errorf(apicode.InvalidInput, "run_id and run_attempt name a positive GitHub Actions run and attempt")
	}
	switch input.RunKind {
	case testReportPullRequest, testReportGroup, testReportMain:
	default:
		return input, core.Errorf(apicode.InvalidInput, "run_kind is pull_request, group or main")
	}
	if strings.TrimSpace(input.Event) == "" {
		return input, core.Errorf(apicode.InvalidInput, "event names the event that started the run")
	}
	if input.RunKind == testReportPullRequest && len(input.Parents) != 2 {
		return input, core.Errorf(apicode.InvalidInput,
			"a pull_request report names both parents of the tested merge commit, the base and the pull request's head, and this one names %d", len(input.Parents))
	}
	return input, nil
}

// testReportClaims refuses a report whose own words differ from the claims of the token that sent
// it: a publisher sends only its own attempt's report.
func testReportClaims(input cireportwire.TestReportInput, run cipheroauth.Run) error {
	if !strings.EqualFold(input.Repository, run.Repository) || input.RunID != run.ID ||
		int64(input.RunAttempt) != run.Attempt || input.Event != run.EventName {
		return core.Errorf(apicode.ReportNotTheRuns,
			"the report names %s run %d attempt %d of a %s event, and this token is for %s run %d attempt %d of a %s event: a publisher sends only its own attempt's report",
			input.Repository, input.RunID, input.RunAttempt, input.Event, run.Repository, run.ID, run.Attempt, run.EventName)
	}
	if input.Commit != run.SHA {
		return core.Errorf(apicode.CommitNotTheRuns,
			"the report is for commit %s, and this token's run tested commit %s: a report names only the commit that its run tested", input.Commit, run.SHA)
	}
	return nil
}

func reportSourceRefused(format string, args ...any) error {
	return core.Errorf(apicode.ReportSourceRefused, format, args...)
}

// testReportSource holds the run to project, the project the body names, and to the repository's
// settings, and answers the kind of run it is. It reads none of Dispatch's records of the run's
// commit: bindTestReport does.
func (s *server) testReportSource(r *http.Request, project string, run cipheroauth.Run, input cireportwire.TestReportInput) (testReportSource, error) {
	ctx := r.Context()
	if err := reportRepositoryIsTheProjects(ctx, s.Deps.Store.Pool, project, run.Repository); err != nil {
		return testReportSource{}, err
	}
	settings, held := s.Deps.RepositorySettings.Of(run.Repository)
	switch {
	case !held:
		return testReportSource{}, reportSourceRefused("Dispatch's repository settings (DISPATCH_REPOSITORY_SETTINGS) do not name %s, so no run of it reports", run.Repository)
	case run.RepositoryID == 0:
		return testReportSource{}, reportSourceRefused("this token carries no repository_id claim, and a report is taken only from a token that names the repository's GitHub ID")
	case run.RepositoryID != settings.ID:
		return testReportSource{}, reportSourceRefused("this token's repository ID is %d, and the settings of %s name %d", run.RepositoryID, run.Repository, settings.ID)
	}
	publisher := run.Repository + "/" + settings.Publisher + "@refs/heads/" + settings.DefaultBranch
	if run.WorkflowRef != publisher {
		return testReportSource{}, reportSourceRefused("this token's job runs %s, and only the publisher %s at the default branch %s sends reports",
			run.WorkflowRef, settings.Publisher, settings.DefaultBranch)
	}
	producer, isProducer := settings.Producer(run.CallingWorkflow)
	if !isProducer {
		return testReportSource{}, reportSourceRefused("this token's run is of the workflow %s, which the settings of %s do not name as a producer", run.CallingWorkflow, run.Repository)
	}
	source := testReportSource{project: project, run: run, settings: settings, producer: producer, commit: run.SHA, branch: settings.DefaultBranch}
	switch {
	case run.EventName == "pull_request" && pullRequestMergeRef.MatchString(run.Ref):
		source.kind = testReportPullRequest
		source.pullRequest, _ = strconv.ParseInt(pullRequestMergeRef.FindStringSubmatch(run.Ref)[1], 10, 64)
	case run.EventName == "push" && run.Ref == "refs/heads/"+settings.DefaultBranch:
		source.kind = testReportMain
	case run.EventName == "push" && strings.HasPrefix(run.Ref, mergeBotStagingRef):
		source.kind = testReportGroup
	case run.EventName == "merge_group":
		if !producer.MergeGroup {
			return testReportSource{}, reportSourceRefused("the settings of %s do not let %s report merge group runs", run.Repository, producer.Workflow)
		}
		source.kind = testReportGroup
	default:
		return testReportSource{}, reportSourceRefused(
			"a %s run at %s does not report: only a pull request's merge ref, a push to %s, a merge bot staging push or a merge group run does",
			run.EventName, run.Ref, settings.DefaultBranch)
	}
	// The report's own run_kind is held to the run before any binding reads it: only a
	// pull_request report names the two parents that bind it.
	if input.RunKind != source.kind {
		return testReportSource{}, core.Errorf(apicode.ReportNotTheRuns,
			"the report says run_kind %s, and this token's %s run at %s is a %s run", input.RunKind, run.EventName, run.Ref, source.kind)
	}
	return source, nil
}

// bindTestReport holds the run to Dispatch's records of its commit and answers, in source, the
// commit and branch the report is bound to.
func (s *server) bindTestReport(r *http.Request, source *testReportSource, input cireportwire.TestReportInput) error {
	ctx, run, pool := r.Context(), source.run, s.Deps.Store.Pool
	switch {
	case source.kind == testReportPullRequest:
		return s.bindPullRequestReport(r, source, int(source.pullRequest), input.Parents[1])
	case run.EventName == "merge_group":
		return bindMergeGroupReport(ctx, pool, run)
	case source.kind == testReportGroup:
		return bindStagingReport(ctx, pool, run)
	}
	return nil
}

// bindPullRequestReport binds a pull_request run's report to the head H of pull request number:
// the tested merge commit's second parent, which must be the commit of the token's check run in
// Dispatch's CI record and a head, current or former, of that pull request.
func (s *server) bindPullRequestReport(r *http.Request, source *testReportSource, number int, head string) error {
	ctx, run := r.Context(), source.run
	_, recorded, err := cievents.ReadCheckRunIdentity(ctx, s.Deps.Store.Pool, run.Repository, run.CheckRun)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			args := []any{"error", docs.LoggedFault(err)}
			if route := accesslog.RouteOf(ctx); route != "" {
				args = append(args, "route", route)
			}
			s.Log().Warn("dispatch: cannot read the recorded check run of a test report", args...)
		}
		return core.Errorf(apicode.CheckRunUnreadable,
			"Dispatch does not yet have a readable record of check run %d of %s. Send the same report again.", run.CheckRun, run.Repository)
	}
	if recorded != head {
		return core.Errorf(apicode.CheckRunNotTheRuns,
			"Dispatch recorded check run %d at commit %s, and the tested merge commit's second parent is %s: the report is bound only to the head its check run is on",
			run.CheckRun, recorded, head)
	}
	var headRef string
	var inRepo bool
	err = s.Deps.Store.Pool.QueryRow(ctx, `
		select h.head_ref, coalesce(pull_request_head_in_repo(h.repo, h.number), false)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and (h.head_sha = $3 or exists (
			select 1 from pull_request_former_heads f
			where f.repo = h.repo and f.number = h.number and f.head_sha = $3))
		limit 1`, run.Repository, number, head).Scan(&headRef, &inRepo)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.ReportNotBound,
			"Dispatch has not recorded commit %s as a head of pull request %d of %s. Send the same report again.", head, number, run.Repository)
	}
	if err != nil {
		return fmt.Errorf("read the heads of pull request %d of %s: %w", number, run.Repository, err)
	}
	source.commit, source.branch = head, ""
	if inRepo {
		source.branch = headRef
	}
	return nil
}

// bindStagingReport takes a push to a merge bot staging branch only when the bot recorded that
// push and the staging commit it pushed before it pushed it: the branch name alone proves nothing.
func bindStagingReport(ctx context.Context, q store.Queryer, run cipheroauth.Run) error {
	var recorded bool
	if err := q.QueryRow(ctx, `select exists (
		select 1 from merge_bot_staging_pushes p
		join merge_bot_stagings s on s.repo = p.repo and s.id = p.staging
		where lower(p.repo) = lower($1) and p.ref = $2 and s.sha = $3)`,
		run.Repository, strings.TrimPrefix(run.Ref, "refs/heads/"), run.SHA).Scan(&recorded); err != nil {
		return fmt.Errorf("read the merge bot's staging pushes of %s: %w", run.Repository, err)
	}
	if !recorded {
		return reportSourceRefused("the merge bot recorded no staging push of %s at %s, so the push's run does not report", run.SHA, run.Ref)
	}
	return nil
}

// bindMergeGroupReport takes a merge_group run only at a merge group commit Dispatch recorded from
// GitHub's merge_group event for the run's ref. The merge queue's own read records a group with no
// ref, which does not count.
func bindMergeGroupReport(ctx context.Context, q store.Queryer, run cipheroauth.Run) error {
	var recorded bool
	if err := q.QueryRow(ctx, `select exists (select 1 from merge_window_merge_groups
		where lower(repo) = lower($1) and head_sha = $2 and head_ref = $3)`,
		run.Repository, run.SHA, run.Ref).Scan(&recorded); err != nil {
		return fmt.Errorf("read the merge groups of %s: %w", run.Repository, err)
	}
	if !recorded {
		return core.Errorf(apicode.ReportNotBound,
			"Dispatch has not recorded a merge_group event of %s at %s for %s. Send the same report again.", run.Repository, run.SHA, run.Ref)
	}
	return nil
}

// testReportChecks is one issue's check blocks a report may bind to, by block ID. It is nil for an
// issue that does not exist, that has no Verification document, or that the report's results
// token does not reach.
type testReportChecks map[string]displaymodel.CheckBlock

// doc is the checks as a reader of test reports learns them (checkkit.TestReports.Learn), in the
// order of their block IDs.
func (checks testReportChecks) doc() checkapply.Doc {
	blocks := slices.SortedFunc(maps.Values(checks), func(a, b displaymodel.CheckBlock) int { return strings.Compare(a.BlockID, b.BlockID) })
	return checkapply.DocOf(checkkit.CheckapplyChecks(blocks))
}

// testReportChecksOf reads issue's checks under the access rule of the results token that sent the
// report: the token names project and is restricted to it, so an issue of any other project,
// private or not, has none.
func (s *server) testReportChecksOf(ctx context.Context, q core.Queryer, project, issue string) (testReportChecks, error) {
	var issueProject string
	var private bool
	stop := core.AuthTimeOf(ctx).Span()
	err := q.QueryRow(ctx, `select i.project_key, p.visibility = 'private' from issues i join projects p on p.key = i.project_key
		where i.key = $1`, issue).Scan(&issueProject, &private)
	stop()
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read issue %s: %w", issue, err)
	}
	if !access.CredentialCovers(access.Credential{Listed: []string{project}, Restricted: true}, issueProject, private) {
		return nil, nil
	}
	artifact, held, err := apidelivery.VerificationOf(ctx, q, issue)
	if err != nil || !held {
		return nil, err
	}
	blocks, err := checkkit.CheckBlocksOf(ctx, q, s.Deps.Docs, artifact, nil)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s: %w", issue, err)
	}
	checks := make(testReportChecks, len(blocks))
	for _, block := range blocks {
		if _, twice := checks[block.BlockID]; !twice {
			checks[block.BlockID] = block
		}
	}
	return checks, nil
}

// reportRepositoryInCheckScope answers whether a check's repository scope (ci_repo and the
// repositories its branches name) holds the report's repository.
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

// testReportBindings binds each declaration of the report to its check. A declaration of a check
// that does not exist, that CI proves by a job (ci_check), whose repository scope leaves out the
// report's repository, or of a revision above the check's, which no text of the check has had, is
// refused; one at an older revision than the check's is kept and named stale.
func (s *server) testReportBindings(ctx context.Context, q core.Queryer, source testReportSource, tests []cireportwire.ReportedTest,
	receipt *cireportwire.TestReportReceipt,
) ([]cireport.Binding, error) {
	checks := map[string]testReportChecks{}
	var bindings []cireport.Binding
	for _, test := range tests {
		for _, declared := range test.Checks {
			set, loaded := checks[declared.Issue]
			if !loaded {
				var err error
				if set, err = s.testReportChecksOf(ctx, q, source.project, declared.Issue); err != nil {
					return nil, err
				}
				checks[declared.Issue] = set
			}
			block, exists := set[declared.Block]
			if !exists || declared.Revision > block.Version || docs.CarriesCICheck(docs.CheckAttributesOfBlock(block)) ||
				!reportRepositoryInCheckScope(block, source.run.Repository) {
				receipt.Refused = append(receipt.Refused, cireportwire.TestReportRefusal{Issue: declared.Issue, Block: declared.Block, TestID: test.TestID})
				continue
			}
			bindings = append(bindings, cireport.Binding{Issue: declared.Issue, Block: declared.Block, Revision: declared.Revision,
				TestID: test.TestID, Outcome: test.Outcome, Branch: source.branch})
			if declared.Revision != block.Version {
				receipt.Stale = append(receipt.Stale, cireportwire.TestReportStale{Issue: declared.Issue, Block: declared.Block, TestID: test.TestID,
					Revision: declared.Revision, CurrentRevision: block.Version})
			}
		}
	}
	return bindings, nil
}

// canonicalTestReport is the report's payload in one form for one content: its lists sorted, so the
// same report sent again has the same digest and is not stored twice.
func canonicalTestReport(input cireportwire.TestReportInput) ([]byte, string, error) {
	inventory := *input.Inventory
	inventory.Files = slices.Clone(inventory.Files)
	slices.SortFunc(inventory.Files, func(a, b cireportwire.DeclarationFile) int { return cmp.Compare(a.Path, b.Path) })
	inventory.Declarations = slices.Clone(inventory.Declarations)
	for i := range inventory.Declarations {
		checks := slices.Clone(inventory.Declarations[i].Checks)
		slices.SortFunc(checks, func(a, b cireportwire.TestReportCheck) int {
			return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Block, b.Block), cmp.Compare(a.Revision, b.Revision))
		})
		inventory.Declarations[i].Checks = checks
	}
	slices.SortFunc(inventory.Declarations, func(a, b cireportwire.TestDeclaration) int { return cmp.Compare(a.TestID, b.TestID) })
	input.Inventory = &inventory
	input.Outcomes = slices.Clone(input.Outcomes)
	slices.SortFunc(input.Outcomes, func(a, b cireportwire.TestOutcome) int { return cmp.Compare(a.TestID, b.TestID) })
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, "", fmt.Errorf("encode the test report: %w", err)
	}
	digest := sha256.Sum256(payload)
	return payload, hex.EncodeToString(digest[:]), nil
}

// testReportRow is the row that stores the report: its identity from the token's claims and its
// payload in canonical form.
func testReportRow(source testReportSource, input cireportwire.TestReportInput) (cireport.Report, error) {
	payload, digest, err := canonicalTestReport(input)
	if err != nil {
		return cireport.Report{}, err
	}
	run := source.run
	return cireport.Report{
		Project: source.project, Repository: strings.ToLower(run.Repository), RepositoryID: run.RepositoryID, RepositoryOwnerID: run.RepositoryOwnerID,
		Commit: source.commit, TestedCommit: input.Commit, Workflow: run.CallingWorkflow, Publisher: run.Workflow,
		Event: run.EventName, Ref: run.Ref, CheckRunID: run.CheckRun, RunID: run.ID, RunAttempt: input.RunAttempt,
		RunKind: source.kind, Branch: source.branch, PullRequest: source.pullRequest, PayloadSHA256: digest, Payload: payload,
	}, nil
}

// replayReceipt answers the receipt of the same report stored before, if there is one.
func replayReceipt(ctx context.Context, q store.Queryer, report cireport.Report) (cireportwire.TestReportReceipt, bool, error) {
	receipt := cireportwire.TestReportReceipt{Refused: []cireportwire.TestReportRefusal{}}
	replayed, stored, err := cireport.ReplayReceipt(ctx, q, report)
	if err != nil || replayed == 0 {
		return receipt, false, err
	}
	if err := json.Unmarshal(stored, &receipt); err != nil {
		return receipt, false, fmt.Errorf("read the receipt of test report %d: %w", replayed, err)
	}
	receipt.ReportID = replayed
	return receipt, true, nil
}

// replayedTestReport answers the receipt of the same report stored before, read before the report
// is bound, so that a replay does not depend on records of the commit that changed since.
func (s *server) replayedTestReport(ctx context.Context, source testReportSource, input cireportwire.TestReportInput) (cireportwire.TestReportReceipt, bool, error) {
	report, err := testReportRow(source, input)
	if err != nil {
		return cireportwire.TestReportReceipt{}, false, err
	}
	return replayReceipt(ctx, s.Deps.Store.Pool, report)
}

// testReportMarks marks each issue whose check states a new report can change: each issue it
// binds; the issue of the pull request it was bound to, whose check states are kept at each of its
// heads and not only its current one, and each issue that holds that pull request by a link alone
// (check_states_pull_request_issues); and the issue of each member of the merge bot staging whose
// push it tested.
const testReportMarks = `select check_states_owe(issue_key) from (
	select b.issue_key from test_report_bindings b where b.report_id = $1
	union
	select h.issue_key from pull_request_heads h
	where $2 = 'pull_request' and lower(h.repo) = lower($3) and h.number = $4
	union
	select linked from check_states_pull_request_issues($3, $4::integer) linked
	where $2 = 'pull_request'
	union
	select h.issue_key from merge_bot_staging_pushes p
	join merge_bot_stagings s on s.repo = p.repo and s.id = p.staging
	cross join lateral jsonb_array_elements(s.members) m
	join pull_request_heads h on lower(h.repo) = lower(s.repo) and h.number = (m->>'number')::int and h.head_sha = m->>'head'
	where $2 = 'group' and lower(p.repo) = lower($3) and p.ref = $5 and s.sha = $6
) issues where issue_key is not null`

// testReportLock is the lock of a repository's test reports, which a report's write takes before
// the locks of the issues it appends to.
func testReportLock(repository string) store.AdvisoryLock {
	return store.AdvisoryLock{Key: advisorystore.TestReportsKey, Arg: repository}
}

// storeTestReport stores the report and its bindings in one transaction, with the marks and the
// test_report.recorded events the report causes, or answers the receipt of the same report that a
// concurrent delivery stored. The transaction opens in the write's turn (store.Pool.BeginInTurn),
// holding the lock of its repository's test reports and then the lock of each issue the report can
// append test_report.recorded on (testReportEventIssues); the events go on those issues alone, and
// are published once the transaction commits.
func (s *server) storeTestReport(ctx context.Context, actor model.Actor, source testReportSource, input cireportwire.TestReportInput,
	tests []cireportwire.ReportedTest,
) (cireportwire.TestReportReceipt, error) {
	report, err := testReportRow(source, input)
	if err != nil {
		return cireportwire.TestReportReceipt{}, err
	}
	receipt := cireportwire.TestReportReceipt{Refused: []cireportwire.TestReportRefusal{}}
	var issues []string
	var appended []model.Event
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if err := store.LockAdvisory(ctx, tx, testReportLock(source.run.Repository)); err != nil {
			return err
		}
		if issues, err = testReportEventIssues(ctx, tx, source); err != nil {
			return err
		}
		owners := make([]store.Owner, len(issues))
		for i, issue := range issues {
			owners[i] = store.IssueOwner(issue)
		}
		return store.LockOwners(ctx, tx, owners...)
	})
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback(ctx)
	if err := reportRepositoryIsTheProjects(ctx, tx, source.project, source.run.Repository); err != nil {
		return receipt, err
	}
	if stored, replayed, err := replayReceipt(ctx, tx, report); err != nil || replayed {
		return stored, err
	}
	bindings, err := s.testReportBindings(ctx, tx, source, tests, &receipt)
	if err != nil {
		return receipt, err
	}
	if report.Receipt, err = json.Marshal(receipt); err != nil {
		return receipt, fmt.Errorf("encode the test report's receipt: %w", err)
	}
	before, err := s.openHeadEvidence(ctx, tx, source, issues)
	if err != nil {
		return receipt, err
	}
	id, inserted, err := cireport.Insert(ctx, tx, report, bindings)
	if err != nil {
		return receipt, err
	}
	if inserted {
		if _, err := tx.Exec(ctx, testReportMarks, id, source.kind, source.run.Repository, source.pullRequest,
			strings.TrimPrefix(source.run.Ref, "refs/heads/"), source.run.SHA); err != nil {
			return receipt, fmt.Errorf("mark the issues of test report %d: %w", id, err)
		}
		if appended, err = s.appendTestReportRecorded(ctx, tx, actor, source, report, id, issues, before); err != nil {
			return receipt, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return receipt, err
	}
	s.Publish(ctx, appended...)
	receipt.ReportID = id
	return receipt, nil
}

// reportRepositoryIsTheProjects refuses a report whose run's repository is not project's default
// repository. storeTestReport asks again inside its transaction, since the project's default
// repository can change after the first answer.
func reportRepositoryIsTheProjects(ctx context.Context, q store.Queryer, project, repository string) error {
	stop := core.AuthTimeOf(ctx).Span()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, q, project, repository)
	stop()
	if err != nil {
		return err
	}
	if !isDefault {
		return core.Errorf(apicode.RepositoryNotTheProjects,
			"%s, the repository of this token's run, is not the default repository of project %s", repository, project)
	}
	return nil
}
