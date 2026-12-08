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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
// repository, the same access-check-before-write shape putArchitectureSourceFrom uses. Unlike
// putArchitectureSourceFrom, the save both versions make, this is a bare pool write with no
// appended event: every sibling settings route scopes its event to the project it changes
// (projectOwner), but delivery_settings is a true singleton with no project, issue, or artifact to
// own it, and events/broker.go's eventOwnerKey refuses an event with none of those unless its
// payload names a specific session target or is a priority's write (the ownerless-event paths
// exist for session-addressed messages and the cross-project priority node, not settings) -- there
// is no project-scoped equivalent for a cross-project configuration table, so this intentionally
// does not force one. Production job names are required and stored trimmed; the production apply
// step and the Pipeline page's three job names are optional, and absent, null or blank values
// store null.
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
	if field := deliverySettingsLoneCR(&input); field != "" {
		writeError(w, r, apicode.DeliverySettingsInput, loneCRRefusal(field))
		return
	}
	repoOwner, repoName, err := parseSourceRepo(input.DeployRepo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The deploy repository and each excluded one are stored under their new name where a rename
	// pair renames them away (refs.Renames.Canonical), so no write stores an old name. The access
	// check below reads the deploy repository by that name, the one GitHub answers for.
	repoOwner, repoName = s.renamedOwnerName(repoOwner, repoName)
	excludedRepos := make([]string, len(input.ExcludedRepos))
	for i, excluded := range input.ExcludedRepos {
		excludedRepos[i] = s.deps.Renames.Canonical(excluded)
	}
	for name, value := range map[string]string{
		"deploy_workflow_path":    input.DeployWorkflowPath,
		"pr_checks_workflow_path": input.PRChecksWorkflowPath,
	} {
		if strings.TrimSpace(value) == "" {
			writeError(w, r, apicode.DeliverySettingsInput, name+" is required")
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

	// The access check runs before any write: a failed re-PUT leaves the stored settings
	// untouched, matching putArchitectureSource's own ordering.
	if _, err := s.deps.GitHub.CheckSource(r.Context(), repoOwner, repoName); err != nil {
		if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) {
			writeError(w, r, apicode.DeliverySettingsAccess, err.Error())
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}

	settings, err := delivery.PutSettings(r.Context(), s.deps.Store.Pool, delivery.DeliverySettings{
		DeployRepo:              repoOwner + "/" + repoName,
		DeployWorkflowPath:      input.DeployWorkflowPath,
		ProductionJobNames:      productionJobNames,
		ProductionApplyStepName: optionalJobName(input.ProductionApplyStepName),
		PRChecksWorkflowPath:    input.PRChecksWorkflowPath,
		PopulationAuthors:       input.PopulationAuthors,
		ExcludedRepos:           excludedRepos,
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

// deliverySettingsLoneCR names the first member of input that holds a lone carriage return
// (pmdoc.HoldsALoneCR), the single texts before the lists, or answers "" where none does. Each is a
// workflow path, a job or step name, an author or a repository that a reader matches by its exact
// text, so putDeliverySettings refuses such a member (loneCRRefusal) before any rule trims it.
func deliverySettingsLoneCR(input *deliverySettingsInput) string {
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
		if text.value != nil && pmdoc.HoldsALoneCR(*text.value) {
			return text.name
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
		if slices.ContainsFunc(list.values, pmdoc.HoldsALoneCR) {
			return "each entry of " + list.name
		}
	}
	return ""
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
