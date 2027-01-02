package docref

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Target adds the resolved document ID and its role to the supplied address. DeletedAt is when a
// removed document was deleted, and nil for a live one.
type Target struct {
	Ref
	Role          string
	Primary       bool
	Name          string
	ArtifactKind  string
	LatestVersion *int
	Deleted       bool
	DeletedAt     *time.Time
	Artifacts     []documents.ArtifactAddress
	DeletedBy     *issues.Actor
}

type address = documents.AttributedAddress[issues.Actor]

// Steps names the declared requests. Zero fields use the ordinary Dispatch step names.
type Steps struct {
	Artifact, Issue, ExternalIssue                                    string
	IssueArtifacts, ProjectArtifact, ProjectArtifacts, AgentArtifacts string
}

// Options controls how a command selects a document from an owner's list.
type Options struct {
	Deleted   bool
	Canonical bool
}

// Resolve resolves the address through the ordinary Dispatch step names. An empty asOf reads the current state.
func Resolve(ctx context.Context, x dispatchcli.Exec, raw, asOf string) (Target, error) {
	ref, err := Parse(raw)
	if err != nil {
		return Target{}, err
	}
	return ResolveRef(ctx, x, ref, asOf, Steps{})
}

// ResolveRef resolves a parsed address through the caller's declared steps.
func ResolveRef(ctx context.Context, x dispatchcli.Exec, ref Ref, asOf string, steps Steps, options ...Options) (Target, error) {
	var opts Options
	if len(options) != 0 {
		opts = options[0]
	}
	var issueArtifacts []address
	if ref.External != "" {
		issue, err := ResolveIssue(ctx, x, ref, asOf, steps.ExternalIssue)
		if err != nil {
			return Target{}, err
		}
		ref.Issue = issue
	}
	if ref.Kind == Issue || ref.Kind == Spec || ref.Kind == Plan || ref.Issue != "" && opts.Deleted {
		var answer struct {
			issues.DocumentLookup
			issues.IssueArtifacts[address]
		}
		query := documents.LookupQuery{AsOf: asOf}.Values()
		_, err := x.Step(ctx, step(steps.Issue, "read-issue"), dispatchcli.StepInput{Path: map[string]string{"key": ref.Issue}, Query: query}, &answer)
		if err != nil {
			return Target{}, err
		}
		issueArtifacts = answer.Artifacts
		switch ref.Kind {
		case Issue, Spec:
			ref.ID = answer.PrimaryArtifactID
			if ref.ID == "" {
				for _, row := range issueArtifacts {
					if row.Primary {
						ref.ID = row.ID
						break
					}
				}
			}
			if ref.ID == "" {
				ref.Slug = "spec"
			}
		case Plan:
			ref.ID = answer.PlanArtifactID
			if ref.ID == "" {
				ref.Slug = "plan-md"
			}
		}
	}
	if ref.ID != "" {
		var answer address
		query := documents.LookupQuery{AsOf: asOf}.Values()
		if _, err := x.Step(ctx, step(steps.Artifact, "read-artifact"), dispatchcli.StepInput{Path: map[string]string{"id": ref.ID}, Query: query}, &answer); err != nil {
			return Target{}, err
		}
		if answer.ID != ref.ID || !owns(ref, answer.ArtifactAddress) {
			return Target{}, missing(ref, nil)
		}
		result := attributed(ref, answer)
		for _, row := range issueArtifacts {
			result.Artifacts = append(result.Artifacts, row.ArtifactAddress)
		}
		return result, nil
	}
	if ref.Project != "" && asOf == "" {
		var answer address
		path := map[string]string{"key": ref.Project, "slug": ref.Slug}
		_, err := x.Step(ctx, step(steps.ProjectArtifact, "read-project-artifact"), dispatchcli.StepInput{Path: path}, &answer)
		if err == nil && answer.ID != "" && owns(ref, answer.ArtifactAddress) && (opts.Canonical || answer.Slug == ref.Slug) {
			return attributed(ref, answer), nil
		}
		if err != nil && !isRefusal(err, "ARTIFACT_NOT_FOUND", "ARTIFACT_REFERENCE_AMBIGUOUS") && !(opts.Deleted && isRefusal(err, "ARTIFACT_DELETED")) {
			return Target{}, err
		}
	}
	if picked, ok, err := selectRow(ref, issueArtifacts); ok || err != nil {
		return picked, err
	}
	rows, err := list(ctx, x, ref, asOf, steps, true, false)
	if err != nil {
		return Target{}, err
	}
	if picked, ok, err := selectRow(ref, rows); ok || err != nil {
		return picked, err
	}
	if ref.Session != "" {
		return Target{}, missing(ref, rows)
	}
	if asOf == "" && (opts.Deleted || ref.Issue != "") {
		deleted, err := list(ctx, x, ref, asOf, steps, true, true)
		if err != nil && opts.Deleted {
			return Target{}, err
		}
		if err == nil {
			picked, ok, err := selectRow(ref, deleted)
			if err != nil {
				return Target{}, err
			}
			if ok {
				if picked.Deleted && !opts.Deleted {
					if _, err := x.Step(ctx, step(steps.Artifact, "read-artifact"), dispatchcli.StepInput{Path: map[string]string{"id": picked.ID}}, nil); err != nil {
						return Target{}, err
					}
				}
				return picked, nil
			}
		}
	}
	rows, err = list(ctx, x, ref, asOf, steps, false, opts.Deleted)
	if err != nil {
		return Target{}, err
	}
	if picked, ok, err := selectRow(ref, rows); ok || err != nil {
		return picked, err
	}
	return Target{}, missing(ref, rows)
}

// ResolveIssue returns the canonical key of an issue address.
func ResolveIssue(ctx context.Context, x dispatchcli.Exec, ref Ref, asOf, name string) (string, error) {
	if ref.External == "" {
		return ref.Issue, nil
	}
	query := documents.LookupQuery{AsOf: asOf, Limit: 2}.Values()
	query.Set("ref", ref.External)
	var answer dispatchwire.Page[issues.IssueAddress]
	if _, err := x.Step(ctx, step(name, "resolve-issue"), dispatchcli.StepInput{Query: query}, &answer); err != nil {
		return "", err
	}
	if len(answer.Items) == 1 && answer.Total == 1 && answer.Items[0].Key != "" {
		return answer.Items[0].Key, nil
	}
	if answer.Total > 1 {
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_REF_AMBIGUOUS", Detail: fmt.Sprintf("More than one issue matches %q. Give its Dispatch key.", ref.External)})
	}
	return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Detail: fmt.Sprintf("No Dispatch issue is linked to %q. Use dispatch issue create --external %s --project KEY --title TITLE.", ref.External, ref.External)})
}

func step(given, ordinary string) string {
	if given != "" {
		return given
	}
	return ordinary
}

func list(ctx context.Context, x dispatchcli.Exec, ref Ref, asOf string, steps Steps, filtered, deleted bool) ([]address, error) {
	q := documents.LookupQuery{AsOf: asOf, Limit: 200, IncludeDeleted: deleted}
	if filtered {
		q.Slug = ref.Slug
	}
	var name string
	var path map[string]string
	switch {
	case ref.Issue != "":
		name = step(steps.IssueArtifacts, "list-issue-artifact")
		path = map[string]string{"key": ref.Issue}
	case ref.Project != "":
		name = step(steps.ProjectArtifacts, "list-project-artifact")
		path = map[string]string{"key": ref.Project}
		q.Issue = "none"
		if filtered && asOf == "" {
			q.Reference, q.Slug = ref.Slug, ""
		}
	default:
		name = step(steps.AgentArtifacts, "list-agent-artifact")
		path = map[string]string{"session_id": ref.Session}
		q.AsOf = ""
	}
	var rows []address
	for {
		var reply dispatchwire.Page[address]
		if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: q.Values()}, &reply); err != nil {
			return nil, err
		}
		rows = append(rows, reply.Items...)
		q.Offset += len(reply.Items)
		if q.Offset >= reply.Total {
			return rows, nil
		}
		if len(reply.Items) == 0 {
			return nil, clikit.Failure(clikit.Problem{Code: "ARTIFACTS_INCOMPLETE", Detail: "Dispatch returned an incomplete document list."})
		}
	}
}

func selectRow(ref Ref, rows []address) (Target, bool, error) {
	var matching []address
	for _, row := range rows {
		if row.ID == "" || !owns(ref, row.ArtifactAddress) {
			continue
		}
		if row.Slug == ref.Slug {
			return attributed(ref, row), true, nil
		}
		if row.Name == ref.Slug {
			matching = append(matching, row)
		}
	}
	switch len(matching) {
	case 0:
		return Target{}, false, nil
	case 1:
		return attributed(ref, matching[0]), true, nil
	default:
		return Target{}, false, clikit.Failure(clikit.Problem{Code: "ARTIFACT_AMBIGUOUS", Detail: fmt.Sprintf("More than one artifact is named %q. Give its slug or artifact ID.", ref.Slug)})
	}
}

func attributed(ref Ref, row address) Target {
	target := found(ref, row.ArtifactAddress)
	target.DeletedBy = row.DeletedBy
	return target
}

func owns(ref Ref, row documents.ArtifactAddress) bool {
	return (ref.Issue == "" || value(row.IssueKey) == ref.Issue) && (ref.Project == "" || row.Project == ref.Project && row.IssueKey == nil && row.SessionID == nil) && (ref.Session == "" || value(row.SessionID) == ref.Session)
}

func found(ref Ref, row documents.ArtifactAddress) Target {
	ref.ID, ref.Issue, ref.Project, ref.Session, ref.Slug = row.ID, value(row.IssueKey), row.Project, value(row.SessionID), row.Slug
	return Target{Ref: ref, Role: row.Role, Primary: row.Primary, Name: row.Name, ArtifactKind: row.Kind, LatestVersion: row.LatestVersion, Deleted: row.DeletedAt != nil, DeletedAt: row.DeletedAt}
}

func isRefusal(err error, codes ...string) bool {
	var response *dispatchclient.Error
	if errors.As(err, &response) {
		return slices.Contains(codes, response.Problem.Code) ||
			response.Sent && response.Problem.Status == http.StatusNotFound && slices.Contains(codes, "ARTIFACT_NOT_FOUND")
	}
	var refusal *clikit.CommandError
	return errors.As(err, &refusal) && slices.Contains(codes, refusal.Problem.Code)
}

func value(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}

func missing(ref Ref, rows []address) error {
	detail := fmt.Sprintf("No artifact matches %q.", ref.Slug)
	if ref.Slug == "" {
		detail = "No artifact matches this address."
	}
	var names []string
	for _, row := range rows {
		if owns(ref, row.ArtifactAddress) && row.Slug != "" && !slices.Contains(names, row.Slug) {
			names = append(names, row.Slug)
		}
		if len(names) == 8 {
			break
		}
	}
	if len(names) != 0 {
		detail += " Available slugs: " + strings.Join(names, ", ") + "."
	}
	return clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_FOUND", Detail: detail})
}
