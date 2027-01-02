package reviewcmd

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const (
	refIssue    = "issue"
	refSpec     = "spec"
	refPlan     = "plan"
	refArtifact = "artifact"
)

type documentRef struct {
	Kind    string
	ID      string
	Issue   string
	Project string
	Slug    string
	Version *int
}

type documentTarget struct {
	documentRef
	Name    string
	Role    string
	Primary bool
	IsDoc   bool
}

type artifactRow struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	Slug     string  `json:"slug"`
	Name     string  `json:"name"`
	Role     string  `json:"role"`
	Primary  bool    `json:"primary"`
	IssueKey *string `json:"issue_key"`
	Project  string  `json:"project"`
}

type issueRead struct {
	Key               string        `json:"key"`
	Title             string        `json:"title"`
	Status            string        `json:"status"`
	PrimaryArtifactID string        `json:"primary_artifact_id"`
	PlanArtifactID    string        `json:"plan_artifact_id"`
	Artifacts         []artifactRow `json:"artifacts"`
}

var (
	issueKeyShape   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)
	projectKeyShape = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
	uuidShape       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func parseDocumentRef(raw string) (documentRef, error) {
	ref := strings.TrimPrefix(raw, "dispatch://")
	if ref == "" || strings.ContainsAny(ref, "?#") {
		return documentRef{}, refUsage(raw)
	}
	parts := strings.Split(ref, "/")
	last := len(parts) - 1
	out := documentRef{}
	if stem, version, ok := strings.Cut(parts[last], "@v"); ok {
		number, err := strconv.ParseUint(version, 10, 31)
		if err != nil || number == 0 || strconv.FormatUint(number, 10) != version || stem == "" {
			return documentRef{}, refUsage(raw)
		}
		pinned := int(number)
		out.Version = &pinned
		parts[last] = stem
	}
	name, key := parts[last], strings.ToUpper(parts[0])
	switch {
	case len(parts) == 1 && uuidShape.MatchString(strings.ToLower(name)):
		out.Kind, out.ID = refArtifact, strings.ToLower(name)
	case len(parts) == 1 && issueKeyShape.MatchString(key):
		out.Kind, out.Issue = refIssue, key
	case len(parts) == 2 && issueKeyShape.MatchString(key) && name == "spec":
		out.Kind, out.Issue = refSpec, key
	case len(parts) == 2 && issueKeyShape.MatchString(key) && name == "plan":
		out.Kind, out.Issue = refPlan, key
	case len(parts) == 3 && parts[1] == "artifact" && issueKeyShape.MatchString(key):
		out.Kind, out.Issue = refArtifact, key
		out.setName(name)
	case len(parts) == 3 && parts[1] == "artifact" && projectKeyShape.MatchString(key):
		out.Kind, out.Project = refArtifact, key
		out.setName(name)
	default:
		return documentRef{}, refUsage(raw)
	}
	return out, nil
}

func (r *documentRef) setName(name string) {
	if uuidShape.MatchString(strings.ToLower(name)) {
		r.ID = strings.ToLower(name)
		return
	}
	r.Slug = name
}

func refUsage(raw string) error {
	return clikit.Usage(fmt.Sprintf("%q is not a document reference. Use KEY/spec, KEY/plan, KEY/artifact/SLUG, PROJECT/artifact/SLUG or a document id, each with an optional @vN.", raw))
}

func resolveDocumentRef(ctx context.Context, x dispatchcli.Exec, ref documentRef) (documentTarget, error) {
	if ref.Kind == refIssue || ref.Kind == refSpec || ref.Kind == refPlan {
		issue, err := readIssue(ctx, x, ref.Issue)
		if err != nil {
			return documentTarget{}, err
		}
		return issueDocument(ref, issue)
	}
	if ref.ID != "" {
		var row artifactRow
		if _, err := x.Step(ctx, "read-artifact", dispatchcli.StepInput{Path: map[string]string{"id": ref.ID}}, &row); err != nil {
			return documentTarget{}, err
		}
		return targetOf(ref, row), nil
	}
	if ref.Project != "" {
		var row artifactRow
		path := map[string]string{"key": ref.Project, "slug": ref.Slug}
		if _, err := x.Step(ctx, "read-project-artifact", dispatchcli.StepInput{Path: path}, &row); err != nil {
			return documentTarget{}, err
		}
		return targetOf(ref, row), nil
	}
	issue, err := readIssue(ctx, x, ref.Issue)
	if err != nil {
		return documentTarget{}, err
	}
	for _, row := range issue.Artifacts {
		if row.Slug == ref.Slug || row.Name == ref.Slug || row.ID == ref.Slug {
			return targetOf(ref, row), nil
		}
	}
	return documentTarget{}, missingDocument(ref.Slug, issue.Artifacts)
}

func readIssue(ctx context.Context, x dispatchcli.Exec, key string) (issueRead, error) {
	var issue issueRead
	_, err := x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: url.Values{}}, &issue)
	return issue, err
}

func issueDocument(ref documentRef, issue issueRead) (documentTarget, error) {
	wanted := issue.PrimaryArtifactID
	if ref.Kind == refPlan {
		wanted = issue.PlanArtifactID
	}
	for _, row := range issue.Artifacts {
		if row.ID == wanted || (wanted == "" && ref.Kind != refPlan && row.Primary) {
			return targetOf(ref, row), nil
		}
	}
	if ref.Kind == refPlan {
		return documentTarget{}, clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_FOUND", Detail: fmt.Sprintf("%s has no plan document.", issue.Key)})
	}
	return documentTarget{}, clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_FOUND", Detail: fmt.Sprintf("%s has no spec document.", issue.Key)})
}

func targetOf(ref documentRef, row artifactRow) documentTarget {
	ref.ID, ref.Slug = row.ID, row.Slug
	if row.IssueKey != nil {
		ref.Issue = *row.IssueKey
	}
	if row.IssueKey == nil && row.Project != "" {
		ref.Project = row.Project
	}
	return documentTarget{documentRef: ref, Name: row.Name, Role: row.Role, Primary: row.Primary, IsDoc: row.Kind == "doc"}
}

func missingDocument(slug string, rows []artifactRow) error {
	var names []string
	for _, row := range rows {
		if row.Slug != "" && len(names) < 8 {
			names = append(names, row.Slug)
		}
	}
	detail := fmt.Sprintf("No document matches %q.", slug)
	if len(names) != 0 {
		detail += " Available slugs: " + strings.Join(names, ", ") + "."
	}
	return clikit.Failure(clikit.Problem{Code: "ARTIFACT_NOT_FOUND", Detail: detail})
}

func playsSpecOrVerification(row artifactRow) bool {
	if row.Kind != "doc" || row.IssueKey == nil {
		return false
	}
	return row.Primary || row.Role == "verification" || (row.Role == "" && row.Slug == "verification-md")
}
