package delivery

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ServiceCIAttempt is a GitHub job hint. Admission rereads all of its identity.
type ServiceCIAttempt struct {
	Mode    string
	RunID   int64
	Attempt int
	JobID   int64
}

// ServiceCIPolicy identifies the protected recipe and the already authorized
// actors for staging pushes and exact-target dispatches.
type ServiceCIPolicy struct {
	RecipeSHA    string
	StagingActor int64
	StagingBase  func(context.Context, string, string, int64) (string, error)
	ExactActors  []int64
}

// VerifyServiceCIRecipe checks the protected release pin before the controller
// loads any request. A stacked comparison base supplies no recipe authority.
func VerifyServiceCIRecipe(ctx context.Context, client *githubapp.Client, recipeSHA string) error {
	if !serviceCISHA(recipeSHA) {
		return errors.New("CI recipe needs an exact protected main commit")
	}
	const owner, repo = serviceCIOwner, serviceCIRepository
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return err
	}
	var comparison struct {
		Status    string               `json:"status"`
		MergeBase struct{ SHA string } `json:"merge_base_commit"`
	}
	body, status, _, err := client.ReadWithin(ctx, token, githubapp.RepoPath(owner, repo)+"/compare/"+recipeSHA+"...main?per_page=1", 1<<20)
	if err := decodeServiceCIFact(body, status, err, &comparison); err != nil {
		return fmt.Errorf("verify the protected CI release pin: %w", err)
	}
	if (comparison.Status != "ahead" && comparison.Status != "identical") || comparison.MergeBase.SHA != recipeSHA {
		return errors.New("CI recipe pin is outside protected main history")
	}
	return nil
}

// ActiveServiceCIAttempts lists only active workflow attempts with a completed
// request upload. The Actions job list remains the source of job identity.
func ActiveServiceCIAttempts(ctx context.Context, waits pageClock, client *githubapp.Client) ([]ServiceCIAttempt, error) {
	const owner, repo = serviceCIOwner, serviceCIRepository
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	var hints []ServiceCIAttempt
	seen := make(map[ServiceCIAttempt]bool)
	for _, workflow := range []struct{ file, job, mode string }{
		{"ci.yaml", "ci", ""},
		{"main-cache.yaml", "main-cache-service", "main-cache"},
		{"test-target.yaml", "exact-target-service", "exact-target"},
	} {
		for page := 1; page <= 40; page++ {
			path := githubapp.RepoPath(owner, repo) + fmt.Sprintf("/actions/workflows/%s/runs?status=in_progress&per_page=25&page=%d", workflow.file, page)
			var list struct {
				Runs  []serviceCIRun `json:"workflow_runs"`
				Total int            `json:"total_count"`
			}
			body, status, _, err := client.ReadWithin(ctx, token, path, githubapp.PollResponseLimit)
			if err := decodeServiceCIFact(body, status, err, &list); err != nil {
				return hints, fmt.Errorf("discover active CI workflow %s: %w", workflow.file, err)
			}
			if list.Runs == nil || list.Total > 1000 {
				return hints, errors.New("active CI workflow listing is missing or exceeds the GitHub search bound")
			}
			for _, run := range list.Runs {
				mode := workflow.mode
				switch {
				case mode == "" && run.Event == "pull_request":
					mode = "pr"
				case mode == "" && run.Event == "push" && strings.HasPrefix(run.HeadBranch, "automation/merge-bot/"):
					mode = "staging"
				case mode == "":
					continue
				}
				if run.ID <= 0 || run.RunAttempt <= 0 || run.Status != "in_progress" ||
					run.HeadRepository.ID != serviceCIRepositoryID || run.Repository.ID != serviceCIRepositoryID {
					continue
				}
				jobs, err := ListWorkflowRunAttemptJobs(ctx, waits, client, owner, repo, run.ID, run.RunAttempt)
				if err != nil {
					return hints, err
				}
				for _, job := range jobs {
					if job.Name != workflow.job || job.Status != "in_progress" || !slices.ContainsFunc(job.Steps, func(step FetchedStep) bool {
						return step.Name == serviceCIRequestStep && step.Conclusion != nil && *step.Conclusion == "success"
					}) {
						continue
					}
					hint := ServiceCIAttempt{Mode: mode, RunID: run.ID, Attempt: run.RunAttempt, JobID: job.ID}
					if !seen[hint] {
						seen[hint] = true
						hints = append(hints, hint)
					}
				}
			}
			if len(list.Runs) < 25 || page*25 >= list.Total {
				break
			}
		}
	}
	return hints, nil
}

// ReadServiceCIAttempt obtains the worker envelope from an exact Actions attempt.
// Protected pushes read their comparison decision from the vetted workflow. The
// exact-target request must also agree with the separately uploaded trust job.
func ReadServiceCIAttempt(ctx context.Context, waits pageClock, client *githubapp.Client, policy ServiceCIPolicy, hint ServiceCIAttempt) (AdmittedServiceCIRequest, []string, error) {
	if hint.Mode == "pr" {
		request, err := ReadServiceCIPullRequest(ctx, waits, client, policy.RecipeSHA, hint.RunID, hint.Attempt, hint.JobID)
		return request, nil, err
	}
	var none AdmittedServiceCIRequest
	if !serviceCISHA(policy.RecipeSHA) || hint.RunID <= 0 || hint.Attempt <= 0 || hint.JobID <= 0 {
		return none, nil, errors.New("protected CI attempt needs an exact job and recipe")
	}
	const owner, repo = serviceCIOwner, serviceCIRepository
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return none, nil, err
	}
	var run serviceCIRun
	body, status, err := client.WorkflowRunAttemptJSON(ctx, token, owner, repo, hint.RunID, hint.Attempt)
	if err := decodeServiceCIFact(body, status, err, &run); err != nil {
		return none, nil, err
	}
	var workflow string
	switch hint.Mode {
	case "staging":
		workflow = serviceCIWorkflow
		if policy.StagingActor <= 0 || run.Actor.ID != policy.StagingActor {
			return none, nil, errors.New("staging run was not pushed by the authorized merge bot")
		}
	case "main-cache":
		workflow = ".github/workflows/main-cache.yaml"
	case "exact-target":
		workflow = ".github/workflows/test-target.yaml"
		if run.Actor.ID <= 0 || !slices.Contains(policy.ExactActors, run.Actor.ID) {
			return none, nil, errors.New("the exact-target dispatch actor is outside the protected caller set")
		}
	default:
		return none, nil, errors.New("unknown protected CI producer")
	}
	if run.Repository.ID != serviceCIRepositoryID || run.HeadRepository.ID != serviceCIRepositoryID ||
		run.ID != hint.RunID || run.RunAttempt != hint.Attempt || run.Path != workflow || !serviceCISHA(run.HeadSHA) {
		return none, nil, errors.New("GitHub did not identify a same-repository protected workflow attempt")
	}
	repoPath := githubapp.RepoPath(owner, repo)
	pinned, err := serviceCIWorkflowBlobAt(ctx, client, token, repoPath, policy.RecipeSHA, workflow)
	if err != nil {
		return none, nil, err
	}
	actual, err := serviceCIWorkflowBlobAt(ctx, client, token, repoPath, run.HeadSHA, workflow)
	if err != nil {
		return none, nil, err
	}
	if pinned != actual {
		return none, nil, errors.New("protected workflow identity differs from the pinned CI recipe")
	}
	var job serviceCIJob
	body, status, err = client.WorkflowJobJSON(ctx, token, owner, repo, hint.JobID)
	if err := decodeServiceCIFact(body, status, err, &job); err != nil {
		return none, nil, err
	}
	if job.ID != hint.JobID || job.RunID != run.ID || job.Attempt != run.RunAttempt || job.Status != "in_progress" {
		return none, nil, errors.New("GitHub job does not identify the requested protected attempt")
	}
	data, err := readServiceCIRequestArtifact(ctx, waits, client, run, job)
	if err != nil {
		return none, nil, err
	}
	var offered protectedServiceCIArtifact
	if err := json.Unmarshal(data, &offered); err != nil {
		return none, nil, err
	}
	if offered.BaseSHA == nil {
		return none, nil, errors.New("protected producer omitted its comparison base")
	}
	source := ProtectedServiceCISource{Mode: hint.Mode, Ref: "refs/heads/" + run.HeadBranch, SourceSHA: run.HeadSHA,
		TestedSHA: run.HeadSHA, BaseSHA: *offered.BaseSHA, ActorID: run.Actor.ID}
	switch hint.Mode {
	case "staging":
		if policy.StagingBase == nil {
			return none, nil, errors.New("the protected merge-bot staging journal is unavailable")
		}
		base, err := policy.StagingBase(ctx, source.TestedSHA, source.Ref, run.ID)
		if err != nil {
			return none, nil, err
		}
		source.BaseSHA = base
	case "main-cache":
		if offered.SelectAll == nil {
			return none, nil, errors.New("protected main-cache workflow omitted its fallback decision")
		}
		source.PushBefore, source.SelectAll = offered.PushBefore, *offered.SelectAll
	case "exact-target":
		trusted, err := readServiceCIExactTrust(ctx, waits, client, run)
		if err != nil {
			return none, nil, err
		}
		source.TestedSHA, source.BaseSHA = trusted.TestedSHA, trusted.BaseSHA
		source.RequestID, source.Evidence, source.Labels = trusted.RequestID, trusted.Evidence, trusted.Labels
	}
	admitted, err := protectedServiceCIIdentity(source, hint.RunID, hint.Attempt, hint.JobID)
	if err != nil {
		return none, nil, err
	}
	if err := checkActiveProtectedServiceCI(admitted, run, job); err != nil {
		return none, nil, err
	}
	if err := bindProtectedServiceCIArtifact(admitted, data); err != nil {
		return none, nil, err
	}
	admitted.RecipeSHA, admitted.StartedAt = policy.RecipeSHA, job.StartedAt
	if err := recheckProtectedServiceCI(ctx, client, token, admitted); err != nil {
		return none, nil, err
	}
	return admitted, source.Labels, nil
}

type serviceCIExactTrust struct {
	WorkflowSHA string   `json:"workflow_sha"`
	TestedSHA   string   `json:"tested_sha"`
	BaseSHA     string   `json:"base_sha"`
	RequestID   string   `json:"request_id"`
	Evidence    string   `json:"evidence"`
	Labels      []string `json:"labels"`
}

func readServiceCIExactTrust(ctx context.Context, waits pageClock, client *githubapp.Client, run serviceCIRun) (serviceCIExactTrust, error) {
	const owner, repo = serviceCIOwner, serviceCIRepository
	var request serviceCIExactTrust
	jobs, err := ListWorkflowRunAttemptJobs(ctx, waits, client, owner, repo, run.ID, run.RunAttempt)
	if err != nil {
		return request, err
	}
	var trust *FetchedJob
	for i := range jobs {
		job := &jobs[i]
		if job.Name == "trust" && job.HeadSHA == run.HeadSHA && job.RunAttempt == run.RunAttempt &&
			job.Status == "completed" && job.Conclusion != nil && *job.Conclusion == "success" {
			if trust != nil {
				return request, errors.New("exact-target run has two trusted producer jobs")
			}
			trust = job
		}
	}
	if trust == nil {
		return request, errors.New("exact-target run has no successful trust job at its protected workflow revision")
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return request, err
	}
	var trustJob serviceCIJob
	body, status, err := client.WorkflowJobJSON(ctx, token, owner, repo, trust.ID)
	if err := decodeServiceCIFact(body, status, err, &trustJob); err != nil {
		return request, err
	}
	if trustJob.ID != trust.ID || trustJob.RunID != run.ID || trustJob.Attempt != run.RunAttempt ||
		trustJob.Name != "trust" || trustJob.HeadSHA != run.HeadSHA || trustJob.Status != "completed" {
		return request, errors.New("the exact-target trust job does not belong to the protected run")
	}
	name := fmt.Sprintf("test-target-trust-%d-%d", run.ID, run.RunAttempt)
	artifacts, err := ListWorkflowRunArtifacts(ctx, waits, client, owner, repo, run.ID, name)
	if err != nil {
		return request, err
	}
	if len(artifacts) != 1 || artifacts[0].RunID != run.ID || artifacts[0].HeadSHA != run.HeadSHA || artifacts[0].Name != name ||
		!serviceCIUploadCreatedAt(trustJob, "Upload the request and the decision", artifacts[0].CreatedAt) {
		return request, errors.New("exact-target does not have one trust artifact from its original upload step")
	}
	var provenance struct {
		TestedSHA        string `json:"tested_sha"`
		RepositoryCommit bool   `json:"repository_commit"`
		SharedCache      *bool  `json:"shared_cache"`
	}
	err = VisitArtifactArchive(ctx, waits, client, owner, repo, artifacts[0], 64<<10, func(archive *zip.Reader) error {
		for name, target := range map[string]any{"request.json": &request, "cache.json": &provenance} {
			if err := VisitArtifactEntry(archive, name, serviceCIRequestLimit, func(input io.Reader) error {
				body, err := io.ReadAll(input)
				if err != nil {
					return err
				}
				return json.Unmarshal(body, target)
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return request, err
	}
	if request.WorkflowSHA != run.HeadSHA || request.TestedSHA != provenance.TestedSHA ||
		!provenance.RepositoryCommit || provenance.SharedCache == nil || *provenance.SharedCache {
		return request, errors.New("the exact-target provenance does not authorize this commit without shared cache writes")
	}
	return request, nil
}
