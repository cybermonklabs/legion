package githubfake

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RequestsPath answers, to a GET of ?after=<seq> (0 where it names none), the requests the fake
// holds whose Seq is above that seq, as a RequestsAnswer: RequestRecords oldest first, at most
// RequestsPage of them, and how many requests it has dropped from its log. A reader asks again
// after the last Seq it was answered until the answer holds none. An after that is no count is
// refused 400, and another method 405. GitHub has no such path, so no request of the server's
// reaches it, and the fake counts no request to it.
const RequestsPath = "/_githubfake/requests"

// RequestsPage is the most RequestRecords one GET of RequestsPath answers.
const RequestsPage = 1000

// RequestsKept is how many requests of the classes other than the comparison the fake's log
// holds: the newest of them, each older one dropped and counted in RequestsAnswer.Dropped, so an
// hour of a run cannot grow the log past the memory its pod is given. It holds every comparison,
// whatever its age, since a judge reads the log for the compares of a results GET.
const RequestsKept = 50_000

// RequestsAnswer is what a GET of RequestsPath answers: the requests after the seq it was asked
// for, and how many requests the fake has dropped from its log since it started, so a log short
// because it was capped is never silent. A dropped request's Seq is below every Seq the answer
// holds of a class other than the comparison.
type RequestsAnswer struct {
	Requests []RequestRecord `json:"requests"`
	Dropped  int64           `json:"dropped"`
}

// comparePattern is the route of a comparison of two commits, the one route whose every request
// the log keeps.
const comparePattern = "/repos/{owner}/{repo}/compare/{basehead}"

type requestLog struct {
	compares []RequestRecord
	others   []RequestRecord
	at       int
	dropped  int64
	seq      int64
}

func (l *requestLog) add(record RequestRecord, keep bool) {
	l.seq++
	record.Seq = l.seq
	switch {
	case keep:
		l.compares = append(l.compares, record)
	case len(l.others) < RequestsKept:
		l.others = append(l.others, record)
	default:
		l.others[l.at] = record
		l.at = (l.at + 1) % RequestsKept
		l.dropped++
	}
}

func (l *requestLog) ordered() (first, second []RequestRecord) {
	if len(l.others) < RequestsKept {
		return l.others, nil
	}
	return l.others[l.at:], l.others[:l.at]
}

func (l *requestLog) after(seq int64, most int) []RequestRecord {
	start, end := l.ordered()
	compares, a, b := rowsAfter(l.compares, seq), rowsAfter(start, seq), rowsAfter(end, seq)
	others := len(a) + len(b)
	other := func(at int) RequestRecord {
		if at < len(a) {
			return a[at]
		}
		return b[at-len(a)]
	}
	page := make([]RequestRecord, 0, min(most, len(compares)+others))
	for i, j := 0, 0; len(page) < most && (i < len(compares) || j < others); {
		if j >= others || i < len(compares) && compares[i].Seq < other(j).Seq {
			page = append(page, compares[i])
			i++
			continue
		}
		page = append(page, other(j))
		j++
	}
	return page
}

// rowsAfter is the rows whose Seq is above seq, the rows ascending by Seq. It asks for no seq of
// its own, so the highest seq a reader can ask for answers no row.
func rowsAfter(rows []RequestRecord, seq int64) []RequestRecord {
	at, _ := slices.BinarySearchFunc(rows, seq, func(row RequestRecord, seq int64) int {
		if row.Seq > seq {
			return 1
		}
		return -1
	})
	return rows[at:]
}

func requestsKeeps(matched route) bool { return matched.pattern == comparePattern }

// RequestRecord is one request the fake counted, in the order it counted them (Seq, from 1 with
// no gap): when it received the request, before the latency sample's wait; its route class, as
// Counts.Requests names classes; its escaped path and its raw query; the dependency of a results
// answer it counted it under (DependencyOf); and what it names: the repository (owner/name) of a
// path under /repos/{owner}/{repo}, or of a GraphQL query's first repository field; each whole
// commit sha it names, sorted, as a parameter of its path (each side of a comparison apart) or as
// an argument of a GraphQL field, an expression <sha>:<path> by its sha; and each pull request
// number it names, sorted, as the number of a path under pulls/{number} or issues/{number} or the
// number argument of a GraphQL pullRequest, issue or issueOrPullRequest field. A refusal by a rule
// is a request the fake counted; a request it has no route or no answer for is not. Each counted
// request takes the next Seq, so a Seq the log is missing is one it dropped (RequestsKept).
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
	page := f.requestLog.after(after, RequestsPage)
	dropped := f.requestLog.dropped
	f.mu.Unlock()
	return jsonAnswer(http.StatusOK, RequestsAnswer{Requests: page, Dropped: dropped})
}
