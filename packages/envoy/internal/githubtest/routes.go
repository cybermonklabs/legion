package githubtest

import (
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The App the fake's installations belong to: its slug, as fake-github.ts answered it, and its
// id, which GitHub's installation answers carry (fakeAppID) and fake-github.ts's did not.
const (
	fakeAppSlug = "dispatch-e2e"
	fakeAppID   = 1
)

// The values fake-github.ts answered for a member a seed leaves out.
const (
	githubActionsAppID  = 15368
	defaultUpdatedAt    = "2026-01-01T00:00:00Z"
	architectureDir     = ".dispatch/architecture"
	installationAccount = "acme"
)

// fortyHex is a ref the commits read can refuse: any other ref is a commit-ish, which a branch
// read asks this route for, and answers the repository's head.
var fortyHex = regexp.MustCompile(`^[0-9a-f]{40}$`)

// product answers a GitHub route Dispatch's clients read, and reports whether r named one; held
// is the hold of a check-runs read that waits for its release. The caller holds f.mu.
func (f *Fake) product(r request) (answer written, held *hold, ok bool) {
	switch {
	case r.Method == http.MethodPost && r.path == "/graphql":
		return jsonAnswer(http.StatusOK, emptySearch()), nil, true
	case r.Method == http.MethodGet && r.path == "/app/installations":
		return jsonAnswer(http.StatusOK, f.installations()), nil, true
	case r.Method == http.MethodGet && r.path == "/installation/repositories":
		return jsonAnswer(http.StatusOK, f.installationRepositories(r)), nil, true
	}
	parts := strings.Split(strings.TrimPrefix(r.path, "/"), "/")
	if r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && isDigits(parts[2]) && parts[3] == "access_tokens" {
		return jsonAnswer(http.StatusCreated, accessToken{
			ExpiresAt: f.now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"),
			Token:     "ghs_fake_" + parts[2],
		}), nil, true
	}
	if r.Method != http.MethodGet || len(parts) < 3 || parts[0] != "repos" || parts[1] == "" || parts[2] == "" {
		return written{}, nil, false
	}
	owner, name, rest := parts[1], parts[2], parts[3:]
	fullName := owner + "/" + name
	repo, seeded := f.repo(fullName)
	switch {
	case len(rest) == 0:
		return f.repository(r, repo, seeded, fullName), nil, true
	case len(rest) == 1 && rest[0] == "installation":
		// A repository nobody seeded, and one seeded as not installed on: both are GitHub's 404,
		// the answer the Go client reads as ErrNoInstallation.
		if !seeded || repo.repo.InstallationMissing {
			return notFound(), nil, true
		}
		return jsonAnswer(http.StatusOK, installationOf(repo.repo)), nil, true
	case len(rest) == 4 && rest[0] == "actions" && rest[1] == "workflows" && rest[2] != "" && rest[3] == "runs":
		if !seeded {
			return notFound(), nil, true
		}
		return jsonAnswer(http.StatusOK, workflowRuns{TotalCount: 0, WorkflowRuns: []workflowRun{}}), nil, true
	case len(rest) == 2 && rest[0] == "actions" && rest[1] == "runs":
		return commitWorkflowRuns(r, repo, seeded), nil, true
	case len(rest) == 2 && rest[0] == "pulls" && isDigits(rest[1]):
		return pullRequestAnswer(repo, seeded, fullName, rest[1]), nil, true
	case len(rest) == 3 && rest[0] == "commits" && rest[1] != "" && rest[2] == "check-runs":
		answer, held := f.checkRuns(r, repo, seeded, fullName, rest[1])
		return answer, held, true
	case len(rest) == 3 && rest[0] == "commits" && rest[1] != "" && rest[2] == "pulls":
		return commitPulls(repo, seeded, fullName, rest[1]), nil, true
	case len(rest) >= 2 && rest[0] == "compare" && strings.Join(rest[1:], "/") != "":
		return compare(repo, seeded, strings.Join(rest[1:], "/")), nil, true
	case len(rest) == 4 && rest[0] == "git" && rest[1] == "ref" && rest[2] == "heads" && rest[3] != "":
		return branchRef(repo, seeded, rest[3]), nil, true
	case len(rest) == 2 && rest[0] == "commits" && rest[1] != "":
		return commit(r, repo, seeded, rest[1]), nil, true
	case len(rest) == 3 && rest[0] == "git" && rest[1] == "trees" && rest[2] != "":
		return tree(repo, seeded, rest[2]), nil, true
	case len(rest) >= 3 && rest[0] == "git" && rest[1] == "blobs" && len(strings.Join(rest[2:], "/")) > len("blob-") && strings.HasPrefix(rest[2], "blob-"):
		return blob(repo, seeded, strings.TrimPrefix(strings.Join(rest[2:], "/"), "blob-")), nil, true
	}
	return written{}, nil, false
}

// repo is the seeded repository fullName names, as a read's path names it.
func (f *Fake) repo(fullName string) (seededRepo, bool) {
	for _, repo := range f.state.repos {
		if repo.name == fullName {
			return repo, true
		}
	}
	return seededRepo{}, false
}

// isDigits reports whether s is one or more ASCII digits, a JavaScript \d+.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// message is GitHub's refusal body, {message}.
type message struct {
	Message string `json:"message"`
}

// notFound is GitHub's 404, {message: "Not Found"}.
func notFound() written {
	return jsonAnswer(http.StatusNotFound, message{Message: "Not Found"})
}

// permissions is an installation's permissions as both installation answers carry them: each
// permission the seed names, and none it leaves out.
type permissions struct {
	Actions      *string `json:"actions,omitempty"`
	Contents     *string `json:"contents,omitempty"`
	PullRequests *string `json:"pull_requests,omitempty"`
}

func permissionsOf(repo FakeRepo) permissions {
	return permissions{Actions: repo.Actions, Contents: repo.Contents, PullRequests: repo.PullRequests}
}

// installation is GET /repos/{owner}/{repo}/installation's answer, as far as Dispatch reads it.
// GitHub's answer carries app_id, which Dispatch decodes (githubapp.Installation), and
// fake-github.ts's did not; the fake takes GitHub's.
type installation struct {
	AppID       int64       `json:"app_id"`
	AppSlug     string      `json:"app_slug"`
	ID          int64       `json:"id"`
	Permissions permissions `json:"permissions"`
}

func installationOf(repo FakeRepo) installation {
	return installation{AppID: fakeAppID, AppSlug: fakeAppSlug, ID: repo.InstallationID, Permissions: permissionsOf(repo)}
}

// listedInstallation is one item of GET /app/installations: an installation and its account.
type listedInstallation struct {
	Account account `json:"account"`
	installation
}

type account struct {
	Login string `json:"login"`
}

// installations is GET /app/installations's answer: one item per distinct installation the seed
// names, in the order each first appears, with the permissions of the last repository seeded
// with it, as fake-github.ts's Map of them held them. The fake pages nothing: one page holds
// every installation, which a client asking for 100 a page reads as the last.
func (f *Fake) installations() []listedInstallation {
	var order []int64
	last := map[int64]FakeRepo{}
	for _, seeded := range f.state.repos {
		id := seeded.repo.InstallationID
		if _, listed := last[id]; !listed {
			order = append(order, id)
		}
		last[id] = seeded.repo
	}
	answer := make([]listedInstallation, 0, len(order))
	for _, id := range order {
		answer = append(answer, listedInstallation{Account: account{Login: installationAccount}, installation: installationOf(last[id])})
	}
	return answer
}

// accessToken is POST /app/installations/{installation_id}/access_tokens's answer: a token that
// names its installation, expiring an hour from now.
type accessToken struct {
	ExpiresAt string `json:"expires_at"`
	Token     string `json:"token"`
}

// installationRepositories is GET /installation/repositories's answer. GitHub's carries
// total_count, which fake-github.ts's did not; the fake takes GitHub's.
type installationRepositories struct {
	Repositories []repositoryName `json:"repositories"`
	TotalCount   int              `json:"total_count"`
}

type repositoryName struct {
	FullName string `json:"full_name"`
}

// installationRepositories answers the repositories of the installation the request's token
// names, the number after "Bearer ghs_fake_" read as JavaScript's Number reads it (jsNumber), as
// fake-github.ts read it: a token that names none, or no seeded installation, lists none. The
// fake pages nothing.
func (f *Fake) installationRepositories(r request) installationRepositories {
	installationID := math.NaN()
	if header, ok := r.Header["Authorization"]; ok && len(header) > 0 {
		installationID = jsNumber(strings.Replace(strings.Join(header, ", "), "Bearer ghs_fake_", "", 1))
	}
	answer := installationRepositories{Repositories: []repositoryName{}}
	for _, seeded := range f.state.repos {
		if float64(seeded.repo.InstallationID) == installationID {
			answer.Repositories = append(answer.Repositories, repositoryName{FullName: seeded.name})
		}
	}
	answer.TotalCount = len(answer.Repositories)
	return answer
}

// searchAnswer is POST /graphql's answer to any query: a search that found nothing. GitHub
// answers an empty search's endCursor null (captured), where fake-github.ts answered ""; the fake
// takes GitHub's.
type searchAnswer struct {
	Data struct {
		Search struct {
			IssueCount int        `json:"issueCount"`
			Nodes      []struct{} `json:"nodes"`
			PageInfo   struct {
				EndCursor   *string `json:"endCursor"`
				HasNextPage bool    `json:"hasNextPage"`
			} `json:"pageInfo"`
		} `json:"search"`
	} `json:"data"`
}

func emptySearch() searchAnswer {
	var answer searchAnswer
	answer.Data.Search.Nodes = []struct{}{}
	return answer
}

// workflowRuns is the answer of both workflow-run listings.
type workflowRuns struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

type workflowRun struct {
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	HeadSHA      string `json:"head_sha"`
}

// commitWorkflowRuns answers GET /repos/{owner}/{repo}/actions/runs?head_sha=: the workflow runs
// seeded for that commit, each naming it as its head, paged (page) with total_count the whole
// list's length. The GitHub link joins them to the check runs by check suite.
func commitWorkflowRuns(r request, repo seededRepo, seeded bool) written {
	if !seeded {
		return notFound()
	}
	query := r.URL.Query()
	headSHA := query.Get("head_sha")
	runs := repo.repo.WorkflowRuns[headSHA]
	answer := workflowRuns{TotalCount: len(runs), WorkflowRuns: []workflowRun{}}
	for _, run := range page(runs, query) {
		answer.WorkflowRuns = append(answer.WorkflowRuns, workflowRun{CheckSuiteID: run.CheckSuiteID, Event: run.Event, ID: run.ID, Name: run.Name, HeadSHA: headSHA})
	}
	return jsonAnswer(http.StatusOK, answer)
}

// pullRequest is a pull request as GET /repos/{owner}/{repo}/pulls/{pull_number} answers it, as
// far as Dispatch reads it.
type pullRequest struct {
	Base           ref      `json:"base"`
	Body           string   `json:"body"`
	Head           pullHead `json:"head"`
	Merged         bool     `json:"merged"`
	MergeCommitSHA *string  `json:"merge_commit_sha"`
	MergedAt       *string  `json:"merged_at"`
	Number         int64    `json:"number"`
	State          string   `json:"state"`
	Title          string   `json:"title"`
	UpdatedAt      string   `json:"updated_at"`
}

type ref struct {
	Ref string `json:"ref"`
}

type pullHead struct {
	Ref  string         `json:"ref"`
	Repo repositoryName `json:"repo"`
	SHA  string         `json:"sha"`
}

// listedPullRequest is one pull request of GET /repos/{owner}/{repo}/commits/{sha}/pulls: the pull
// read's members and its page on github.com.
type listedPullRequest struct {
	pullRequest
	HTMLURL string `json:"html_url"`
}

func pullRequestOf(seeded FakePull, fullName string, number int64) pullRequest {
	return pullRequest{
		Base: ref{Ref: orDefault(seeded.BaseRef, "main")},
		Body: seeded.Body,
		Head: pullHead{
			Ref:  orDefault(seeded.HeadRef, "branch-"+strconv.FormatInt(number, 10)),
			Repo: repositoryName{FullName: orDefault(seeded.HeadRepo, fullName)},
			SHA:  seeded.HeadSHA,
		},
		Merged:         seeded.Merged,
		MergeCommitSHA: seeded.MergeCommitSHA,
		MergedAt:       seeded.MergedAt,
		Number:         number,
		State:          seeded.State,
		Title:          seeded.Title,
		UpdatedAt:      orDefault(seeded.UpdatedAt, defaultUpdatedAt),
	}
}

// orDefault is *value, or fallback where the seed left it out.
func orDefault(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

// pullRequestAnswer answers GET /repos/{owner}/{repo}/pulls/{pull_number}: the seeded pull request
// as GitHub answers it. A stored pull request's attribution read is skipped on a server error,
// leaving the row as seeded, so an unseeded one answers 500: a 404 would mark it unfetchable and
// change the delivery data under the test.
func pullRequestAnswer(repo seededRepo, seeded bool, fullName, digits string) written {
	pull, held := repo.repo.Pulls[digits]
	if !seeded || !held {
		return jsonAnswer(http.StatusInternalServerError, message{Message: "fixture has no pull request"})
	}
	number, _ := strconv.ParseInt(digits, 10, 64)
	return jsonAnswer(http.StatusOK, pullRequestOf(pull, fullName, number))
}

// checkRuns is GET /repos/{owner}/{repo}/commits/{ref}/check-runs's answer.
type checkRuns struct {
	CheckRuns  []checkRun `json:"check_runs"`
	TotalCount int        `json:"total_count"`
}

type checkRun struct {
	App         checkRunApp    `json:"app"`
	CheckSuite  checkSuite     `json:"check_suite"`
	CompletedAt *string        `json:"completed_at"`
	Conclusion  *string        `json:"conclusion"`
	HTMLURL     string         `json:"html_url"`
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	Output      CheckRunOutput `json:"output"`
	Status      string         `json:"status"`
}

type checkRunApp struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

type checkSuite struct {
	ID int64 `json:"id"`
}

// checkRuns answers a commit's check runs, paged (page) with total_count the whole list's length,
// and counts the read; a seeded fault answers its status, or holds the read (FakeCheckRunFault),
// which then answers the runs of the seed it was read under. The caller holds f.mu.
func (f *Fake) checkRuns(r request, repo seededRepo, seeded bool, fullName, sha string) (written, *hold) {
	if !seeded {
		return notFound(), nil
	}
	reads := f.state.checkRunReads[fullName]
	if reads == nil {
		reads = map[string]int{}
		f.state.checkRunReads[fullName] = reads
	}
	reads[sha]++
	fault := repo.repo.CheckRunFaults[sha]
	if fault.Status != nil {
		return jsonAnswer(*fault.Status, message{Message: "Server Error"}), nil
	}
	runs := repo.repo.CheckRuns[sha]
	answer := checkRuns{CheckRuns: []checkRun{}, TotalCount: len(runs)}
	for _, run := range page(runs, r.URL.Query()) {
		listed := checkRun{
			App:         checkRunApp{ID: githubActionsAppID, Slug: "github-actions"},
			CheckSuite:  checkSuite{ID: run.CheckSuiteID},
			CompletedAt: run.CompletedAt,
			Conclusion:  run.Conclusion,
			HTMLURL:     orDefault(run.HTMLURL, "https://github.com/"+fullName+"/runs/"+strconv.FormatInt(run.ID, 10)),
			ID:          run.ID,
			Name:        run.Name,
			Status:      run.Status,
		}
		if run.AppID != nil {
			listed.App.ID = *run.AppID
		}
		if run.Output != nil {
			listed.Output = *run.Output
		}
		answer.CheckRuns = append(answer.CheckRuns, listed)
	}
	encoded := jsonAnswer(http.StatusOK, answer)
	if !fault.Hold || f.closed {
		return encoded, nil
	}
	held := &hold{released: make(chan struct{})}
	f.state.holds = append(f.state.holds, held)
	return encoded, held
}

// commitPulls answers GET /repos/{owner}/{repo}/commits/{commit_sha}/pulls: the seeded pull
// requests commit_pulls names for the commit, in its order, one it names that Pulls does not
// left out. Dispatch reads it when a result names a commit that is the head of no pull request it
// has an event for.
func commitPulls(repo seededRepo, seeded bool, fullName, sha string) written {
	if !seeded {
		return notFound()
	}
	answer := []listedPullRequest{}
	for _, number := range repo.repo.CommitPulls[sha] {
		pull, held := repo.repo.Pulls[strconv.FormatInt(number, 10)]
		if !held {
			continue
		}
		answer = append(answer, listedPullRequest{
			pullRequest: pullRequestOf(pull, fullName, number),
			HTMLURL:     "https://github.com/" + fullName + "/pull/" + strconv.FormatInt(number, 10),
		})
	}
	return jsonAnswer(http.StatusOK, answer)
}

// comparison is the compare's answer, of which Dispatch decodes status alone.
type comparison struct {
	Status string `json:"status"`
}

// compare answers GET /repos/{owner}/{repo}/compare/{base}...{head}: a branch that holds the
// commit is behind it (identical when it is the branch's last commit), and one that does not is
// diverged. A basehead with no "..." is 404.
func compare(repo seededRepo, seeded bool, basehead string) written {
	decoded, err := url.PathUnescape(basehead)
	sides := strings.Split(decoded, "...")
	if !seeded || err != nil || len(sides) < 2 {
		return notFound()
	}
	commits := repo.repo.BranchCommits[sides[0]]
	status := "diverged"
	for i, sha := range commits {
		if sha == sides[1] {
			status = "behind"
			if i == len(commits)-1 {
				status = "identical"
			}
			break
		}
	}
	return jsonAnswer(http.StatusOK, comparison{Status: status})
}

// gitRef is the exact branch read's answer.
type gitRef struct {
	Object gitObject `json:"object"`
	Ref    string    `json:"ref"`
}

type gitObject struct {
	SHA  string `json:"sha"`
	Type string `json:"type"`
}

// branchRef answers GET /repos/{owner}/{repo}/git/ref/heads/{branch}, the branch's name
// percent-decoded: a branch the repository was seeded with answers its ref at the commit the
// commits read answers, and any other name 404, as GitHub does.
func branchRef(repo seededRepo, seeded bool, escaped string) written {
	branch, err := url.PathUnescape(escaped)
	branches := repo.repo.Branches
	if branches == nil {
		branches = []string{"main"}
	}
	if !seeded || err != nil || !slices.Contains(branches, branch) {
		return notFound()
	}
	return jsonAnswer(http.StatusOK, gitRef{Object: gitObject{SHA: repo.commit, Type: "commit"}, Ref: "refs/heads/" + branch})
}

// commitObject is the commits read's JSON answer, its sha alone.
type commitObject struct {
	SHA string `json:"sha"`
}

// commit answers GET /repos/{owner}/{repo}/commits/{ref} as GitHub does: the bare sha for Accept:
// application/vnd.github.sha (what Ref and HasCommit ask for), the commit's JSON otherwise, and
// 422 No commit found for SHA for a 40-hex ref the repository does not hold, the one answer
// HasCommit reads as absence. Any other ref answers the repository's commit.
func commit(r request, repo seededRepo, seeded bool, escaped string) written {
	if !seeded {
		return notFound()
	}
	ref, err := url.PathUnescape(escaped)
	if err != nil {
		return notFound()
	}
	isSHA := fortyHex.MatchString(ref)
	if isSHA && !repo.held[ref] {
		return jsonAnswer(http.StatusUnprocessableEntity, message{Message: "No commit found for SHA: " + ref})
	}
	sha := repo.commit
	if isSHA {
		sha = ref
	}
	if r.Header.Get("Accept") == "application/vnd.github.sha" {
		return written{status: http.StatusOK, contentType: "application/vnd.github.sha; charset=utf-8", body: []byte(sha)}
	}
	return jsonAnswer(http.StatusOK, commitObject{SHA: sha})
}

// treeListing is the tree read's answer.
type treeListing struct {
	SHA       string      `json:"sha"`
	Truncated bool        `json:"truncated"`
	Tree      []treeEntry `json:"tree"`
}

type treeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int    `json:"size"`
}

// tree answers GET /repos/{owner}/{repo}/git/trees/{sha}:.dispatch/architecture, the tree-ish
// percent-decoded: the architecture directory's files, in their seeded order, each a regular blob
// named blob-<name>. Any other directory, as a repository without the directory, is GitHub's 404.
func tree(repo seededRepo, seeded bool, escaped string) written {
	treeish, err := url.PathUnescape(escaped)
	// fake-github.ts took the part after the first ":" up to a second one, if any.
	parts := strings.Split(treeish, ":")
	if !seeded || err != nil || len(parts) < 2 || parts[1] != architectureDir {
		return notFound()
	}
	answer := treeListing{SHA: "tree-" + repo.commit, Tree: []treeEntry{}}
	if files := repo.repo.Files; files != nil {
		for _, name := range files.names {
			answer.Tree = append(answer.Tree, treeEntry{Path: name, Mode: "100644", Type: "blob", SHA: "blob-" + name, Size: len(files.contents[name])})
		}
	}
	return jsonAnswer(http.StatusOK, answer)
}

// blobContent is the blob read's answer.
type blobContent struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

// blob answers GET /repos/{owner}/{repo}/git/blobs/blob-<name>: the seeded file of that name,
// base64-encoded, the name as the path carries it, percent-encoding kept, as fake-github.ts read
// it.
func blob(repo seededRepo, seeded bool, name string) written {
	if !seeded || repo.repo.Files == nil {
		return notFound()
	}
	content, held := repo.repo.Files.contents[name]
	if !held {
		return notFound()
	}
	return jsonAnswer(http.StatusOK, blobContent{Content: base64.StdEncoding.EncodeToString([]byte(content)), Encoding: "base64"})
}

// repositoryAnswer is GET /repos/{owner}/{repo}'s answer, as far as Dispatch reads it.
type repositoryAnswer struct {
	DefaultBranch string `json:"default_branch"`
	FullName      string `json:"full_name"`
}

// repository answers GET /repos/{owner}/{repo}, the read CheckSource makes to prove a minted token
// works and DefaultBranch makes for the default branch: 401 for a request with no token of the
// fake's own, 404 for a repository nobody seeded.
func (f *Fake) repository(r request, repo seededRepo, seeded bool, fullName string) written {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
		return jsonAnswer(http.StatusUnauthorized, message{Message: "Requires authentication"})
	}
	if !seeded {
		return notFound()
	}
	return jsonAnswer(http.StatusOK, repositoryAnswer{DefaultBranch: orDefault(repo.repo.DefaultBranch, "main"), FullName: fullName})
}

// page is GitHub's page of a list, as fake-github.ts took it: per_page (30 when left out, at most
// 100) items from page page (1 when left out), each read as JavaScript's Number reads it
// (jsNumber) and the page cut as Array.prototype.slice cuts one (sliceIndex).
func page[T any](items []T, query url.Values) []T {
	perPage, pageNumber := 30.0, 1.0
	if values, ok := query["per_page"]; ok {
		// math.Min of NaN is NaN, as JavaScript's Math.min of it is.
		perPage = math.Min(jsNumber(values[0]), 100)
	}
	if values, ok := query["page"]; ok {
		pageNumber = jsNumber(values[0])
	}
	start, end := sliceIndex((pageNumber-1)*perPage, len(items)), sliceIndex(pageNumber*perPage, len(items))
	if end <= start {
		return nil
	}
	return items[start:end]
}

// sliceIndex is the index Array.prototype.slice takes relative for, in a list of length items:
// NaN is 0, a fraction is cut toward zero, a negative index counts back from the end, and an index
// past either end stops there.
func sliceIndex(relative float64, length int) int {
	if math.IsNaN(relative) {
		return 0
	}
	relative = math.Trunc(relative)
	if relative < 0 {
		return int(math.Max(float64(length)+relative, 0))
	}
	return int(math.Min(relative, float64(length)))
}

// jsNumber is JavaScript's Number of a string, for the strings a query or a header gives: its
// whitespace trimmed, "" is 0, Infinity and the 0x, 0o and 0b integers are read as JavaScript
// reads them, a decimal number as itself, and anything else is NaN.
func jsNumber(s string) float64 {
	s = strings.TrimSpace(s)
	switch s {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			value, err := strconv.ParseUint(s[2:], base, 64)
			if err != nil {
				return math.NaN()
			}
			return float64(value)
		}
	}
	if strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune("0123456789+-.eE", r) }) {
		return math.NaN()
	}
	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return value
		}
		return math.NaN()
	}
	return value
}
