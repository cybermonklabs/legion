package resultcmd

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type issueRefPage struct {
	Items []struct {
		Key string `json:"key"`
	} `json:"items"`
}

func resolveIssue(ctx context.Context, x dispatchcli.Exec, reference string) (string, error) {
	if !strings.Contains(reference, "#") {
		return reference, nil
	}
	var page issueRefPage
	if _, err := x.Step(ctx, "resolve-issue", dispatchcli.StepInput{Query: url.Values{"ref": {reference}}}, &page); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	slices.Sort(keys)
	switch len(keys) {
	case 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Status: http.StatusNotFound, Detail: "no Dispatch issue is linked to " + reference})
	case 1:
		return keys[0], nil
	}
	return "", clikit.Failure(clikit.Problem{Code: "AMBIGUOUS_ISSUE_REF", Status: http.StatusBadRequest,
		Detail: `external issue reference "` + reference + `" is linked to multiple Dispatch issues: ` + strings.Join(keys, ", ")})
}
