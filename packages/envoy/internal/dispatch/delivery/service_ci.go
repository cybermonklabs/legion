package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const (
	serviceCIOwner                 = "cybermonklabs"
	serviceCIRepository            = "legion"
	serviceCIRepositoryID          = 1146927990
	serviceCIWorkflow              = ".github/workflows/ci.yaml"
	serviceCIWorkflowID            = 397779729
	serviceCIMainCacheWorkflowID   = 467777670
	serviceCIExactTargetWorkflowID = 468904044
	serviceCIRequestStep           = "Publish the build service request"
	serviceCIRequestLimit          = 16 << 10
	serviceCICheckName             = "legion-build-service"
	serviceCIRequiredScope         = "required"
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
	RecipeSHA    string `json:"recipe_sha,omitempty"`
}

// AdmittedServiceCIRequest is the fixed worker input built from GitHub's own run and merge records.
type AdmittedServiceCIRequest struct {
	serviceCIRequest
	HeadRepositoryID int64     `json:"head_repository_id"`
	WorkflowID       int64     `json:"workflow_id"`
	JobID            int64     `json:"job_id"`
	StartedAt        time.Time `json:"started_at"`
	BaseSHA          string    `json:"base_sha"`
	PushBefore       string    `json:"push_before,omitempty"`
	SelectAll        bool      `json:"select_all,omitempty"`
	ActorID          int64     `json:"actor_id,omitempty"`
	RequestID        string    `json:"request_id,omitempty"`
	TargetEvidence   string    `json:"evidence,omitempty"`
	LabelsSHA256     string    `json:"labels_sha256,omitempty"`
}

// IsRequiredPackageCI identifies the direct pull-request workflow registered for required ci.
func (r AdmittedServiceCIRequest) IsRequiredPackageCI() bool {
	return r.Mode == "pr" && r.WorkflowID == serviceCIWorkflowID
}

type serviceCIRepositoryRef struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type serviceCIRun struct {
	ID         int64  `json:"id"`
	WorkflowID int64  `json:"workflow_id"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Event      string `json:"event"`
	Path       string `json:"path"`
	HeadSHA    string `json:"head_sha"`
	HeadBranch string `json:"head_branch"`
	Actor      struct {
		ID int64 `json:"id"`
	} `json:"actor"`
	Repository          serviceCIRepositoryRef `json:"repository"`
	HeadRepository      serviceCIRepositoryRef `json:"head_repository"`
	PullRequests        []serviceCIPullRequest `json:"pull_requests"`
	ReferencedWorkflows []json.RawMessage      `json:"referenced_workflows"`
}

type serviceCIStep struct {
	Name        string    `json:"name"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

type serviceCIJob struct {
	ID         int64           `json:"id"`
	RunID      int64           `json:"run_id"`
	Attempt    int             `json:"run_attempt"`
	Name       string          `json:"name"`
	HeadSHA    string          `json:"head_sha"`
	Status     string          `json:"status"`
	Conclusion string          `json:"conclusion"`
	StartedAt  time.Time       `json:"started_at"`
	Steps      []serviceCIStep `json:"steps"`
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

func checkActiveServiceCIRequest(request serviceCIRequest, run serviceCIRun, job serviceCIJob, pr serviceCIPullRequest) error {
	if run.Status != "in_progress" || job.Status != "in_progress" {
		return errors.New("GitHub did not verify an active ci workflow and job")
	}
	return checkServiceCIRequestIdentity(request, run, job, pr)
}

func checkServiceCIRequestIdentity(request serviceCIRequest, run serviceCIRun, job serviceCIJob, pr serviceCIPullRequest) error {
	switch {
	case request.Mode != "pr" || request.Job != "ci" || request.RepositoryID != serviceCIRepositoryID:
		return errors.New("build service request did not name Legion's PR ci job")
	case !serviceCISHA(request.SourceSHA) || !serviceCISHA(request.TestedSHA) || request.SourceSHA == request.TestedSHA:
		return errors.New("build service request did not bind the source and test merge")
	case run.ID <= 0 || run.ID != request.RunID || run.RunAttempt <= 0 || run.RunAttempt != request.RunAttempt ||
		run.Event != "pull_request" || run.Path != serviceCIWorkflow || len(run.ReferencedWorkflows) != 0 ||
		run.Repository.ID != request.RepositoryID || run.HeadRepository.ID != request.RepositoryID ||
		run.Repository.FullName != serviceCIOwner+"/"+serviceCIRepository || run.WorkflowID != serviceCIWorkflowID ||
		(run.HeadSHA != request.SourceSHA && run.HeadSHA != request.TestedSHA):
		return errors.New("GitHub did not verify the same-repository ci workflow at that attempt")
	case job.ID <= 0 || job.RunID != run.ID || job.Attempt != run.RunAttempt || job.Name != request.Job ||
		(job.HeadSHA != request.SourceSHA && job.HeadSHA != request.TestedSHA):
		return errors.New("GitHub did not verify the ci job at that attempt")
	case !slices.ContainsFunc(job.Steps, func(step serviceCIStep) bool {
		return step.Name == serviceCIRequestStep && step.Conclusion == "success"
	}):
		return errors.New("GitHub has not reported the request upload as successful")
	case !serviceCIPRInRun(request, run):
		return errors.New("GitHub did not associate this pull request with the CI workflow attempt")
	case !serviceCICurrentPR(request, pr):
		return errors.New("GitHub did not verify the same-repository PR and its current official test merge")
	}
	return nil
}

func serviceCIPRInRun(request serviceCIRequest, run serviceCIRun) bool {
	return slices.ContainsFunc(run.PullRequests, func(associated serviceCIPullRequest) bool {
		return associated.Number == request.PullRequest && associated.Head.SHA == request.SourceSHA && associated.Base.Ref == request.BaseRef &&
			associated.Head.Repository.ID == request.RepositoryID && associated.Base.Repository.ID == request.RepositoryID
	})
}

func serviceCICurrentPR(request serviceCIRequest, pr serviceCIPullRequest) bool {
	return pr.Number > 0 && pr.Number == request.PullRequest && request.Ref == fmt.Sprintf("refs/pull/%d/merge", pr.Number) &&
		pr.State == "open" && !pr.Draft && pr.Head.Repository.ID == request.RepositoryID && pr.Base.Repository.ID == request.RepositoryID &&
		pr.Head.SHA == request.SourceSHA && request.BaseRef != "" && pr.Base.Ref == request.BaseRef && pr.MergeCommitSHA == request.TestedSHA
}

func admitServiceCI(request serviceCIRequest, run serviceCIRun, job serviceCIJob, pr serviceCIPullRequest, merge serviceCIMerge) (AdmittedServiceCIRequest, error) {
	if err := checkActiveServiceCIRequest(request, run, job, pr); err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	if merge.SHA != request.TestedSHA || len(merge.Parents) != 2 || merge.Parents[1].SHA != request.SourceSHA || !serviceCISHA(merge.Parents[0].SHA) {
		return AdmittedServiceCIRequest{}, errors.New("GitHub did not verify the exact test merge and its parents")
	}
	return AdmittedServiceCIRequest{serviceCIRequest: request, HeadRepositoryID: run.HeadRepository.ID,
		WorkflowID: run.WorkflowID, JobID: job.ID, StartedAt: job.StartedAt, BaseSHA: merge.Parents[0].SHA}, nil
}

func serviceCIRequestUploadedAt(job serviceCIJob, created time.Time) bool {
	return serviceCIUploadCreatedAt(job, serviceCIRequestStep, created)
}

func serviceCIUploadCreatedAt(job serviceCIJob, name string, created time.Time) bool {
	var upload *serviceCIStep
	for i := range job.Steps {
		step := &job.Steps[i]
		if step.Name != name {
			continue
		}
		if upload != nil {
			return false
		}
		upload = step
	}
	return upload != nil && upload.Conclusion == "success" && !job.StartedAt.IsZero() &&
		!upload.StartedAt.Before(job.StartedAt) && !created.Before(upload.StartedAt) && !created.After(upload.CompletedAt)
}

// ReadServiceCIPullRequest admits one active Actions attempt after verifying its request and source.
func ReadServiceCIPullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, recipeSHA string, runID int64, attempt int, jobID int64) (AdmittedServiceCIRequest, error) {
	if !serviceCISHA(recipeSHA) || runID <= 0 || attempt <= 0 || jobID <= 0 {
		return AdmittedServiceCIRequest{}, errors.New("invalid protected recipe or GitHub run, attempt or job ID")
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
		run.WorkflowID != serviceCIWorkflowID || run.Path != serviceCIWorkflow || len(run.ReferencedWorkflows) != 0 ||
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
	body, err = readServiceCIRequestArtifact(ctx, waits, client, run, job)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	var request serviceCIRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return AdmittedServiceCIRequest{}, fmt.Errorf("read build service request: %w", err)
	}
	if request.RunID != runID || request.RunAttempt != attempt ||
		request.PullRequest <= 0 || !serviceCISHA(request.TestedSHA) || request.RecipeSHA != recipeSHA {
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
	recipeWorkflow, err := serviceCIWorkflowBlob(ctx, client, token, path, recipeSHA)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	testedWorkflow, err := serviceCIWorkflowBlob(ctx, client, token, path, admitted.TestedSHA)
	if err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	if recipeWorkflow != testedWorkflow {
		return AdmittedServiceCIRequest{}, errors.New("the tested tree changes the protected CI workflow")
	}
	if err := recheckServiceCIPullRequest(ctx, client, token, admitted); err != nil {
		return AdmittedServiceCIRequest{}, err
	}
	return admitted, nil
}

func readServiceCIRequestArtifact(ctx context.Context, waits pageClock, client *githubapp.Client, run serviceCIRun, job serviceCIJob) ([]byte, error) {
	const owner, repo = serviceCIOwner, serviceCIRepository
	name := fmt.Sprintf("ci-service-request-%d", run.RunAttempt)
	artifacts, err := ListWorkflowRunArtifacts(ctx, waits, client, owner, repo, run.ID, name)
	if err != nil {
		return nil, err
	}
	if len(artifacts) != 1 || artifacts[0].ID <= 0 || artifacts[0].RunID != run.ID || artifacts[0].Name != name ||
		artifacts[0].HeadSHA != run.HeadSHA || !serviceCIRequestUploadedAt(job, artifacts[0].CreatedAt) {
		return nil, errors.New("GitHub did not list one request artifact of the named run and attempt")
	}
	return ReadArtifactFile(ctx, waits, client, owner, repo, artifacts[0], "request.json", serviceCIRequestLimit)
}

// ProtectedServiceCISource carries facts already authenticated by the mode's producer.
// Staging uses the merge bot's journal, main-cache uses the protected push and its
// comparison decision, and exact-target uses the authorized dispatch and provenance.
type ProtectedServiceCISource struct {
	Mode, Ref, SourceSHA, TestedSHA, BaseSHA string
	PushBefore                               string
	SelectAll                                bool
	ActorID                                  int64
	RequestID, Evidence                      string
	Labels                                   []string
}

var serviceCIStagingRef = regexp.MustCompile(`^refs/heads/automation/merge-bot/[^/]+/[1-9][0-9]*$`)

func protectedServiceCIIdentity(source ProtectedServiceCISource, runID int64, attempt int, jobID int64) (AdmittedServiceCIRequest, error) {
	if runID <= 0 || attempt <= 0 || jobID <= 0 || !serviceCISHA(source.SourceSHA) || !serviceCISHA(source.TestedSHA) {
		return AdmittedServiceCIRequest{}, errors.New("protected CI request lacks an exact attempt or revision")
	}
	if source.Mode != "exact-target" && (source.SourceSHA != source.TestedSHA ||
		!serviceCISHA(source.BaseSHA) || source.BaseSHA == source.TestedSHA) {
		return AdmittedServiceCIRequest{}, errors.New("protected push does not have a distinct trusted comparison base")
	}
	admitted := AdmittedServiceCIRequest{
		serviceCIRequest: serviceCIRequest{RepositoryID: serviceCIRepositoryID, RunID: runID, RunAttempt: attempt,
			Ref: source.Ref, BaseRef: "main", SourceSHA: source.SourceSHA, TestedSHA: source.TestedSHA, Mode: source.Mode},
		HeadRepositoryID: serviceCIRepositoryID, JobID: jobID, BaseSHA: source.BaseSHA, ActorID: source.ActorID,
	}
	switch source.Mode {
	case "staging":
		if !serviceCIStagingRef.MatchString(source.Ref) {
			return AdmittedServiceCIRequest{}, errors.New("protected staging did not name a journaled merge-bot ref")
		}
		admitted.Job, admitted.WorkflowID = "ci", serviceCIWorkflowID
	case "main-cache":
		if source.Ref != "refs/heads/main" || !serviceCISHA(source.PushBefore) || source.PushBefore == source.TestedSHA ||
			(source.SelectAll && source.BaseSHA != source.PushBefore) {
			return AdmittedServiceCIRequest{}, errors.New("main-cache did not bind the protected push and selection fallback")
		}
		admitted.Job, admitted.WorkflowID = "main-cache-service", serviceCIMainCacheWorkflowID
		admitted.PushBefore, admitted.SelectAll = source.PushBefore, source.SelectAll
	case "exact-target":
		if source.Ref != "refs/heads/main" || source.ActorID <= 0 ||
			(source.BaseSHA != "" && (!serviceCISHA(source.BaseSHA) || source.BaseSHA == source.TestedSHA)) ||
			(source.Evidence != "target-exit" && source.Evidence != "go-cases") {
			return AdmittedServiceCIRequest{}, errors.New("exact-target did not bind an authorized dispatch on main")
		}
		digest, err := protectedServiceCILabelsDigest(source.Labels)
		if err != nil {
			return AdmittedServiceCIRequest{}, err
		}
		admitted.Job, admitted.WorkflowID = "exact-target-service", serviceCIExactTargetWorkflowID
		admitted.RequestID, admitted.TargetEvidence, admitted.LabelsSHA256 = source.RequestID, source.Evidence, digest
	default:
		return AdmittedServiceCIRequest{}, errors.New("unknown protected build service producer")
	}
	return admitted, nil
}

func protectedServiceCILabelsDigest(labels []string) (string, error) {
	if len(labels) == 0 {
		return "", errors.New("exact-target has no requested labels")
	}
	seen := make(map[string]bool, len(labels))
	for _, label := range labels {
		if len(label) > 240 || !serviceCIPublicLabel.MatchString(label) || seen[label] {
			return "", errors.New("exact-target has an invalid or repeated label")
		}
		seen[label] = true
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(labels, "\n")+"\n"))), nil
}

func serviceCIProducer(mode string) (event, workflow string) {
	switch mode {
	case "pr":
		return "pull_request", serviceCIWorkflow
	case "staging":
		return "push", serviceCIWorkflow
	case "main-cache":
		return "push", ".github/workflows/main-cache.yaml"
	case "exact-target":
		return "workflow_dispatch", ".github/workflows/test-target.yaml"
	}
	return "", ""
}

func checkActiveProtectedServiceCI(admitted AdmittedServiceCIRequest, run serviceCIRun, job serviceCIJob) error {
	event, workflow := serviceCIProducer(admitted.Mode)
	if event == "" || admitted.Mode == "pr" {
		return errors.New("unknown protected build service producer")
	}
	if run.ID != admitted.RunID || run.RunAttempt != admitted.RunAttempt || run.WorkflowID != admitted.WorkflowID ||
		run.Status != "in_progress" || run.Event != event || run.Path != workflow || run.HeadSHA != admitted.SourceSHA ||
		run.HeadBranch != strings.TrimPrefix(admitted.Ref, "refs/heads/") ||
		run.Repository.ID != serviceCIRepositoryID || run.HeadRepository.ID != serviceCIRepositoryID ||
		run.Repository.FullName != serviceCIOwner+"/"+serviceCIRepository ||
		(admitted.ActorID > 0 && run.Actor.ID != admitted.ActorID) {
		return errors.New("GitHub did not verify the exact protected CI workflow attempt")
	}
	if job.ID != admitted.JobID || job.RunID != run.ID || job.Attempt != run.RunAttempt || job.Name != admitted.Job ||
		job.Status != "in_progress" || job.StartedAt.IsZero() || job.HeadSHA != run.HeadSHA ||
		!slices.ContainsFunc(job.Steps, func(step serviceCIStep) bool {
			return step.Name == serviceCIRequestStep && step.Conclusion == "success"
		}) {
		return errors.New("GitHub did not verify the active protected CI job and successful request upload")
	}
	return nil
}

type protectedServiceCIArtifact struct {
	serviceCIRequest
	BaseSHA      *string  `json:"base_sha"`
	PushBefore   string   `json:"push_before"`
	SelectAll    *bool    `json:"select_all"`
	RequestID    *string  `json:"request_id"`
	Evidence     string   `json:"evidence"`
	Labels       []string `json:"labels"`
	LabelsSHA256 string   `json:"labels_sha256"`
}

func bindProtectedServiceCIArtifact(admitted AdmittedServiceCIRequest, data []byte) error {
	var offered protectedServiceCIArtifact
	if err := json.Unmarshal(data, &offered); err != nil {
		return fmt.Errorf("read protected build service request: %w", err)
	}
	if offered.serviceCIRequest != admitted.serviceCIRequest || offered.BaseSHA == nil || *offered.BaseSHA != admitted.BaseSHA {
		return errors.New("protected build service request does not match the trusted attempt and comparison base")
	}
	if admitted.Mode == "main-cache" && (offered.PushBefore != admitted.PushBefore ||
		offered.SelectAll == nil || *offered.SelectAll != admitted.SelectAll) {
		return errors.New("main-cache request differs from the trusted push and selection fallback")
	}
	if admitted.Mode == "exact-target" {
		digest, err := protectedServiceCILabelsDigest(offered.Labels)
		if err != nil || digest != admitted.LabelsSHA256 || offered.LabelsSHA256 != digest ||
			offered.Evidence != admitted.TargetEvidence || offered.RequestID == nil || *offered.RequestID != admitted.RequestID {
			return errors.New("exact-target request differs from the authorized labels and evidence")
		}
	}
	return nil
}

// RecheckProtectedServiceCI verifies the latest workflow attempt and active job before a submit or publish.
func RecheckProtectedServiceCI(ctx context.Context, client *githubapp.Client, admitted AdmittedServiceCIRequest) error {
	token, err := client.RepositoryToken(ctx, serviceCIOwner, serviceCIRepository)
	if err != nil {
		return err
	}
	return recheckProtectedServiceCI(ctx, client, token, admitted)
}

func recheckProtectedServiceCI(ctx context.Context, client *githubapp.Client, token string, admitted AdmittedServiceCIRequest) error {
	const owner, repo = serviceCIOwner, serviceCIRepository
	var run serviceCIRun
	body, status, err := client.WorkflowRunJSON(ctx, token, owner, repo, admitted.RunID)
	if err := decodeServiceCIFact(body, status, err, &run); err != nil {
		return fmt.Errorf("recheck the latest protected CI workflow attempt: %w", err)
	}
	if serviceCIRerun(admitted, run) {
		return ErrServiceCIAttemptRetried
	}
	var job serviceCIJob
	body, status, err = client.WorkflowJobJSON(ctx, token, owner, repo, admitted.JobID)
	if err := decodeServiceCIFact(body, status, err, &job); err != nil {
		return fmt.Errorf("recheck the exact protected CI job: %w", err)
	}
	if err := checkActiveProtectedServiceCI(admitted, run, job); err != nil {
		return errors.Join(ErrServiceCIAttemptStale, err)
	}
	return nil
}

// RecheckServiceCIPullRequest verifies that the admitted attempt is still current before execution or publication.
func RecheckServiceCIPullRequest(ctx context.Context, client *githubapp.Client, admitted AdmittedServiceCIRequest) error {
	token, err := client.RepositoryToken(ctx, serviceCIOwner, serviceCIRepository)
	if err != nil {
		return err
	}
	return recheckServiceCIPullRequest(ctx, client, token, admitted)
}

func recheckServiceCIPullRequest(ctx context.Context, client *githubapp.Client, token string, admitted AdmittedServiceCIRequest) error {
	if admitted.RunID <= 0 || admitted.RunAttempt <= 0 || admitted.JobID <= 0 || admitted.PullRequest <= 0 ||
		admitted.HeadRepositoryID != serviceCIRepositoryID || admitted.WorkflowID != serviceCIWorkflowID ||
		!serviceCISHA(admitted.BaseSHA) || !serviceCISHA(admitted.RecipeSHA) {
		return errors.New("the build service has no admitted pull request attempt to recheck")
	}
	const owner, repo = serviceCIOwner, serviceCIRepository
	var run serviceCIRun
	body, status, err := client.WorkflowRunJSON(ctx, token, owner, repo, admitted.RunID)
	if err := decodeServiceCIFact(body, status, err, &run); err != nil {
		return fmt.Errorf("recheck the current ci workflow attempt: %w", err)
	}
	rerun := serviceCIRerun(admitted, run)
	failedRun := run.Status == "completed" && run.Conclusion == "failure"
	if !rerun && (run.ID != admitted.RunID || run.RunAttempt != admitted.RunAttempt || (run.Status != "in_progress" && !failedRun)) {
		return ErrServiceCIAttemptStale
	}
	var pr serviceCIPullRequest
	path := fmt.Sprintf("%s/pulls/%d", githubapp.RepoPath(owner, repo), admitted.PullRequest)
	body, status, _, err = client.ReadWithin(ctx, token, path, 1<<20)
	if err := decodeServiceCIFact(body, status, err, &pr); err != nil {
		return fmt.Errorf("recheck the pull request and its test merge: %w", err)
	}
	if rerun {
		if serviceCICurrentPR(admitted.serviceCIRequest, pr) {
			return ErrServiceCIAttemptRetried
		}
		return ErrServiceCIAttemptStale
	}
	var job serviceCIJob
	body, status, err = client.WorkflowJobJSON(ctx, token, owner, repo, admitted.JobID)
	if err := decodeServiceCIFact(body, status, err, &job); err != nil {
		return fmt.Errorf("recheck the exact ci job: %w", err)
	}
	if job.ID != admitted.JobID || !job.StartedAt.Equal(admitted.StartedAt) {
		return errors.New("GitHub did not return the admitted ci job and start")
	}
	if job.Status == "completed" && job.Conclusion == "failure" {
		if err := checkServiceCIRequestIdentity(admitted.serviceCIRequest, run, job, pr); err != nil {
			return errors.Join(ErrServiceCIAttemptStale, err)
		}
		return ErrServiceCIReporterFailed
	}
	if err := checkActiveServiceCIRequest(admitted.serviceCIRequest, run, job, pr); err != nil {
		return errors.Join(ErrServiceCIAttemptStale, err)
	}
	return nil
}

// ErrServiceCIAttemptStale identifies a run that GitHub authenticated and no longer considers active.
var ErrServiceCIAttemptStale = errors.New("the enrolled CI attempt is no longer active")

// ErrServiceCIAttemptRetried means GitHub started a newer attempt for the same workflow run.
var ErrServiceCIAttemptRetried = errors.New("the enrolled CI run has a newer attempt")

// ErrServiceCIReporterFailed leaves an existing allocation available for a later reporting attempt.
var ErrServiceCIReporterFailed = errors.New("the exact ci reporting job failed after its request upload")

func serviceCIRerun(admitted AdmittedServiceCIRequest, run serviceCIRun) bool {
	switch run.Status {
	case "queued", "in_progress", "requested", "pending", "waiting":
	default:
		return false
	}
	event, workflow := serviceCIProducer(admitted.Mode)
	if event == "" || run.Event != event || run.Path != workflow ||
		run.Repository.FullName != serviceCIOwner+"/"+serviceCIRepository ||
		run.ID != admitted.RunID || run.WorkflowID != admitted.WorkflowID || run.RunAttempt <= admitted.RunAttempt ||
		run.Repository.ID != admitted.RepositoryID || run.HeadRepository.ID != admitted.HeadRepositoryID ||
		(admitted.ActorID > 0 && run.Actor.ID != admitted.ActorID) {
		return false
	}
	if admitted.Mode == "pr" {
		return len(run.ReferencedWorkflows) == 0 && (run.HeadSHA == admitted.SourceSHA || run.HeadSHA == admitted.TestedSHA) &&
			serviceCIPRInRun(admitted.serviceCIRequest, run)
	}
	return run.HeadSHA == admitted.SourceSHA && run.HeadBranch == strings.TrimPrefix(admitted.Ref, "refs/heads/")
}

func serviceCIWorkflowBlob(ctx context.Context, client *githubapp.Client, token, repoPath, revision string) (string, error) {
	return serviceCIWorkflowBlobAt(ctx, client, token, repoPath, revision, serviceCIWorkflow)
}

func serviceCIWorkflowBlobAt(ctx context.Context, client *githubapp.Client, token, repoPath, revision, workflow string) (string, error) {
	var file struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	body, status, _, err := client.ReadWithin(ctx, token, repoPath+"/contents/"+workflow+"?ref="+url.QueryEscape(revision), 1<<20)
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
	Scope      string `json:"scope,omitempty"`
	// DockerTests counts the configured runnable consumers, including the separate guard when it needs Docker.
	DockerTests *int `json:"docker_tests,omitempty"`
}

// MatchesRequiredLabels checks the original selector file against its checked selection.
func (s ServiceCISelection) MatchesRequiredLabels(data []byte) bool {
	if s.Scope != serviceCIRequiredScope || s.Patterns != s.SmallTests ||
		s.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return false
	}
	if len(data) == 0 {
		return s.Patterns == 0
	}
	body, ended := strings.CutSuffix(string(data), "\n")
	labels := strings.Split(body, "\n")
	if !ended || len(labels) != s.Patterns {
		return false
	}
	for i, label := range labels {
		if !requiredLiteralLabel(label) || (i > 0 && labels[i-1] >= label) {
			return false
		}
	}
	return true
}

var requiredPackagePath = regexp.MustCompile(`^[a-zA-Z0-9_./+-]*$`)

func requiredLiteralLabel(label string) bool {
	local, ok := strings.CutPrefix(label, "//")
	pkg, target, explicit := strings.Cut(local, ":")
	return ok && explicit && requiredPackagePath.MatchString(pkg) && !strings.Contains(label, "...") &&
		(pkg == "" || canonicalRelativeCIPath(pkg)) &&
		target != "all" && target != "all-targets" && canonicalRelativeCIPath(target) &&
		!strings.ContainsAny(target, `:*\`) &&
		!strings.ContainsFunc(target, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func canonicalRelativeCIPath(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") &&
		!path.IsAbs(name) && path.Clean(name) == name
}

func (s *ServiceCISelection) dockerRequirement(guard bool) (required, known bool) {
	if s == nil || s.SmallTests < 0 || s.DockerTests == nil || *s.DockerTests < 0 {
		return false, false
	}
	if extra := *s.DockerTests - s.SmallTests; extra > 0 && !(guard && extra == 1) {
		return false, false
	}
	return *s.DockerTests > 0, true
}

type ServiceCIPhase struct {
	ExitCode                 *int     `json:"exit_code"`
	SelectionSHA256          string   `json:"selection_sha256"`
	Command                  []string `json:"command"`
	FailedTargets            []string `json:"failed_targets,omitempty"`
	StoppedBEPBytes          *int64   `json:"stopped_bep_bytes,omitempty"`
	StoppedBEPSHA256         string   `json:"stopped_bep_sha256,omitempty"`
	StoppedTestFailureSHA256 string   `json:"stopped_test_failure_sha256,omitempty"`
}

// ServiceCIRuntime holds the controller's observed Linux sandbox, namespace and Docker controls.
type ServiceCIRuntime struct {
	BazelSandbox         string                  `json:"bazel_sandbox"`
	SandboxOptionsSHA256 string                  `json:"sandbox_options_sha256"`
	UserNamespaceExit    *int                    `json:"user_namespace_exit"`
	Docker               *ServiceCIDockerRuntime `json:"docker,omitempty"`
}

// ServiceCIDockerRuntime records the observed start, isolation, and shutdown of the test daemon.
type ServiceCIDockerRuntime struct {
	Start     string `json:"start"`
	Isolation string `json:"isolation"`
	Stop      string `json:"stop"`
}

func (r *ServiceCIRuntime) verified(dockerRequired bool) bool {
	return r != nil && r.BazelSandbox == "linux-sandbox" && serviceCISelectionDigest.MatchString(r.SandboxOptionsSHA256) &&
		r.UserNamespaceExit != nil && *r.UserNamespaceExit == 0 &&
		(!dockerRequired || (r.Docker != nil && r.Docker.Start == "passed" && r.Docker.Isolation == "passed" && r.Docker.Stop == "passed"))
}

// ServiceCIResult carries the controller's verification of the private execution evidence.
type ServiceCIResult struct {
	Request                AdmittedServiceCIRequest
	ManagerJobUID          string
	WorkerJobUID           string
	PodUID                 string
	ObservedJobExitCode    *int
	ObservedTestedSHA      string
	ObservedBaseSHA        string
	ObservedRecipeSHA      string
	ObservedSmallTests     *int
	ObservedLabelsSHA256   string
	ExactTargetsVerified   bool
	SelectionComplete      bool
	Selection              ServiceCISelection
	BazelBinary            string
	SelectionFile          string
	Build                  *ServiceCIPhase
	TestBuild              *ServiceCIPhase
	Test                   *ServiceCIPhase
	Inventory              bool
	SlowCases              bool
	Runtime                *ServiceCIRuntime
	EvidenceSHA256         string
	EvidenceGeneration     int64
	WorkerRecordSHA256     string
	PrepareBudgetSeconds   int
	ReportedFailure        *ServiceCIFailure `json:",omitempty"`
	StopReason             string
	TimeoutSeconds         int
	WorkspaceGuard         bool
	WorkspaceGuardRequired bool
	WorkspaceGuardPhase    *ServiceCIPhase
}

// ServiceCIFailure identifies the first failure reported by the original native execution.
type ServiceCIFailure struct {
	FirstFailedPhase         string                     `json:"first_failed_phase,omitempty"`
	ExitCode                 int                        `json:"exit_code"`
	FailedTargets            []string                   `json:"failed_targets,omitempty"`
	StopReason               string                     `json:"stop_reason,omitempty"`
	ModuleVet                *ServiceCIModuleVetFailure `json:"module_vet,omitempty"`
	StoppedTestFailureSHA256 string                     `json:"stopped_test_failure_sha256,omitempty"`
}

// ServiceCIModuleVetFailure records the first Go command that failed before selection.
type ServiceCIModuleVetFailure struct {
	Module string `json:"module"`
	Stage  string `json:"stage"`
	Exit   int    `json:"exit"`
}

func (f *ServiceCIFailure) valid(request AdmittedServiceCIRequest, nativeExit int) bool {
	if nativeExit <= 0 || nativeExit > 255 || f.ExitCode < 0 || f.ExitCode > 255 ||
		(f.ExitCode == 0 && len(f.FailedTargets) == 0) || len(f.FailedTargets) > 50 {
		return false
	}
	if f.StoppedTestFailureSHA256 != "" && (!request.IsRequiredPackageCI() || f.FirstFailedPhase != "test" ||
		(nativeExit != 124 && !serviceCIInterrupted(nativeExit)) || f.ExitCode != nativeExit ||
		!serviceCISelectionDigest.MatchString(f.StoppedTestFailureSHA256)) {
		return false
	}
	if f.FirstFailedPhase == "module_vet" {
		vet := f.ModuleVet
		return request.IsRequiredPackageCI() && vet != nil && len(f.FailedTargets) == 0 &&
			f.StopReason == "" && vet.Exit == f.ExitCode && vet.Exit > 0 &&
			(vet.Stage == "list" || vet.Stage == "vet") && len(vet.Module) <= 240 &&
			requiredPackagePath.MatchString(vet.Module) && (vet.Module == "." || canonicalRelativeCIPath(vet.Module))
	}
	if f.ModuleVet != nil {
		return false
	}
	switch f.FirstFailedPhase {
	case "":
		return f.ExitCode == nativeExit && len(f.FailedTargets) == 0 &&
			(f.StopReason == "" || (f.StopReason == "build-test-deadline" && nativeExit == 124))
	case "test_build", "workspace_guard":
		if request.Mode != "pr" {
			return false
		}
	case "build", "test":
	default:
		return false
	}
	return f.StopReason == "" && !slices.ContainsFunc(f.FailedTargets, func(label string) bool {
		return len(label) > 240 || !serviceCIPublicLabel.MatchString(label)
	})
}

func serviceCIInterrupted(exit int) bool {
	return exit == 130 || exit == 143
}

func (f *ServiceCIFailure) confirmedBy(verified *ServiceCIFailure) bool {
	return verified != nil && verified.FirstFailedPhase == f.FirstFailedPhase && verified.ExitCode == f.ExitCode &&
		verified.StoppedTestFailureSHA256 == f.StoppedTestFailureSHA256 &&
		!slices.ContainsFunc(f.FailedTargets, func(label string) bool { return !slices.Contains(verified.FailedTargets, label) })
}

var serviceCISelectionDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ServiceCICheck binds an observed terminal result to the admitted request and the submitted Job.
func ServiceCICheck(request AdmittedServiceCIRequest, jobUID string, result ServiceCIResult) (githubapp.CheckRunPost, error) {
	return serviceCICheck(request, jobUID, result, true)
}

// ServiceCIArchiveUnavailableCheck records what the original worker reported without certifying its archive.
func ServiceCIArchiveUnavailableCheck(request AdmittedServiceCIRequest, jobUID string, result ServiceCIResult) (githubapp.CheckRunPost, error) {
	return serviceCICheck(request, jobUID, result, false)
}

func serviceCICheck(request AdmittedServiceCIRequest, jobUID string, result ServiceCIResult, archiveAvailable bool) (githubapp.CheckRunPost, error) {
	if request != result.Request || jobUID == "" || jobUID != result.ManagerJobUID ||
		result.WorkerJobUID == "" || result.WorkerJobUID == jobUID || result.PodUID == "" || result.ObservedJobExitCode == nil ||
		result.ObservedTestedSHA != request.TestedSHA || result.ObservedBaseSHA != request.BaseSHA {
		return githubapp.CheckRunPost{}, errors.New("build service evidence does not belong to the admitted job and revision")
	}
	if request.Mode == "pr" && (!serviceCISHA(request.RecipeSHA) || result.ObservedRecipeSHA != request.RecipeSHA) {
		return githubapp.CheckRunPost{}, errors.New("build service evidence does not bind the protected recipe")
	}
	requiredPackages := request.IsRequiredPackageCI()
	workerExit := *result.ObservedJobExitCode
	stoppedDeadline := workerExit == 124 && result.StopReason == "build-test-deadline" && result.TimeoutSeconds == 3600 &&
		result.PrepareBudgetSeconds > 0 && result.PrepareBudgetSeconds < result.TimeoutSeconds
	stoppedSignal := serviceCIInterrupted(workerExit) && result.StopReason == "" && result.TimeoutSeconds == 0
	reported := result.ReportedFailure
	if reported != nil && (!reported.valid(request, workerExit) ||
		(reported.StoppedTestFailureSHA256 != "" && serviceCIInterrupted(workerExit) && !stoppedSignal) ||
		(reported.ModuleVet != nil && (result.SelectionComplete || result.Selection != (ServiceCISelection{}) ||
			result.Build != nil || result.TestBuild != nil || result.Test != nil ||
			result.WorkspaceGuardRequired || result.WorkspaceGuardPhase != nil))) {
		return githubapp.CheckRunPost{}, errors.New("the original worker reported invalid failure evidence")
	}
	type reporterOutput struct {
		RepositoryID             int64               `json:"repository_id"`
		TestedSHA                string              `json:"tested_sha"`
		BaseSHA                  string              `json:"base_sha"`
		RunID                    int64               `json:"run_id"`
		RunAttempt               int                 `json:"run_attempt"`
		JobID                    int64               `json:"job_id"`
		WorkflowID               int64               `json:"workflow_id,omitempty"`
		Job                      string              `json:"job,omitempty"`
		StartedAt                *time.Time          `json:"started_at,omitempty"`
		PullRequest              int                 `json:"pull_request"`
		BaseRef                  string              `json:"base_ref"`
		SourceSHA                string              `json:"source_sha"`
		Mode                     string              `json:"mode"`
		Ref                      string              `json:"ref"`
		RecipeSHA                string              `json:"recipe_sha,omitempty"`
		PushBefore               string              `json:"push_before,omitempty"`
		SelectAll                *bool               `json:"select_all,omitempty"`
		RequestID                *string             `json:"request_id,omitempty"`
		TargetEvidence           string              `json:"evidence,omitempty"`
		LabelsSHA256             string              `json:"labels_sha256,omitempty"`
		ObservedLabelsSHA256     string              `json:"observed_labels_sha256,omitempty"`
		ExactTargetsVerified     bool                `json:"exact_targets_verified,omitempty"`
		WorkerRecordSHA256       string              `json:"worker_record_sha256,omitempty"`
		EvidenceSHA256           string              `json:"evidence_sha256,omitempty"`
		Selection                *ServiceCISelection `json:"selection,omitempty"`
		Build                    *ServiceCIPhase     `json:"build,omitempty"`
		TestBuild                *ServiceCIPhase     `json:"test_build,omitempty"`
		Test                     *ServiceCIPhase     `json:"test,omitempty"`
		Inventory                bool                `json:"inventory"`
		SlowCases                bool                `json:"slow_cases"`
		Runtime                  *ServiceCIRuntime   `json:"runtime,omitempty"`
		WorkspaceGuard           bool                `json:"workspace_guard"`
		WorkspaceGuardRequired   bool                `json:"workspace_guard_required"`
		WorkspaceGuardPhase      *ServiceCIPhase     `json:"workspace_guard_phase,omitempty"`
		FirstFailedPhase         string              `json:"first_failed_phase,omitempty"`
		FailedTargets            []string            `json:"failed_targets,omitempty"`
		TimeoutSeconds           int                 `json:"timeout_seconds,omitempty"`
		PrepareBudgetSeconds     int                 `json:"prepare_budget_seconds,omitempty"`
		StopReason               string              `json:"stop_reason,omitempty"`
		ArchiveUnavailable       bool                `json:"archive_unavailable,omitempty"`
		ReportedFailure          *ServiceCIFailure   `json:"reported_failure,omitempty"`
		NativeExit               *int                `json:"native_exit,omitempty"`
		StoppedTestFailureSHA256 string              `json:"stopped_test_failure_sha256,omitempty"`
	}
	output := reporterOutput{RepositoryID: request.RepositoryID, TestedSHA: request.TestedSHA, BaseSHA: request.BaseSHA,
		RunID: request.RunID, RunAttempt: request.RunAttempt, JobID: request.JobID, PullRequest: request.PullRequest,
		BaseRef: request.BaseRef, SourceSHA: request.SourceSHA, Mode: request.Mode, Ref: request.Ref}
	output.RecipeSHA = request.RecipeSHA
	if requiredPackages {
		output.WorkflowID, output.Job, output.StartedAt = request.WorkflowID, request.Job, &request.StartedAt
	}
	if request.Mode == "main-cache" {
		output.PushBefore, output.SelectAll = request.PushBefore, &request.SelectAll
	}
	if request.Mode == "exact-target" {
		output.RequestID, output.TargetEvidence, output.LabelsSHA256 = &request.RequestID, request.TargetEvidence, request.LabelsSHA256
	}
	binding := output
	output.Inventory, output.SlowCases = result.Inventory, result.SlowCases
	output.WorkspaceGuard, output.WorkspaceGuardRequired = result.WorkspaceGuard, result.WorkspaceGuardRequired
	if result.Selection.Patterns >= 0 && result.Selection.SmallTests >= 0 && serviceCISelectionDigest.MatchString(result.Selection.SHA256) {
		selection := result.Selection
		if request.Mode != "pr" {
			selection.DockerTests = nil
		}
		if !requiredPackages {
			selection.Scope = ""
		}
		output.Selection = &selection
		output.Build = serviceCIPublicPhase("build", result, result.Build)
		output.TestBuild = serviceCIPublicPhase("test_build", result, result.TestBuild)
		output.Test = serviceCIPublicPhase("test", result, result.Test)
		output.WorkspaceGuardPhase = serviceCIPublicPhase("workspace_guard", result, result.WorkspaceGuardPhase)
	}
	dockerRequired, dockerKnown := true, true
	if request.Mode == "pr" {
		dockerRequired, dockerKnown = output.Selection.dockerRequirement(result.WorkspaceGuardRequired)
	}
	if serviceCISelectionDigest.MatchString(result.EvidenceSHA256) && serviceCISelectionDigest.MatchString(result.WorkerRecordSHA256) {
		output.EvidenceSHA256 = result.EvidenceSHA256
		output.WorkerRecordSHA256 = result.WorkerRecordSHA256
		if dockerKnown && result.Runtime.verified(dockerRequired) {
			runtime := *result.Runtime
			if !dockerRequired {
				runtime.Docker = nil
			}
			output.Runtime = &runtime
		}
	}
	observedEmpty := result.ObservedSmallTests != nil && *result.ObservedSmallTests == 0 && result.Selection.SmallTests == 0
	type phaseResult struct {
		name     string
		reported *ServiceCIPhase
		record   *ServiceCIPhase
	}
	phases := []phaseResult{{"build", result.Build, output.Build}, {"test", result.Test, output.Test}}
	if request.Mode == "pr" {
		phases = []phaseResult{{"test_build", result.TestBuild, output.TestBuild}, {"test", result.Test, output.Test}}
		if result.WorkspaceGuardRequired {
			phases = append(phases, phaseResult{"workspace_guard", result.WorkspaceGuardPhase, output.WorkspaceGuardPhase})
		}
		phases = append(phases, phaseResult{"build", result.Build, output.Build})
	}
	if requiredPackages {
		phases = []phaseResult{{"test", result.Test, output.Test}}
		if observedEmpty && result.Test == nil {
			phases = nil
		}
	}
	requiredSelection := output.Selection != nil && output.Selection.Scope == serviceCIRequiredScope &&
		result.SelectionComplete && output.Selection.Patterns == output.Selection.SmallTests
	workspaceGuardConsistent := result.WorkspaceGuardRequired == (result.WorkspaceGuardPhase != nil) &&
		(!result.WorkspaceGuardRequired || request.Mode == "pr")
	phasesPassed := workspaceGuardConsistent
	var verifiedFailure *ServiceCIFailure
	if output.EvidenceSHA256 != "" && result.SelectionComplete && output.Selection != nil && (!requiredPackages || requiredSelection) {
		for _, phase := range phases {
			if phase.record == nil {
				phasesPassed = false
				break
			}
			exit := *phase.record.ExitCode
			if len(phase.record.FailedTargets) != 0 || (exit != 0 && !(phase.name == "test" && exit == 4 && observedEmpty && !requiredPackages)) {
				phasesPassed = false
				if *result.ObservedJobExitCode != 0 && (exit == 1 || exit == 3 || exit == 4 || len(phase.record.FailedTargets) != 0) {
					verifiedFailure = &ServiceCIFailure{FirstFailedPhase: phase.name,
						ExitCode: exit, FailedTargets: phase.record.FailedTargets}
					if reported != nil && reported.StoppedTestFailureSHA256 != "" && phase.name == "test" &&
						(exit == 8 || exit >= 124) && phase.record.StoppedBEPSHA256 != "" && len(phase.record.FailedTargets) != 0 &&
						phase.reported.StoppedTestFailureSHA256 == reported.StoppedTestFailureSHA256 && (stoppedDeadline || stoppedSignal) {
						verifiedFailure.ExitCode = workerExit
						verifiedFailure.StoppedTestFailureSHA256 = reported.StoppedTestFailureSHA256
					}
					output.FirstFailedPhase = verifiedFailure.FirstFailedPhase
					output.FailedTargets = verifiedFailure.FailedTargets
				}
				break
			}
		}
	}
	runtimeVerified := output.Runtime != nil
	selectAllVerified := request.Mode != "main-cache" || !request.SelectAll ||
		(output.Selection != nil && output.Selection.Patterns == 1 &&
			output.Selection.SHA256 == fmt.Sprintf("%x", sha256.Sum256([]byte("//...\n"))))
	unexpectedPhase := (request.Mode != "pr" && result.TestBuild != nil) ||
		(result.WorkspaceGuardPhase != nil && (request.Mode != "pr" || !result.WorkspaceGuardRequired))
	if requiredPackages {
		unexpectedPhase = result.Build != nil || result.TestBuild != nil || result.WorkspaceGuardRequired ||
			result.WorkspaceGuardPhase != nil ||
			(result.Test != nil && (!requiredSelection || result.Selection.Patterns <= 0))
	}
	timedOut := request.Mode != "exact-target" && workerExit == 124 &&
		output.EvidenceSHA256 != "" && result.TimeoutSeconds == 60*60 &&
		result.PrepareBudgetSeconds == 3590 && result.StopReason == "build-test-deadline" &&
		output.FirstFailedPhase == "" && !unexpectedPhase
	if timedOut {
		// A missing later phase is normal at a deadline. An earlier recorded phase must still verify.
		ended := false
		for _, phase := range phases {
			if phase.reported == nil {
				ended = true
				continue
			}
			if ended || phase.record == nil || len(phase.record.FailedTargets) != 0 {
				timedOut = false
				break
			}
			exit := *phase.record.ExitCode
			ended = exit == 8 || exit >= 124
			if exit != 0 && !ended && !(phase.name == "test" && exit == 4 && observedEmpty && !requiredPackages) {
				timedOut = false
				break
			}
		}
	}
	conclusion, summary := "failure", "The service did not certify all required build and test phases."
	accounted := verifiedFailure != nil || timedOut
	if reported != nil && reported.FirstFailedPhase != "" {
		accounted = reported.confirmedBy(verifiedFailure)
	}
	if !archiveAvailable || (workerExit > 0 && !accounted) {
		if !archiveAvailable {
			output = binding
			output.ArchiveUnavailable = true
			summary = "The original worker archive was unavailable."
		}
		output.FirstFailedPhase, output.FailedTargets = "", nil
		if reported == nil {
			switch {
			case verifiedFailure != nil && (archiveAvailable || !requiredPackages):
				reported = verifiedFailure
			case timedOut && (archiveAvailable || !requiredPackages):
				reported = &ServiceCIFailure{ExitCode: workerExit, StopReason: result.StopReason}
			case workerExit > 0 && workerExit <= 255:
				reported = &ServiceCIFailure{ExitCode: workerExit}
			}
		}
		output.ReportedFailure = reported
		if requiredPackages && workerExit > 0 && reported != nil {
			output.NativeExit = &workerExit
			if reported.StoppedTestFailureSHA256 != "" && result.StopReason == "build-test-deadline" {
				output.StopReason = result.StopReason
			}
		}
		if reported != nil && reported.ModuleVet != nil {
			summary = fmt.Sprintf("Go %s failed in %s (exit %d). %s",
				reported.ModuleVet.Stage, reported.ModuleVet.Module, reported.ModuleVet.Exit, summary)
		} else if reported != nil && reported.FirstFailedPhase != "" {
			summary = "The original worker reported a " + reported.FirstFailedPhase + " failure. " + summary
		} else if reported != nil && reported.StopReason == "build-test-deadline" {
			summary = "The original worker reported reaching its build and test deadline. " + summary
		} else if reported != nil {
			summary = fmt.Sprintf("The original worker reported exit %d. %s", reported.ExitCode, summary)
		}
	} else if request.Mode == "exact-target" {
		summary = "The service did not certify the exact requested test evidence."
		if *result.ObservedJobExitCode == 0 && result.TimeoutSeconds == 0 && runtimeVerified &&
			result.ExactTargetsVerified && serviceCISelectionDigest.MatchString(request.LabelsSHA256) &&
			result.ObservedLabelsSHA256 == request.LabelsSHA256 {
			output.ExactTargetsVerified = true
			conclusion, summary = "success", "The exact requested test evidence passed on the build service."
		}
	} else if requiredPackages && workerExit == 0 {
		summary = "The service did not certify the exact required package tests."
		if request.Job == "ci" && !request.StartedAt.IsZero() && result.TimeoutSeconds == 0 &&
			requiredSelection && output.EvidenceSHA256 != "" && runtimeVerified && !unexpectedPhase &&
			result.ObservedSmallTests != nil && *result.ObservedSmallTests == output.Selection.SmallTests &&
			result.ObservedLabelsSHA256 == output.Selection.SHA256 &&
			(!observedEmpty || output.Selection.SHA256 == fmt.Sprintf("%x", sha256.Sum256(nil))) && phasesPassed {
			output.ObservedLabelsSHA256 = result.ObservedLabelsSHA256
			conclusion, summary = "success", "The exact required package tests passed on the build service."
		}
	} else if *result.ObservedJobExitCode == 0 && result.TimeoutSeconds == 0 && result.SelectionComplete && output.EvidenceSHA256 != "" &&
		output.Selection != nil && result.Selection.Scope == "" && result.ObservedSmallTests != nil && *result.ObservedSmallTests == output.Selection.SmallTests &&
		phasesPassed && runtimeVerified && selectAllVerified && output.Inventory && output.SlowCases && output.WorkspaceGuard {
		conclusion, summary = "success", "The affected build and selected small tests passed on the build service."
	} else if timedOut {
		conclusion, summary = "timed_out", "The service recorded the approved build and test deadline."
		output.TimeoutSeconds = result.TimeoutSeconds
		output.PrepareBudgetSeconds, output.StopReason = result.PrepareBudgetSeconds, result.StopReason
	} else if output.FirstFailedPhase != "" {
		summary = "The first failed Bazel phase was " + output.FirstFailedPhase + "."
		if verifiedFailure.StoppedTestFailureSHA256 != "" {
			output.NativeExit = &workerExit
			output.StoppedTestFailureSHA256 = verifiedFailure.StoppedTestFailureSHA256
			if stoppedDeadline {
				output.TimeoutSeconds, output.PrepareBudgetSeconds, output.StopReason = result.TimeoutSeconds, result.PrepareBudgetSeconds, result.StopReason
			}
		}
	} else if workerExit == 0 && !dockerKnown {
		summary = "The service did not verify the configured tests' Docker requirements."
	} else if *result.ObservedJobExitCode == 0 && !runtimeVerified {
		summary = "The service did not verify the required Linux sandbox, namespace or Docker controls."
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

func serviceCIPublicPhase(kind string, result ServiceCIResult, phase *ServiceCIPhase) *ServiceCIPhase {
	if phase == nil || phase.ExitCode == nil || phase.SelectionSHA256 != result.Selection.SHA256 || len(phase.Command) < 2 {
		return nil
	}
	verb := "test"
	if kind == "build" || kind == "test_build" {
		verb = "build"
	}
	if !path.IsAbs(result.BazelBinary) || phase.Command[0] != result.BazelBinary || phase.Command[1] != verb {
		return nil
	}
	required := []string{"--config=ci"}
	if verb == "test" {
		required = append(required, "--flaky_test_attempts=1", "--runs_per_test=1")
	}
	switch kind {
	case "build":
		required = append(required, "--build_tag_filters=-manual")
	case "test_build", "test":
		required = append(required, "--build_tests_only", "--test_tag_filters=-manual", "--test_size_filters=small")
	case "workspace_guard":
		required = append(required, "//bazel/go:check_go_work_sum", "--build_tests_only",
			"--test_tag_filters=-manual", "--test_timeout=60,300,900,4200")
	}
	baseKind, registryMode := "merged-range", "merged-range"
	if result.Request.Mode == "pr" {
		baseKind, registryMode = "pull-request", "head"
	}
	bound := []string{
		"--repo_env=LEGION_BASE_SHA=" + result.Request.BaseSHA,
		"--repo_env=LEGION_BASE_KIND=" + baseKind,
		"--repo_env=REGISTRY_MODE=" + registryMode,
		"--repo_env=REGISTRY_BASE_SHA=" + result.Request.BaseSHA,
		"--repo_env=REGISTRY_HEAD_SHA=" + result.Request.TestedSHA,
		"--build_metadata=COMMIT_SHA=" + result.Request.TestedSHA,
	}
	if kind == "test_build" {
		failFast := slices.Index(phase.Command, "--nokeep_going")
		if failFast < 0 || slices.ContainsFunc(phase.Command[failFast+1:], func(arg string) bool {
			return strings.HasPrefix(arg, "--config=")
		}) {
			return nil
		}
		bound = append(bound, "--nokeep_going")
	}
	var selectors int
	allowPackagePath := kind == "test" && result.Request.IsRequiredPackageCI()
	if allowPackagePath {
		config := slices.Index(phase.Command, "--config=ci")
		buildStop := slices.Index(phase.Command, "--nokeep_going")
		testStop := slices.Index(phase.Command, "--notest_keep_going")
		if buildStop >= 0 || testStop >= 0 {
			if buildStop <= config || testStop <= config {
				return nil
			}
			bound = append(bound, "--nokeep_going", "--notest_keep_going")
		}
	}
	runUnder := ""
	if allowPackagePath && path.Base(result.BazelBinary) == "required-tested-bazel" {
		runUnder = "--run_under=" + path.Join(path.Dir(result.BazelBinary), "required-test-run-under")
	}
	seen := make(map[string]bool)
	for _, arg := range phase.Command[2:] {
		if slices.Contains(required, arg) || slices.Contains(bound, arg) {
			if seen[arg] {
				return nil
			}
			seen[arg] = true
		} else if path.IsAbs(result.SelectionFile) && arg == "--target_pattern_file="+result.SelectionFile {
			selectors++
		} else if allowPackagePath && arg == "--package_path=%workspace%" {
			allowPackagePath = false
		} else if runUnder != "" && arg == runUnder {
			runUnder = ""
		} else if !serviceCIPrivatePhaseOption(kind, arg) {
			return nil
		}
	}
	if len(seen) != len(required)+len(bound) {
		return nil
	}
	command := []string{"bazel", verb}
	if kind == "workspace_guard" {
		if selectors != 0 {
			return nil
		}
	} else {
		if selectors != 1 {
			return nil
		}
		command = append(command, "--target_pattern_file=<affected-targets>")
	}
	exit := *phase.ExitCode
	if exit < -64 || exit > 255 {
		return nil
	}
	if exit < 0 {
		exit = 128 - exit
	}
	stopped := exit == 8 || exit >= 124
	if phase.StoppedBEPBytes != nil && (!stopped || *phase.StoppedBEPBytes < 0) ||
		stopped && len(phase.FailedTargets) != 0 && (phase.StoppedBEPBytes == nil || *phase.StoppedBEPBytes == 0) {
		return nil
	}
	if phase.StoppedBEPSHA256 != "" && (!stopped || kind != "test" || !result.Request.IsRequiredPackageCI() ||
		phase.StoppedBEPBytes == nil || !serviceCISelectionDigest.MatchString(phase.StoppedBEPSHA256)) {
		return nil
	}
	var labels []string
	for _, label := range phase.FailedTargets {
		if len(label) > 240 || !serviceCIPublicLabel.MatchString(label) {
			return nil
		}
		if len(labels) < 50 {
			labels = append(labels, label)
		}
	}
	return &ServiceCIPhase{ExitCode: &exit, SelectionSHA256: result.Selection.SHA256,
		Command: append(command, required...), FailedTargets: labels, StoppedBEPBytes: phase.StoppedBEPBytes,
		StoppedBEPSHA256: phase.StoppedBEPSHA256}
}

func serviceCIPrivatePhaseOption(kind, arg string) bool {
	switch arg {
	case "--config=test-env", "--config=ci-test-env":
		return kind == "build" || kind == "test_build"
	case "--test_timeout=60,300,900,4200":
		return kind == "test"
	case "--nokeep_going", "--keep_going=true", "--keep_going=false":
		return kind == "build"
	case "--nobuild_runfile_links", "--skip_incompatible_explicit_targets", "--jobs=8", "--jobs=16",
		"--remote_cache=", "--remote_executor=", "--remote_downloader=", "--experimental_remote_downloader=",
		"--bes_backend=", "--disk_cache=", "--noremote_upload_local_results":
		return true
	}
	key, value, found := strings.Cut(arg, "=")
	if !found || value == "" {
		return false
	}
	switch key {
	case "--build_event_json_file", "--execution_log_compact_file":
		return true
	case "--build_metadata":
		return value == "REPO_URL=https://github.com/cybermonklabs/legion"
	}
	return false
}
