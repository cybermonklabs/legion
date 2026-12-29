package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const (
	serviceCIOwner        = "cybermonklabs"
	serviceCIRepository   = "legion"
	serviceCIRepositoryID = 1146927990
	serviceCIWorkflow     = ".github/workflows/ci.yaml"
	serviceCIWorkflowID   = 397779729
	serviceCIRequestStep  = "Publish the build service request"
	serviceCIRequestLimit = 16 << 10
	serviceCICheckName    = "legion-build-service"
)

type serviceCIRequest struct {
	RepositoryID int64  `json:"repository_id"`
	PullRequest  int    `json:"pull_request"`
	BaseRef      string `json:"base_ref"`
	Ref          string `json:"ref"`
	SourceSHA    string `json:"source_sha"`
	TestedSHA    string `json:"tested_sha"`
	RunID        int64  `json:"run_id"`
	RunAttempt   int    `json:"run_attempt"`
	Job          string `json:"job"`
	Mode         string `json:"mode"`
}

// AdmittedServiceCIRequest is the fixed worker input built from GitHub's own run and merge records.
type AdmittedServiceCIRequest struct {
	serviceCIRequest
	HeadRepositoryID int64  `json:"head_repository_id"`
	WorkflowID       int64  `json:"workflow_id"`
	JobID            int64  `json:"job_id"`
	BaseSHA          string `json:"base_sha"`
}

type serviceCIRepositoryRef struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type serviceCIRun struct {
	ID             int64                  `json:"id"`
	WorkflowID     int64                  `json:"workflow_id"`
	RunAttempt     int                    `json:"run_attempt"`
	Status         string                 `json:"status"`
	Event          string                 `json:"event"`
	Path           string                 `json:"path"`
	HeadSHA        string                 `json:"head_sha"`
	Repository     serviceCIRepositoryRef `json:"repository"`
	HeadRepository serviceCIRepositoryRef `json:"head_repository"`
	PullRequests   []serviceCIPullRequest `json:"pull_requests"`
}

type serviceCIStep struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

type serviceCIJob struct {
	ID        int64           `json:"id"`
	RunID     int64           `json:"run_id"`
	Attempt   int             `json:"run_attempt"`
	Name      string          `json:"name"`
	HeadSHA   string          `json:"head_sha"`
	Status    string          `json:"status"`
	StartedAt time.Time       `json:"started_at"`
	Steps     []serviceCIStep `json:"steps"`
}

type serviceCIPRRef struct {
	Ref        string                 `json:"ref"`
	SHA        string                 `json:"sha"`
	Repository serviceCIRepositoryRef `json:"repo"`
}

type serviceCIPullRequest struct {
	Number         int            `json:"number"`
	State          string         `json:"state"`
	Draft          bool           `json:"draft"`
	MergeCommitSHA string         `json:"merge_commit_sha"`
	Head           serviceCIPRRef `json:"head"`
	Base           serviceCIPRRef `json:"base"`
}

type serviceCIMerge struct {
	SHA     string                 `json:"sha"`
	Parents []struct{ SHA string } `json:"parents"`
}

func serviceCISHA(value string) bool {
	return len(value) == 40 && commitid.Valid(value) && !commitid.Zero(value)
}

func admitServiceCI(request serviceCIRequest, run serviceCIRun, job serviceCIJob, pr serviceCIPullRequest, merge serviceCIMerge) (AdmittedServiceCIRequest, error) {
	switch {
	case request.Mode != "pr" || request.Job != "ci" || request.RepositoryID != serviceCIRepositoryID:
		return AdmittedServiceCIRequest{}, errors.New("build service request did not name Legion's PR ci job")
	case !serviceCISHA(request.SourceSHA) || !serviceCISHA(request.TestedSHA) || request.SourceSHA == request.TestedSHA:
		return AdmittedServiceCIRequest{}, errors.New("build service request did not bind the source and test merge")
	case run.ID <= 0 || run.ID != request.RunID || run.RunAttempt <= 0 || run.RunAttempt != request.RunAttempt ||
		run.Status != "in_progress" || run.Event != "pull_request" || run.Path != serviceCIWorkflow ||
		run.Repository.ID != request.RepositoryID || run.HeadRepository.ID != request.RepositoryID ||
		run.Repository.FullName != serviceCIOwner+"/"+serviceCIRepository || run.WorkflowID != serviceCIWorkflowID ||
		(run.HeadSHA != request.SourceSHA && run.HeadSHA != request.TestedSHA):
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify a running same-repository ci workflow at that attempt")
	case job.ID <= 0 || job.RunID != run.ID || job.Attempt != run.RunAttempt || job.HeadSHA != run.HeadSHA || job.Name != request.Job || job.Status != "in_progress":
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify the active ci job at that attempt")
	case !slices.ContainsFunc(job.Steps, func(step serviceCIStep) bool {
		return step.Name == serviceCIRequestStep && step.Conclusion == "success"
	}):
		return AdmittedServiceCIRequest{}, errors.New("GitHub has not reported the request upload as successful")
	case !slices.ContainsFunc(run.PullRequests, func(associated serviceCIPullRequest) bool {
		return associated.Number == request.PullRequest && associated.Head.SHA == request.SourceSHA && associated.Base.Ref == request.BaseRef &&
			associated.Head.Repository.ID == request.RepositoryID && associated.Base.Repository.ID == request.RepositoryID
	}):
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not associate this pull request with the CI workflow attempt")
	case pr.Number <= 0 || pr.Number != request.PullRequest || request.Ref != fmt.Sprintf("refs/pull/%d/merge", pr.Number) || pr.State != "open" || pr.Draft ||
		pr.Head.Repository.ID != request.RepositoryID || pr.Base.Repository.ID != request.RepositoryID ||
		pr.Head.SHA != request.SourceSHA || request.BaseRef != "main" || pr.Base.Ref != request.BaseRef || pr.MergeCommitSHA != request.TestedSHA:
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify the same-repository PR and its current official test merge")
	case merge.SHA != request.TestedSHA || len(merge.Parents) != 2 || merge.Parents[1].SHA != request.SourceSHA || !serviceCISHA(merge.Parents[0].SHA):
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify the exact test merge and its parents")
	}
	return AdmittedServiceCIRequest{serviceCIRequest: request, HeadRepositoryID: run.HeadRepository.ID,
		WorkflowID: run.WorkflowID, JobID: job.ID, BaseSHA: merge.Parents[0].SHA}, nil
}

// ReadServiceCIPullRequest admits one active Actions attempt after verifying its request and source.
func ReadServiceCIPullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, runID int64, attempt int, jobID int64) (AdmittedServiceCIRequest, error) {
	if runID <= 0 || attempt <= 0 || jobID <= 0 {
		return AdmittedServiceCIRequest{}, errors.New("invalid GitHub run, attempt or job ID")
	}
	const owner, repo = serviceCIOwner, serviceCIRepository
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	var run serviceCIRun
	body, status, err := client.WorkflowRunAttemptJSON(ctx, token, owner, repo, runID, attempt)
	if err := decodeServiceCIFact(body, status, err, &run); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read the exact ci workflow attempt: %w", err)
	}
	if run.ID != runID || run.RunAttempt != attempt || run.Status != "in_progress" || run.Event != "pull_request" ||
		run.WorkflowID != serviceCIWorkflowID || run.Path != serviceCIWorkflow ||
		run.Repository.ID != serviceCIRepositoryID || run.HeadRepository.ID != serviceCIRepositoryID {
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify an eligible CI attempt")
	}
	var job serviceCIJob
	body, status, err = client.WorkflowJobJSON(ctx, token, owner, repo, jobID)
	if err := decodeServiceCIFact(body, status, err, &job); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read GitHub ci job %d at the requested attempt: %w", jobID, err)
	}
	if job.ID != jobID || job.RunID != runID || job.Attempt != attempt || job.Status != "in_progress" || job.StartedAt.IsZero() {
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not return an eligible active ci job")
	}
	name := fmt.Sprintf("ci-service-request-%d", attempt)
	artifacts, err := ListWorkflowRunArtifacts(ctx, waits, client, owner, repo, runID, name)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	if len(artifacts) != 1 || artifacts[0].ID <= 0 || artifacts[0].RunID != runID || artifacts[0].Name != name ||
		artifacts[0].HeadSHA != run.HeadSHA || artifacts[0].CreatedAt.Before(job.StartedAt) {
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not list one request artifact of the named run and attempt")
	}
	body, err = ReadArtifactFile(ctx, waits, client, owner, repo, artifacts[0], "request.json", serviceCIRequestLimit)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	var request serviceCIRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read build service request: %w", err)
	}
	if request.RunID != runID || request.RunAttempt != attempt ||
		request.PullRequest <= 0 || !serviceCISHA(request.TestedSHA) {
		return AdmittedServiceCIRequest{}, errors.New("build service request does not match the GitHub artifact and attempt")
	}
	path := githubapp.RepoPath(owner, repo)
	var merge serviceCIMerge
	body, status, _, err = client.ReadWithin(ctx, token, path+"/git/commits/"+request.TestedSHA, 1<<20)
	if err := decodeServiceCIFact(body, status, err, &merge); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read the exact GitHub test merge: %w", err)
	}
	var pr serviceCIPullRequest
	body, status, _, err = client.ReadWithin(ctx, token, fmt.Sprintf("%s/pulls/%d", path, request.PullRequest), 1<<20)
	if err := decodeServiceCIFact(body, status, err, &pr); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read the live GitHub PR merge ref: %w", err)
	}
	admitted, err := admitServiceCI(request, run, job, pr, merge)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	baseWorkflow, err := serviceCIWorkflowBlob(ctx, client, token, path, admitted.BaseSHA)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	testedWorkflow, err := serviceCIWorkflowBlob(ctx, client, token, path, admitted.TestedSHA)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	if baseWorkflow != testedWorkflow {
		return AdmittedServiceCIRequest{}, errors.New("the tested tree changes the protected CI workflow")
	}
	return admitted, nil
}

func serviceCIWorkflowBlob(ctx context.Context, client *githubapp.Client, token, repoPath, revision string) (string, error) {
	var file struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	body, status, _, err := client.ReadWithin(ctx, token, repoPath+"/contents/"+serviceCIWorkflow+"?ref="+url.QueryEscape(revision), 1<<20)
	if err := decodeServiceCIFact(body, status, err, &file); err != nil {
		return "", fmt.Errorf("read the CI workflow at %s: %w", revision, err)
	}
	if file.Type != "file" || !serviceCISHA(file.SHA) {
		return "", errors.New("GitHub did not return the workflow's file object")
	}
	return file.SHA, nil
}

func decodeServiceCIFact(body []byte, status int, err error, dst any) error {
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GitHub returned HTTP %d", status)
	}
	return json.Unmarshal(body, dst)
}

type ServiceCISelection struct {
	Patterns   int    `json:"patterns"`
	SmallTests int    `json:"small_tests"`
	SHA256     string `json:"sha256"`
}

type ServiceCIPhase struct {
	ExitCode        *int     `json:"exit_code"`
	SelectionSHA256 string   `json:"selection_sha256"`
	Command         []string `json:"command"`
}

// ServiceCIResult carries the controller's verification of the private execution evidence.
type ServiceCIResult struct {
	Request              AdmittedServiceCIRequest
	ManagerJobUID        string
	WorkerJobUID         string
	PodUID               string
	ObservedJobExitCode  *int
	ObservedTestedSHA    string
	ObservedBaseSHA      string
	ObservedSmallTests   *int
	SelectionComplete    bool
	Selection            ServiceCISelection
	Build                *ServiceCIPhase
	Test                 *ServiceCIPhase
	Inventory            bool
	SlowCases            bool
	EvidenceSHA256       string
	WorkerRecordSHA256   string
	PrepareBudgetSeconds int
	StopReason           string
	TimeoutSeconds       int
	WorkspaceGuard       bool
	FailedTargets        []string
}

var serviceCISelectionDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ServiceCICheck binds an observed terminal result to the admitted request and the submitted Job.
func ServiceCICheck(request AdmittedServiceCIRequest, jobUID string, result ServiceCIResult) (githubapp.CheckRunPost, error) {
	if request != result.Request || jobUID == "" || jobUID != result.ManagerJobUID ||
		result.WorkerJobUID == "" || result.WorkerJobUID == jobUID || result.PodUID == "" || result.ObservedJobExitCode == nil ||
		result.ObservedTestedSHA != request.TestedSHA || result.ObservedBaseSHA != request.BaseSHA {
		return githubapp.CheckRunPost{}, errors.New("build service evidence does not belong to the admitted job and revision")
	}
	type reporterOutput struct {
		RepositoryID       int64              `json:"repository_id"`
		TestedSHA          string             `json:"tested_sha"`
		BaseSHA            string             `json:"base_sha"`
		RunID              int64              `json:"run_id"`
		RunAttempt         int                `json:"run_attempt"`
		JobID              int64              `json:"job_id"`
		PullRequest        int                `json:"pull_request"`
		BaseRef            string             `json:"base_ref"`
		SourceSHA          string             `json:"source_sha"`
		Mode               string             `json:"mode"`
		Ref                string             `json:"ref"`
		WorkerRecordSHA256 string             `json:"worker_record_sha256,omitempty"`
		EvidenceSHA256     string             `json:"evidence_sha256,omitempty"`
		Selection          ServiceCISelection `json:"selection"`
		Build              *ServiceCIPhase    `json:"build,omitempty"`
		Test               *ServiceCIPhase    `json:"test,omitempty"`
		Inventory          bool               `json:"inventory"`
		SlowCases          bool               `json:"slow_cases"`
		WorkspaceGuard     bool               `json:"workspace_guard"`
		FailedTargets      []string           `json:"failed_targets,omitempty"`
		TimeoutSeconds     int                `json:"timeout_seconds,omitempty"`
	}
	output := reporterOutput{RepositoryID: request.RepositoryID, TestedSHA: request.TestedSHA, BaseSHA: request.BaseSHA,
		RunID: request.RunID, RunAttempt: request.RunAttempt, JobID: request.JobID, PullRequest: request.PullRequest,
		BaseRef: request.BaseRef, SourceSHA: request.SourceSHA, Mode: request.Mode, Ref: request.Ref,
		Selection: result.Selection,
		Build:     serviceCIPublicPhase("build", result.Selection.SHA256, result.Build),
		Test:      serviceCIPublicPhase("test", result.Selection.SHA256, result.Test),
		Inventory: result.Inventory, SlowCases: result.SlowCases, WorkspaceGuard: result.WorkspaceGuard}
	for _, label := range result.FailedTargets {
		if len(label) <= 240 && serviceCIPublicLabel.MatchString(label) {
			output.FailedTargets = append(output.FailedTargets, label)
		}
		if len(output.FailedTargets) == 50 {
			break
		}
	}
	if serviceCISelectionDigest.MatchString(result.EvidenceSHA256) && serviceCISelectionDigest.MatchString(result.WorkerRecordSHA256) {
		output.EvidenceSHA256 = result.EvidenceSHA256
		output.WorkerRecordSHA256 = result.WorkerRecordSHA256
	}
	conclusion, summary := "failure", "The service did not certify all required build and test phases."
	if *result.ObservedJobExitCode == 0 && result.TimeoutSeconds == 0 && result.SelectionComplete && output.EvidenceSHA256 != "" &&
		output.Selection.Patterns >= 0 && output.Selection.SmallTests >= 0 &&
		result.ObservedSmallTests != nil && *result.ObservedSmallTests == output.Selection.SmallTests &&
		serviceCISelectionDigest.MatchString(output.Selection.SHA256) &&
		output.Build != nil && *output.Build.ExitCode == 0 && output.Test != nil &&
		(*output.Test.ExitCode == 0 || *output.Test.ExitCode == 4 && output.Selection.SmallTests == 0) &&
		output.Inventory && output.SlowCases && output.WorkspaceGuard && len(result.FailedTargets) == 0 {
		conclusion, summary = "success", "The affected build and selected small tests passed on the build service."
	} else if *result.ObservedJobExitCode == 124 && output.EvidenceSHA256 != "" && result.TimeoutSeconds == 60*60 &&
		result.PrepareBudgetSeconds == 3590 && result.StopReason == "build-test-deadline" && len(result.FailedTargets) == 0 {
		conclusion, summary = "timed_out", "The service recorded the approved build and test deadline."
		output.TimeoutSeconds = result.TimeoutSeconds
	}
	text, err := json.Marshal(output)
	if err != nil {
		return githubapp.CheckRunPost{}, err
	}
	return githubapp.CheckRunPost{Name: serviceCICheckName, HeadSHA: request.SourceSHA, Conclusion: conclusion,
		ExternalID: fmt.Sprintf("legion-ci:%d:%d:%s", request.RunID, request.RunAttempt, request.Mode),
		Title:      "Legion build service", Summary: summary, Text: string(text)}, nil
}

var serviceCIPublicLabel = regexp.MustCompile(`^//[a-zA-Z0-9./_-]*:[a-zA-Z0-9./_+-]+$`)

func serviceCIPublicPhase(kind, selection string, phase *ServiceCIPhase) *ServiceCIPhase {
	if phase == nil || phase.ExitCode == nil || phase.SelectionSHA256 != selection || len(phase.Command) < 2 ||
		phase.Command[0] != "bazel" || phase.Command[1] != kind {
		return nil
	}
	var selectors int
	for _, arg := range phase.Command[2:] {
		if !strings.HasPrefix(arg, "--") || arg == "--" {
			return nil
		}
		if path, ok := strings.CutPrefix(arg, "--target_pattern_file="); ok && path != "" {
			selectors++
		}
	}
	if selectors != 1 {
		return nil
	}
	command := []string{"bazel", kind, "--target_pattern_file=<affected-targets>", "--config=ci"}
	required := []string{"--build_tag_filters=-manual"}
	if kind == "test" {
		required = []string{"--build_tests_only", "--test_tag_filters=-manual", "--test_size_filters=small"}
	}
	for _, flag := range append(required, "--config=ci") {
		if !slices.Contains(phase.Command[2:], flag) {
			return nil
		}
	}
	return &ServiceCIPhase{ExitCode: phase.ExitCode, SelectionSHA256: selection, Command: append(command, required...)}
}
