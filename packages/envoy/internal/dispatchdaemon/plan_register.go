package dispatchdaemon

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

const registerPath = "/legion/v1/plans/register"

var issueKey = regexp.MustCompile("^" + keyshape.IssueKeyShape + "$")
var versionNumber = regexp.MustCompile("^" + keyshape.IssueNumberShape + "$")

// PlanRegisterOptions carries the versioned plan reference and its optional dispositions.
type PlanRegisterOptions struct {
	Ref                                string
	Cancellations, Transfers, Archives Input
	DryRun                             bool
}

type planRegistration struct {
	Issue         string                         `json:"issue"`
	ArtifactID    string                         `json:"artifactId"`
	Version       int                            `json:"version"`
	Cancellations *[]report.PlanTaskCancellation `json:"cancellations,omitempty"`
	Transfers     *[]report.PlanTaskTransfer     `json:"transfers,omitempty"`
	Archives      *[]report.TaskArchive          `json:"archives,omitempty"`
}

// PlanRegister selects a plan version. Ref is KEY/PLAN@vN or dispatch://KEY/artifact/PLAN@vN,
// with PLAN a slug, filename, or artifact UUID. It returns the daemon's JSON, or an HTTP request preview on a dry run.
func (c Client) PlanRegister(ctx context.Context, o PlanRegisterOptions) (json.RawMessage, error) {
	body, err := parsePlanRef(o.Ref)
	if err != nil {
		return nil, err
	}
	body.Cancellations, err = planList(o.Cancellations, c.Files, "--cancellations-json", func(row report.PlanTaskCancellation) bool {
		return row.Task != "" && row.Reason != ""
	})
	if err != nil {
		return nil, err
	}
	body.Transfers, err = planList(o.Transfers, c.Files, "--transfers-json", func(row report.PlanTaskTransfer) bool {
		return row.Task != "" && row.Binding != ""
	})
	if err != nil {
		return nil, err
	}
	body.Archives, err = planList(o.Archives, c.Files, "--archives-json", func(row report.TaskArchive) bool {
		return row.Task != "" && row.Repository != "" && row.Tag != "" && row.Commit != ""
	})
	if err != nil {
		return nil, err
	}
	if o.DryRun {
		return preview(registerPath, body)
	}
	target, err := c.daemonTarget()
	if err != nil {
		return nil, err
	}
	readRef := body.Issue
	if !isArtifactID(body.ArtifactID) {
		body.ArtifactID, err = c.resolvePlan(ctx, body.Issue, body.ArtifactID)
		if err != nil {
			return nil, err
		}
		readRef = o.Ref
	}
	return c.post(ctx, target, registerPath, readRef, body)
}

func parsePlanRef(ref string) (planRegistration, error) {
	ref = strings.TrimPrefix(ref, "dispatch://")
	issue, document, _ := strings.Cut(ref, "/")
	document = strings.TrimPrefix(document, "artifact/")
	name, version, _ := strings.Cut(document, "@v")
	number, err := strconv.Atoi(version)
	if !issueKey.MatchString(issue) || strings.TrimSpace(name) == "" || !versionNumber.MatchString(version) || err != nil {
		return planRegistration{}, usage("INVALID_PLAN_REFERENCE", "give a versioned plan reference such as KEY/plan@v3 or KEY/ARTIFACT-ID@v3")
	}
	return planRegistration{Issue: issue, ArtifactID: name, Version: number}, nil
}

func isArtifactID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && strings.EqualFold(id, parsed.String())
}

func planList[T any](input Input, files FileReader, flag string, valid func(T) bool) (*[]T, error) {
	if input.Inline == nil && input.File == nil {
		return nil, nil
	}
	data, err := readInput(input, files, flag)
	if err != nil {
		return nil, err
	}
	if err := validateText(data, flag); err != nil {
		return nil, err
	}
	var rows []T
	if err := jsonv2.Unmarshal(data, &rows, jsonv2.RejectUnknownMembers(true), jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, usage("INVALID_JSON_LIST", "%s must be a JSON array: %v", flag, err)
	}
	if rows == nil {
		return nil, usage("INVALID_JSON_LIST", "%s must be a JSON array", flag)
	}
	for i, row := range rows {
		if !valid(row) {
			return nil, usage("INVALID_JSON_LIST", "%s entry %d must give every required field", flag, i+1)
		}
	}
	return &rows, nil
}

type planArtifact struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Slug    string `json:"slug"`
	Primary bool   `json:"primary"`
	Deleted string `json:"deleted_at"`
}

func (c Client) resolvePlan(ctx context.Context, issue, name string) (string, error) {
	const issueRoute = "/api/v2/issues/{key}"
	var view struct {
		Primary   string         `json:"primary_artifact_id"`
		Artifacts []planArtifact `json:"artifacts"`
	}
	if err := c.lookup(ctx, issueRoute, "/api/v2/issues/"+issue, &view); err != nil {
		return "", err
	}
	id, err := findPlanArtifact(view.Artifacts, view.Primary, name)
	if err != nil || id != "" {
		return id, err
	}
	if name != "spec" {
		const listRoute = "/api/v1/issues/{key}/artifacts"
		var listed []planArtifact
		if err := c.lookup(ctx, listRoute, "/api/v1/issues/"+issue+"/artifacts?include_deleted=true", &listed); err != nil {
			return "", err
		}
		id, err = findPlanArtifact(listed, "", name)
		if err != nil || id != "" {
			return id, err
		}
	}
	return "", failure("PLAN_NOT_FOUND", "cannot find a plan named %q on %s", name, issue)
}

func findPlanArtifact(artifacts []planArtifact, primary, name string) (string, error) {
	if name == "spec" {
		for _, artifact := range artifacts {
			if artifact.Primary || artifact.ID == primary {
				return matchArtifact(artifact)
			}
		}
		return "", nil
	}
	for _, artifact := range artifacts {
		if artifact.Slug == name {
			return matchArtifact(artifact)
		}
	}
	filename := name
	if name == "plan" {
		filename = "plan.md"
	}
	var found *planArtifact
	for _, artifact := range artifacts {
		if artifact.Name != filename && !(name == "plan" && artifact.Slug == "plan-md") {
			continue
		}
		if found != nil {
			return "", failure("PLAN_REFERENCE_AMBIGUOUS", "%q names more than one artifact. Use the slug or artifact ID.", name)
		}
		found = &artifact
	}
	if found == nil {
		return "", nil
	}
	return matchArtifact(*found)
}

func matchArtifact(artifact planArtifact) (string, error) {
	if artifact.Deleted != "" {
		return "", failure("PLAN_NOT_FOUND", "the plan artifact %q is deleted", artifact.Slug)
	}
	if !isArtifactID(artifact.ID) {
		return "", failure("DISPATCH_INVALID_ANSWER", "Dispatch did not return an artifact ID for %q", artifact.Slug)
	}
	return artifact.ID, nil
}

func (c Client) lookup(ctx context.Context, template, path string, into any) error {
	if c.CheckOperation == nil || c.Dispatch == nil {
		return failure("PLAN_LOOKUP_UNAVAILABLE", "a named plan needs a Dispatch operation check and HTTP client")
	}
	if err := c.CheckOperation(http.MethodGet, template); err != nil {
		var problem *Error
		if errors.As(err, &problem) {
			return err
		}
		return failure("SERVER_LACKS_OPERATION", "%v", err)
	}
	address, err := url.Parse(strings.TrimRight(c.DispatchURL, "/") + path)
	if err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") {
		return failure("PLAN_LOOKUP_UNAVAILABLE", "a named plan needs an HTTP or HTTPS Dispatch address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return failure("PLAN_LOOKUP_UNAVAILABLE", "cannot create the Dispatch lookup request: %v", err)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	resp, err := c.Dispatch.Do(req)
	if err != nil {
		return failure("PLAN_LOOKUP_FAILED", "could not read the plan from Dispatch: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return failure("PLAN_LOOKUP_FAILED", "could not read the plan from Dispatch: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		var problem refusal
		_ = json.Unmarshal(data, &problem)
		return responseFailure("Dispatch", "PLAN_LOOKUP_FAILED", resp.StatusCode, problem)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return failure("DISPATCH_INVALID_ANSWER", "cannot read the Dispatch plan lookup: %v", err)
	}
	return nil
}
