package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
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

func answeredHidden(w http.ResponseWriter, r *http.Request, reader Reader, read kind, repository string, match []string) bool {
	sight, err := read.sight(r, reader, repository, match)
	return answeredUnseen(w, r, read, repository, match, sight, err)
}

func answersPullAsIssue(answer proxyResponse) bool {
	var issue struct {
		PullRequest *struct{} `json:"pull_request"`
	}
	return json.Unmarshal(answer.body, &issue) == nil && issue.PullRequest != nil
}

func answeredSightOfNumber(ctx context.Context, reader Reader, answer proxyResponse) (Sight, error) {
	var named struct {
		Title string `json:"title"`
		Head  struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := json.Unmarshal(answer.body, &named); err != nil {
		return Seen, err
	}
	return reader.Titled(ctx, named.Title, named.Head.Ref)
}

type namedRepository struct {
	FullName string `json:"full_name"`
}

var errAnswered = errors.New("the request is answered")

var redirected = regexp.MustCompile(`^/(?:repositories/(?<id>[1-9][0-9]*)|repos/(?<name>[^/]+/[^/]+))/(?<rest>.+)$`)

func redirectedSight(r *http.Request, reader Reader, read kind, asked, final string, nameOf func(id string) (string, error)) (Sight, error) {
	asked, _, _ = strings.Cut(asked, "?")
	if strings.EqualFold(final, asked) {
		return Seen, nil
	}
	to := redirected.FindStringSubmatch(final)
	if to == nil {
		return Hidden, nil
	}
	id, repository, rest := to[redirected.SubexpIndex("id")], to[redirected.SubexpIndex("name")], to[redirected.SubexpIndex("rest")]
	var err error
	if id != "" {
		if repository, err = nameOf(id); err != nil {
			return Seen, err
		}
	}
	sight := HiddenRepository
	if match := readable.FindStringSubmatch("repos/" + repository + "/" + rest); match != nil && match[read.group] != "" {
		if sight, err = read.sight(r, reader, repository, match); err != nil {
			return Seen, err
		}
	}
	if sight == HiddenRepository && !strings.HasSuffix(asked, "/"+rest) {
		return Hidden, nil
	}
	return sight, nil
}

func answeredUnseen(w http.ResponseWriter, r *http.Request, read kind, repository string, match []string, sight Sight, err error) bool {
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: the GitHub proxy could not read whether its caller sees what a path names",
				append([]any{"path", "/" + match[0]}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, r, refusalform.V1, apicode.InternalError, "the GitHub proxy could not read whether its caller sees what the path names")
		return true
	}
	switch sight {
	case Hidden:
		read.missing(match).write(w)
	case HiddenRepository:
		appNotInstalled(w, r, repository, false)
	}
	return sight != Seen
}

func sightOfNumber(r *http.Request, reader Reader, repository string, match []string) (Sight, error) {
	number, err := strconv.ParseInt(numberNamed(match), 10, 32)
	if err != nil {
		number = 0
	}
	return reader.Number(r.Context(), repository, int(number))
}

func numberNamed(match []string) string {
	return match[0][strings.LastIndexByte(match[0], '/')+1:]
}

func missingNumber(match []string) proxyResponse {
	if match[referenceGroup] == "pulls" {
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
