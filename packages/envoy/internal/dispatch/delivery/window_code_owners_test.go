package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// codeOwnersGitHub is a fake of what a complete pass and a refresh read of each repository of the
// reconcile: an empty merge queue at base, the open pull requests pulls, as the list and a direct
// read answer them, the branch's rules, each CODEOWNERS file by its path at any commit, each pull
// request's files (its whole body listing names where it names one; paged, per_page to a page with
// a next link, where paged names it; first a 422 with failOnce's body where failOnce names one),
// and each pull request itself, at the head moved names where it names one. slow, when set, runs
// as each REST read of a pull request arrives, outside the fake's lock: the place such a read takes
// its time on the reconcile's clock. slowFiles, when set, runs the same way as each page of a pull
// request's files arrives, with its number. filesLimited answers each pull request it names with
// GitHub's exhausted rate limit. It counts the reads of the CODEOWNERS files and of each pull
// request's files, by number and by repository and number, and fails a read of a team's members,
// which the window never makes. Every repository answers the same pull requests.
type codeOwnersGitHub struct {
	mu                sync.Mutex
	rules             []any
	rulesETag         string
	pulls             []map[string]any
	codeOwners        map[string]string
	codeOwnersRefused bool
	codeOwnersReads   int
	files             map[int][]any
	filesRefused      map[int]bool
	filesLimited      map[int]bool
	fileReads         map[int]int
	listed            map[string]int // reads of each pull request's files, by "owner/repo#number"
	listing           map[int][]byte
	paged             map[int][]any
	failOnce          map[int][]byte
	fileTimeoutOnce   int
	moved             map[int]string
	// changed is each pull request's changed_files where it names one, else the length of its
	// paged or whole list.
	changed   map[int]int
	noCommit  bool
	slow      func()
	slowFiles func(number int)
	// slowQuery, when set, runs as each GraphQL query arrives, with its repository and its text,
	// outside the fake's lock, as slow does.
	slowQuery func(repo, query string)
	// codeOwnersStatus, where set, answers the CODEOWNERS read with it and codeOwnersBody.
	codeOwnersStatus int
	codeOwnersBody   string
}

// codeOwnersRule is a pull_request rule of the branch with parameters.
func codeOwnersRule(parameters map[string]any) map[string]any {
	return map[string]any{"type": "pull_request", "parameters": parameters}
}

// newCodeOwnersReconcile is the reconcile of acme/widgets against g, with #7 and #8 open on main,
// approved at their heads, their head rows written as their events would have.
func newCodeOwnersReconcile(t *testing.T, g *codeOwnersGitHub) *WindowReconcile {
	t.Helper()
	return newCodeOwnersReconcileOf(t, g, "acme/widgets")
}

// newCodeOwnersReconcileOf is the reconcile of repos against g, each with #7 and #8 open on main,
// approved at their heads, their head rows written as their events would have.
func newCodeOwnersReconcileOf(t *testing.T, g *codeOwnersGitHub, repos ...string) *WindowReconcile {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for _, n := range []int{7, 8} {
		for _, repo := range repos {
			seedWindowHead(t, ctx, pool, repo, n, "main")
		}
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.fileReads, g.listed = map[int]int{}, map[string]int{}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		g.mu.Lock()
		slowQuery := g.slowQuery
		g.mu.Unlock()
		if slowQuery != nil {
			slowQuery(fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]), body.Query)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
		switch nameWithOwner := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]); {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"nameWithOwner": nameWithOwner,
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			nodes := make([]any, len(g.pulls))
			for i, p := range g.pulls {
				nodes[i] = p
			}
			data["repository"] = map[string]any{"nameWithOwner": nameWithOwner,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}
		case strings.Contains(body.Query, "object(expression:"):
			g.codeOwnersReads++
			if g.codeOwnersStatus != 0 {
				w.WriteHeader(g.codeOwnersStatus)
				_, _ = w.Write([]byte(g.codeOwnersBody))
				return
			}
			if g.codeOwnersRefused {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
				return
			}
			repository := map[string]any{"root": map[string]any{"oid": "base"}}
			if g.noCommit {
				repository["root"] = nil
			}
			for name, value := range body.Variables {
				expression, _ := value.(string)
				commit, path, ok := strings.Cut(expression, ":")
				if !ok || name == "owner" {
					continue
				}
				if commit != "base" {
					t.Errorf("the CODEOWNERS read asks for %q, want the base's head", expression)
				}
				switch text, found := g.codeOwners[path]; {
				case found && text == "<tree>":
					repository[name] = map[string]any{"__typename": "Tree"}
				case found && text == "<no text>":
					repository[name] = map[string]any{"__typename": "Blob", "text": nil, "isTruncated": false, "isBinary": false}
				case found && text == "<truncated>":
					repository[name] = map[string]any{"__typename": "Blob", "text": "* @someone\n", "isTruncated": true, "isBinary": false}
				case found:
					repository[name] = map[string]any{"__typename": "Blob", "text": text, "isTruncated": false, "isBinary": false}
				default:
					repository[name] = nil
				}
			}
			data["repository"] = repository
		case strings.Contains(body.Query, "team(slug:"):
			t.Errorf("the window read a team's members: %s", body.Query)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			repository := map[string]any{"nameWithOwner": nameWithOwner}
			for i, n := range windowAliasNumbers(body.Variables) {
				repository[fmt.Sprintf("p%d", i)] = nil
				for _, pull := range g.pulls {
					if pull["number"] == n {
						repository[fmt.Sprintf("p%d", i)] = windowWritersPull(body.Query, pull, nil)
					}
				}
			}
			data["repository"] = repository
		default:
			t.Errorf("the pass sent a query the fake does not answer: %s", body.Query)
		}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.rulesETag != "" {
			w.Header().Set("ETag", g.rulesETag)
			if req.Header.Get("If-None-Match") == g.rulesETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		mustEncode(t, w, append([]any{map[string]any{"type": "required_status_checks",
			"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}}}, g.rules...))
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/files", func(w http.ResponseWriter, req *http.Request) {
		number, _ := strconv.Atoi(req.PathValue("number"))
		g.mu.Lock()
		slowFiles := g.slowFiles
		g.mu.Unlock()
		if slowFiles != nil {
			slowFiles(number)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.fileReads[number]++
		g.listed[fmt.Sprintf("%s/%s#%d", req.PathValue("owner"), req.PathValue("repo"), number)]++
		if g.filesRefused[number] {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		if g.filesLimited[number] {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "API rate limit exceeded"})
			return
		}
		if number == g.fileTimeoutOnce {
			g.fileTimeoutOnce = 0
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		if body, ok := g.failOnce[number]; ok {
			delete(g.failOnce, number)
			w.WriteHeader(http.StatusUnprocessableEntity)
			if _, err := w.Write(body); err != nil {
				t.Logf("write #%d's refusal: %v", number, err)
			}
			return
		}
		if body, ok := g.listing[number]; ok {
			if _, err := w.Write(body); err != nil {
				t.Logf("write #%d's files: %v", number, err)
			}
			return
		}
		if all, ok := g.paged[number]; ok {
			perPage, _ := strconv.Atoi(req.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(req.URL.Query().Get("page"))
			page = max(page, 1)
			lo, hi := min((page-1)*perPage, len(all)), min(page*perPage, len(all))
			if hi < len(all) {
				githubtest.LinkNextPage(w, req, page+1)
			}
			mustEncode(t, w, all[lo:hi])
			return
		}
		mustEncode(t, w, append([]any{}, g.files[number]...))
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, req *http.Request) {
		number, _ := strconv.Atoi(req.PathValue("number"))
		g.mu.Lock()
		slow := g.slow
		g.mu.Unlock()
		if slow != nil {
			slow()
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, pull := range g.pulls {
			if pull["number"] != number {
				continue
			}
			head := pull["headRefOid"]
			if moved, ok := g.moved[number]; ok {
				head = moved
			}
			changed, ok := g.changed[number]
			if !ok {
				changed = max(len(g.paged[number]), len(g.files[number]))
			}
			mustEncode(t, w, map[string]any{"number": number, "state": "open", "head": map[string]any{"sha": head, "ref": pull["headRefName"]},
				"base": map[string]any{"ref": pull["baseRefName"]}, "changed_files": changed})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	// Use the test's deadline for the local HTTP fixture. A real HTTP timeout under load
	// would start a retry on the reconcile's fake clock, which only the test can advance.
	client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP},
		githubapp.WithLimits(ratelimit.New(pool)),
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	r := NewWindowReconcile(pool, client, &windowTestCI{}, repos, nil)
	r.clock = clocktest.New(windowTestStart)
	return r
}

// codeOwnersPass drives the expected retry waits, runs one complete pass, and answers each
// pull request of the resulting snapshot by number.
func codeOwnersPass(t *testing.T, r *WindowReconcile, retries ...time.Duration) map[int]mergewindow.PullRequest {
	t.Helper()
	if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }, retries...); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	pulls := map[int]mergewindow.PullRequest{}
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
	}
	return pulls
}

// file is GitHub's listing of one changed file at path, renamed from previous where it is not "".
func file(path, previous string) map[string]any {
	f := map[string]any{"filename": path, "status": "modified"}
	if previous != "" {
		f["status"], f["previous_filename"] = "renamed", previous
	}
	return f
}

// sjawhar is the owner set legion's CODEOWNERS file gives the file at path.
func sjawharOwns(path string) []mergewindow.CodeOwnerSet {
	return []mergewindow.CodeOwnerSet{{Path: path, Owners: []string{"@sjawhar"}, Members: []string{"sjawhar"}}}
}

// requireOwners fails t unless p's review rules are rules and its code owners are sets, read, or
// not read where sets is nil and unread.
func requireOwners(t *testing.T, step string, p mergewindow.PullRequest, rules mergewindow.ReviewRules, sets []mergewindow.CodeOwnerSet, unread bool) {
	t.Helper()
	if p.ReviewRules != rules || !reflect.DeepEqual(p.CodeOwners, sets) || slices.Contains(p.Unread, mergewindow.UnreadCodeOwners) != unread {
		t.Fatalf("%s: #%d holds the review rules %+v and the code owners %+v, unread %q; want %+v, %+v and code owners unread %t",
			step, p.Number, p.ReviewRules, p.CodeOwners, p.Unread, rules, sets, unread)
	}
}

// A complete pass reads what the base's pull_request rules require of reviews, and, where they
// require a code owner's review, the base's CODEOWNERS file, the first of .github/CODEOWNERS,
// CODEOWNERS and docs/CODEOWNERS at the base's head, and the changed files of each pull request
// the window reads at its head and base, a renamed file under both its paths, once for each head,
// and recorded only where GitHub's pull request is at that head and base after the listing. It
// reads no team's members: a set that names a team is flagged, for GitHub's review decision, which
// each read of a pull request records at the head it answered. The window's snapshot then holds
// each pull request's sets of owners; a file or file list it could not read leaves those owners
// unread, never none, and the pass goes on, while a failed read of the file at the base a good read
// recorded keeps that read. A pass whose rules need no code owner reads none of them.
func TestWindowReconcileReadsTheCodeOwners(t *testing.T) {
	t.Parallel()
	const legion = "**/AGENTS.md @sjawhar\n**/ARCHITECTURE.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	ownedRule := codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true,
		"require_last_push_approval": false, "required_review_thread_resolution": false, "dismiss_stale_reviews_on_push": false})
	legionFiles := func() map[int][]any {
		return map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", ""), file("docs/new.md", "AGENTS.md")}}
	}

	t.Run("the owners of each change, read once for each head", func(t *testing.T) {
		t.Parallel()
		g := &codeOwnersGitHub{rules: []any{ownedRule}, rulesETag: `"rules"`, codeOwners: map[string]string{".github/CODEOWNERS": legion}, files: legionFiles()}
		r := newCodeOwnersReconcile(t, g)
		g.pulls[0]["reviewDecision"] = "APPROVED"
		pulls := codeOwnersPass(t, r)
		requireOwners(t, "first pass", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		requireOwners(t, "first pass", pulls[8], owned, sjawharOwns("AGENTS.md"), false)
		if pulls[7].ReviewDecision != "APPROVED" || pulls[8].ReviewDecision != "NONE" {
			t.Fatalf("the review decisions are %q and %q, want APPROVED as GitHub answered #7 and NONE where it answered none for #8",
				pulls[7].ReviewDecision, pulls[8].ReviewDecision)
		}
		g.mu.Lock()
		g.codeOwnersRefused = true
		g.mu.Unlock()
		pulls = codeOwnersPass(t, r)
		requireOwners(t, "a pass whose read of the file at the same base failed", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		g.mu.Lock()
		g.codeOwnersRefused = false
		g.mu.Unlock()
		g.mu.Lock()
		reads, files := g.codeOwnersReads, readCounts(g.fileReads)
		g.pulls[0]["headRefOid"] = "head-7b"
		g.files[7] = []any{file("README.md", "")}
		g.mu.Unlock()
		if reads != 2 || files != "7:1 8:1" {
			t.Fatalf("after two passes the CODEOWNERS file was read %d times and the files %s; want 2 and once for each head", reads, files)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
			t.Fatal(err)
		}
		if pulls[7] = codeOwnersPass(t, r)[7]; pulls[7].Head != "head-7b" {
			t.Fatalf("#7 is at %s after its push, want head-7b", pulls[7].Head)
		}
		requireOwners(t, "after #7's push", pulls[7], owned, nil, false)
		g.mu.Lock()
		reads7 := g.fileReads[7]
		g.mu.Unlock()
		if reads7 != 2 {
			t.Fatalf("#7's files were read %d times after its push, want 2", reads7)
		}
	})

	for _, row := range []struct {
		name   string
		g      *codeOwnersGitHub
		want   map[int][]mergewindow.CodeOwnerSet
		unread map[int]bool
		rules  mergewindow.ReviewRules
	}{
		{"the CODEOWNERS file refused", &codeOwnersGitHub{codeOwnersRefused: true}, nil, map[int]bool{7: true, 8: true}, owned},
		{"one pull request's files refused", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, filesRefused: map[int]bool{8: true}},
			map[int][]mergewindow.CodeOwnerSet{7: sjawharOwns("skills/x/SKILL.md")}, map[int]bool{8: true}, owned},
		{"a team owner", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "skills/ @acme/maintainers\n"}},
			map[int][]mergewindow.CodeOwnerSet{7: {{Path: "skills/x/SKILL.md", Owners: []string{"@acme/maintainers"}, Team: true}}}, nil, owned},
		{"a file list GitHub answers at another head", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, moved: map[int]string{8: "head-8z"}},
			map[int][]mergewindow.CodeOwnerSet{7: sjawharOwns("skills/x/SKILL.md")}, map[int]bool{8: true}, owned},
		{"the first of the three paths", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "README.md @root\n", "docs/CODEOWNERS": "README.md @docs\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@root"}, Members: []string{"root"}}}}, nil, owned},
		{"docs/CODEOWNERS alone", &codeOwnersGitHub{codeOwners: map[string]string{"docs/CODEOWNERS": "README.md @docs\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@docs"}, Members: []string{"docs"}}}}, nil, owned},
		{"no CODEOWNERS file", &codeOwnersGitHub{}, nil, nil, owned},
		{"a directory at the first path, a file at the second", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<tree>", "CODEOWNERS": "README.md @root\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@root"}, Members: []string{"root"}}}}, nil, owned},
		{"GitHub answers no commit at the base", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, noCommit: true},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"a file GitHub answers with no text", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<no text>"}},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"a file GitHub answers truncated", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<truncated>"}},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"more files than GitHub lists", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, files: map[int][]any{7: manyFiles(PullRequestFilesMost), 8: legionFiles()[8]},
			changed: map[int]int{7: PullRequestFilesMost + 1}},
			map[int][]mergewindow.CodeOwnerSet{8: sjawharOwns("AGENTS.md")}, map[int]bool{7: true}, owned},
		{"exactly as many files as GitHub lists", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, files: map[int][]any{7: manyFiles(PullRequestFilesMost), 8: legionFiles()[8]}},
			map[int][]mergewindow.CodeOwnerSet{8: sjawharOwns("AGENTS.md")}, nil, owned},
		{"no code owner rule", &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 2})}, codeOwners: map[string]string{".github/CODEOWNERS": legion}},
			nil, nil, mergewindow.ReviewRules{Approvals: 2}},
		{"two rules, the most approvals and each switch", &codeOwnersGitHub{rules: []any{
			codeOwnersRule(map[string]any{"required_approving_review_count": 2, "require_last_push_approval": true}),
			codeOwnersRule(map[string]any{"required_approving_review_count": 1, "required_review_thread_resolution": true}),
		}}, nil, nil, mergewindow.ReviewRules{Approvals: 2, LastPushApproval: true, ThreadResolution: true}},
		{"required reviewers", &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1,
			"required_reviewers": []any{map[string]any{"minimum_approvals": 0}, map[string]any{"minimum_approvals": 1}}})}},
			nil, nil, mergewindow.ReviewRules{Approvals: 1, RequiredReviewers: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := row.g
			if g.rules == nil {
				g.rules = []any{ownedRule}
			}
			if g.files == nil {
				g.files = legionFiles()
			}
			r := newCodeOwnersReconcile(t, g)
			pulls := codeOwnersPass(t, r)
			for _, n := range []int{7, 8} {
				requireOwners(t, row.name, pulls[n], row.rules, row.want[n], row.unread[n])
			}
			g.mu.Lock()
			reads, files := g.codeOwnersReads, readCounts(g.fileReads)
			g.mu.Unlock()
			if !row.rules.CodeOwners && (reads != 0 || files != "") {
				t.Fatalf("with no code owner rule the pass read the CODEOWNERS file %d times and the files %s; want neither", reads, files)
			}
		})
	}

	// GitHub's text in a failed CODEOWNERS read is kept as the read's unread with each lone carriage
	// return a line feed, one the cut splits from its line feed included, whether GitHub refuses the
	// query at a status other than 200 or names its refusal beside no data, and every other byte as
	// the read's failure holds it. The file a read finds is an exact copy of GitHub's: its path and
	// text keep their bytes, a lone carriage return in the text included.
	t.Run("GitHub's text in the CODEOWNERS read", func(t *testing.T) {
		t.Parallel()
		const head = "window GraphQL: status 502: "
		cut := strings.Repeat("a", 511)
		refused := func(status int, body string) *codeOwnersGitHub {
			return &codeOwnersGitHub{codeOwnersStatus: status, codeOwnersBody: body}
		}
		for _, row := range []struct {
			name string
			g    *codeOwnersGitHub
			want WindowCodeOwners
		}{
			{"502-interior", refused(http.StatusBadGateway, `{"message":"Bad`+"\r"+`gateway"}`),
				WindowCodeOwners{Unread: head + `{"message":"Bad` + "\n" + `gateway"}`}},
			{"502-crlf-split-by-the-cut", refused(http.StatusBadGateway, cut+"\r\ntail"),
				WindowCodeOwners{Unread: head + cut + "\n… (517 bytes)"}},
			{"502-ordinary", refused(http.StatusBadGateway, `{"message":"Bad gateway"}`),
				WindowCodeOwners{Unread: head + `{"message":"Bad gateway"}`}},
			{"502-lf", refused(http.StatusBadGateway, "Bad\ngateway"), WindowCodeOwners{Unread: head + "Bad\ngateway"}},
			{"502-crlf", refused(http.StatusBadGateway, "Bad\r\ngateway"), WindowCodeOwners{Unread: head + "Bad\r\ngateway"}},
			{"502-mixed", refused(http.StatusBadGateway, "Bad\ngate\r\nway"), WindowCodeOwners{Unread: head + "Bad\ngate\r\nway"}},
			{"502-literal-backslash-r", refused(http.StatusBadGateway, `{"message":"Bad \r gateway"}`),
				WindowCodeOwners{Unread: head + `{"message":"Bad \r gateway"}`}},
			{"refusal-beside-no-data-interior", refused(http.StatusOK, `{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not\raccessible"}]}`),
				WindowCodeOwners{Unread: "window GraphQL FORBIDDEN: Resource not\naccessible"}},
			{"file-text-with-a-lone-cr", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "README.md @root\r* @other\n"}},
				WindowCodeOwners{Path: ".github/CODEOWNERS", Content: "README.md @root\r* @other\n"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				row.g.rules, row.g.files = []any{ownedRule}, legionFiles()
				r := newCodeOwnersReconcile(t, row.g)
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass failed: %v", err)
				}
				read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
				if err != nil {
					t.Fatalf("read the window: %v", err)
				}
				if read.CodeOwners == nil || *read.CodeOwners != row.want {
					t.Errorf("the recorded read of the code owners is %q, want %q", read.CodeOwners, row.want)
				}
			})
		}
	})
}

// The review rules of a repository row an older release wrote, which holds only the columns'
// defaults, are no read: each pull request's review rules are unread until a complete read of
// this release records them. The row is made one an older release wrote by setting its
// reviews_read false and its review columns to their defaults, as the migration leaves such a row.
func TestWindowReviewRulesAnOlderReleaseWroteAreUnread(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1})}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	if _, err := r.pool.Exec(t.Context(), `
		update merge_window_repositories set reviews_read = false, required_approving_review_count = 0 where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.PullRequests) == 0 {
		t.Fatal("the window reads no pull request")
	}
	for _, p := range s.PullRequests {
		if !slices.Contains(p.Unread, mergewindow.UnreadReviewRules) {
			t.Fatalf("on a row an older release wrote #%d holds the review rules %+v, unread %q; want them unread", p.Number, p.ReviewRules, p.Unread)
		}
	}
	if pulls := codeOwnersPass(t, r); slices.Contains(pulls[7].Unread, mergewindow.UnreadReviewRules) || pulls[7].ReviewRules != (mergewindow.ReviewRules{Approvals: 1}) {
		t.Fatalf("after a complete read #7 holds the review rules %+v, unread %q; want one approval, read", pulls[7].ReviewRules, pulls[7].Unread)
	}
}

// A refresh that confirms a new approval reads that pull request's changed files where the rules
// require a code owner's review, and wakes the evaluator, so its owners are read at that refresh
// with no second complete pass. A writer's request for changes, which a review event records
// unconfirmed, leaves the reviews unread until that refresh's writers-only read returns it; the
// snapshot then names its writer.
func TestWindowRefreshReadsANewApprovalsCodeOwners(t *testing.T) {
	t.Parallel()
	const legion = "**/SKILL.md @sjawhar\nskills/ @sjawhar\n"
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": legion},
		files:      map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/y/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 9, "main")
	g.mu.Lock()
	g.pulls = append(g.pulls, windowTestPull(9, "main"))
	changes := windowTestPull(8, "main")["latestOpinionatedReviews"].(map[string]any)
	changes["nodes"] = append(changes["nodes"].([]any), map[string]any{"databaseId": 80, "state": "CHANGES_REQUESTED", "submittedAt": "2026-01-01T00:01:00Z",
		"author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-8"}})
	g.pulls[1]["latestOpinionatedReviews"] = changes
	g.mu.Unlock()
	for _, event := range []string{
		`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"9","head_sha":"head-9","author":"alice","state":"approved","review_id":"9","commit_id":"head-9","submitted_at":"2026-01-01T00:00:00Z"}`,
		`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"8","head_sha":"head-8","author":"bob","state":"changes_requested","review_id":"80","commit_id":"head-8","submitted_at":"2026-01-01T00:01:00Z"}`,
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, event); err != nil {
			t.Fatal(err)
		}
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.PullRequests {
		if p.Number == 8 && !slices.Contains(p.Unread, mergewindow.UnreadReviews) {
			t.Fatalf("before the refresh #8's reviews are read %q, want unread while bob's request for changes is unconfirmed", p.Unread)
		}
	}
	conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("the refresh failed: %v", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the refresh's file read", true)
	s, err = windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pulls := map[int]mergewindow.PullRequest{}
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
	}
	requireOwners(t, "after the refresh", pulls[9], mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, sjawharOwns("skills/y/SKILL.md"), false)
	if !slices.Equal(pulls[8].ChangesRequested, []string{"bob"}) || slices.Contains(pulls[8].Unread, mergewindow.UnreadReviews) {
		t.Fatalf("after the refresh #8 names the requests for changes %q, unread %q; want bob's, read", pulls[8].ChangesRequested, pulls[8].Unread)
	}
	g.mu.Lock()
	reads := g.fileReads[9]
	g.mu.Unlock()
	if reads != 1 {
		t.Fatalf("#9's files were read %d times, want once, at the refresh", reads)
	}
}

// The refresh's read of an approved pull request's files writes only the files table, which
// notifies nobody, so it wakes the evaluator itself: a refresh whose writers-only read recorded the
// approval has already woken it, before the files were read. Here #9's approval is recorded by a
// complete pass whose read of its files GitHub refused, and the files read alone must notify.
func TestWindowRefreshFileReadWakesTheEvaluator(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:        map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}},
		filesRefused: map[int]bool{7: true}}
	r := newCodeOwnersReconcile(t, g)
	if pulls := codeOwnersPass(t, r); !slices.Contains(pulls[7].Unread, mergewindow.UnreadCodeOwners) {
		t.Fatalf("with #7's files refused, #7 holds the unread %q, want code owners unread", pulls[7].Unread)
	}
	g.mu.Lock()
	g.filesRefused[7] = false
	g.mu.Unlock()
	conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
	if err := r.readApprovedFiles(t.Context(), windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}, []int{7}, nil, &windowPassCost{}); err != nil {
		t.Fatalf("the files read failed: %v", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the refresh's file read", true)
}

// A complete pass reads its pull requests' files after its write of merge_window_repositories
// woke the evaluator, so the pass's file reads wake it themselves, and they do so for the lists
// they recorded when the end of their time cuts them short. Here a first pass records the
// repository with every list refused; then #7's list is read at once and #8's 30 pages take ten
// seconds each, and the reads' time ends 25 s in, at #8's third page, inside #8's own bound.
func TestAPassFileReadWakesTheEvaluatorThoughItsEndCutsTheReads(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 10*time.Second, 8)
	g.mu.Lock()
	g.filesRefused = map[int]bool{7: true, 8: true}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass with every list refused failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the pass with every list refused", "acme/widgets", nil, []int{7, 8})
	g.mu.Lock()
	g.filesRefused = nil
	g.mu.Unlock()
	conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
	ctx, cancel := r.clock.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var cost windowPassCost
	if errs := r.readPassFiles(ctx, r.clock.Now(), []string{"acme/widgets"}, &cost); len(errs) != 0 || cost.filesRead != 1 || cost.filesLeft != 1 {
		t.Fatalf("the file reads whose time ended in #8's list answered %v and counted %d lists read and %d not read; want no failure, #7 read and #8 left", errs, cost.filesRead, cost.filesLeft)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the pass's file read of #7", true)
	requireSlowFilesRead(t, r, "the file reads cut at #8", "acme/widgets", []int{7}, []int{8})
}

// manyFiles is n changed files, none of them owned.
func manyFiles(n int) []any {
	files := make([]any, n)
	for i := range files {
		files[i] = file(fmt.Sprintf("generated/%04d.txt", i), "")
	}
	return files
}

// readCounts is counts as "number:count" pairs in number order.
func readCounts(counts map[int]int) string {
	var pairs []string
	for _, n := range slices.Sorted(maps.Keys(counts)) {
		pairs = append(pairs, fmt.Sprintf("%d:%d", n, counts[n]))
	}
	return strings.Join(pairs, " ")
}

// A pull request's file list is that head's answer whatever its size, so no later pass lists it
// again while the head and base stand. #8 reports a gateway timeout once, then returns a page
// past the 1 MiB bound of a single GitHub read. #10's eleven files of 1.5 MiB each pass the page
// bound (githubapp.PollResponseLimit) at 100 to a page and are read 10 to a page, the owned file on
// the second page. #9's one file passes the bound at either page size and is recorded unread at
// its head. An oversized refusal is no answer: #11's first listing is a 422 and the second pass
// reads its files.
func TestAPassAnswersEachPullRequestsFilesOnceAtItsHead(t *testing.T) {
	t.Parallel()
	page := func(name string, bytes int) []byte {
		return []byte(`[{"filename":"` + name + `","status":"modified","patch":"` + strings.Repeat("a", bytes) + `"}]`)
	}
	patch := strings.Repeat("b", 3<<19) // 1.5 MiB
	var eleven []any
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		eleven = append(eleven, map[string]any{"filename": "docs/" + name + ".txt", "status": "modified", "patch": patch})
	}
	eleven = append(eleven, map[string]any{"filename": "skills/z/SKILL.md", "status": "modified", "patch": patch})
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:      map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:           map[int][]any{7: {file("skills/x/SKILL.md", "")}, 11: {file("skills/w/SKILL.md", "")}},
		listing:         map[int][]byte{8: page("skills/y/SKILL.md", 2<<20), 9: page("big.txt", githubapp.PollResponseLimit)},
		paged:           map[int][]any{10: eleven},
		failOnce:        map[int][]byte{11: []byte(strings.Repeat("c", githubapp.PollResponseLimit+1))},
		fileTimeoutOnce: 8,
	}
	r := newCodeOwnersReconcile(t, g)
	g.mu.Lock()
	for _, n := range []int{9, 10, 11} {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.mu.Unlock()
	codeOwnersPass(t, r, githubPageRetryWait)
	// The oversized refusal is no answer: one listing of #11, no retry at 10 a page, no record.
	g.mu.Lock()
	refusedReads := g.fileReads[11]
	g.mu.Unlock()
	var recorded bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select from pull_request_window_files where repo = 'acme/widgets' and number = 11)`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if refusedReads != 1 || recorded {
		t.Fatalf("after the first pass #11 was listed %d times and recorded %t; want one listing and no record", refusedReads, recorded)
	}
	pulls := codeOwnersPass(t, r)
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "#7", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
	requireOwners(t, "#8, whose page passes 1 MiB", pulls[8], owned, sjawharOwns("skills/y/SKILL.md"), false)
	requireOwners(t, "#9, whose one file passes the bound", pulls[9], owned, nil, true)
	requireOwners(t, "#10, whose page of 100 passes the bound", pulls[10], owned, sjawharOwns("skills/z/SKILL.md"), false)
	requireOwners(t, "#11, after an oversized refusal", pulls[11], owned, sjawharOwns("skills/w/SKILL.md"), false)
	g.mu.Lock()
	listed := readCounts(g.fileReads)
	g.mu.Unlock()
	// #9: a page of 100 and a page of 10, both past the bound, on the first pass alone. #10: the
	// page of 100, then two pages of 10. #11: the refusal, then its files on the second pass.
	if listed != "7:1 8:2 9:2 10:3 11:2" {
		t.Fatalf("over two passes the files were listed %s; want 7:1 8:2 9:2 10:3 11:2", listed)
	}
	var why string
	if err := r.pool.QueryRow(t.Context(), `select unread from pull_request_window_files where repo = 'acme/widgets' and number = 9 and head_sha = 'head-9'`).Scan(&why); err != nil {
		t.Fatalf("#9's files: %v; want a row recorded unread at head-9", err)
	}
	if !strings.Contains(why, fmt.Sprint(githubapp.PollResponseLimit)) {
		t.Fatalf("#9's files are recorded unread for %q; want the bound its page passed named", why)
	}
}

// A pull request that carries a merge group's change lists about 3,000 changed files, 30 pages of
// GitHub's file list (on 2026-12-20, #10652 of cybermonklabs/legion listed 2,992). A pass lists
// those pages once for each head and base: a second pass at the same head lists none of them, and
// a push lists all 30 again. The owned file is on the last page, so the owners read show the whole
// list was read.
func TestAPassListsThirtyPagesOfFilesOnceForEachHead(t *testing.T) {
	t.Parallel()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files: map[int][]any{8: {file("README.md", "")}},
		paged: map[int][]any{7: append(manyFiles(2969), file("skills/x/SKILL.md", ""))}}
	r := newCodeOwnersReconcile(t, g)
	pages := func() int {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.fileReads[7]
	}
	requireOwners(t, "the first pass", codeOwnersPass(t, r)[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
	if listed := pages(); listed != 30 {
		t.Fatalf("the first pass listed %d pages of #7's files, want all 30", listed)
	}
	requireOwners(t, "a second pass at the same head", codeOwnersPass(t, r)[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
	if listed := pages(); listed != 30 {
		t.Fatalf("a second pass at #7's same head and base listed %d more pages of its files, want none", listed-30)
	}
	g.mu.Lock()
	g.pulls[0]["headRefOid"] = "head-7b"
	g.mu.Unlock()
	if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "the pass after #7's push", codeOwnersPass(t, r)[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
	if listed := pages(); listed != 60 {
		t.Fatalf("the pass after #7's push listed %d pages of its files, want all 30 again", listed-30)
	}
}

// GitHub lists 3,000 entries of a pull request's files at most (PullRequestFilesMost), so a list
// of 3,000 is whole only where GitHub's count of its changed files (changed_files) is the number
// of distinct files it names. #7 lists 3,000 entries over 30 pages. With no count, a smaller one,
// or a list that names a file twice, the read is no answer: no list is stored at #7's head, its
// failure is, and a pass at the same head once GitHub counts 3,000 and lists each file once lists
// all 30 pages again and stores the 3,000 paths whole. With a count above 3,000 the list is stored
// unread at #7's head, no failure is stored, and a second pass at that head lists none of its
// pages. Fails where the count is not compared at the cap, where a list with no count or a smaller
// one is stored, where it is compared with the entries rather than the files they name, where a
// list that names a file twice is stored whole, and where such a list is stored unread.
func TestAListOfThreeThousandFilesIsWholeOnlyWhereGitHubCountsAsMany(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		listed  []any
		changed int
		unread  string // #7's list as stored unread, "" for a read that is no answer
	}{
		{"no count", manyFiles(PullRequestFilesMost), 0, ""},
		{"a smaller count", manyFiles(PullRequestFilesMost), PullRequestFilesMost - 1, ""},
		{"a larger count", manyFiles(PullRequestFilesMost), PullRequestFilesMost + 1, "GitHub lists 3000 of its 3001 files, the most it lists"},
		{"one file listed twice", append(manyFiles(PullRequestFilesMost-1), file("generated/0000.txt", "")), PullRequestFilesMost, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
				files: map[int][]any{8: {file("README.md", "")}}, paged: map[int][]any{7: row.listed}, changed: map[int]int{7: row.changed}}
			r := newCodeOwnersReconcile(t, g)
			pages := func() int {
				g.mu.Lock()
				defer g.mu.Unlock()
				return g.fileReads[7]
			}
			// stored is #7's list rows at head-7, the paths and the unread text of one, and its failure rows.
			stored := func() (lists, paths int, unread string, failures int) {
				t.Helper()
				if err := r.pool.QueryRow(t.Context(), `
					select count(*), coalesce(max(cardinality(files)), 0), coalesce(max(unread), ''),
						(select count(*) from merge_window_file_failures where repo = 'acme/widgets' and number = 7)
					from pull_request_window_files where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).
					Scan(&lists, &paths, &unread, &failures); err != nil {
					t.Fatal(err)
				}
				return lists, paths, unread, failures
			}
			codeOwnersPass(t, r)
			if row.unread == "" {
				if lists, _, unread, failures := stored(); lists != 0 || failures != 1 {
					t.Fatalf("with GitHub's count %d, the pass stored %d lists of #7 (unread %q) and %d failures; want none and one", row.changed, lists, unread, failures)
				}
				g.mu.Lock()
				g.changed[7] = PullRequestFilesMost
				g.paged[7] = manyFiles(PullRequestFilesMost)
				g.mu.Unlock()
				codeOwnersPass(t, r)
				if lists, paths, unread, _ := stored(); lists != 1 || paths != PullRequestFilesMost || unread != "" || pages() != 60 {
					t.Fatalf("once GitHub counts 3,000, the pass at the same head stored %d lists of #7, %d paths, unread %q, over %d pages in all; want one whole list of 3000 paths, over 60 pages",
						lists, paths, unread, pages())
				}
				return
			}
			codeOwnersPass(t, r)
			if lists, paths, unread, failures := stored(); lists != 1 || paths != 0 || unread != row.unread || failures != 0 || pages() != 30 {
				t.Fatalf("over two passes at one head #7's list was stored %d times with %d paths, unread %q, beside %d failures, over %d pages; want once, unread %q, no failure, over 30 pages",
					lists, paths, unread, failures, pages(), row.unread)
			}
		})
	}
}

// everyVerdict is #n's verdict in the snapshot a repository whose merge bot is on judges
// (LoadEveryWindowSnapshot), under the bot's head rule.
func everyVerdict(t *testing.T, r *WindowReconcile, n int) mergewindow.PullRequestVerdict {
	t.Helper()
	s, err := windowAttributor().LoadEveryWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.BotHeadChecks = true
	for _, head := range mergewindow.Evaluate(s, nil).Heads {
		for _, p := range head.PullRequests {
			if p.Number == n {
				return p
			}
		}
	}
	t.Fatalf("no verdict for #%d", n)
	return mergewindow.PullRequestVerdict{}
}

// A pull request that lands on a trunk other than the default branch holds no pull request that
// lands on the default branch, so the verdict of such a pull request names no unread fact of it.
// #7 lands on main, approved, its files read. #8 targets release outside a stack, so a complete
// pass never reads its files: only the every-pull-request snapshot sees it, through unapproved #9,
// whose stack says it lands on main through branch-8. Fails where an unread pull request holds
// others whatever its trunk: #7 is Not judged on the code owners of #8.
func TestAnUnreadPullRequestOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 9, 0)
	r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake)}
	g.files[7] = []any{file("README.md", "")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`update pull_request_heads set checked_at = clock_timestamp() where number = 7`,
		`update pull_request_heads set base_ref = case number when 8 then 'release' else 'branch-8' end where number in (8, 9)`,
		`update pull_request_window_facts set stack_head = 'head-8', stack_base = 'release', stack_number = null, stack_base_ref = null where number = 8`,
		`update pull_request_window_facts set stack_head = 'head-9', stack_base = 'branch-8', stack_number = 33, stack_base_ref = 'main' where number = 9`,
		`delete from pull_request_reviews where number = 9`,
		`delete from pull_request_window_files where number in (8, 9)`,
	} {
		if _, err := r.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, picked, _, err := r.passFileHeads(t.Context(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(picked, func(h PullRequestHead) bool { return h.Number == 8 }) {
		t.Fatalf("a complete pass would read #8's files (%v); the case needs a layer only the every-pull-request snapshot sees", picked)
	}
	v := everyVerdict(t, r, 7)
	if slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.Contains(fact, "#8") }) {
		t.Fatalf("#7, its files read, is %v on %v: #8 lands on release and holds nothing on main", v.Kind, v.Unread)
	}
}

// Rewriting or replacing a base can change the file list without a push to the pull request's head.
func TestAForcedBasePushReadsTheMatchingFileListOnce(t *testing.T) {
	t.Parallel()
	const repo, sibling, base = "acme/widgets", "acme/other", "stack/base"
	const path = "skills/new/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	for _, tc := range []struct {
		name, ref, before, after string
		forced                   any
		want                     int
	}{
		{"forced base", "refs/heads/" + base, "a", "b", true, 2},
		{"base deletion", "refs/heads/" + base, "a", "0", false, 2},
		{"base creation", "refs/heads/" + base, "0", "b", false, 2},
		{"SHA-256 base deletion", "refs/heads/" + base, strings.Repeat("a", 64), strings.Repeat("0", 64), false, 2},
		{"SHA-256 base creation", "refs/heads/" + base, strings.Repeat("0", 64), strings.Repeat("b", 64), false, 2},
		{"ordinary base", "refs/heads/" + base, "a", "b", false, 1},
		{"late legacy base push", "refs/heads/" + base, "a", "b", nil, 2},
		{"legacy nonmoving notification", "refs/heads/" + base, "a", "a", nil, 1},
		{"forced unrelated", "refs/heads/other", "a", "b", true, 1},
		{"forced case-distinct branch", "refs/heads/Stack/base", "a", "b", true, 1},
		{"forced matching tag", "refs/tags/" + base, "a", "b", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
			r := newCodeOwnersReconcileOf(t, g, repo, sibling)
			for _, name := range []string{repo, sibling} {
				seedWindowHead(t, t.Context(), r.pool, name, 9, base)
			}
			target := windowTestPull(9, base)
			target["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
			g.pulls = append(g.pulls, target)
			requireOwners(t, "initial files", codeOwnersPass(t, r)[9], owned, nil, false)
			g.mu.Lock()
			g.files = map[int][]any{9: {file(path, "")}, 7: {file(path, "")}}
			g.mu.Unlock()
			var pushedAt time.Time
			if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&pushedAt); err != nil {
				t.Fatal(err)
			}
			applyPush := func(delivery, before, after string, at time.Time) bool {
				t.Helper()
				if len(before) == 1 {
					before = strings.Repeat(before, 40)
				}
				if len(after) == 1 {
					after = strings.Repeat(after, 40)
				}
				push := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "push", Delivery: delivery, Body: map[string]any{
					"ref": tc.ref, "before": before, "after": after, "forced": tc.forced,
					"repository": map[string]any{"full_name": repo, "name": "widgets", "owner": map[string]any{"login": "acme"}, "pushed_at": at.Format(time.RFC3339Nano)},
				}})
				wrote, err := RecordWindowEnvelope(withDeliveryID(t.Context(), delivery), r.pool, []string{repo, sibling}, push.Payload)
				if err != nil {
					t.Fatal(err)
				}
				return wrote
			}
			counts := func(step string, want int) {
				t.Helper()
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.listed[repo+"#9"] != want || g.listed[sibling+"#9"] != 1 || g.listed[repo+"#7"] != 1 || g.listed[repo+"#8"] != 1 {
					t.Fatalf("%s: read #9 %d times, want %d; read sibling #9, #7 and #8 %d, %d and %d times, want one each",
						step, g.listed[repo+"#9"], want, g.listed[sibling+"#9"], g.listed[repo+"#7"], g.listed[repo+"#8"])
				}
			}
			if wrote := applyPush("base-push", tc.before, tc.after, pushedAt); tc.name == "forced unrelated" && !wrote {
				t.Fatal("recording a move without notifying an evaluator did not report the saved mark")
			}
			snapshot := codeOwnersPass(t, r)
			counts("first pass after push", tc.want)
			var wantOwners []mergewindow.CodeOwnerSet
			if tc.want == 2 {
				wantOwners = sjawharOwns(path)
			}
			requireOwners(t, "after push", snapshot[9], owned, wantOwners, false)
			requireOwners(t, "on another base", snapshot[7], owned, nil, false)
			want := tc.want
			if tc.forced == true && want == 2 {
				applyPush("same-fields-new-delivery", tc.before, tc.after, pushedAt)
				codeOwnersPass(t, r)
				want++
				counts("after the same timed fields on a distinct delivery", want)
				applyPush("second-base-push", "b", "c", pushedAt)
				codeOwnersPass(t, r)
				want++
				counts("after a second push in the same second", want)
				applyPush("", "b", "c", pushedAt)
				codeOwnersPass(t, r)
				want++
				counts("after a raw push with no delivery identity", want)
				applyPush("older-push", "d", "e", pushedAt.Add(-time.Minute))
				codeOwnersPass(t, r)
				counts("after an older push with a different tip", want)
			}
			if applyPush("base-push", tc.before, tc.after, pushedAt) {
				t.Fatal("a replay reported a second write")
			}
			codeOwnersPass(t, r)
			counts("after a replay", want)
		})
	}
}

func TestBootstrapSharesARequestBudgetBetweenPassAndApprovalRefresh(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	backlog := make([]int, 0, 20)
	for n := 20; n < 40; n++ {
		backlog = append(backlog, n)
		seedWindowHead(t, ctx, r.pool, repo, n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	codeOwnersPass(t, r)
	migrateSavedWindowLists(t, r.pool)
	// A live mark must not release older rows from the shared catch-up allowance.
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","forced":"true","after":"replacement"}`); err != nil {
		t.Fatal(err)
	}
	// The 20 pull requests cost 20 pages and a confirmation each, above the catch-up budget.
	pageFiles := make([]any, 2000)
	for i := range pageFiles {
		pageFiles[i] = file(fmt.Sprintf("docs/file-%d", i), "")
	}
	var confirmed atomic.Int32
	g.mu.Lock()
	g.paged = map[int][]any{}
	for _, n := range backlog {
		g.paged[n] = pageFiles
	}
	clear(g.fileReads)
	g.slow = func() { confirmed.Add(1) }
	g.mu.Unlock()
	refresh := NewWindowReconcile(r.pool, r.github, &windowTestCI{}, []string{repo}, nil)
	refresh.clock = clocktest.New(windowTestStart)
	target, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Pass(ctx) }()
	refreshErr := refresh.readApprovedFiles(ctx, target, backlog, nil, &windowPassCost{})
	if err := errors.Join(refreshErr, <-done); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	pages := 0
	for _, count := range g.fileReads {
		pages += count
	}
	g.mu.Unlock()
	if attempts := pages + int(confirmed.Load()); attempts != 360 {
		t.Fatalf("catch-up sent %d file pages and confirmations across both callers, want 360", attempts)
	}
	waiting := func() int {
		t.Helper()
		var count int
		if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_files f
			where not exists (select from merge_window_current_file_lists current where current.repo = f.repo and current.number = f.number)`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	held := waiting()
	if held == 0 || held >= len(backlog) {
		t.Fatalf("expected a partially serviced, still-unread backlog, got %d lists waiting", held)
	}
	t.Logf("both callers spent exactly 360 requests; %d saved lists stayed unread", held)
	seedWindowHead(t, ctx, r.pool, repo, 100, "main")
	g.mu.Lock()
	g.pulls = append(g.pulls, windowTestPull(100, "main"))
	g.files = map[int][]any{100: {file("skills/new/SKILL.md", "")}}
	g.mu.Unlock()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "new head while the catch-up is held", codeOwnersPass(t, r)[100], owned, sjawharOwns("skills/new/SKILL.md"), false)
	if got := waiting(); got != held {
		t.Fatalf("exhausted allowance released %d lists", held-got)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_file_bootstrap_budget
		set last_admitted_at = clock_timestamp() - interval '1 hour 1 second'`); err != nil {
		t.Fatal(err)
	}
	codeOwnersPass(t, r)
	if got := waiting(); got != 0 {
		t.Fatalf("after the allowance reopens, %d lists are still unread", got)
	}
}

func TestAQueuedBootstrapReadSkipsTheListAnotherCallerRepaired(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	migrateSavedWindowLists(t, r.pool)
	target, heads, _, err := r.passFileHeads(ctx, repo)
	if err != nil || len(heads) != 2 {
		t.Fatalf("the scheduler chose %d lists with error %v, want two", len(heads), err)
	}
	if err := r.readApprovedFiles(ctx, target, []int{7}, nil, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	if err := r.readHeadsFiles(ctx, target, heads, nil, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[7] != 2 || g.fileReads[8] != 2 {
		t.Fatalf("the already-repaired and pending lists were read %d and %d times, want two each", g.fileReads[7], g.fileReads[8])
	}
}

func TestNewHeadsAreChosenBeforeTheBootstrapBacklog(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	for number := 20; number <= 120; number++ {
		seedWindowHead(t, ctx, r.pool, repo, number, "main")
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		select repo, number, head_sha, base_ref, '{}', '', clock_timestamp()
		from pull_request_heads where repo = $1 and number between 20 and 119`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		select repo, number, 'alice', number, 'APPROVED', head_sha, clock_timestamp(), true
		from pull_request_heads where repo = $1 and number >= 20`, repo); err != nil {
		t.Fatal(err)
	}
	migrateSavedWindowLists(t, r.pool)
	_, heads, _, err := r.passFileHeads(ctx, repo)
	if err != nil || len(heads) != 100 {
		t.Fatalf("chosen heads = %d, err = %v; want 100", len(heads), err)
	}
	if got := heads[0].Number; got != 120 {
		t.Fatalf("the first request is #%d; want new head #120 before the backlog", got)
	}
}

func TestOrdinaryFilesAreReadBeforeAnotherRepositorysCatchUp(t *testing.T) {
	t.Parallel()
	for _, refresh := range []bool{false, true} {
		name := "pass"
		if refresh {
			name = "approval-refresh"
		}
		t.Run(name, func(t *testing.T) {
			const early, later = "acme/early", "acme/later"
			g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}}
			r := newCodeOwnersReconcileOf(t, g, early, later)
			ctx := t.Context()
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			migrateSavedWindowLists(t, r.pool)
			if _, err := r.pool.Exec(ctx, `delete from pull_request_window_files where repo = $1 and number = 7`, later); err != nil {
				t.Fatal(err)
			}
			if refresh {
				if _, err := r.pool.Exec(ctx, `
					update pull_request_reviews set write_access = false
					where repo in ($1, $2) and state = 'APPROVED'`, early, later); err != nil {
					t.Fatal(err)
				}
			}
			fake := r.clock.(*clocktest.Fake)
			g.slowFiles = func(int) { fake.Advance(20 * time.Second) }
			bounded, cancel := r.clock.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			if refresh {
				_ = r.Refresh(bounded)
			} else {
				_ = r.readPassFiles(bounded, r.clock.Now(), []string{early, later}, &windowPassCost{})
			}
			var current bool
			if err := r.pool.QueryRow(ctx, `select exists (select from merge_window_current_file_lists
				where repo = $1 and number = 7)`, later).Scan(&current); err != nil {
				t.Fatal(err)
			}
			if !current {
				t.Fatal("the later repository's ordinary list did not finish before catch-up spent the shared deadline")
			}
		})
	}
}

func migrateSavedWindowLists(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		drop view merge_window_current_file_lists;
		drop table merge_window_base_force_pushes;
		drop table if exists merge_window_file_bootstrap_budget;
		delete from schema_migrations where version = 20261222175400`); err != nil {
		t.Fatal(err)
	}
	if err := (&store.Store{Pool: pool}).Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFlaglessPushAfterBootstrapUsesTheSharedAllowance(t *testing.T) {
	t.Parallel()
	const repo, path = "acme/widgets", "skills/new/SKILL.md"
	ctx := t.Context()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	migrateSavedWindowLists(t, r.pool)
	requireOwners(t, "after the bootstrap recovered the old list", codeOwnersPass(t, r)[7], owned, nil, false)
	exhaust := func() {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `
			update merge_window_file_bootstrap_budget set used = 360, last_admitted_at = clock_timestamp()`); err != nil {
			t.Fatal(err)
		}
	}
	push := func(delivery, payload string) {
		t.Helper()
		if wrote, err := RecordWindowEnvelope(withDeliveryID(ctx, delivery), r.pool, []string{repo}, payload); err != nil || !wrote {
			t.Fatalf("record %s: wrote %v, %v", delivery, wrote, err)
		}
	}
	exhaust()
	g.mu.Lock()
	g.files = map[int][]any{7: {file(path, "")}}
	g.mu.Unlock()
	push("old-listener", `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"a","after":"b"}`)
	requireOwners(t, "after a flagless push with no allowance", codeOwnersPass(t, r)[7], owned, nil, true)
	g.mu.Lock()
	reads := g.fileReads[7]
	g.mu.Unlock()
	if reads != 2 {
		t.Fatalf("the flagless push bypassed the allowance: read #7 %d times, want the two earlier reads", reads)
	}
	push("new-listener", `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"b","after":"c","forced":"true"}`)
	requireOwners(t, "after a known force push with no allowance", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
	g.mu.Lock()
	g.files = nil
	g.mu.Unlock()
	push("old-listener-again", `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"c","after":"b"}`)
	requireOwners(t, "after a second flagless push with no allowance", codeOwnersPass(t, r)[7], owned, nil, true)
	if _, err := r.pool.Exec(ctx, `
		update merge_window_file_bootstrap_budget set last_admitted_at = clock_timestamp() - interval '1 hour 1 second'`); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after allowance reopens", codeOwnersPass(t, r)[7], owned, nil, false)
}

// A delayed envelope can arrive after the first post-upgrade repair.
func TestABasePushInTheBootstrapSecondFencesAListing(t *testing.T) {
	t.Parallel()
	const repo, path = "acme/widgets", "skills/new/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	requireOwners(t, "before upgrading", codeOwnersPass(t, r)[7], owned, nil, false)
	migrateSavedWindowLists(t, r.pool)
	var at time.Time
	if err := r.pool.QueryRow(t.Context(), `
		select date_trunc('second', invalidated_at) from merge_window_base_force_pushes
		where repo = $1 and base_ref = 'main'`, repo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after recovering the pre-upgrade list", codeOwnersPass(t, r)[7], owned, nil, false)
	ctx := t.Context()
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, r.pool, deliveryTestLeases(t, r.pool), r.github,
		events.NewBroker(), loadedSettingsCache(t, ctx, r.pool), NewAttributor())
	in.windowRepos = []string{repo}
	startIntake(t, in)
	awaitBoundDurable(t, client)
	push := func(delivery, before, after string, forced any, pushedAt string, files []any) {
		t.Helper()
		g.mu.Lock()
		g.files = map[int][]any{7: files}
		g.mu.Unlock()
		envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
			Event: "push", Delivery: delivery, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
			Body: map[string]any{
				"ref": "refs/heads/main", "before": strings.Repeat(before, 40), "after": strings.Repeat(after, 40), "forced": forced,
				"repository": map[string]any{"full_name": repo, "name": "widgets", "owner": map[string]any{"login": "acme"}, "pushed_at": pushedAt},
			}})
		if err := client.Publish(envelope); err != nil {
			t.Fatal(err)
		}
		awaitAcknowledged(t, client)
	}
	atGitHub := at.Format(time.RFC3339)
	push("equal-second-move", "a", "b", true, atGitHub, []any{file(path, "")})
	requireOwners(t, "after the equal-second push arrives", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
	push("old-listener-move", "b", "c", nil, "", nil)
	requireOwners(t, "after the untimed legacy envelope arrives", codeOwnersPass(t, r)[7], owned, nil, false)
	push("return-in-same-second", "c", "b", true, atGitHub, []any{file(path, "")})
	requireOwners(t, "after a distinct same-second return to the timed tip", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
	push("next-timed-move", "b", "d", true, atGitHub, []any{file(path, "")})
	requireOwners(t, "after another timed push", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
	push("ordinary-move", "d", "e", false, atGitHub, nil)
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_files where repo = $1 and number = 7`, repo); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "a listing taken on the advanced base", codeOwnersPass(t, r)[7], owned, nil, false)
	push("legacy-rollback", "e", "d", nil, "", []any{file(path, "")})
	requireOwners(t, "after an untimed rollback to a previously marked tip", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
}

// A pre-push listing that answers late cannot satisfy the new read.
func TestAForcedBasePushFencesAListingInFlight(t *testing.T) {
	t.Parallel()
	const repo, base = "acme/widgets", "stack/base"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	seedWindowHead(t, t.Context(), r.pool, repo, 9, base)
	target := windowTestPull(9, base)
	target["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
	g.pulls = append(g.pulls, target)
	forced := make(chan error, 1)
	retarget := func(to string) error {
		return UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: repo, Number: 9, HeadSHA: "head-9", HeadRef: "branch-9", BaseRef: to, State: "open",
		})
	}
	recordForce := sync.OnceFunc(func() {
		var pushErr error
		defer func() { forced <- pushErr }()
		if pushErr = retarget("main"); pushErr != nil {
			return
		}
		var at time.Time
		if pushErr = r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); pushErr != nil {
			return
		}
		payload := fmt.Sprintf(`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/stack/base","before":"%s","after":"%s","forced":"true","pushed_at":%q}`,
			strings.Repeat("a", 40), strings.Repeat("b", 40), at.Format(time.RFC3339Nano))
		if _, pushErr = RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, payload); pushErr != nil {
			return
		}
		pushErr = retarget(base)
	})
	g.slowFiles = func(number int) {
		if number == 9 {
			recordForce()
		}
	}
	after := codeOwnersPass(t, r)
	select {
	case err := <-forced:
		if err != nil {
			t.Fatalf("record force push during listing: %v", err)
		}
	default:
		t.Fatal("the file listing did not trigger the force push")
	}
	requireOwners(t, "listing that started before the force push", after[9], owned, nil, true)
	g.mu.Lock()
	g.files = map[int][]any{9: {file("skills/new/SKILL.md", "")}}
	g.mu.Unlock()
	requireOwners(t, "next pass", codeOwnersPass(t, r)[9], owned, sjawharOwns("skills/new/SKILL.md"), false)
	codeOwnersPass(t, r)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[9] != 2 {
		t.Fatalf("listed #9 %d times; want old listing and exactly one read after the force push", g.fileReads[9])
	}
}

// An approval refresh must read the same stale lists that the evaluator rejects.
func TestApprovalRefreshReadsAFileListInvalidatedByAForcePush(t *testing.T) {
	t.Parallel()
	const repo, path = "acme/widgets", "skills/new/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	requireOwners(t, "before the force push", codeOwnersPass(t, r)[7], owned, nil, false)
	g.mu.Lock()
	g.files = map[int][]any{7: {file(path, "")}}
	g.mu.Unlock()
	payload := fmt.Sprintf(`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"%s","after":"%s","forced":"true"}`,
		strings.Repeat("a", 40), strings.Repeat("b", 40))
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, payload); err != nil {
		t.Fatal(err)
	}
	target, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.readApprovedFiles(t.Context(), target, []int{7}, nil, &windowPassCost{}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pulls := map[int]mergewindow.PullRequest{}
	for _, p := range snapshot.PullRequests {
		pulls[p.Number] = p
	}
	requireOwners(t, "after approval refresh", pulls[7], owned, sjawharOwns(path), false)
	requireOwners(t, "waiting for a complete pass", pulls[8], owned, nil, true)
	codeOwnersPass(t, r)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fileReads[7] != 2 || g.fileReads[8] != 2 {
		t.Fatalf("file listings for #7 and #8 = %d and %d; want one original read and one reread each", g.fileReads[7], g.fileReads[8])
	}
}
