package githubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// Sight is whether the caller of a request may read what its path names.
type Sight int

const (
	// Seen is a path that the caller may read.
	Seen Sight = iota
	// Hidden is a pull request, an issue or a commit that the caller may not read.
	Hidden
	// HiddenRepository is a path in a repository that the caller may not read.
	HiddenRepository
)

// Reader answers the Sight of the caller of a request. A repository is owner/name, and a commit an id
// or an abbreviation of one, each in any letter case.
type Reader interface {
	Number(ctx context.Context, repository string, number int) (Sight, error)
	Commit(ctx context.Context, repository, commit string) (Sight, error)
	// Titled is of a pull request or an issue that GitHub answers, by its title and its branch.
	Titled(ctx context.Context, title, branch string) (Sight, error)
}

func answeredHidden(w http.ResponseWriter, r *http.Request, reader Reader, repository string, match []string) bool {
	sight, err := sightOf(r, reader, repository, match)
	return answeredUnseen(w, r, repository, match, sight, err)
}

func answeredTitled(w http.ResponseWriter, r *http.Request, reader Reader, repository string, match []string, answer proxyResponse) bool {
	if answer.status != http.StatusOK || match[referenceGroup] == "" {
		return false
	}
	var named struct {
		Title string `json:"title"`
		Head  struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	sight, err := Seen, json.Unmarshal(answer.body, &named)
	if err == nil {
		sight, err = reader.Titled(r.Context(), named.Title, named.Head.Ref)
	}
	return answeredUnseen(w, r, repository, match, sight, err)
}

func answeredUnseen(w http.ResponseWriter, r *http.Request, repository string, match []string, sight Sight, err error) bool {
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: the GitHub proxy could not read whether its caller sees what a path names",
				append([]any{"path", "/" + match[0]}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, r, apirefusal.V1, apicode.InternalError, "the GitHub proxy could not read whether its caller sees what the path names")
		return true
	}
	switch sight {
	case Hidden:
		missing(match).write(w)
	case HiddenRepository:
		appNotInstalled(w, r, repository, false)
	}
	return sight != Seen
}

func sightOf(r *http.Request, reader Reader, repository string, match []string) (Sight, error) {
	switch {
	case match[checksGroup] != "":
		return reader.Commit(r.Context(), repository, match[checksGroup])
	case match[runsGroup] != "":
		return reader.Commit(r.Context(), repository, r.URL.Query().Get(workflowRunsCommit))
	}
	number, err := strconv.ParseInt(match[numberGroup], 10, 32)
	if err != nil {
		number = 0
	}
	return reader.Number(r.Context(), repository, int(number))
}

func missing(match []string) proxyResponse {
	switch {
	case match[runsGroup] != "":
		return proxyResponse{status: http.StatusOK, contentType: "application/json", body: []byte(`{"total_count":0,"workflow_runs":[]}` + "\n")}
	case match[checksGroup] != "":
		return gitHubRefusal(http.StatusUnprocessableEntity, "No commit found for SHA: "+match[checksGroup], "checks/runs#list-check-runs-for-a-git-reference")
	case match[referenceGroup] == "pulls":
		return gitHubRefusal(http.StatusNotFound, "Not Found", "pulls/pulls#get-a-pull-request")
	}
	return gitHubRefusal(http.StatusNotFound, "Not Found", "issues/issues#get-an-issue")
}

func gitHubRefusal(status int, message, documentation string) proxyResponse {
	return proxyResponse{status: status, contentType: "application/json; charset=utf-8",
		body: fmt.Appendf(nil, `{"message":%q,"documentation_url":"https://docs.github.com/rest/%s","status":"%d"}`, message, documentation, status)}
}

func (p proxyResponse) write(w http.ResponseWriter) {
	if p.contentType != "" {
		w.Header().Set("Content-Type", p.contentType)
	}
	w.Header().Set(SourceHeader, SourceGitHub)
	w.WriteHeader(p.status)
	_, _ = w.Write(p.body)
}
