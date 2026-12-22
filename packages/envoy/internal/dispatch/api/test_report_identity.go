package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const testReportCIWorkflow = ".github/workflows/ci.yaml"

type testReportIdentity struct {
	Repository   string
	RepositoryID int64
	Commit       string
	RunID        int64
	RunAttempt   int
	RunKind      string
	DispatchMode string
	Branch       string
	Members      []int
}

type testReportRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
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

type testReportActionsJob struct {
	ID          int64  `json:"id"`
	RunID       int64  `json:"run_id"`
	RunAttempt  int64  `json:"run_attempt"`
	Name        string `json:"name"`
	HeadSHA     string `json:"head_sha"`
	CheckRunURL string `json:"check_run_url"`
}

func (s *server) verifyTestReportRun(ctx context.Context, project string, run oauthwire.Run, input testReportInput) (testReportIdentity, error) {
	if input.RunID != run.ID || int64(input.RunAttempt) != run.Attempt {
		return testReportIdentity{}, errorf(apicode.CheckRunNotTheRuns, "this token is for run %d attempt %d", run.ID, run.Attempt)
	}
	if run.Workflow != testReportCIWorkflow {
		return testReportIdentity{}, errorf(apicode.CheckNotThisJobs, "only a job of ci.yaml writes test reports")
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
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, project, run.Repository)
	if err != nil {
		return testReportIdentity{}, err
	}
	if !isDefault || !strings.EqualFold(input.Repository, run.Repository) {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects, "the report and token must name the default repository of project %s", project)
	}
	owner, name, _ := strings.Cut(run.Repository, "/")
	client := s.deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return testReportIdentity{}, githubUnanswered("the repository "+run.Repository, apicode.CheckRunUnreadable, err)
	}
	root := githubapp.RepoPath(owner, name)
	var repo testReportRepository
	if err := readTestReportGitHub(ctx, client, token, run.Repository, root, &repo); err != nil {
		return testReportIdentity{}, err
	}
	if repo.ID <= 0 || repo.FullName == "" {
		return testReportIdentity{}, githubUnanswered("the repository "+run.Repository, apicode.CheckRunUnreadable,
			fmt.Errorf("GitHub named no numeric ID or full name"))
	}
	var attempt testReportRunAttempt
	attemptPath := fmt.Sprintf("%s/actions/runs/%d/attempts/%d", root, run.ID, run.Attempt)
	if err := readTestReportGitHub(ctx, client, token, run.Repository, attemptPath, &attempt); err != nil {
		return testReportIdentity{}, err
	}
	if attempt.Repository.ID != repo.ID || attempt.HeadRepo.ID != repo.ID {
		return testReportIdentity{}, errorf(apicode.RepositoryNotTheProjects, "the run and its head must belong to repository %d, the default repository of project %s", repo.ID, project)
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
	if err := s.verifyTestReportJob(ctx, client, token, owner, name, run, attempt); err != nil {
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
	identity := testReportIdentity{Repository: strings.ToLower(repo.FullName), RepositoryID: repo.ID,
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
		return githubUnanswered(path, apicode.CheckRunUnreadable, err)
	}
	return nil
}

func (s *server) verifyTestReportJob(ctx context.Context, client *githubapp.Client, token, owner, name string, run oauthwire.Run, attempt testReportRunAttempt) error {
	var job testReportActionsJob
	path := githubapp.RepoPath(owner, name) + "/actions/jobs/" + strconv.FormatInt(run.CheckRun, 10)
	if err := readTestReportGitHub(ctx, client, token, run.Repository, path, &job); err != nil {
		return err
	}
	// GitHub does not promise that a job uses its check run's ID. Confirm the reference in
	// GitHub's answer before accepting a job addressed this way.
	checkPath := githubapp.RepoPath(owner, name) + "/check-runs/" + strconv.FormatInt(run.CheckRun, 10)
	if job.ID != run.CheckRun || job.Name == "" || !strings.HasSuffix(job.CheckRunURL, checkPath) {
		return errorf(apicode.CheckNotThisJobs, "GitHub did not identify a job for check run %d", run.CheckRun)
	}
	if job.RunID != run.ID || job.RunAttempt != run.Attempt || job.HeadSHA != attempt.HeadSHA {
		return errorf(apicode.CheckRunNotTheRuns, "GitHub did not confirm this job's run, attempt and head")
	}
	check, err := s.specReads.CheckRun(ctx, specresults.NewRepository(client, run.Repository), run.CheckRun)
	if err != nil {
		return githubUnanswered(checkPath, apicode.CheckRunUnreadable, err)
	}
	if check.HeadSHA != attempt.HeadSHA {
		return errorf(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			check.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "the workflow attempt", attempt.HeadSHA))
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
	// GitHub's run response names the ref, not the selected checkout or the scope of its tests.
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
		return "", errorf(apicode.CommitNotTheRuns, "the manual run's event artifact does not confirm this run, attempt and checkout")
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
		where p.repo = $1 and p.ref = $2 and p.run = $3 and p.sent_at is not null and s.sha = $4`,
		identity.Repository, identity.Branch, identity.RunID, identity.Commit).Scan(&members)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(members) == 0) {
		return nil, errorf(apicode.CheckRunNotTheRuns, "no merge bot staging binds this branch, commit and workflow run")
	}
	if err != nil {
		return nil, fmt.Errorf("read staging members of %s run %d: %w", identity.Repository, identity.RunID, err)
	}
	return members, nil
}
