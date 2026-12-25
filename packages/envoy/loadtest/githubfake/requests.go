package githubfake

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RequestsPath answers, to a GET of ?after=<seq> (0 where it names none), the requests the fake
// has counted since it started whose Seq is above that seq, as RequestRecords oldest first, at
// most RequestsPage of them; a reader asks again after the last Seq it was answered until the
// answer is empty. An after that is no count is refused 400, and another method 405. GitHub has no
// such path, so no request of the server's reaches it, and the fake counts no request to it.
const RequestsPath = "/_githubfake/requests"

// RequestsPage is the most RequestRecords one GET of RequestsPath answers.
const RequestsPage = 1000

// RequestRecord is one request the fake counted, in the order it counted them (Seq, from 1 with
// no gap): when it received the request, before the latency sample's wait; its route class, as
// Counts.Requests names classes; its escaped path and its raw query; the dependency of a results
// answer it counted it under (DependencyOf); and what it names: the repository (owner/name) of a
// path under /repos/{owner}/{repo}, or of a GraphQL query's first repository field; each whole
// commit sha it names, sorted, as a parameter of its path (each side of a comparison apart) or as
// an argument of a GraphQL field, an expression <sha>:<path> by its sha; and each pull request
// number it names, sorted, as the number of a path under pulls/{number} or issues/{number} or the
// number argument of a GraphQL pullRequest, issue or issueOrPullRequest field. A refusal by a rule
// is a request the fake counted; a request it has no route or no answer for is not.
type RequestRecord struct {
	Seq        int64     `json:"seq"`
	At         time.Time `json:"at"`
	Class      string    `json:"class"`
	Path       string    `json:"path"`
	Query      string    `json:"query,omitempty"`
	Dependency string    `json:"dependency"`
	Repository string    `json:"repo,omitempty"`
	Commits    []string  `json:"commits,omitempty"`
	Pulls      []int     `json:"pulls,omitempty"`
}

type requestReads struct {
	dependency string
	repository string
	commits    []string
	pulls      []int
}

func (matched route) readsOf(r *http.Request, params map[string]string) requestReads {
	reads := requestReads{dependency: matched.dependencyOf(r, params)}
	if params["owner"] != "" && params["repo"] != "" {
		reads.repository = params["owner"] + "/" + params["repo"]
	}
	for name, value := range params {
		switch name {
		case "owner", "repo":
			continue
		case "number":
			if number, err := strconv.Atoi(value); err == nil {
				reads.pulls = append(reads.pulls, number)
			}
		}
		for _, side := range strings.Split(value, "...") {
			reads.commits = appendCommits(reads.commits, side)
		}
	}
	return reads.tidy()
}

func appendCommits(commits []string, value any) []string {
	switch value := value.(type) {
	case string:
		if sha, _, _ := strings.Cut(value, ":"); wholeSHA.MatchString(sha) {
			return append(commits, sha)
		}
	case []any:
		for _, item := range value {
			commits = appendCommits(commits, item)
		}
	case map[string]any:
		for _, item := range value {
			commits = appendCommits(commits, item)
		}
	}
	return commits
}

func (reads requestReads) tidy() requestReads {
	slices.Sort(reads.commits)
	reads.commits = slices.Compact(reads.commits)
	slices.Sort(reads.pulls)
	reads.pulls = slices.Compact(reads.pulls)
	return reads
}

func (f *Fake) requestLogAnswer(r *http.Request) answer {
	if r.Method != http.MethodGet {
		return methodNotAllowed(http.MethodGet)
	}
	after := int64(0)
	if asked := r.URL.Query().Get("after"); asked != "" {
		n, err := strconv.ParseInt(asked, 10, 64)
		if err != nil || n < 0 {
			return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: after " + strconv.Quote(asked) + " is no count of requests"})
		}
		after = n
	}
	f.mu.Lock()
	from := int(min(after, int64(len(f.requestLog))))
	page := f.requestLog[from:min(from+RequestsPage, len(f.requestLog))]
	f.mu.Unlock()
	if len(page) == 0 {
		page = []RequestRecord{}
	}
	return jsonAnswer(http.StatusOK, page)
}
