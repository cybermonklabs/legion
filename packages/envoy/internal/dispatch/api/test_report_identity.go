package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

const (
	testReportCIWorkflow = ".github/workflows/ci.yaml"
	testReportPublisher  = ".github/workflows/test-report.yaml@refs/heads/main"
)

type testReportIdentity struct {
	Repository        string
	RepositoryID      int64
	RepositoryOwnerID int64
	Commit            string
	RunID             int64
	RunAttempt        int
	RunKind           string
	DispatchMode      string
	Branch            string
	Members           []int
}

type testReportRepository struct {
	ID    int64 `json:"id"`
	Owner struct {
		ID int64 `json:"id"`
	} `json:"owner"`
}

type testReportRunAttempt struct {
	ID         int64                `json:"id"`
	RunAttempt int64                `json:"run_attempt"`
	Event      string               `json:"event"`
	Path       string               `json:"path"`
	HeadBranch string               `json:"head_branch"`
	HeadSHA    string               `json:"head_sha"`
	Repository testReportRepository `json:"repository"`
	HeadRepo   testReportRepository `json:"head_repository"`
}

func (s *server) verifyTestReportRun(ctx context.Context, project string, run oauthwire.Run, input testReportInput) (testReportIdentity, error) {
	if input.RunID != run.ID || int64(input.RunAttempt) != run.Attempt {
		return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "this token is for run %d attempt %d", run.ID, run.Attempt)
	}
	if run.WorkflowRef != run.Repository+"/"+testReportPublisher {
		return testReportIdentity{}, errorf(apicode.CheckNotThisJobs, "only a job of test-report.yaml at refs/heads/main writes test reports")
	}
	branch, branchRef := strings.CutPrefix(run.Ref, "refs/heads/")
	switch input.RunKind {
	case "pull_request":
		if run.EventName != "pull_request" {
			return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "a pull_request report requires a pull_request run")
		}
	case "group":
		if run.EventName != "push" || !branchRef || !strings.HasPrefix(branch, mergeBotStagingBranches) {
			return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "a group report requires a push on a merge bot staging branch")
		}
	case "main":
		if run.Ref != "refs/heads/main" || (run.EventName != "push" && run.EventName != "workflow_dispatch") {
			return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "a main report requires a push or manual run on main")
		}
	}
	pinned, refusal, isDefault, err := specresults.DefaultRepositoryIDs(ctx, s.deps.Store.Pool, project, run.Repository)
	if err != nil {
		return testReportIdentity{}, err
	}
	if !isDefault || !strings.EqualFold(input.Repository, run.Repository) {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects, "the report and token must name the default repository of project %s", project)
	}
	if pinned.ID == 0 {
		if refusal != "" {
			return testReportIdentity{}, errorf(apicode.DefaultRepositoryIDsNotRecorded,
				"project %s has not confirmed %s: %s; confirm the intended repository with an authorized default repository set", project, run.Repository, refusal)
		}
		return testReportIdentity{}, errorf(apicode.DefaultRepositoryIDsNotRecorded,
			"project %s has not confirmed the GitHub IDs of %s; Dispatch has not read them yet, or its GitHub App cannot read the repository", project, run.Repository)
	}
	owner, name, _ := strings.Cut(run.Repository, "/")
	client := s.deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return testReportIdentity{}, testReportIdentityReadRefusal(err, "the repository "+run.Repository)
	}
	root := githubapp.RepoPath(owner, name)
	repo, err := specresults.ReadRepositoryIDs(ctx, client, token, run.Repository)
	if err != nil {
		return testReportIdentity{}, testReportIdentityReadRefusal(err, "the repository "+run.Repository)
	}
	if repo != pinned {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects,
			"GitHub names repository %d owned by %d, but project %s confirmed repository %d owned by %d",
			repo.ID, repo.OwnerID, project, pinned.ID, pinned.OwnerID)
	}
	var attempt testReportRunAttempt
	attemptPath := fmt.Sprintf("%s/actions/runs/%d/attempts/%d", root, run.ID, run.Attempt)
	if err := readTestReportGitHub(ctx, client, token, run.Repository, attemptPath, &attempt); err != nil {
		return testReportIdentity{}, err
	}
	if attempt.Repository.ID != pinned.ID || attempt.HeadRepo.ID != pinned.ID {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects, "the run and its head must belong to repository %d, the default repository of project %s", pinned.ID, project)
	}
	if attempt.Repository.Owner.ID != pinned.OwnerID || attempt.HeadRepo.Owner.ID != pinned.OwnerID {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects, "the run and its head must name owner %d of the default repository of project %s", pinned.OwnerID, project)
	}
	if attempt.ID != run.ID || attempt.RunAttempt != run.Attempt || attempt.Event != run.EventName {
		return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "GitHub returned a different run, attempt or event than this token names")
	}
	workflow, _, _ := strings.Cut(attempt.Path, "@")
	if workflow != testReportCIWorkflow {
		return testReportIdentity{}, errorf(apicode.CheckNotThisJobs, "GitHub does not name ci.yaml as the workflow of this run")
	}
	if !commitid.Valid(attempt.HeadSHA) || attempt.HeadBranch == "" ||
		(input.RunKind != "pull_request" && (attempt.HeadSHA != run.SHA || attempt.HeadBranch != branch)) {
		return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "GitHub did not confirm the run's head commit and branch")
	}
	if err := s.verifyTestReportJob(ctx, owner, name, run, attempt.HeadSHA); err != nil {
		return testReportIdentity{}, err
	}

	// For pull_request, GitHub names the pull request head on the attempt and job; the token's
	// sha is the synthetic merge. Manual main runs can select a different checkout than their ref.
	var mode string
	if run.EventName == "workflow_dispatch" {
		mode, err = s.testReportManualMode(ctx, run, owner, name, input.Commit)
		if err != nil {
			return testReportIdentity{}, err
		}
	} else if input.Commit != attempt.HeadSHA {
		return testReportIdentity{}, errorf(apicode.CommitNotTheRuns, "the report names commit %s, but this run tested %s", input.Commit, attempt.HeadSHA)
	}
	identity := testReportIdentity{Repository: strings.ToLower(run.Repository), RepositoryID: pinned.ID, RepositoryOwnerID: pinned.OwnerID,
		Commit: input.Commit, RunID: run.ID, RunAttempt: input.RunAttempt, RunKind: input.RunKind,
		DispatchMode: mode, Branch: attempt.HeadBranch}
	if input.RunKind == "group" {
		identity.Members, err = s.testReportStagingMembers(ctx, identity)
		if err != nil {
			return testReportIdentity{}, err
		}
	}
	return identity, nil
}

func readTestReportGitHub(ctx context.Context, client *githubapp.Client, token, repo, path string, value any) error {
	if err := client.ReadRepositoryObject(ctx, token, repo, path, value); err != nil {
		return testReportIdentityReadRefusal(err, path)
	}
	return nil
}

func testReportIdentityReadRefusal(err error, what string) error {
	return githubReadRefusal(err, what, "so the run's identity is not proven",
		apicode.CheckRunNotShown, apicode.CheckRunUnreadable)
}

func (s *server) verifyTestReportJob(ctx context.Context, owner, name string, run oauthwire.Run, head string) error {
	client := s.deps.GitHub
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, s.clock(), client, owner, name, run.ID, int(run.Attempt))
	if err != nil {
		var page *githubapp.ActionsPageStatusError
		if _, limited := githubapp.AsRateLimit(err); !limited && errors.As(err, &page) &&
			(page.Status == http.StatusForbidden || page.Status == http.StatusNotFound) {
			err = errors.Join(githubapp.ErrRepositoryUnreadable, err)
		}
		return testReportIdentityReadRefusal(err, fmt.Sprintf("jobs of %s run %d attempt %d", run.Repository, run.ID, run.Attempt))
	}
	// The job ID and check-run ID are independent. Membership comes from the verified attempt's
	// job listing; only check_run_url connects its job to the token's check run.
	var job *delivery.FetchedJob
	for i := range jobs {
		if jobs[i].CheckRunID != run.CheckRun {
			continue
		}
		if job != nil {
			return errorf(apicode.CheckNotThisJobs, "more than one job of this attempt names check run %d", run.CheckRun)
		}
		job = &jobs[i]
	}
	if job == nil || job.Name == "" {
		return errorf(apicode.CheckNotThisJobs, "no identified job of this attempt names check run %d", run.CheckRun)
	}
	if job.HeadSHA != head {
		return errorf(apicode.CheckRunNotTheRuns, "the job and workflow attempt name different heads")
	}
	check, err := s.specReads.CheckRun(ctx, specresults.NewRepository(client, run.Repository), run.CheckRun)
	if err != nil {
		return testReportIdentityReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository))
	}
	if check.HeadSHA != head {
		return errorf(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			check.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "the workflow attempt", head))
	}
	if check.Name != job.Name {
		return errorf(apicode.CheckNotThisJobs, "the check run and its job have different names")
	}
	return nil
}

func (s *server) testReportManualMode(ctx context.Context, run oauthwire.Run, owner, name, commit string) (string, error) {
	artifactName := "event-fields-" + strconv.FormatInt(run.Attempt, 10)
	client := s.deps.GitHub
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, s.clock(), client, owner, name, run.ID, artifactName)
	if err != nil {
		return "", githubUnanswered(artifactName, apicode.CheckRunUnreadable, err)
	}
	if len(artifacts) != 1 || artifacts[0].Name != artifactName || artifacts[0].RunID != run.ID || artifacts[0].ID <= 0 {
		return "", githubUnanswered(artifactName, apicode.CheckRunUnreadable, fmt.Errorf("GitHub did not name one artifact for run %d", run.ID))
	}
	data, err := delivery.ReadArtifactFile(ctx, s.clock(), client, owner, name, artifacts[0], "event-fields.json", 64<<10)
	if err != nil {
		return "", githubUnanswered(artifactName, apicode.CheckRunUnreadable, err)
	}
	// GitHub's run response names the ref, not the requested commit or the scope of its tests.
	var event struct {
		RunID      int64  `json:"run_id"`
		RunAttempt int64  `json:"run_attempt"`
		Name       string `json:"event"`
		Ref        string `json:"ref"`
		SHA        string `json:"sha"`
		Commit     string `json:"commit"`
		Mode       string `json:"mode"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return "", githubUnanswered(artifactName, apicode.CheckRunUnreadable, err)
	}
	if event.Name != run.EventName || event.Ref != run.Ref || event.SHA != run.SHA {
		return "", errorf(apicode.CheckRunNotTheRuns, "the run's dispatch inputs do not match this token's event, ref and head")
	}
	if event.RunID != run.ID || event.RunAttempt != run.Attempt || event.Commit != commit {
		return "", errorf(apicode.CommitNotTheRuns, "the manual run's event artifact does not confirm this run, attempt and requested commit")
	}
	if event.Mode != "full" && event.Mode != "labels" {
		return "", errorf(apicode.CommitNotTheRuns, "the manual run's event artifact does not name a full or labels dispatch mode")
	}
	return event.Mode, nil
}

func (s *server) testReportStagingMembers(ctx context.Context, identity testReportIdentity) ([]int, error) {
	var members []int
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select array(select (member->>'number')::int from jsonb_array_elements(s.members) as member)
		from merge_bot_staging_pushes p
		join merge_bot_stagings s on s.repo = p.repo and s.id = p.staging
		where lower(p.repo) = lower($1) and p.ref = $2 and p.run = $3 and p.sent_at is not null and s.sha = $4`,
		identity.Repository, identity.Branch, identity.RunID, identity.Commit).Scan(&members)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(members) == 0) {
		return nil, errorf(apicode.CheckRunNotTheRuns, "no merge bot staging binds this branch, commit and workflow run")
	}
	if err != nil {
		return nil, fmt.Errorf("read staging members of %s run %d: %w", identity.Repository, identity.RunID, err)
	}
	return members, nil
}
