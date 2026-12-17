package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// codeOwnersGitHub is a fake of what a complete pass reads of acme/widgets: an empty merge queue at
// base, the open pull requests pulls, the branch's rules, each CODEOWNERS file by its path at any
// commit, each team's members, and each pull request's files. It counts the reads of the CODEOWNERS
// files and of each pull request's files.
type codeOwnersGitHub struct {
	mu                sync.Mutex
	rules             []any
	rulesETag         string
	pulls             []map[string]any
	codeOwners        map[string]string
	codeOwnersRefused bool
	codeOwnersReads   int
	teams             map[string][]string
	teamRefused       bool
	files             map[int][]any
	filesRefused      map[int]bool
	fileReads         map[int]int
}

// codeOwnersRule is a pull_request rule of the branch with parameters.
func codeOwnersRule(parameters map[string]any) map[string]any {
	return map[string]any{"type": "pull_request", "parameters": parameters}
}

// newCodeOwnersReconcile is the reconcile of acme/widgets against g, with #7 and #8 open on main,
// approved at their heads, their head rows written as their events would have.
func newCodeOwnersReconcile(t *testing.T, g *codeOwnersGitHub) *WindowReconcile {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for _, n := range []int{7, 8} {
		seedWindowHead(t, ctx, pool, "acme/widgets", n, "main")
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.fileReads = map[int]int{}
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
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"nameWithOwner": "acme/widgets",
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			nodes := make([]any, len(g.pulls))
			for i, p := range g.pulls {
				nodes[i] = p
			}
			data["repository"] = map[string]any{"nameWithOwner": "acme/widgets",
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}
		case strings.Contains(body.Query, "object(expression:"):
			g.codeOwnersReads++
			if g.codeOwnersRefused {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
				return
			}
			repository := map[string]any{}
			for name, value := range body.Variables {
				expression, _ := value.(string)
				commit, path, ok := strings.Cut(expression, ":")
				if !ok || name == "owner" {
					continue
				}
				if commit != "base" {
					t.Errorf("the CODEOWNERS read asks for %q, want the base's head", expression)
				}
				if text, found := g.codeOwners[path]; found {
					repository[name] = map[string]any{"text": text, "isTruncated": false, "isBinary": false}
				} else {
					repository[name] = nil
				}
			}
			data["repository"] = repository
		case strings.Contains(body.Query, "team(slug:"):
			if g.teamRefused {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
				return
			}
			logins, found := g.teams[fmt.Sprintf("%v/%v", body.Variables["org"], body.Variables["team"])]
			if !found {
				data["organization"] = map[string]any{"team": nil}
				break
			}
			nodes := make([]any, len(logins))
			for i, login := range logins {
				nodes[i] = map[string]any{"login": login}
			}
			data["organization"] = map[string]any{"team": map[string]any{"members": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}}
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
		if g.filesRefused[number] {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		mustEncode(t, w, append([]any{}, g.files[number]...))
	})
	client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP}, githubapp.WithLimits(ratelimit.New(pool)))
	r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"acme/widgets"}, nil)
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
// CODEOWNERS and docs/CODEOWNERS at the base's head, the members of each team it names, and the
// changed files of each pull request the window reads at its head and base, a renamed file under
// both its paths, once for each head. The window's snapshot then holds each pull request's sets of
// owners; a file, team or file list it could not read leaves those owners unread, never none, and
// the pass goes on. A pass whose rules need no code owner reads none of them.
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
		pulls := codeOwnersPass(t, r)
		requireOwners(t, "first pass", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		requireOwners(t, "first pass", pulls[8], owned, sjawharOwns("AGENTS.md"), false)
		pulls = codeOwnersPass(t, r)
		requireOwners(t, "a pass the rules answer 304", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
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
		{"a team owner", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "skills/ @acme/maintainers\n"}, teams: map[string][]string{"acme/maintainers": {"Bob"}}},
			map[int][]mergewindow.CodeOwnerSet{7: {{Path: "skills/x/SKILL.md", Owners: []string{"@acme/maintainers"}, Members: []string{"bob"}}}}, nil, owned},
		{"a team refused", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "skills/ @acme/maintainers\n"}, teamRefused: true}, nil, map[int]bool{7: true, 8: true}, owned},
		{"a team GitHub answers no team for", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "skills/ @acme/maintainers\n"}}, nil, map[int]bool{7: true, 8: true}, owned},
		{"the first of the three paths", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "README.md @root\n", "docs/CODEOWNERS": "README.md @docs\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@root"}, Members: []string{"root"}}}}, nil, owned},
		{"docs/CODEOWNERS alone", &codeOwnersGitHub{codeOwners: map[string]string{"docs/CODEOWNERS": "README.md @docs\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@docs"}, Members: []string{"docs"}}}}, nil, owned},
		{"no CODEOWNERS file", &codeOwnersGitHub{}, nil, nil, owned},
		{"more files than GitHub lists", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, files: map[int][]any{7: manyFiles(PullRequestFilesMost), 8: legionFiles()[8]}},
			map[int][]mergewindow.CodeOwnerSet{8: sjawharOwns("AGENTS.md")}, map[int]bool{7: true}, owned},
		{"no code owner rule", &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 2})}, codeOwners: map[string]string{".github/CODEOWNERS": legion}},
			nil, nil, mergewindow.ReviewRules{Approvals: 2}},
		{"two rules, the most approvals and each switch", &codeOwnersGitHub{rules: []any{
			codeOwnersRule(map[string]any{"required_approving_review_count": 2, "require_last_push_approval": true}),
			codeOwnersRule(map[string]any{"required_approving_review_count": 1, "required_review_thread_resolution": true}),
		}}, nil, nil, mergewindow.ReviewRules{Approvals: 2, LastPushApproval: true, ThreadResolution: true}},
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
