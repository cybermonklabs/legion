package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// codeOwnersGitHub is a fake of what a complete pass and a refresh read of each repository of the
// reconcile: an empty merge queue at base, the open pull requests pulls, as the list and a direct
// read answer them, the branch's rules, each CODEOWNERS file by its path at any commit, each pull
// request's files (its whole body listing names where it names one; paged, per_page to a page with
// a next link, where paged names it; first a 422 with failOnce's body where failOnce names one), and
// each pull request itself, at the head moved names where it names one. slow, when set, runs as
// each REST read of a pull request arrives, outside the fake's lock: the place such a read takes its
// time on the reconcile's clock. It counts the reads of the CODEOWNERS files and of each pull
// request's files, by number and by repository and number, keeps the order of the files' reads
// (listings), and fails a read of a team's members, which the window never makes. Every repository
// answers the same pull requests.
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
	fileReads         map[int]int
	listed            map[string]int // reads of each pull request's files, by "owner/repo#number"
	listings          []string       // the reads of the files, by "owner/repo#number", in their order
	listing           map[int][]byte
	paged             map[int][]any
	failOnce          map[int][]byte
	moved             map[int]string
	noCommit          bool
	slow              func()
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
		defer g.mu.Unlock()
		g.fileReads[number]++
		key := fmt.Sprintf("%s/%s#%d", req.PathValue("owner"), req.PathValue("repo"), number)
		g.listed[key]++
		g.listings = append(g.listings, key)
		if g.filesRefused[number] {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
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
				q := req.URL.Query()
				q.Set("page", strconv.Itoa(page+1))
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, req.Host, req.URL.Path, q.Encode()))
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
			mustEncode(t, w, map[string]any{"number": number, "state": "open", "head": map[string]any{"sha": head, "ref": pull["headRefName"]},
				"base": map[string]any{"ref": pull["baseRefName"]}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP}, githubapp.WithLimits(ratelimit.New(pool)))
	r := NewWindowReconcile(pool, client, &windowTestCI{}, repos, nil)
	r.clock = clocktest.New(windowTestStart)
	return r
}

// codeOwnersPass runs one complete pass of r and answers each pull request of the window's
// snapshot after it, by number.
func codeOwnersPass(t *testing.T, r *WindowReconcile) map[int]mergewindow.PullRequest {
	t.Helper()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	return codeOwnersSnapshot(t, r)
}

// codeOwnersSnapshot answers each pull request of the window's snapshot, by number.
func codeOwnersSnapshot(t *testing.T, r *WindowReconcile) map[int]mergewindow.PullRequest {
	t.Helper()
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

// codeOwnersListed answers the pull requests whose files g listed since it last answered, by
// "owner/repo#number", in the order it listed them.
func codeOwnersListed(g *codeOwnersGitHub) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	listed := g.listings
	g.listings = nil
	return listed
}

// listedIn is numbers of repo as codeOwnersListed answers them.
func listedIn(repo string, numbers ...int) []string {
	listed := make([]string, len(numbers))
	for i, n := range numbers {
		listed[i] = fmt.Sprintf("%s#%d", repo, n)
	}
	return listed
}

// stackedCodeOwnersReconcile is newCodeOwnersReconcile's reconcile with #9 open too, stacked on
// stack-base, a branch no pull request of the window heads, whose stack's trunk is main.
func stackedCodeOwnersReconcile(t *testing.T, g *codeOwnersGitHub) *WindowReconcile {
	t.Helper()
	r := newCodeOwnersReconcile(t, g)
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 9, "stack-base")
	stacked := windowTestPull(9, "stack-base")
	stacked["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
	g.mu.Lock()
	g.pulls = append(g.pulls, stacked)
	g.mu.Unlock()
	return r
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
		{"more files than GitHub lists", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, files: map[int][]any{7: manyFiles(PullRequestFilesMost), 8: legionFiles()[8]}},
			map[int][]mergewindow.CodeOwnerSet{8: sjawharOwns("AGENTS.md")}, map[int]bool{7: true}, owned},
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
	if err := r.readApprovedFiles(t.Context(), windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}, []int{7}); err != nil {
		t.Fatalf("the files read failed: %v", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the refresh's file read", true)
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
// again while the head and base stand and the row is younger than windowFilesMaxAge: #8's page
// holds one file with a 2 MiB patch, past the 1 MiB bound of a single GitHub read, and is read
// whole; #10's eleven files of 1.5 MiB each pass the page bound (githubapp.PollResponseLimit) at
// 100 to a page and are read 10 to a page, the owned file on the second page; #9's one file passes
// the bound at either page size and is recorded unread at its head, with that bound as its reason.
// A refusal past the bound is no answer: #11's first listing is an oversized 422 and the second
// pass reads its files. Fails at the commit before this change: #8, #9 and #10 are each refused at
// 1 MiB, recorded nowhere, and listed again on the second pass.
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
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}, 11: {file("skills/w/SKILL.md", "")}},
		listing:    map[int][]byte{8: page("skills/y/SKILL.md", 2<<20), 9: page("big.txt", githubapp.PollResponseLimit)},
		paged:      map[int][]any{10: eleven},
		failOnce:   map[int][]byte{11: []byte(strings.Repeat("c", githubapp.PollResponseLimit+1))}}
	r := newCodeOwnersReconcile(t, g)
	g.mu.Lock()
	for _, n := range []int{9, 10, 11} {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.mu.Unlock()
	codeOwnersPass(t, r)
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
	if listed != "7:1 8:1 9:2 10:3 11:2" {
		t.Fatalf("over two passes the files were listed %s; want 7:1 8:1 9:2 10:3 11:2", listed)
	}
	var why string
	if err := r.pool.QueryRow(t.Context(), `select unread from pull_request_window_files where repo = 'acme/widgets' and number = 9 and head_sha = 'head-9'`).Scan(&why); err != nil {
		t.Fatalf("#9's files: %v; want a row recorded unread at head-9", err)
	}
	if !strings.Contains(why, fmt.Sprint(githubapp.PollResponseLimit)) {
		t.Fatalf("#9's files are recorded unread for %q; want the bound its page passed named", why)
	}
}

// A pull request's recorded files answer only at the head and base branch its head row holds, so a
// retarget, from the pull request's event or from the head row's repair after a read of the window
// (headRow), leaves its code owners unread until its files are listed against the new base. A row
// listed on a base the pull request returns to answers again: the list is the change against that
// base's merge base at that head, which only a move of the base changes, and that waits for the
// row's age (TestAnOldFilesRowWaitsForTheListingsLeft). Here #9 moves from stack-base to main and
// back with no pass between, and the pass after lists nothing; then it moves to main, and the next
// pass lists its files against main. It passes at the commit before this change, which kept rows
// by head and base branch already.
func TestARetargetListsAPullRequestsFilesAgain(t *testing.T) {
	t.Parallel()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file("docs/a.md", "")}, 8: {file("docs/b.md", "")}, 9: {file("README.md", "")}}}
	r := stackedCodeOwnersReconcile(t, g)
	requireOwners(t, "the first pass", codeOwnersPass(t, r)[9], owned, nil, false)
	codeOwnersListed(g)
	retarget := func(base string) {
		t.Helper()
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 9, HeadSHA: "head-9", HeadRef: "branch-9", BaseRef: base, State: "open"}); err != nil {
			t.Fatal(err)
		}
	}
	retarget("main")
	requireOwners(t, "#9 retargeted to main", codeOwnersSnapshot(t, r)[9], owned, nil, true)
	retarget("stack-base")
	requireOwners(t, "#9 retargeted back to stack-base", codeOwnersSnapshot(t, r)[9], owned, nil, false)
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); len(got) != 0 {
		t.Fatalf("the pass after #9 returned to stack-base listed the files of %v; want none", got)
	}
	g.mu.Lock()
	g.pulls[2]["baseRefName"], g.pulls[2]["stack"] = "main", nil
	g.files[9] = append(g.files[9], file("skills/x/SKILL.md", ""))
	g.mu.Unlock()
	retarget("main")
	requireOwners(t, "the pass after #9's retarget to main", codeOwnersPass(t, r)[9], owned, sjawharOwns("skills/x/SKILL.md"), false)
	if got := codeOwnersListed(g); !slices.Equal(got, listedIn("acme/widgets", 9)) {
		t.Fatalf("the pass after #9's retarget to main listed the files of %v; want #9's", got)
	}
}

// A files row older than windowFilesMaxAge still answers for its head row, so the window judges its
// code owners from it, and a pass lists its files again after every repository's complete read,
// never with one of the windowFileReads listings a repository's read spends on the pull requests
// whose files are not read at its head and base. Here #7's row was read seven hours ago, as one the
// release before this change wrote may have been, and #8 to #108, 101 pull requests whose files no
// listing recorded, are more than one repository read's listings: the first pass lists #8 to #107
// and then #7, the second lists #108, and the third lists nothing.
func TestAnOldFilesRowIsListedAfterTheMissingOnes(t *testing.T) {
	t.Parallel()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	last := 8 + windowFileReads
	g.mu.Lock()
	for n := 9; n <= last; n++ {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.mu.Unlock()
	if _, err := r.pool.Exec(t.Context(), `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 7, 'head-7', 'main', '{skills/x/SKILL.md}', '', now() - interval '7 hours')`); err != nil {
		t.Fatal(err)
	}
	first := make([]int, 0, windowFileReads+1)
	for n := 8; n < last; n++ {
		first = append(first, n)
	}
	for pass, want := range [][]string{listedIn("acme/widgets", append(first, 7)...), listedIn("acme/widgets", last), nil} {
		requireOwners(t, fmt.Sprintf("pass %d", pass+1), codeOwnersPass(t, r)[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		if got := codeOwnersListed(g); !slices.Equal(got, want) {
			t.Fatalf("pass %d listed the files of %v; want %v", pass+1, got, want)
		}
	}
}

// Rows older than windowFilesMaxAge are listed again oldest first, and a younger row is not. Here,
// after #7, #8 and #9 are listed, #7's read is made seven hours old, #8's eight and #9's five; the
// window judges each from its row meanwhile, and the next pass lists #8, then #7. Fails at the
// commit before this change: no pass lists a row again while its head and base stand.
func TestOldFilesRowsAreListedAgainOldestFirst(t *testing.T) {
	t.Parallel()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	paths := map[int]string{7: "skills/x/SKILL.md", 8: "skills/y/SKILL.md", 9: "skills/z/SKILL.md"}
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file(paths[7], "")}, 8: {file(paths[8], "")}, 9: {file(paths[9], "")}}}
	r := newCodeOwnersReconcile(t, g)
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 9, "main")
	g.mu.Lock()
	g.pulls = append(g.pulls, windowTestPull(9, "main"))
	g.mu.Unlock()
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); !slices.Equal(got, listedIn("acme/widgets", 7, 8, 9)) {
		t.Fatalf("the first pass listed the files of %v; want #7's, #8's and #9's", got)
	}
	if _, err := r.pool.Exec(t.Context(), `
		update pull_request_window_files set read_at = now() - make_interval(hours => case number when 7 then 7 when 8 then 8 else 5 end)
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	pulls := codeOwnersSnapshot(t, r)
	for n, path := range paths {
		requireOwners(t, fmt.Sprintf("#%d while its row waits", n), pulls[n], owned, sjawharOwns(path), false)
	}
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); !slices.Equal(got, listedIn("acme/widgets", 8, 7)) {
		t.Fatalf("the pass after the rows aged listed the files of %v; want #8's, then #7's", got)
	}
}

// A pass lists at most windowAgedFileReads of the rows older than windowFilesMaxAge again, across
// all its repositories, the oldest first, so the time a backlog of old rows costs a pass stays
// bounded; and a list GitHub answers differently at the same head and base changes the owners the
// window judges. Here acme/widgets and acme/other each hold eight such rows, #7 to #14, aged so
// that the ten oldest alternate between them and the oldest of all is acme/other's #14, the last a
// pull request listed in number order. The next pass lists those ten, oldest first, and the pass
// after it the other six; acme/widgets' #7, whose GitHub list gains an owned file at the same
// head, holds no owner before the pass and that file's owner after it.
func TestAPassListsAtMostTenOldFilesRows(t *testing.T) {
	t.Parallel()
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	repos := []string{"acme/widgets", "acme/other"}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}, files: map[int][]any{}}
	r := newCodeOwnersReconcileOf(t, g, repos...)
	g.mu.Lock()
	for n := 7; n <= 14; n++ {
		if n > 8 {
			for _, repo := range repos {
				seedWindowHead(t, t.Context(), r.pool, repo, n, "main")
			}
			g.pulls = append(g.pulls, windowTestPull(n, "main"))
		}
		g.files[n] = []any{file(fmt.Sprintf("docs/%d.md", n), "")}
	}
	g.mu.Unlock()
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); len(got) != 16 {
		t.Fatalf("the first pass listed the files of %v; want all sixteen", got)
	}
	if _, err := r.pool.Exec(t.Context(), `
		update pull_request_window_files f set read_at = now() - make_interval(hours => aged.hours)
		from (values ('acme/other', 14, 30), ('acme/widgets', 7, 29), ('acme/other', 13, 28), ('acme/widgets', 8, 27),
			('acme/other', 12, 26), ('acme/widgets', 9, 25), ('acme/other', 11, 24), ('acme/widgets', 10, 23),
			('acme/other', 10, 22), ('acme/widgets', 11, 21), ('acme/widgets', 12, 12), ('acme/widgets', 13, 11),
			('acme/widgets', 14, 10), ('acme/other', 7, 9), ('acme/other', 8, 8), ('acme/other', 9, 7)) aged (repo, number, hours)
		where f.repo = aged.repo and f.number = aged.number`); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "acme/widgets#7 before the pass", codeOwnersSnapshot(t, r)[7], owned, nil, false)
	g.mu.Lock()
	g.files[7] = append(g.files[7], file("skills/7/SKILL.md", ""))
	g.mu.Unlock()
	want := []string{"acme/other#14", "acme/widgets#7", "acme/other#13", "acme/widgets#8", "acme/other#12",
		"acme/widgets#9", "acme/other#11", "acme/widgets#10", "acme/other#10", "acme/widgets#11"}
	requireOwners(t, "acme/widgets#7 after the pass", codeOwnersPass(t, r)[7], owned, sjawharOwns("skills/7/SKILL.md"), false)
	if got := codeOwnersListed(g); !slices.Equal(got, want) {
		t.Fatalf("the pass after the rows aged listed the files of %v; want %v", got, want)
	}
	codeOwnersPass(t, r)
	if got, want := codeOwnersListed(g), []string{"acme/widgets#12", "acme/widgets#13", "acme/widgets#14", "acme/other#7", "acme/other#8", "acme/other#9"}; !slices.Equal(got, want) {
		t.Fatalf("the next pass listed the files of %v; want %v", got, want)
	}
}

// The old rows are listed after every repository's complete read is recorded, with the time the
// pass has left: a pass whose old rows take the rest of its deadline still records both
// repositories' reads (merge_window_repositories' read_at and reviews_read), fails nothing, and
// logs the old rows' stage with the deadline that ended it. Fails at the commit before this change,
// where the first repository's read listed its old rows and the deadline ended that read before
// its record and the second repository's read altogether.
func TestAPassRecordsEveryRepositoryBeforeItsOldFilesRows(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files: map[int][]any{7: {file("docs/7.md", "")}, 8: {file("docs/8.md", "")}}}
	r := newCodeOwnersReconcileOf(t, g, repos...)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	codeOwnersPass(t, r)
	readAt := func() map[string]time.Time {
		t.Helper()
		rows, err := r.pool.Query(t.Context(), `select repo, read_at from merge_window_repositories where repo = any($1)`, repos)
		if err != nil {
			t.Fatal(err)
		}
		read := map[string]time.Time{}
		var repo string
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&repo, &at}, func() error { read[repo] = at; return nil }); err != nil {
			t.Fatal(err)
		}
		return read
	}
	before := readAt()
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_files set read_at = now() - interval '7 hours'`); err != nil {
		t.Fatal(err)
	}
	clock := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	g.slow = func() { clock.Advance(windowPassTimeout) }
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("a pass whose old rows took the rest of its deadline failed: %v", err)
	}
	after := readAt()
	for _, repo := range repos {
		if !after[repo].After(before[repo]) {
			t.Errorf("%s's complete read is recorded at %v, as before the pass (%v); want this pass's read recorded", repo, after[repo], before[repo])
		}
	}
	if read := windowReviewsRead(t, r, repos...); !read["acme/widgets"] || !read["acme/other"] {
		t.Errorf("after the pass reviews_read = %v; want both repositories read", read)
	}
	if lines := logs.Lines("dispatch: merge window old file listings"); !strings.Contains(lines, "deadline") {
		t.Errorf("the pass logged its old rows' stage as %q; want the deadline that ended it", lines)
	}
}

// A listing of an old row that fails, for a reason other than a rate limit, waits an hour before a
// pass lists that row again, so the rows behind it get their turn: the ten oldest rows' listings
// are refused, and the pass after the one that tried them lists the eleventh instead of trying the
// ten again; an hour later they are listed again. Fails at the commit before this change: every
// pass lists the same ten.
func TestAFailedOldFilesListingWaitsAnHour(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}, files: map[int][]any{}}
	r := newCodeOwnersReconcile(t, g)
	g.mu.Lock()
	for n := 7; n <= 17; n++ {
		if n > 8 {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
			g.pulls = append(g.pulls, windowTestPull(n, "main"))
		}
		g.files[n] = []any{file(fmt.Sprintf("docs/%d.md", n), "")}
	}
	g.mu.Unlock()
	codeOwnersPass(t, r)
	codeOwnersListed(g)
	// #7 is the oldest, 23 hours; #17 the youngest, 13 hours.
	if _, err := r.pool.Exec(t.Context(), `
		update pull_request_window_files set read_at = now() - make_interval(hours => (30 - number)::integer)
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	ten := listedIn("acme/widgets", 7, 8, 9, 10, 11, 12, 13, 14, 15, 16)
	g.mu.Lock()
	g.filesRefused = map[int]bool{}
	for n := 7; n <= 16; n++ {
		g.filesRefused[n] = true
	}
	g.mu.Unlock()
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); !slices.Equal(got, ten) {
		t.Fatalf("the pass after the rows aged listed the files of %v; want the ten oldest, %v", got, ten)
	}
	codeOwnersPass(t, r)
	if got, want := codeOwnersListed(g), listedIn("acme/widgets", 17); !slices.Equal(got, want) {
		t.Fatalf("the pass after the ten were refused listed the files of %v; want %v", got, want)
	}
	g.mu.Lock()
	g.filesRefused = nil
	g.mu.Unlock()
	r.clock.(*clocktest.Fake).Advance(time.Hour + time.Minute)
	codeOwnersPass(t, r)
	if got := codeOwnersListed(g); !slices.Equal(got, ten) {
		t.Fatalf("an hour later a pass listed the files of %v; want the ten again, %v", got, ten)
	}
}

// statementFault is a pgx tracer (storetest.Traced) that runs each statement fail answers true for
// on a context already cancelled, so the statement fails as one the database could not serve does,
// and counts them.
type statementFault struct {
	mu     sync.Mutex
	fail   func(sql string, args []any) bool
	failed int
}

func (f *statementFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail == nil || !f.fail(data.SQL, data.Args) {
		return ctx
	}
	f.failed++
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*statementFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// windowRepositoriesReadAt is, for each of repos, the time merge_window_repositories records its
// last complete read at.
func windowRepositoriesReadAt(t *testing.T, r *WindowReconcile, repos ...string) map[string]time.Time {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select repo, read_at from merge_window_repositories where repo = any($1)`, repos)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]time.Time{}
	var repo string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&repo, &at}, func() error { read[repo] = at; return nil }); err != nil {
		t.Fatal(err)
	}
	return read
}

// The age of a recorded list is no part of a repository's required read: the read sends no query
// for it, and the old rows' stage measures each row's age against the database time its
// repository's read already holds. Here the first query for the database's clock after each
// repository's read of its changed files (ReadWindow) fails, as a database that cannot serve it
// would, and both repositories' complete reads are still recorded, the pass fails nothing, and the
// four old rows are listed again. Fails at the commit before this change, whose read of the
// changed files asked the database's clock for the rows' age and failed the repository's read with
// it.
func TestAPassRecordsEveryRepositoryWithNoClockReadForTheOldRows(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files: map[int][]any{7: {file("docs/7.md", "")}, 8: {file("docs/8.md", "")}}}
	r := newCodeOwnersReconcileOf(t, g, repos...)
	codeOwnersPass(t, r)
	codeOwnersListed(g)
	before := windowRepositoriesReadAt(t, r, repos...)
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_files set read_at = now() - interval '7 hours'`); err != nil {
		t.Fatal(err)
	}
	// Armed by the read of the recorded files, which ReadWindow follows with its reads of the
	// merge groups and the queue; any other statement disarms it.
	armed := false
	fault := &statementFault{fail: func(sql string, _ []any) bool {
		switch {
		case strings.Contains(sql, "select f.number, f.files, f.unread, f.read_at from pull_request_window_files f"):
			armed = true
		case armed && strings.TrimSpace(sql) == "select clock_timestamp()":
			armed = false
			return true
		case strings.Contains(sql, "merge_window_merge_groups") || strings.Contains(sql, "merge_window_queues"):
		default:
			armed = false
		}
		return false
	}}
	r.pool = storetest.Traced(t, r.pool, fault, nil)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	after := windowRepositoriesReadAt(t, r, repos...)
	for _, repo := range repos {
		if !after[repo].After(before[repo]) {
			t.Errorf("%s's complete read is recorded at %v, as before the pass (%v); want this pass's read recorded", repo, after[repo], before[repo])
		}
	}
	if read := windowReviewsRead(t, r, repos...); !read["acme/widgets"] || !read["acme/other"] {
		t.Errorf("after the pass reviews_read = %v; want both repositories read", read)
	}
	var logged struct {
		Failed int `json:"failed"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.Lines("dispatch: merge window reconcile pass"))), &logged); err != nil || logged.Failed != 0 {
		t.Errorf("the pass logged %d failed (%v); want 0", logged.Failed, err)
	}
	if got := codeOwnersListed(g); len(got) != 4 {
		t.Errorf("the pass listed the files of %v; want the four old rows", got)
	}
}

// A repository whose read fails supplies no old rows to the pass's listing: here acme/other's
// read fails at its last step before its record, the pruning of the checks of heads no open pull
// request holds, and of the four old rows only acme/widgets' two are listed. Fails at the commit
// before this change, which listed acme/other's old rows too.
func TestARepositoryWhoseReadFailsListsNoOldRows(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files: map[int][]any{7: {file("docs/7.md", "")}, 8: {file("docs/8.md", "")}}}
	r := newCodeOwnersReconcileOf(t, g, repos...)
	codeOwnersPass(t, r)
	codeOwnersListed(g)
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_files set read_at = now() - interval '7 hours'`); err != nil {
		t.Fatal(err)
	}
	fault := &statementFault{fail: func(sql string, args []any) bool {
		return strings.Contains(sql, "delete from pull_request_window_checks c") && len(args) > 0 && args[0] == "acme/other"
	}}
	r.pool = storetest.Traced(t, r.pool, fault, nil)
	err := r.Pass(t.Context())
	fault.mu.Lock()
	fired := fault.failed
	fault.mu.Unlock()
	if fired != 1 {
		t.Fatalf("the fault on acme/other's pruning of checks fired %d times; want once, or the test checks nothing", fired)
	}
	if err == nil || !strings.Contains(err.Error(), "merge window acme/other: prune checks: ") {
		t.Fatalf("the pass answered %v; want acme/other's read failed at its pruning of checks", err)
	}
	got := codeOwnersListed(g)
	slices.Sort(got)
	if want := listedIn("acme/widgets", 7, 8); !slices.Equal(got, want) {
		t.Fatalf("the pass listed the files of %v; want %v, acme/widgets' old rows alone", got, want)
	}
}
