// Package hostedci holds Dispatch's evidence of GitHub-hosted CI on protected branches: the grants
// that admit a hosted job's GitHub Actions OIDC token, the worker that copies workflow runs and jobs
// from the CI copy stream (the webhook listener's stored copies of GitHub's lane) into PostgreSQL, and the reads and writes of the hosted CI routes (the
// facts of one run or job, and the shared census of a workflow's dispatched runs). It reads no
// GitHub API: the worker reads NATS, the routes read PostgreSQL, and a census receipt carries the
// producer's own verified listing.
package hostedci

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Grant is one entry of DISPATCH_HOSTED_CI_GRANTS: the claims a hosted job's token must carry to be
// admitted under it, and what the job may read (Read) and register a census for (Census).
// Principal is a label Dispatch records; it names the Workload Identity principal set whose
// attribute rule the grant mirrors.
type Grant struct {
	Name              string        `json:"name"`
	Principal         string        `json:"principal"`
	RepositoryOwnerID string        `json:"repository_owner_id"`
	RepositoryID      string        `json:"repository_id"`
	Ref               string        `json:"ref"`
	JobWorkflowRef    string        `json:"job_workflow_ref"`
	Environment       string        `json:"environment"`
	Events            []string      `json:"events"`
	Read              []string      `json:"read"`
	Census            []CensusScope `json:"census"`
}

// CensusScope is one repository and workflow file a grant may register a census for.
type CensusScope struct {
	Repository string `json:"repository"`
	Workflow   string `json:"workflow"`
}

// ReadsRepository says whether the grant may read the facts of repository.
func (g Grant) ReadsRepository(repository string) bool {
	return slices.Contains(g.Read, repository)
}

// CountsScope says whether the grant may register a census of repository and workflow.
func (g Grant) CountsScope(repository, workflow string) bool {
	return slices.Contains(g.Census, CensusScope{Repository: repository, Workflow: workflow})
}

// GrantedEvents are the only events a grant may list and admission admits: a push to the protected
// ref, a schedule and a manual dispatch, each of which runs the workflow as that ref holds it. Every
// other event is refused: a pull request's events run code the pull request chose, and a
// workflow_run or repository_dispatch run is started by another run or caller.
var GrantedEvents = []string{"push", "schedule", "workflow_dispatch"}

var (
	repositoryForm         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9._-]*$`)
	deliveryRepositoryForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	digitsForm             = regexp.MustCompile(`^[0-9]+$`)
)

// ParseGrants reads DISPATCH_HOSTED_CI_GRANTS: a JSON array of grants, each named once. An empty
// value is no grant. It refuses malformed JSON, a member no grant has, an empty name, owner id,
// repository id, ref, job workflow ref or event list, an id that is not digits, a job workflow ref
// whose @ suffix is not the grant's ref, an event outside GrantedEvents, a grant that neither reads
// nor counts, a repository that is not lower-case owner/name, a census workflow outside
// .github/workflows/, and a name used twice.
func ParseGrants(raw string) ([]Grant, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.DisallowUnknownFields()
	var grants []Grant
	if err := decoder.Decode(&grants); err != nil {
		return nil, decodeRefusal(err)
	}
	if decoder.More() {
		return nil, errors.New("not a JSON array of grants: text follows the array")
	}
	if len(grants) == 0 {
		return nil, errors.New("the array holds no grant")
	}
	names := make(map[string]bool, len(grants))
	for i, grant := range grants {
		if err := grant.check(); err != nil {
			return nil, fmt.Errorf("grant %d: %w", i, err)
		}
		if names[grant.Name] {
			return nil, fmt.Errorf("grant %d: its name is the name of an earlier grant", i)
		}
		names[grant.Name] = true
	}
	return grants, nil
}

func decodeRefusal(err error) error {
	var syntax *json.SyntaxError
	var typed *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("not a JSON array of grants: malformed JSON at byte %d", syntax.Offset)
	case errors.As(err, &typed) && typed.Field != "":
		return fmt.Errorf("not a JSON array of grants: member %s has the wrong type", typed.Field)
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return errors.New("not a JSON array of grants: a grant holds a member no grant has")
	}
	return errors.New("not a JSON array of grants")
}

func (g Grant) check() error {
	for _, field := range []struct{ name, value string }{
		{"name", g.Name}, {"repository_owner_id", g.RepositoryOwnerID}, {"repository_id", g.RepositoryID},
		{"ref", g.Ref}, {"job_workflow_ref", g.JobWorkflowRef},
	} {
		if strings.TrimSpace(field.value) == "" {
			return errors.New(field.name + " is empty")
		}
	}
	if !digitsForm.MatchString(g.RepositoryOwnerID) || !digitsForm.MatchString(g.RepositoryID) {
		return errors.New("repository_owner_id and repository_id must be GitHub's numeric ids")
	}
	if !strings.HasPrefix(g.Ref, "refs/") {
		return errors.New("ref is not a full ref such as refs/heads/main")
	}
	if !strings.HasSuffix(g.JobWorkflowRef, "@"+g.Ref) {
		return errors.New("job_workflow_ref does not end in @ and the grant's ref")
	}
	if len(g.Events) == 0 {
		return errors.New("events is empty")
	}
	for _, event := range g.Events {
		if strings.TrimSpace(event) == "" {
			return errors.New("events holds an empty event")
		}
		if !slices.Contains(GrantedEvents, event) {
			return errors.New("events holds an event other than push, schedule and workflow_dispatch")
		}
	}
	if len(g.Read) == 0 && len(g.Census) == 0 {
		return errors.New("the grant neither reads (read) nor counts (census)")
	}
	for _, repository := range g.Read {
		if !repositoryForm.MatchString(repository) {
			return errors.New("read holds a repository that is not a lower-case owner/name")
		}
	}
	for _, scope := range g.Census {
		if !repositoryForm.MatchString(scope.Repository) {
			return errors.New("census holds a repository that is not a lower-case owner/name")
		}
		if !workflowForm(scope.Workflow) {
			return errors.New("census holds a workflow that is not a file under .github/workflows/")
		}
	}
	return nil
}

func workflowForm(workflow string) bool {
	file, ok := strings.CutPrefix(workflow, ".github/workflows/")
	return ok && file != "" && !strings.Contains(file, "/") && !strings.ContainsAny(file, " \t\n")
}

// Enrolled is every repository a grant reads: the repositories whose runs and jobs the worker keeps
// and whose subjects are the durable's filter. A census scope enrols no repository: a census
// carries its producer's own listing.
func Enrolled(grants []Grant) map[string]bool {
	enrolled := make(map[string]bool)
	for _, grant := range grants {
		for _, repository := range grant.Read {
			enrolled[repository] = true
		}
	}
	return enrolled
}

// Settings are the three DISPATCH_HOSTED_CI_* settings as boot read them.
type Settings struct {
	Issuer   string
	Audience string
	Grants   []Grant
}

// Configured says whether hosted CI is configured: an issuer, an audience and a grant.
func (s Settings) Configured() bool {
	return s.Issuer != "" && s.Audience != "" && len(s.Grants) > 0
}

// AudienceRefusal refuses an audience that a Google Workload Identity provider takes, so a token a
// job sends to Dispatch cannot be exchanged at Google's STS.
func AudienceRefusal(audience string) error {
	lowered := strings.ToLower(strings.TrimSpace(audience))
	for _, prefix := range []string{"//iam.googleapis.com/", "https://iam.googleapis.com/", "iam.googleapis.com/", "https://sts.googleapis.com", "//sts.googleapis.com"} {
		if strings.HasPrefix(lowered, prefix) {
			return errors.New("the audience is a Google Workload Identity audience; name one only Dispatch takes, so a token sent to Dispatch cannot be exchanged at Google")
		}
	}
	return nil
}
