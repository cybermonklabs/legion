package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// getDeliverySettings answers GET /api/v1/settings/delivery and GET /api/v2/settings/delivery with
// the one delivery_settings row, or null when none has been written yet.
func (s *server) getDeliverySettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	settings, err := delivery.GetSettings(r.Context(), s.deps.Store.Pool)
	if err != nil {
		if errors.Is(err, delivery.ErrNoSettings) {
			WriteJSON(w, http.StatusOK, nil)
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, settings)
}

// deliverySettingsInput is the body of PUT /api/v1/settings/delivery and of PUT
// /api/v2/settings/delivery.
type deliverySettingsInput struct {
	DeployRepo              string       `json:"deploy_repo" required:"true"`
	DeployWorkflowPath      string       `json:"deploy_workflow_path" required:"true"`
	ProductionJobNames      []string     `json:"production_job_names" required:"true"`
	ProductionApplyStepName *string      `json:"production_apply_step_name"`
	PRChecksWorkflowPath    string       `json:"pr_checks_workflow_path" required:"true"`
	PopulationAuthors       []string     `json:"population_authors" required:"true"`
	ExcludedRepos           []string     `json:"excluded_repos"`
	StagingE2EJobName       *string      `json:"staging_e2e_job_name"`
	StagingApplyJobName     *string      `json:"staging_apply_job_name"`
	PRChecksRollupJobName   *string      `json:"pr_checks_rollup_job_name"`
	Actor                   *model.Actor `json:"actor"`
}

// putDeliverySettings answers PUT /api/v1/settings/delivery and PUT /api/v2/settings/delivery: set
// (or replace) the one delivery_settings row after proving the GitHub App can read the deploy
// repository and both workflows, the same access-check-before-write shape putArchitectureSourceFrom
// uses, and it stores each workflow's path as GitHub answers it. Unlike putArchitectureSourceFrom,
// the save both versions make, this is a bare pool write with no appended event: every sibling
// settings route scopes its event to the project it changes (projectOwner), but delivery_settings
// is a true singleton with no project, issue, or artifact to own it, and events/broker.go's
// eventOwnerKey refuses an event with none of those unless its payload names a specific session
// target or is a priority's write (the ownerless-event paths exist for session-addressed messages
// and the cross-project priority node, not settings) -- there is no project-scoped equivalent for
// a cross-project configuration table, so this intentionally does not force one. Production job
// names are required and stored trimmed; the production apply step and the Pipeline page's three
// job names are optional, and absent, null or blank values store null.
func (s *server) putDeliverySettings(w http.ResponseWriter, r *http.Request) {
	var input deliverySettingsInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	warnDeliverySettingsLoneCR(r, &input)
	repoOwner, repoName, err := parseSourceRepo(input.DeployRepo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workflows := [...]struct {
		field string
		path  *string
	}{
		{"deploy_workflow_path", &input.DeployWorkflowPath},
		{"pr_checks_workflow_path", &input.PRChecksWorkflowPath},
	}
	for _, workflow := range workflows {
		if strings.TrimSpace(*workflow.path) == "" {
			writeError(w, r, apicode.DeliverySettingsInput, workflow.field+" is required")
			return
		}
	}
	if len(input.PopulationAuthors) == 0 {
		writeError(w, r, apicode.DeliverySettingsInput, "population_authors must name at least one author")
		return
	}
	productionJobNames, refusal := trimmedProductionJobNames(input.ProductionJobNames)
	if refusal != "" {
		writeError(w, r, apicode.DeliverySettingsInput, refusal)
		return
	}

	ctx := r.Context()
	client := s.deps.GitHub
	source, err := client.CheckSource(ctx, repoOwner, repoName)
	var token string
	if err == nil {
		token, err = client.Token(ctx, source.InstallationID)
	}
	if err != nil {
		if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) {
			writeError(w, r, apicode.DeliverySettingsAccess, err.Error())
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}

	// Webhooks carry GitHub's full path, not the spelling a caller uses to look up the workflow.
	for _, workflow := range workflows {
		path, err := client.WorkflowPath(ctx, token, repoOwner, repoName, *workflow.path)
		if err != nil {
			status, ok := errors.AsType[*githubapp.StatusError](err)
			limited, rateLimited := githubapp.AsRateLimit(err)
			switch {
			case rateLimited || (ok && status.Status >= http.StatusInternalServerError):
				refusal := errorf(apicode.GitHubUnreadable, "GitHub did not answer the read of %s %q: %s. Nothing was saved", workflow.field, *workflow.path, gitHubReason(err))
				if rateLimited && limited.Wait > 0 {
					refusal.retryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
				}
				s.writeHandlerError(w, r, refusal)
				return
			case ok && status.Status == http.StatusNotFound:
				writeError(w, r, apicode.DeliverySettingsInput, fmt.Sprintf("%s %q was not found in %s/%s", workflow.field, *workflow.path, repoOwner, repoName))
				return
			case ok && status.Status == http.StatusForbidden:
				// GitHub refuses the read to an App without Actions read on the repository.
				writeError(w, r, apicode.DeliverySettingsAccess, fmt.Sprintf("the GitHub App cannot read the workflows of %s/%s: %s", repoOwner, repoName, gitHubReason(err)))
				return
			}
			s.writeHandlerError(w, r, err)
			return
		}
		*workflow.path = path
	}

	settings, err := delivery.PutSettings(ctx, s.deps.Store.Pool, delivery.DeliverySettings{
		DeployRepo:              repoOwner + "/" + repoName,
		DeployWorkflowPath:      input.DeployWorkflowPath,
		ProductionJobNames:      productionJobNames,
		ProductionApplyStepName: optionalJobName(input.ProductionApplyStepName),
		PRChecksWorkflowPath:    input.PRChecksWorkflowPath,
		PopulationAuthors:       input.PopulationAuthors,
		ExcludedRepos:           input.ExcludedRepos,
		StagingE2EJobName:       optionalJobName(input.StagingE2EJobName),
		StagingApplyJobName:     optionalJobName(input.StagingApplyJobName),
		PRChecksRollupJobName:   optionalJobName(input.PRChecksRollupJobName),
	}, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, settings)
}

// optionalJobName is an optional job-name setting as delivery_settings stores it: trimmed, or nil
// when the caller sent none, null, or only whitespace.
func optionalJobName(name *string) *string {
	if name == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*name)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// warnDeliverySettingsLoneCR checks the settings as sent, before their existing trims, and warns
// of a lone carriage return in a workflow path, job or step name, author or repository.
func warnDeliverySettingsLoneCR(r *http.Request, input *deliverySettingsInput) {
	for _, text := range []struct {
		name  string
		value *string
	}{
		{"deploy_workflow_path", &input.DeployWorkflowPath},
		{"production_apply_step_name", input.ProductionApplyStepName},
		{"pr_checks_workflow_path", &input.PRChecksWorkflowPath},
		{"staging_e2e_job_name", input.StagingE2EJobName},
		{"staging_apply_job_name", input.StagingApplyJobName},
		{"pr_checks_rollup_job_name", input.PRChecksRollupJobName},
	} {
		if text.value != nil {
			warnOfALoneCR(r, text.name, *text.value)
		}
	}
	for _, list := range []struct {
		name   string
		values []string
	}{
		{"production_job_names", input.ProductionJobNames},
		{"population_authors", input.PopulationAuthors},
		{"excluded_repos", input.ExcludedRepos},
	} {
		warnOfALoneCR(r, list.name, list.values...)
	}
}

// trimmedProductionJobNames is production_job_names as delivery_settings stores it: each name
// trimmed, in order. It refuses an empty list, a blank name and a name given twice once trimmed,
// since every reader matches a job by its exact name.
func trimmedProductionJobNames(raw []string) ([]string, string) {
	if len(raw) == 0 {
		return nil, "production_job_names must name at least one job"
	}
	names := make([]string, len(raw))
	for i, name := range raw {
		names[i] = strings.TrimSpace(name)
		if names[i] == "" {
			return nil, fmt.Sprintf("production_job_names[%d] is blank", i)
		}
		if slices.Contains(names[:i], names[i]) {
			return nil, fmt.Sprintf("production_job_names names %q twice", names[i])
		}
	}
	return names, ""
}
