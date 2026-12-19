package delivery

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/githubtest"
)

// codeOwnersGitHub is a fake of what a complete pass and a refresh read of acme/widgets: an empty
// merge queue at main's head (base, "base" where it is ""), the open pull requests pulls, as the
// list and a direct read answer them, the branch's rules, each CODEOWNERS file by its path at
// "base" (codeOwners) and at each other commit it holds (codeOwnersAt), a branch's head by its ref
// (branches, null for a branch it does not name), each pull request's files, and each pull request
// itself, at the head moved names where it names one. It answers a read of CODEOWNERS files as
// GitHub does, each entry with its type under the commit it is read in, a path the commit does not
// hold null with a NOT_FOUND entry beside the data, unless silentAbsence leaves that entry out, and
// each commit with its own id, unless oid names another ("-" for none). A file's text in place of
// its contents answers an odd entry: "<tree>" a directory, "<submodule>" a submodule, "<null
// object>" a file with no blob, "<no type>" a file with no type, "<no text>" and "<truncated>" a
// blob with no text or a cut one. It counts the reads of the CODEOWNERS
// files, with the heads each asks for (codeOwnersAsked, one entry a read), and of each pull
// request's files, and fails a read of a team's members, which the window never makes, and a read
// of the CODEOWNERS files at a commit it does not hold.
type codeOwnersGitHub struct {
	mu                sync.Mutex
	rules             []any
	rulesETag         string
	base              string
	pulls             []map[string]any
	codeOwners        map[string]string
	codeOwnersAt      map[string]map[string]string
	branches          map[string]string
	codeOwnersRefused bool
	codeOwnersReads   int
	codeOwnersAsked   []string
	files             map[int][]any
	filesRefused      map[int]bool
	fileReads         map[int]int
	moved             map[int]string
	noCommit          bool
	oid               string
	silentAbsence     bool
	onCodeOwnersRead  func()
	onQueueRead       func()
}

// codeOwnersFileField is one file(path:) field of a read of CODEOWNERS files: its alias and its
// path.
var codeOwnersFileField = regexp.MustCompile(`(\w+):file\(path:"([^"]*)"\)`)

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
		var errs []any
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"nameWithOwner": "acme/widgets",
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": cmp.Or(g.base, "base")}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
			if g.onQueueRead != nil {
				callback := g.onQueueRead
				g.onQueueRead = nil
				callback()
			}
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
			paths := map[string]string{}
			for _, field := range codeOwnersFileField.FindAllStringSubmatch(body.Query, -1) {
				paths[field[1]] = field[2]
			}
			repository := map[string]any{}
			var asked []string
			for name, value := range body.Variables {
				if name == "owner" || name == "name" {
					continue
				}
				expression, _ := value.(string)
				asked = append(asked, expression)
				commit := expression
				branch, byRef := strings.CutPrefix(expression, "refs/heads/")
				if byRef {
					commit = g.branches[branch]
				}
				files, held := g.codeOwnersAt[commit]
				if commit == "base" {
					files, held = g.codeOwners, true
				}
				if !held && !(byRef && commit == "") {
					t.Errorf("the CODEOWNERS read asks for %q, a commit the fake does not hold", expression)
				}
				if !held || g.noCommit {
					repository[name] = nil
					continue
				}
				answer := map[string]any{"oid": cmp.Or(g.oid, commit)}
				if g.oid == "-" {
					answer = map[string]any{}
				}
				for alias, path := range paths {
					blob := func(text any, size int, truncated bool) map[string]any {
						return map[string]any{"type": "blob", "object": map[string]any{"__typename": "Blob", "byteSize": size, "text": text, "isTruncated": truncated, "isBinary": false}}
					}
					switch text, found := files[path]; {
					case !found:
						answer[alias] = nil
						if !g.silentAbsence {
							errs = append(errs, map[string]any{"type": "NOT_FOUND", "path": []any{"repository", name, alias}, "message": "Could not resolve file for path '" + path + "'."})
						}
					case text == "<tree>":
						answer[alias] = map[string]any{"type": "tree", "object": map[string]any{"__typename": "Tree"}}
					case text == "<submodule>":
						answer[alias] = map[string]any{"type": "commit", "object": nil}
					case text == "<null object>":
						answer[alias] = map[string]any{"type": "blob", "object": nil}
					case text == "<no type>":
						entry := blob("README.md @typeless\n", len("README.md @typeless\n"), false)
						delete(entry, "type")
						answer[alias] = entry
					case text == "<no text>":
						answer[alias] = blob(nil, 0, false)
					case text == "<truncated>":
						answer[alias] = blob("* @someone\n", 2<<20, true)
					default:
						answer[alias] = blob(text, len(text), false)
					}
				}
				repository[name] = answer
			}
			slices.Sort(asked)
			g.codeOwnersAsked = append(g.codeOwnersAsked, strings.Join(asked, " "))
			data["repository"] = repository
			if g.onCodeOwnersRead != nil {
				callback := g.onCodeOwnersRead
				g.onCodeOwnersRead = nil
				callback()
			}
		case strings.Contains(body.Query, "team(slug:"):
			t.Errorf("the window read a team's members: %s", body.Query)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			repository := map[string]any{"nameWithOwner": "acme/widgets"}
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
		answer := map[string]any{"data": data}
		if errs != nil {
			answer["errors"] = errs
		}
		mustEncode(t, w, answer)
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
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, req *http.Request) {
		number, _ := strconv.Atoi(req.PathValue("number"))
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

// A push that advances the default branch invalidates its old CODEOWNERS read until the
// reconcile reads the new commit. The old owner's approval must not be judged using that read.
func TestWindowCodeOwnersAreUnreadAfterBasePush(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:        []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"base-2": {".github/CODEOWNERS": "skills/ @bob\n"}},
		files:        map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "before the push", codeOwnersPass(t, r)[7], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
	g.mu.Lock()
	g.base = "base-2"
	g.mu.Unlock()
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"base-2"}`); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after the push, before the reconcile", stackedPull(t, r, 7), rules, nil, true)
	requireOwners(t, "after the reconcile", codeOwnersPass(t, r)[7], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// A repository head changed by another writer also fences the default branch's older read.
func TestWindowCodeOwnersRequireRepositoryBaseMatch(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "before the repository head moves", codeOwnersPass(t, r)[7], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_sha = 'base-2' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after the repository head moves", stackedPull(t, r, 7), rules, nil, true)
}

func TestWindowCodeOwnersAreUnreadAfterStackBasePush(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{
			"head-7":  {".github/CODEOWNERS": "skills/ @alice\n"},
			"head-7b": {".github/CODEOWNERS": "skills/ @bob\n"},
		},
		branches: map[string]string{"branch-7": "head-7"},
		files:    map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "before the push", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
	g.mu.Lock()
	g.branches["branch-7"] = "head-7b"
	g.mu.Unlock()
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/branch-7","before":"head-7","after":"head-7b"}`); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after the push, before the reconcile", stackedPull(t, r, 9), rules, nil, true)
	requireOwners(t, "after the reconcile", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// A push delivered while a CODEOWNERS query is in flight fences its older answer.
func TestWindowCodeOwnersPushFencesInflightRead(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{
			"head-7":  {".github/CODEOWNERS": "skills/ @alice\n"},
			"head-7b": {".github/CODEOWNERS": "skills/ @bob\n"},
		},
		branches: map[string]string{"branch-7": "head-7"},
		files:    map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "before the push", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
	g.mu.Lock()
	g.onCodeOwnersRead = func() {
		g.branches["branch-7"] = "head-7b"
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
			`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/branch-7","before":"head-7","after":"head-7b"}`); err != nil {
			t.Errorf("record the push during the read: %v", err)
		}
	}
	g.mu.Unlock()
	requireOwners(t, "after the push overtakes the read", codeOwnersPass(t, r)[9], rules, nil, true)
	requireOwners(t, "after the next reconcile", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// A push after the queue read must fence the queue's older default-base observation even when an
// earlier push was missed and the repository row cannot advance from its recorded head.
func TestWindowCodeOwnersFenceQueueReadOvertakenByPush(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		t.Run(fmt.Sprintf("no previous owner row=%t", cold), func(t *testing.T) {
			g := &codeOwnersGitHub{
				rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
				codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
				codeOwnersAt: map[string]map[string]string{
					"base-x": {".github/CODEOWNERS": "skills/ @alice\n"},
					"base-y": {".github/CODEOWNERS": "skills/ @bob\n"},
				},
				files: map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
			}
			r := newCodeOwnersReconcile(t, g)
			rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			requireOwners(t, "initial read", codeOwnersPass(t, r)[7], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
			if cold {
				if _, err := r.pool.Exec(t.Context(), `delete from merge_window_base_code_owners where repo = 'acme/widgets'`); err != nil {
					t.Fatal(err)
				}
			}
			g.mu.Lock()
			g.base = "base-x" // The push from base to base-x was lost.
			g.onQueueRead = func() {
				g.base = "base-y"
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base-x","after":"base-y"}`); err != nil {
					t.Errorf("record push during queue read: %v", err)
				}
			}
			g.mu.Unlock()
			requireOwners(t, "queue read overtaken by a push", codeOwnersOvertakenPass(t, r, 7), rules, nil, true)
			requireOwners(t, "next reconcile", codeOwnersPass(t, r)[7], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
		})
	}
}

// A push that overtakes the first queue read cannot create a repository row at its older head.
func TestWindowCodeOwnersFenceColdStartQueueRead(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		base:  "base-x",
		codeOwnersAt: map[string]map[string]string{
			"base-x": {".github/CODEOWNERS": "skills/ @alice\n"},
			"base-y": {".github/CODEOWNERS": "skills/ @bob\n"},
		},
		files: map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	g.mu.Lock()
	g.onQueueRead = func() {
		g.base = "base-y"
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
			`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base-x","after":"base-y"}`); err != nil {
			t.Errorf("record push during first queue read: %v", err)
		}
	}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "a push overtook the repository's read") {
		t.Fatalf("overtaken first pass: %v; want the push fence error", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository != nil {
		t.Fatalf("repository after overtaken first pass = %+v, %v; want no complete repository read", read.Repository, err)
	}
	requireOwners(t, "next reconcile", codeOwnersPass(t, r)[7], mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// A push to an unrelated branch does not interrupt a complete read, in either review or check mode.
func TestWindowReconcileIgnoresUnrelatedPushDuringPass(t *testing.T) {
	t.Parallel()
	for _, checkMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("check mode=%t", checkMode), func(t *testing.T) {
			g := &codeOwnersGitHub{
				rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
				codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
				files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
			}
			r := newCodeOwnersReconcile(t, g)
			if checkMode {
				r.WithApprovalCheck(mergewindow.ApprovalCheck{Name: "ci-ok", AppID: 1})
			}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set read_at = '2000-01-01' where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			g.mu.Lock()
			g.onQueueRead = func() {
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/unrelated","before":"old","after":"new"}`); err != nil {
					t.Errorf("record unrelated push: %v", err)
				}
			}
			g.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("unrelated push interrupted the pass: %v", err)
			}
			var renewed bool
			if err := r.pool.QueryRow(t.Context(), `select read_at > '2000-01-01' from merge_window_repositories where repo = 'acme/widgets'`).Scan(&renewed); err != nil || !renewed {
				t.Fatalf("complete read timestamp renewed = %t (%v), want true", renewed, err)
			}
		})
	}
}

// A distinct reset can have the same after SHA as the old observation; it must still fence a
// query that has already captured a different branch head.
func TestWindowCodeOwnersFenceResetDuringRead(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{
			"branch-x": {".github/CODEOWNERS": "skills/ @alice\n"},
			"branch-y": {".github/CODEOWNERS": "skills/ @bob\n"},
		},
		branches: map[string]string{"branch-7": "branch-y"},
		files:    map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "initial read", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
	g.mu.Lock()
	g.branches["branch-7"] = "branch-x" // The push from Y to X was lost.
	g.onCodeOwnersRead = func() {
		g.branches["branch-7"] = "branch-y"
		if _, err := RecordWindowEnvelope(withDeliveryID(t.Context(), "reset-x-y"), r.pool, []string{"acme/widgets"},
			`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/branch-7","before":"branch-x","after":"branch-y"}`); err != nil {
			t.Errorf("record reset during read: %v", err)
		}
	}
	g.mu.Unlock()
	requireOwners(t, "reset overtakes read", codeOwnersPass(t, r)[9], rules, nil, true)
	requireOwners(t, "next reconcile", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// A redelivery of an older reset cannot make old content current again.
func TestWindowCodeOwnersReplayCannotRevalidateOldRead(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{
			"branch-x": {".github/CODEOWNERS": "skills/ @alice\n"},
			"branch-y": {".github/CODEOWNERS": "skills/ @bob\n"},
		},
		branches: map[string]string{"branch-7": "branch-x"},
		files:    map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "initial read", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "alice"), false)
	old := `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/branch-7","before":"branch-y","after":"branch-x"}`
	if _, err := RecordWindowEnvelope(withDeliveryID(t.Context(), "old-reset"), r.pool, []string{"acme/widgets"}, old); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.branches["branch-7"] = "branch-y"
	g.mu.Unlock()
	if _, err := RecordWindowEnvelope(withDeliveryID(t.Context(), "new-push"), r.pool, []string{"acme/widgets"},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/branch-7","before":"branch-x","after":"branch-y"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(withDeliveryID(t.Context(), "old-reset"), r.pool, []string{"acme/widgets"}, old); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after old delivery replay", stackedPull(t, r, 9), rules, nil, true)
	requireOwners(t, "next reconcile", codeOwnersPass(t, r)[9], rules, ownedBy("skills/x/SKILL.md", "bob"), false)
	if _, err := RecordWindowEnvelope(withDeliveryID(t.Context(), "old-reset"), r.pool, []string{"acme/widgets"}, old); err != nil {
		t.Fatal(err)
	}
	requireOwners(t, "after duplicate delivery following the fresh read", stackedPull(t, r, 9), rules, ownedBy("skills/x/SKILL.md", "bob"), false)
}

func codeOwnersOvertakenPass(t *testing.T, r *WindowReconcile, number int) mergewindow.PullRequest {
	t.Helper()
	if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "a push overtook the repository's read") {
		t.Fatalf("overtaken pass: %v; want the push fence error", err)
	}
	return stackedPull(t, r, number)
}

// A complete pass reads what the base's pull_request rules require of reviews, and, where they
// require a code owner's review, the base's CODEOWNERS file, the first of .github/CODEOWNERS,
// CODEOWNERS and docs/CODEOWNERS at the base's head, once for each head of the base, and the
// changed files of each pull request the window reads at its head and base, a renamed file under
// both its paths, once for each head, and recorded only where GitHub's pull request is at that head
// and base after the listing. It reads no team's members: a set that names a team is flagged, for
// GitHub's review decision, which each read of a pull request records at the head it answered. The
// window's snapshot then holds each pull request's sets of owners; a file or file list it could not
// read leaves those owners unread, never none, and the pass goes on, and so does a failed read of
// the file at a head the base moved to. A pass whose rules need no code owner reads none of them.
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
		requireOwners(t, "a pass at the same base, which asks GitHub nothing GitHub would refuse", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		g.mu.Lock()
		g.base, g.codeOwnersAt = "base-2", map[string]map[string]string{"base-2": {".github/CODEOWNERS": legion}}
		g.mu.Unlock()
		pulls = codeOwnersPass(t, r)
		requireOwners(t, "a pass whose read of the file at the base's new head failed", pulls[7], owned, nil, true)
		g.mu.Lock()
		g.codeOwnersRefused = false
		g.mu.Unlock()
		pulls = codeOwnersPass(t, r)
		requireOwners(t, "the next pass", pulls[7], owned, sjawharOwns("skills/x/SKILL.md"), false)
		g.mu.Lock()
		reads, asked, files := g.codeOwnersReads, g.codeOwnersAsked, readCounts(g.fileReads)
		g.pulls[0]["headRefOid"] = "head-7b"
		g.files[7] = []any{file("README.md", "")}
		g.mu.Unlock()
		if want := []string{"base", "base-2"}; reads != 3 || !slices.Equal(asked, want) || files != "7:1 8:1" {
			t.Fatalf("after four passes the CODEOWNERS file was read %d times, at %q, and the files %s; want 3, a refused read and a read at base-2 after one at base, and once for each head",
				reads, asked, files)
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
		{"a submodule at the first path, a file at the second", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<submodule>", "CODEOWNERS": "README.md @root\n"}},
			map[int][]mergewindow.CodeOwnerSet{8: {{Path: "README.md", Owners: []string{"@root"}, Members: []string{"root"}}}}, nil, owned},
		{"a file at the first path GitHub answers with no object, a file at the second", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<null object>", "CODEOWNERS": "README.md @root\n"}},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"an entry GitHub answers with no type", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": "<no type>"}},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"GitHub answers no commit at the base", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, noCommit: true},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"GitHub answers another commit than the base's head", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, oid: "other"},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"GitHub answers a commit with no id", &codeOwnersGitHub{codeOwners: map[string]string{".github/CODEOWNERS": legion}, oid: "-"},
			nil, map[int]bool{7: true, 8: true}, owned},
		{"a path GitHub answers neither present nor absent", &codeOwnersGitHub{codeOwners: map[string]string{"CODEOWNERS": "README.md @root\n"}, silentAbsence: true},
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

// GitHub takes a pull request's code owners from the CODEOWNERS file of the pull request's own base
// branch. #9 is stacked on #7's branch, branch-7, whose file at its head, head-7, gives skills/ to
// bob, where main's gives it to alice. So bob's approval of #9's change to skills/x/SKILL.md is
// its code owner's, and alice's is not.
func TestWindowReconcileReadsAStackedPullRequestsCodeOwnersAtItsBase(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"head-7": {".github/CODEOWNERS": "skills/ @bob\n"}},
		branches:     map[string]string{"branch-7": "head-7"},
		files:        map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	p := codeOwnersPass(t, r)[9]
	if p.Number != 9 {
		t.Fatal("the window's snapshot holds no #9")
	}
	// judged is Ready's answer for #9 approved at its head by reviewer alone, its checks read there
	// and none required, so only its approval decides.
	judged := func(reviewer string) mergewindow.Readiness {
		pr := p
		pr.Approvals = []mergewindow.Approval{{Reviewer: reviewer, Commit: pr.Head, At: windowTestStart, Proof: mergewindow.Readiness{Ready: true}}}
		pr.ChecksHead = pr.Head
		pr.Unread = slices.DeleteFunc(slices.Clone(pr.Unread), func(fact string) bool { return fact == mergewindow.UnreadChecks })
		return mergewindow.Ready(pr, nil, mergewindow.ApprovalCheck{})
	}
	if got := judged("bob"); !got.Ready {
		t.Errorf("bob's approval of #9: Ready = %+v; want ready, since branch-7's CODEOWNERS gives skills/ to bob", got)
	}
	if got, want := judged("alice"), "no approval by an owner of skills/x/SKILL.md (@bob) stands at head-9"; got.Ready || got.Reason != want {
		t.Errorf("alice's approval of #9: Ready = %+v; want not ready for %q, since only main's CODEOWNERS gives skills/ to alice", got, want)
	}
	requireOwners(t, "#9 on branch-7", p, mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, ownedBy("skills/x/SKILL.md", "bob"), false)
}

// stackOn adds to g and r #number stacked on base, approved at its head, its stack's trunk main,
// its head row written as its events would have.
func stackOn(t *testing.T, g *codeOwnersGitHub, r *WindowReconcile, number int, base string) {
	t.Helper()
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, base)
	stacked := windowTestPull(number, base)
	stacked["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
	g.mu.Lock()
	g.pulls = append(g.pulls, stacked)
	g.mu.Unlock()
}

// ownedBy is the one owner set a CODEOWNERS file that gives path's directory to login gives path.
func ownedBy(path, login string) []mergewindow.CodeOwnerSet {
	return []mergewindow.CodeOwnerSet{{Path: path, Owners: []string{"@" + login}, Members: []string{login}}}
}

// A pass reads the CODEOWNERS file of every base branch it needs in one query: main's at the head
// its queue read answered, once for each such head, and each other base branch's at the head GitHub
// answers for refs/heads/<branch>, at each pass, since no read of the pass answers that head. #9 is
// stacked on #7's branch-7, and #10 on feature, which is no open pull request's branch. A push to
// branch-7 that no event carried leaves #7's head row, and GitHub's list, at head-7, and the next
// pass reads branch-7's file at GitHub's head of the branch, head-7b, all the same. A pass forgets
// the read of a branch no pull request it reads targets any longer: here once #10 moves to main.
func TestWindowReconcileReadsStackedBasesAtTheirBranchHeads(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"head-7": {".github/CODEOWNERS": "skills/ @bob\n"}, "head-7b": {"CODEOWNERS": "skills/ @carol\n"},
			"feature-1": {"docs/CODEOWNERS": "skills/ @dave\n"}},
		branches: map[string]string{"branch-7": "head-7", "feature": "feature-1"},
		files: map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")},
			10: {file("skills/y/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	stackOn(t, g, r, 10, "feature")
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	asked := func() []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.codeOwnersAsked)
	}

	pulls := codeOwnersPass(t, r)
	requireOwners(t, "first pass", pulls[9], owned, ownedBy("skills/x/SKILL.md", "bob"), false)
	requireOwners(t, "first pass", pulls[10], owned, ownedBy("skills/y/SKILL.md", "dave"), false)
	pulls = codeOwnersPass(t, r)
	requireOwners(t, "second pass", pulls[9], owned, ownedBy("skills/x/SKILL.md", "bob"), false)
	if got, want := asked(), []string{"base refs/heads/branch-7 refs/heads/feature", "refs/heads/branch-7 refs/heads/feature"}; !slices.Equal(got, want) {
		t.Fatalf("after two passes the CODEOWNERS reads asked for the heads %q; want %q: every branch in one read, then main's no more at the same head", got, want)
	}

	g.mu.Lock()
	g.branches["branch-7"] = "head-7b"
	g.mu.Unlock()
	pulls = codeOwnersPass(t, r)
	requireOwners(t, "after a push to branch-7 no event carried", pulls[9], owned, ownedBy("skills/x/SKILL.md", "carol"), false)

	g.mu.Lock()
	g.pulls[3]["baseRefName"], g.pulls[3]["stack"] = "main", nil
	g.mu.Unlock()
	if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 10, HeadSHA: "head-10", HeadRef: "branch-10", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	pulls = codeOwnersPass(t, r)
	requireOwners(t, "after #10 moved to main", pulls[10], owned, ownedBy("skills/y/SKILL.md", "alice"), false)
	if got, want := asked()[2:], []string{"refs/heads/branch-7 refs/heads/feature", "refs/heads/branch-7"}; !slices.Equal(got, want) {
		t.Fatalf("the third and fourth passes' CODEOWNERS reads asked for the heads %q; want %q", got, want)
	}
	rows, err := r.pool.Query(t.Context(), `select base_ref || ' ' || base_sha from merge_window_base_code_owners where repo = 'acme/widgets' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"branch-7 head-7b", "main base"}; err != nil || !slices.Equal(recorded, want) {
		t.Fatalf("the reads recorded are %q (%v); want %q, feature's forgotten", recorded, err, want)
	}
}

// The refresh that confirms a stacked pull request's new approval reads the CODEOWNERS file of its
// base branch where no read of it is recorded, at the head GitHub answers for the branch, and
// wakes the evaluator, so the stacked pull request's code owners are read at that refresh with no
// second complete pass.
func TestWindowRefreshReadsANewStackedApprovalsBaseCodeOwners(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"head-7": {".github/CODEOWNERS": "skills/ @bob\n"}},
		branches:     map[string]string{"branch-7": "head-7"},
		files:        map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	codeOwnersPass(t, r)
	stackOn(t, g, r, 9, "branch-7")
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
		`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"9","head_sha":"head-9","author":"alice","state":"approved","review_id":"9","commit_id":"head-9","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("the refresh failed: %v", err)
	}
	requireOwners(t, "after the refresh", stackedPull(t, r, 9), mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, ownedBy("skills/x/SKILL.md", "bob"), false)
	g.mu.Lock()
	asked := slices.Clone(g.codeOwnersAsked)
	g.mu.Unlock()
	if want := []string{"base", "refs/heads/branch-7"}; !slices.Equal(asked, want) {
		t.Fatalf("the CODEOWNERS reads asked for the heads %q; want %q: main's at the pass, branch-7's at the refresh", asked, want)
	}
}

// The refresh's read of a confirmed approval reads its base branch's CODEOWNERS file where no read
// of that branch is recorded, though the pull request's files are recorded at its head and base,
// as a release that read no base branch's file leaves them, or a refresh that a rate limit cut
// short after the files, and it wakes the evaluator for that read alone.
func TestWindowRefreshReadsAMissingBaseBesideRecordedFiles(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"head-7": {".github/CODEOWNERS": "skills/ @bob\n"}},
		branches:     map[string]string{"branch-7": "head-7"},
		files:        map[int][]any{7: {file("README.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	codeOwnersPass(t, r)
	if _, err := r.pool.Exec(t.Context(), `delete from merge_window_base_code_owners where repo = 'acme/widgets' and base_ref = 'branch-7'`); err != nil {
		t.Fatal(err)
	}
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "with no read of branch-7", stackedPull(t, r, 9), owned, nil, true)
	conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
	if err := r.readApprovedFiles(t.Context(), windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}, []int{9}, &windowPassCost{}); err != nil {
		t.Fatalf("the refresh's read failed: %v", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the refresh's read of branch-7's file", true)
	requireOwners(t, "after the refresh's read", stackedPull(t, r, 9), owned, ownedBy("skills/x/SKILL.md", "bob"), false)
	g.mu.Lock()
	files, asked := g.fileReads[9], slices.Clone(g.codeOwnersAsked)
	g.mu.Unlock()
	if want := []string{"base refs/heads/branch-7", "refs/heads/branch-7"}; files != 1 || !slices.Equal(asked, want) {
		t.Fatalf("#9's files were read %d times and the CODEOWNERS reads asked for the heads %q; want once, at the pass, and %q", files, asked, want)
	}
}

// A pass reads its base branches' CODEOWNERS files in one answer larger than the bound the client
// reads a GraphQL answer within where its call names none, 1 MiB, since each branch's part of it
// fits that bound: two files of 600 KiB, main's and branch-7's.
func TestWindowReconcileReadsBaseBranchesWhoseFilesTogetherPassOneMebibyte(t *testing.T) {
	t.Parallel()
	pad := "# " + strings.Repeat("x", 600<<10) + "\n"
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners:   map[string]string{".github/CODEOWNERS": pad + "skills/ @alice\n"},
		codeOwnersAt: map[string]map[string]string{"head-7": {".github/CODEOWNERS": pad + "skills/ @bob\n"}},
		branches:     map[string]string{"branch-7": "head-7"},
		files:        map[int][]any{7: {file("skills/y/SKILL.md", "")}, 8: {file("README.md", "")}, 9: {file("skills/x/SKILL.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	stackOn(t, g, r, 9, "branch-7")
	pulls := codeOwnersPass(t, r)
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	requireOwners(t, "#7 on main", pulls[7], owned, ownedBy("skills/y/SKILL.md", "alice"), false)
	requireOwners(t, "#9 on branch-7", pulls[9], owned, ownedBy("skills/x/SKILL.md", "bob"), false)
	g.mu.Lock()
	asked := slices.Clone(g.codeOwnersAsked)
	g.mu.Unlock()
	if want := []string{"base refs/heads/branch-7"}; !slices.Equal(asked, want) {
		t.Fatalf("the CODEOWNERS reads asked for the heads %q; want %q, one read", asked, want)
	}
}

// GitHub answers the text of each of the three paths a branch holds a file at, whichever of them
// it reads, so a pass reads a branch whose first file is small and readable within a bound that
// holds all three texts, each as GitHub's JSON spells it: here the two lower paths of main hold
// 200,000 characters of '<' each, which a JSON answer spells as \u003c, about 2.4 MB together.
func TestWindowReconcileReadsABranchWhoseLowerFilesAreLarge(t *testing.T) {
	t.Parallel()
	large := "# " + strings.Repeat("<", 200_000) + "\n"
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n", "CODEOWNERS": large, "docs/CODEOWNERS": large},
		files:      map[int][]any{7: {file("skills/y/SKILL.md", "")}, 8: {file("README.md", "")}}}
	r := newCodeOwnersReconcile(t, g)
	requireOwners(t, "#7 on main", codeOwnersPass(t, r)[7], mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, ownedBy("skills/y/SKILL.md", "alice"), false)
}

// stackedPull is #number as the window's snapshot of acme/widgets holds it.
func stackedPull(t *testing.T, r *WindowReconcile, number int) mergewindow.PullRequest {
	t.Helper()
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.PullRequests {
		if p.Number == number {
			return p
		}
	}
	t.Fatalf("the window's snapshot holds no #%d", number)
	return mergewindow.PullRequest{}
}

// The read of several base branches' CODEOWNERS files sends exactly the query GitHub answered in
// testdata/window_codeowners.json, captured from cybermonklabs/legion with one branch read at a
// head a read answered and one at refs/heads/main, and reads GitHub's answer, its NOT_FOUND entries
// for the paths each commit does not hold among it, as each branch's head and the first of the
// three paths that holds a file there.
func TestWindowCodeOwnersReadIsTheQueryGitHubAnswered(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "window_codeowners.json"))
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Request struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		} `json:"request"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Query != capture.Request.Query || !reflect.DeepEqual(body.Variables, capture.Request.Variables) {
			t.Errorf("the read sent %s %v; want the captured %s %v", body.Query, body.Variables, capture.Request.Query, capture.Request.Variables)
		}
		_, _ = w.Write(capture.Response)
	})
	client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP}, githubapp.WithLimits(ratelimit.New(pool)))
	r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"cybermonklabs/legion"}, nil)
	r.clock = clocktest.New(windowTestStart)
	const held = "e8097696e1daa75e160a322e9dff41c36190dbf5"
	reads, err := r.readCodeOwnersFiles(t.Context(), windowRepo{full: "cybermonklabs/legion", owner: "cybermonklabs", name: "legion"},
		[]windowBase{{ref: "main", head: held}, {ref: "main"}}, &windowPassCost{})
	want := []windowBaseRead{
		{head: held, owners: WindowCodeOwners{Path: ".github/CODEOWNERS", Content: "**/AGENTS.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"}},
		{head: "bf4425b4ff86f7543edae36a2d0a1f8d8e92c103", owners: WindowCodeOwners{Path: ".github/CODEOWNERS",
			Content: "**/AGENTS.md @sjawhar\n**/ARCHITECTURE.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"}},
	}
	if err != nil || !reflect.DeepEqual(reads, want) {
		t.Fatalf("the read answers %+v (%v); want %+v", reads, err, want)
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
	if err := r.readApprovedFiles(t.Context(), windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}, []int{7}, &windowPassCost{}); err != nil {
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
