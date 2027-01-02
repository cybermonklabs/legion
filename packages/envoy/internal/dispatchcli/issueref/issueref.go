// Package issueref gives the issue a dispatch command acts on: the default of --issue from
// LEGION_ISSUE, and the Dispatch key of an issue that an external owner/repo#n reference names.
package issueref

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

var (
	nativeKey   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	externalRef = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)#([1-9][0-9]*)$`)
	bareNumber  = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// Default returns the issue that LEGION_ISSUE names, the default of --issue: a native key as it
// stands, an owner/repo#n reference with owner and repository in lower case and without .git, or a
// bare positive number as that issue of the GitHub repository of the working directory. It
// refuses with a usage problem, and sends nothing, when LEGION_ISSUE is empty, has another form, or
// is a bare number outside a GitHub repository.
func Default(ctx context.Context, x dispatchcli.Exec) (string, error) {
	given := x.Getenv("LEGION_ISSUE")
	switch {
	case given == "":
		return "", clikit.Usage("issue is required; supply issue or set LEGION_ISSUE")
	case nativeKey.MatchString(given):
		return given, nil
	case externalRef.MatchString(given):
		parts := externalRef.FindStringSubmatch(given)
		repo := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(parts[2])), ".git")
		return strings.ToLower(strings.TrimSpace(parts[1])) + "/" + repo + "#" + parts[3], nil
	case !bareNumber.MatchString(given):
		return "", clikit.Usage("LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number")
	}
	repo, found := x.CwdRepo(ctx)
	if !found {
		return "", clikit.Usage("issue is required; LEGION_ISSUE needs a GitHub repository in cwd")
	}
	return repo + "#" + given, nil
}

// Key returns the Dispatch key of the issue that ref names. A ref with no "#" is a key and comes
// back as it stands, with no request. An owner/repo#n reference is looked up through step, the
// tool's name for GET /api/v2/issues?ref=REF, and must be linked to exactly one issue: none fails
// ISSUE_NOT_FOUND (404), more than one fails AMBIGUOUS_ISSUE_REF (400) naming the keys in order.
func Key(ctx context.Context, x dispatchcli.Exec, step, ref string) (string, error) {
	return lookup(ctx, x, step, ref, "no Dispatch issue is linked to "+ref)
}

// ExistingKey is Key for a command that posts on the issue: its ISSUE_NOT_FOUND also says how to
// create the issue for ref.
func ExistingKey(ctx context.Context, x dispatchcli.Exec, step, ref string) (string, error) {
	return lookup(ctx, x, step, ref, fmt.Sprintf("no Dispatch issue is linked to %s; create it first with dispatch issue create --external %s --project <key> --title <title>", ref, ref))
}

func lookup(ctx context.Context, x dispatchcli.Exec, step, ref, missing string) (string, error) {
	if !strings.Contains(ref, "#") {
		return ref, nil
	}
	var page dispatchwire.Page[issues.IssueAddress]
	if _, err := x.Step(ctx, step, dispatchcli.StepInput{Query: issues.IssueRefQuery{Ref: ref}.Values()}, &page); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	slices.Sort(keys)
	switch len(keys) {
	case 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Status: http.StatusNotFound, Applied: clikit.AppliedNo, Detail: missing})
	case 1:
		return keys[0], nil
	}
	return "", clikit.Failure(clikit.Problem{Code: "AMBIGUOUS_ISSUE_REF", Status: http.StatusBadRequest, Applied: clikit.AppliedNo,
		Detail: `external issue reference "` + ref + `" is linked to multiple Dispatch issues: ` + strings.Join(keys, ", ")})
}
