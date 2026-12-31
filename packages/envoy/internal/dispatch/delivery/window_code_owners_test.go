package delivery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type codeOwnersGitHub struct {
	mu                sync.Mutex
	rules             []any
	rulesETag         string
	pulls             []map[string]any
	openPageSize      int
	openLaterBase     string
	codeOwners        map[string]string
	codeOwnersRefused bool
	codeOwnersReads   int
	files             map[int][]any
	filesRefused      map[int]bool
	filesLimited      map[int]bool
	fileReads         map[int]int
	listed            map[string]int
	listOrder         []string
	listing           map[int][]byte
	paged             map[int][]any
	failOnce          map[int][]byte
	filesQueryRefused bool
	fileTimeoutOnce   int
	moved             map[int]string
	changed           map[int]int
	noCommit          bool
	base              string
	comparison        string
	lostCommits       bool
	comparisons       []string
	slow              func()
	slowFiles         func(number int)
	slowQuery         func(repo, query string)
	withoutRateLedger bool
	namesRefused      bool
	namesRefusedOf    map[int]bool
	nameAnswer        func(number, offset int, answer map[string]any) map[string]any
	nameReply         func(w http.ResponseWriter, query string) bool
	nameQueries       []string
	nameLanes         []githubapp.GraphQLLane
	lane              githubapp.GraphQLLane
	beforeSlot        func(ctx context.Context, bulk bool)
	graphQLReads      int
	restReads         map[int]int
}

type codeOwnersSlots struct {
	*ratelimit.Store
	g *codeOwnersGitHub
}

func (s codeOwnersSlots) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	s.g.mu.Lock()
	s.g.lane = githubapp.GraphQLLane(bulk)
	beforeSlot := s.g.beforeSlot
	s.g.mu.Unlock()
	if beforeSlot != nil {
		beforeSlot(ctx, bulk)
	}
	return s.Store.TakeGraphQLSlot(ctx, installation, bulk)
}

var fileNamesCursor = regexp.MustCompile(`after:"([^"]*)"`)

func (g *codeOwnersGitHub) refusesNames(number int) bool {
	_, listing := g.listing[number]
	_, failing := g.failOnce[number]
	return g.namesRefused || g.namesRefusedOf[number] || g.slowFiles != nil || g.slow != nil ||
		g.filesRefused[number] || g.filesLimited[number] || listing || failing || number == g.fileTimeoutOnce
}

func (g *codeOwnersGitHub) changedFiles(pull map[string]any) map[string]any {
	number, _ := pull["number"].(int)
	changed, ok := g.changed[number]
	if !ok {
		changed = max(len(g.paged[number]), len(g.files[number]))
	}
	counts := map[string]any{"changed_files": changed, "additions": 0, "deletions": 0}
	for name := range counts {
		if value, ok := pull[name]; ok {
			counts[name] = value
		}
	}
	return counts
}

func (g *codeOwnersGitHub) answerFileNames(t *testing.T, repo string, pull map[string]any, field windowQueryField) map[string]any {
	t.Helper()
	number, _ := pull["number"].(int)
	offset := 0
	if after := fileNamesCursor.FindStringSubmatch(field.text); after != nil {
		decoded, err := base64.RawStdEncoding.DecodeString(after[1])
		if err != nil {
			t.Errorf("the query pages by the cursor %q, which GitHub never answered: %v", after[1], err)
		}
		offset, _ = strconv.Atoi(string(decoded))
	}
	g.countFileRead(repo, number)
	all := g.files[number]
	if paged, ok := g.paged[number]; ok {
		all = paged
	}
	end := min(offset+100, len(all))
	nodes := []any{}
	for _, value := range all[min(offset, len(all)):end] {
		listed, _ := value.(map[string]any)
		status, _ := listed["status"].(string)
		nodes = append(nodes, map[string]any{"path": listed["filename"], "changeType": strings.ToUpper(status), "additions": 0, "deletions": 0})
	}
	counts := g.changedFiles(pull)
	answer := maps.Clone(pull)
	answer["changedFiles"], answer["additions"], answer["deletions"] = counts["changed_files"], counts["additions"], counts["deletions"]
	answer["files"] = map[string]any{"totalCount": min(len(all), PullRequestFilesMost), "nodes": nodes,
		"pageInfo": map[string]any{"hasNextPage": end < len(all), "endCursor": base64.RawStdEncoding.EncodeToString([]byte(strconv.Itoa(end)))}}
	if head, ok := g.moved[number]; ok {
		answer["headRefOid"] = head
	}
	if g.nameAnswer != nil {
		return g.nameAnswer(number, offset, answer)
	}
	return answer
}

func (g *codeOwnersGitHub) countFileRead(repo string, number int) {
	g.fileReads[number]++
	key := fmt.Sprintf("%s#%d", repo, number)
	g.listed[key]++
	if g.listOrder != nil {
		g.listOrder = append(g.listOrder, key)
	}
}

func answerWindowComparison(t *testing.T, w http.ResponseWriter, status string) {
	t.Helper()
	switch status {
	case "":
		status = "behind"
	case "gone":
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
		return
	case "unrelated":
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "No common ancestor between base-2 and base."})
		return
	case "refused":
		w.WriteHeader(http.StatusBadGateway)
		mustEncode(t, w, map[string]any{"message": "Server Error"})
		return
	}
	mustEncode(t, w, map[string]any{"status": status})
}

func codeOwnersRule(parameters map[string]any) map[string]any {
	return map[string]any{"type": "pull_request", "parameters": parameters}
}

func newCodeOwnersReconcile(t *testing.T, g *codeOwnersGitHub) *WindowReconcile {
	t.Helper()
	return newCodeOwnersReconcileOf(t, g, "acme/widgets")
}

func answerUnlessGone(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Errorf("encode response: %v", err)
	}
	if _, err := w.Write(body); err != nil {
		t.Logf("the client gave up before its answer: %v", err)
	}
}

func newCodeOwnersReconcileOf(t *testing.T, g *codeOwnersGitHub, repos ...string) *WindowReconcile {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for _, n := range []int{7, 8} {
		for _, repo := range repos {
			seedWindowHead(t, ctx, pool, repo, n, "main")
		}
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	g.fileReads, g.restReads, g.listed = map[int]int{}, map[int]int{}, map[string]int{}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		selection := windowFixtureQuery(t, w, body.Query)
		if selection == nil {
			return
		}
		repositoryFields := selection.at("repository")
		g.mu.Lock()
		slowQuery := g.slowQuery
		g.mu.Unlock()
		if slowQuery != nil {
			slowQuery(fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]), body.Query)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.graphQLReads++
		if g.filesQueryRefused && strings.Contains(body.Query, "files(first:") {
			g.filesQueryRefused = false
			mustEncode(t, w, map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"nameWithOwner": "acme/widgets",
						"pullRequests": map[string]any{
							"pageInfo": map[string]any{"hasNextPage": false},
							"nodes":    []any{nil},
						},
					},
					"rateLimit": map[string]any{"cost": 1},
				},
				"errors": []any{map[string]any{
					"type": "INTERNAL", "message": "changed file count unavailable",
					"path": []any{"repository", "pullRequests", "nodes", 0, "changedFiles"},
				}},
			})
			return
		}
		base := g.base
		if base == "" {
			base = "base"
		}
		data := selection.projectObject(map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}, nil)
		var errs []any
		switch nameWithOwner := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]); {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": nameWithOwner,
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": base}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}, nil)
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			pulls := g.pulls
			page := map[string]any{"hasNextPage": false}
			if g.openPageSize > 0 {
				start := 0
				if cursor, ok := body.Variables["cursor"].(string); ok {
					var err error
					start, err = strconv.Atoi(cursor)
					if err != nil || start < 0 || start >= len(g.pulls) {
						t.Errorf("unexpected open-pull cursor %q", cursor)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
				}
				if start > 0 && g.openLaterBase != "" {
					base = g.openLaterBase
				}
				end := min(start+g.openPageSize, len(g.pulls))
				pulls = g.pulls[start:end]
				if end < len(g.pulls) {
					page = map[string]any{"hasNextPage": true, "endCursor": strconv.Itoa(end)}
				}
			}
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": nameWithOwner,
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": base}},
				"pullRequests":     map[string]any{"pageInfo": page, "nodes": pulls}}, nil)
		case strings.Contains(body.Query, "object(expression:"):
			g.codeOwnersReads++
			if g.codeOwnersRefused {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
				return
			}
			repository := map[string]any{"root": map[string]any{"oid": base}}
			if g.noCommit {
				repository["root"] = nil
			}
			for name, value := range body.Variables {
				expression, _ := value.(string)
				commit, path, ok := strings.Cut(expression, ":")
				if !ok || name == "owner" {
					continue
				}
				if commit != base {
					t.Errorf("the CODEOWNERS read asks for %q, want the base's head %q", expression, base)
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
			for alias, fixture := range repository {
				field := repositoryFields.field(alias)
				if field.name == "object" {
					repository[alias] = field.children.project(fixture, nil)
				} else {
					delete(repository, alias)
				}
			}
			data["repository"] = repository
		case strings.Contains(body.Query, "team(slug:"):
			t.Errorf("the window read a team's members: %s", body.Query)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			repository := repositoryFields.projectObject(map[string]any{"nameWithOwner": nameWithOwner}, nil)
			if strings.Contains(body.Query, "files(first:") {
				g.nameQueries, g.nameLanes = append(g.nameQueries, body.Query), append(g.nameLanes, g.lane)
				if g.nameReply != nil && g.nameReply(w, body.Query) {
					return
				}
			}
			for i, n := range windowAliasNumbers(body.Variables) {
				alias := fmt.Sprintf("p%d", i)
				field := repositoryFields.field(alias)
				if field.name != "pullRequest" {
					continue
				}
				repository[alias] = nil
				for _, pull := range g.pulls {
					if pull["number"] != n {
						continue
					}
					if files := field.children.field("files"); files.name == "files" {
						if g.refusesNames(n) {
							pull = maps.Clone(pull)
							maps.Copy(pull, map[string]any{"files": nil, "changedFiles": 0, "additions": 0, "deletions": 0})
							errs = append(errs, map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query.",
								"path": []any{"repository", alias, "files"}})
						} else {
							pull = g.answerFileNames(t, nameWithOwner, pull, files)
						}
					}
					repository[alias] = field.children.projectObject(pull, nil)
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
		answerUnlessGone(t, w, answer)
	})
	fake.handle("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.comparisons = append(g.comparisons, req.PathValue("basehead"))
		answerWindowComparison(t, w, g.comparison)
	})
	fake.handle("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.lostCommits {
			w.WriteHeader(http.StatusUnprocessableEntity)
			mustEncode(t, w, map[string]any{"message": "No commit found for SHA: " + req.PathValue("sha")})
			return
		}
		_, _ = io.WriteString(w, req.PathValue("sha"))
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
		g.restReads[number]++
		g.countFileRead(req.PathValue("owner")+"/"+req.PathValue("repo"), number)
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
			answerUnlessGone(t, w, all[lo:hi])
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
		g.restReads[number]++
		for _, pull := range g.pulls {
			if pull["number"] != number {
				continue
			}
			head := pull["headRefOid"]
			if moved, ok := g.moved[number]; ok {
				head = moved
			}
			answer := map[string]any{"number": number, "state": "open", "head": map[string]any{"sha": head, "ref": pull["headRefName"]},
				"base": map[string]any{"ref": pull["baseRefName"]}}
			maps.Copy(answer, g.changedFiles(pull))
			mustEncode(t, w, answer)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	options := []githubapp.Option{githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if !g.withoutRateLedger {
		options = append(options, githubapp.WithLimits(codeOwnersSlots{ratelimit.New(pool), g}))
	}
	client := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP}, options...)
	r := NewWindowReconcile(pool, client, &windowTestCI{}, repos, nil)
	r.clock = clocktest.New(windowTestStart)
	return r
}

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

func file(path, previous string) map[string]any {
	f := map[string]any{"filename": path, "status": "modified"}
	if previous != "" {
		f["status"], f["previous_filename"] = "renamed", previous
	}
	return f
}

func sjawharOwns(path string) []mergewindow.CodeOwnerSet {
	return []mergewindow.CodeOwnerSet{{Path: path, Owners: []string{"@sjawhar"}, Members: []string{"sjawhar"}}}
}

func requireOwners(t *testing.T, step string, p mergewindow.PullRequest, rules mergewindow.ReviewRules, sets []mergewindow.CodeOwnerSet, unread bool) {
	t.Helper()
	if p.ReviewRules != rules || !reflect.DeepEqual(p.CodeOwners, sets) || slices.Contains(p.Unread, mergewindow.UnreadCodeOwners) != unread {
		t.Fatalf("%s: #%d holds the review rules %+v and the code owners %+v, unread %q; want %+v, %+v and code owners unread %t",
			step, p.Number, p.ReviewRules, p.CodeOwners, p.Unread, rules, sets, unread)
	}
}

// If this test fails because it is brittle, delete it.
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
		if reads != 2 || files != "7:1 8:2" {
			t.Fatalf("after two passes the CODEOWNERS file was read %d times and the files %s; want 2, and once for each head, #8's by REST too for its renamed file", reads, files)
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
}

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
	if err := r.readApprovedFiles(t.Context(), windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}, []int{7}, nil, nil, &windowPassCost{}); err != nil {
		t.Fatalf("the files read failed: %v", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the refresh's file read", true)
}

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
	fake := r.clock.(*clocktest.Fake)
	end := fake.Now().Add(25 * time.Second)
	g.mu.Lock()
	g.filesRefused = nil
	g.slowFiles = func(number int) {
		if number == 8 {
			if left := end.Sub(fake.Now()); left > 0 {
				fake.Advance(min(10*time.Second, left))
			}
		}
	}
	g.mu.Unlock()
	conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
	ctx, cancel := r.clock.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var cost windowPassCost
	if errs := r.readPassFiles(ctx, r.clock.Now(), []string{"acme/widgets"}, &cost); len(errs) != 0 || cost.filesRead != 1 || cost.filesLeft != 1 {
		t.Fatalf("the file reads whose time ended in #8's list answered %v and counted %d lists read and %d not read; want no failure, #7 read and #8 left", errs, cost.filesRead, cost.filesLeft)
	}
	if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read context ended with %v, want its deadline", err)
	}
	requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, "the pass's file read of #7", true)
	requireSlowFilesRead(t, r, "the file reads cut at #8", "acme/widgets", []int{7}, []int{8})
}

func manyFiles(n int) []any {
	files := make([]any, n)
	for i := range files {
		files[i] = file(fmt.Sprintf("generated/%04d.txt", i), "")
	}
	return files
}

func readCounts(counts map[int]int) string {
	var pairs []string
	for _, n := range slices.Sorted(maps.Keys(counts)) {
		pairs = append(pairs, fmt.Sprintf("%d:%d", n, counts[n]))
	}
	return strings.Join(pairs, " ")
}

func TestOldFileListRefreshesAfterAnOrdinaryBaseMerge(t *testing.T) {
	t.Parallel()
	const repo, oldPath, newPath = "acme/widgets", "skills/old/SKILL.md", "skills/new/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file(oldPath, ""), file("README.md", "")}, 8: {file(oldPath, "")}}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	requireOwners(t, "before the merge", codeOwnersPass(t, r)[7], owned, sjawharOwns(oldPath), false)
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_files set read_at = clock_timestamp() -
			case number when 7 then interval '7 hours' else interval '5 hours' end
		where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{
		`{"kind":"pr","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","changed_files":"2","additions":"0","deletions":"0"}`,
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"merged","forced":"false","code_owners_owed":"false"}`,
	} {
		if wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, payload); err != nil || !wrote {
			t.Fatalf("record %s: wrote %t, %v", payload, wrote, err)
		}
	}
	g.mu.Lock()
	g.files[7], g.files[8] = []any{file(newPath, "")}, []any{file(newPath, "")}
	g.mu.Unlock()
	check := func(step, path string, wantReads int) {
		t.Helper()
		read, err := ReadWindow(ctx, r.pool, repo)
		if err != nil {
			t.Fatal(err)
		}
		if read.Repository == nil || read.Repository.BaseSHA != "merged" || len(read.PullRequests) != 2 {
			t.Fatalf("%s: ordinary push did not advance the base with both pull requests still open", step)
		}
		for i, p := range read.PullRequests {
			want := []string{path, oldPath}[i]
			pr := windowReviewsOf(read)(windowPullRequest(p), p)
			requireOwners(t, step, pr, owned, sjawharOwns(want), false)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.fileReads[7] != wantReads || g.fileReads[8] != 1 {
			t.Fatalf("%s: file reads %s; want 7:%d 8:1", step, readCounts(g.fileReads), wantReads)
		}
	}
	check("after the ordinary push, before refresh", oldPath, 1)
	for range 2 {
		if errs := r.readPassFiles(ctx, r.clock.Now().Add(time.Minute), []string{repo}, &windowPassCost{}); len(errs) != 0 {
			t.Fatal(errs)
		}
		check("after the file phase", newPath, 2)
	}
}

func TestAgedFileReadsWaitForMissingListsAndShareOnePassLimit(t *testing.T) {
	t.Parallel()
	const widgets, other = "acme/widgets", "acme/other"
	repos := []string{widgets, other}
	r, g := newSlowFilesReconcile(t, repos, 18, 0)
	ctx := t.Context()
	codeOwnersPass(t, r)
	if files := windowFilesRead(t, r, repos...); len(files) != 24 {
		t.Fatalf("initial pass recorded %d files, want 24", len(files))
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_files set read_at = statement_timestamp() -
			(case when number = 8 then 30 when number = 18 then 8 else number end) * interval '1 hour'
		where (repo = $1 and number % 2 = 1) or (repo = $2 and number % 2 = 0)`, widgets, other); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `delete from pull_request_window_files where repo = $1 and number = 8`, widgets); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.listOrder = []string{}
	g.filesRefused = map[int]bool{17: true}
	g.mu.Unlock()
	pass := func(want ...string) {
		t.Helper()
		codeOwnersPass(t, r)
		g.mu.Lock()
		defer g.mu.Unlock()
		if !slices.Equal(g.listOrder, want) {
			t.Fatalf("listed %v, want %v", g.listOrder, want)
		}
		g.listOrder = g.listOrder[:0]
	}
	pass(widgets+"#8", other+"#8", widgets+"#17", other+"#16", widgets+"#15", other+"#14",
		widgets+"#13", other+"#12", widgets+"#11", other+"#10", widgets+"#9")
	requireSlowFilesRead(t, r, "after #17's failed refresh", widgets, []int{17}, nil)
	if _, err := r.pool.Exec(ctx, `update merge_window_file_failures set failed_at = clock_timestamp() - interval '59 minutes'
		where repo = $1 and number = 17`, widgets); err != nil {
		t.Fatal(err)
	}
	pass(other+"#18", widgets+"#7")
	if _, err := r.pool.Exec(ctx, `update merge_window_file_failures set failed_at = clock_timestamp() - interval '61 minutes'
		where repo = $1 and number = 17`, widgets); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	delete(g.filesRefused, 17)
	g.mu.Unlock()
	pass(widgets + "#17")
	pass()
}

func TestAgedFileReadDoesNotOverrideNewerPullRequestCounts(t *testing.T) {
	t.Parallel()
	const repo, path = "acme/widgets", "skills/x/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file(path, "")}}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	requireOwners(t, "original list", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp() - interval '7 hours'
		where repo = $1 and number = 7`, repo); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	g.mu.Lock()
	g.slowFiles = func(number int) {
		if number == 7 {
			once.Do(func() {
				const payload = `{"kind":"pr","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","changed_files":"2","additions":"0","deletions":"0"}`
				if wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, payload); err != nil || !wrote {
					t.Errorf("record newer counts: wrote %t, %v", wrote, err)
				}
			})
		}
	}
	g.mu.Unlock()
	requireOwners(t, "older listing overtaken by event", codeOwnersPass(t, r)[7], owned, nil, true)
	g.mu.Lock()
	g.files[7] = []any{file(path, ""), file("README.md", "")}
	g.mu.Unlock()
	requireOwners(t, "required read at the newer counts", codeOwnersPass(t, r)[7], owned, sjawharOwns(path), false)
}

func TestAgedFileReadKeepsCompleteListOnTruncation(t *testing.T) {
	t.Parallel()
	for _, oversized := range []bool{true, false} {
		name := "GitHub file cap"
		if oversized {
			name = "oversized page"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkTruncatedAgedFileRead(t, oversized)
		})
	}
}

func checkTruncatedAgedFileRead(t *testing.T, oversized bool) {
	t.Helper()
	const repo, oldPath, newPath = "acme/widgets", "skills/old/SKILL.md", "skills/new/SKILL.md"
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files:      map[int][]any{7: {file(oldPath, "")}}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	requireOwners(t, "complete list", codeOwnersPass(t, r)[7], owned, sjawharOwns(oldPath), false)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp() - interval '7 hours'
		where repo = $1 and number = 7`, repo); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	wantReads := 2
	if oversized {
		g.listing = map[int][]byte{7: []byte(`[{"filename":"` + newPath + `","patch":"` + strings.Repeat("x", githubapp.PollResponseLimit) + `"}]`)}
		wantReads = 3
	} else {
		g.paged = map[int][]any{7: manyFiles(PullRequestFilesMost)}
		g.changed = map[int]int{7: PullRequestFilesMost + 1}
	}
	g.mu.Unlock()
	requireOwners(t, "truncated reread", codeOwnersPass(t, r)[7], owned, sjawharOwns(oldPath), false)
	g.mu.Lock()
	reads := g.fileReads[7]
	delete(g.listing, 7)
	delete(g.paged, 7)
	delete(g.changed, 7)
	g.files[7] = []any{file(newPath, "")}
	g.mu.Unlock()
	if reads != wantReads {
		t.Fatalf("file requests = %d, want %d including the initial request", reads, wantReads)
	}
	requireOwners(t, "during cooldown", codeOwnersPass(t, r)[7], owned, sjawharOwns(oldPath), false)
	if tag, err := r.pool.Exec(ctx, `update merge_window_file_failures set failed_at = clock_timestamp() - interval '61 minutes'
		where repo = $1 and number = 7`, repo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age failed reread record: %v, %v", tag, err)
	}
	requireOwners(t, "after retry", codeOwnersPass(t, r)[7], owned, sjawharOwns(newPath), false)
}

func TestAgedFileReadCommitsOnlyCurrentListAndCounts(t *testing.T) {
	t.Parallel()
	const repo, oldPath, newPath = "acme/widgets", "skills/old/SKILL.md", "skills/new/SKILL.md"
	const sameCounts = `{"kind":"pr","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","changed_files":"2","additions":"0","deletions":"0"}`
	for _, scenario := range []struct {
		name, event string
		forced      bool
	}{
		{name: "newer event repeats counts", event: sameCounts},
		{name: "base force push", event: `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"rewritten","forced":"true"}`, forced: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule},
				codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
				files:      map[int][]any{7: {file(oldPath, ""), file("README.md", "")}}}
			r := newCodeOwnersReconcile(t, g)
			ctx := t.Context()
			requireOwners(t, "complete list", codeOwnersPass(t, r)[7], owned, sjawharOwns(oldPath), false)
			record := func(payload string) error {
				wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, payload)
				if err != nil || !wrote {
					return fmt.Errorf("record event: wrote %t, %v", wrote, err)
				}
				return nil
			}
			if err := record(sameCounts); err != nil {
				t.Fatal(err)
			}
			var oldRead time.Time
			if err := r.pool.QueryRow(ctx, `update pull_request_window_files set read_at = clock_timestamp() - interval '7 hours'
				where repo = $1 and number = 7 returning read_at`, repo).Scan(&oldRead); err != nil {
				t.Fatal(err)
			}
			recorded := make(chan error, 1)
			once := sync.OnceFunc(func() { recorded <- record(scenario.event) })
			g.mu.Lock()
			g.files[7] = []any{file(newPath, "")}
			g.slowFiles = func(n int) {
				if n == 7 {
					once()
				}
			}
			g.mu.Unlock()
			after := codeOwnersPass(t, r)[7]
			select {
			case err := <-recorded:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("reread did not overlap the event")
			}
			if !scenario.forced {
				requireOwners(t, "same-count event", after, owned, sjawharOwns(newPath), false)
				return
			}
			requireOwners(t, "force push invalidates the old list", after, owned, nil, true)
			var readAt time.Time
			var count int
			if err := r.pool.QueryRow(ctx, `select f.read_at, w.changed_files from pull_request_window_files f
				join pull_request_window_facts w using (repo, number) where f.repo = $1 and f.number = 7`, repo).Scan(&readAt, &count); err != nil {
				t.Fatal(err)
			}
			g.mu.Lock()
			g.base = "rewritten"
			g.files[7] = []any{file(newPath, ""), file("README.md", "")}
			g.mu.Unlock()
			if !readAt.Equal(oldRead) || count != 2 {
				t.Errorf("invalidated reread changed the cached list timestamp from %s to %s or counts from 2 to %d", oldRead, readAt, count)
			}
			requireOwners(t, "required read on rewritten base", codeOwnersPass(t, r)[7], owned, sjawharOwns(newPath), false)
		})
	}
}

func TestAgedFileReadsUseOnlyTimeLeftAfterCatchUp(t *testing.T) {
	t.Parallel()
	for _, pageTime := range []time.Duration{0, 25 * time.Second} {
		t.Run(pageTime.String(), func(t *testing.T) {
			t.Parallel()
			const agedRepo, catchUpRepo = "acme/widgets", "acme/other"
			repos := []string{agedRepo, catchUpRepo}
			r, g := newSlowFilesReconcile(t, repos, 8, 0)
			ctx := t.Context()
			codeOwnersPass(t, r)
			if _, err := r.pool.Exec(ctx, `
				update pull_request_window_files set read_at = clock_timestamp() - interval '7 hours'
				where repo = $1 and number = 7`, agedRepo); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into merge_window_base_force_pushes
				(repo, base_ref, pushed_at, invalidated_at, bootstrap_at)
				values ($1, 'main', '-infinity', clock_timestamp(), clock_timestamp())`, catchUpRepo); err != nil {
				t.Fatal(err)
			}
			fake := r.clock.(*clocktest.Fake)
			g.mu.Lock()
			g.listOrder = []string{}
			g.slowFiles = func(int) { fake.Advance(pageTime) }
			g.mu.Unlock()
			if errs := r.readPassFiles(ctx, r.clock.Now(), repos, &windowPassCost{}); len(errs) != 0 {
				t.Fatal(errs)
			}
			want := []string{catchUpRepo + "#7", catchUpRepo + "#8"}
			if pageTime == 0 {
				want = append(want, agedRepo+"#7")
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if !slices.Equal(g.listOrder, want) {
				t.Fatalf("file requests = %v, want %v", g.listOrder, want)
			}
		})
	}
}

func TestAgedFileReadsSkipRateLimitedRepositoryBeforeChoosing(t *testing.T) {
	t.Parallel()
	const limitedRepo, availableRepo = "acme/widgets", "acme/other"
	repos := []string{limitedRepo, availableRepo}
	r, g := newSlowFilesReconcile(t, repos, 18, 0)
	ctx := t.Context()
	codeOwnersPass(t, r)
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_files set read_at = clock_timestamp() -
			case when repo = $1 then interval '8 hours' else interval '7 hours' end
		where repo = $1 or (repo = $2 and number = 7)`, limitedRepo, availableRepo); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.listOrder = []string{}
	g.mu.Unlock()
	r.readAgedPassFiles(ctx, repos, map[string]bool{limitedRepo: true}, &windowPassCost{})
	g.mu.Lock()
	defer g.mu.Unlock()
	if want := []string{availableRepo + "#7"}; !slices.Equal(g.listOrder, want) {
		t.Fatalf("file requests = %v, want %v; held lists must not fill the pass limit", g.listOrder, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassAnswersEachPullRequestsFilesOnceAtItsHead(t *testing.T) {
	t.Parallel()
	page := func(name string, bytes int) []byte {
		return []byte(`[{"filename":"` + name + `","status":"modified","patch":"` + strings.Repeat("a", bytes) + `"}]`)
	}
	patch := strings.Repeat("b", 3<<19)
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
		namesRefusedOf:  map[int]bool{10: true},
		changed:         map[int]int{8: 1, 9: 1},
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

func TestAListOfThreeThousandFilesIsWholeOnlyWhereGitHubCountsAsMany(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		listed  []any
		changed int
		unread  string
		pages   int
	}{
		{"no count", manyFiles(PullRequestFilesMost), 0, "", 1 + 30 + 30},
		{"a smaller count", manyFiles(PullRequestFilesMost), PullRequestFilesMost - 1, "", 1 + 30 + 30},
		{"a larger count", manyFiles(PullRequestFilesMost), PullRequestFilesMost + 1, "GitHub lists 3000 of its 3001 files, the most it lists", 1},
		{"one file listed twice", append(manyFiles(PullRequestFilesMost-1), file("generated/0000.txt", "")), PullRequestFilesMost, "", 30 + 30 + 30},
		{"one file listed twice below the cap", append(manyFiles(PullRequestFilesMost-2), file("generated/0000.txt", "")), PullRequestFilesMost - 1, "", 30 + 30 + 30},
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
				if lists, paths, unread, _ := stored(); lists != 1 || paths != PullRequestFilesMost || unread != "" || pages() != row.pages {
					t.Fatalf("once GitHub counts 3,000, the pass at the same head stored %d lists of #7, %d paths, unread %q, over %d pages in all; want one whole list of 3000 paths, over %d pages",
						lists, paths, unread, pages(), row.pages)
				}
				return
			}
			codeOwnersPass(t, r)
			if lists, paths, unread, failures := stored(); lists != 1 || paths != 0 || unread != row.unread || failures != 0 || pages() != row.pages {
				t.Fatalf("over two passes at one head #7's list was stored %d times with %d paths, unread %q, beside %d failures, over %d pages; want once, unread %q, no failure, over %d pages",
					lists, paths, unread, failures, pages(), row.unread, row.pages)
			}
		})
	}
}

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

func TestBaseInvalidationRecoversCurrentCodeOwnerFacts(t *testing.T) {
	t.Parallel()
	for _, why := range []string{"uncertain base", "bootstrap", "force-push"} {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			checkCodeOwnersAfterBaseInvalidation(t, why)
		})
	}
}

func checkCodeOwnersAfterBaseInvalidation(t *testing.T, why string) {
	t.Helper()
	const repo, path = "acme/widgets", "skills/x/SKILL.md"
	const changedPath, secondPath = "docs/actual-change.md", "docs/second-change.md"
	const first = 7
	const last = first + windowFileReads + 9
	const retired, movedMergeBase, changedHead = first + 1, first + 2, first + 3
	before := strings.Repeat("a", 40)
	after := before
	if why == "force-push" {
		after = strings.Repeat("b", 40)
	}
	r, g := newSlowFilesReconcile(t, []string{repo}, last, 0)
	oldSide := strings.Repeat("d", 40)
	var acceptedLaggingBase atomic.Bool
	r.fileBaseProof = func(_ context.Context, req conflicts.FileListBaseRequest) ([]conflicts.FileListBaseStatus, error) {
		answers := make([]conflicts.FileListBaseStatus, len(req.Pulls))
		for i, pair := range req.Pulls {
			answers[i] = conflicts.FileListBaseSame
			switch {
			case pair.Base == oldSide:
				answers[i] = conflicts.FileListBaseNotAncestor
			case pair.Base == before && pair.Head == fmt.Sprintf("head-%d", movedMergeBase):
				answers[i] = conflicts.FileListBaseChanged
			case pair.Base == before && pair.Head == "head-7" && pair.Base != req.LiveBase:
				acceptedLaggingBase.Store(true)
			}
			if pair.Head == "different-head" {
				t.Error("the worker was asked to prove a pull whose head differs from the held head")
			}
		}
		return answers, nil
	}
	g.base = before
	g.rulesETag = `"owner-rules"`
	g.codeOwners[".github/CODEOWNERS"] += changedPath + " @reviewer\n" + secondPath + " @editor\n"
	r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake)}
	codeOwnersPass(t, r)
	initial := codeOwnersPass(t, r)
	if got, want := len(initial), last-first+1; got != want {
		t.Fatalf("snapshot before the push includes %d pull requests, want %d", got, want)
	}
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	if why == "uncertain base" {
		wrote, err := markWindowLostBaseMove(t.Context(), r.pool, repo, "main", before)
		if err != nil || !wrote {
			t.Fatalf("record the first uncertain base: wrote=%t, err=%v", wrote, err)
		}
		codeOwnersPass(t, r)
		initial = codeOwnersPass(t, r)
		if _, err := r.pool.Exec(t.Context(), `
			update merge_window_file_bootstrap_budget set used = $1, last_admitted_at = clock_timestamp()`,
			windowFileBootstrapRequests); err != nil {
			t.Fatal(err)
		}
	}
	for n := first; n <= last; n++ {
		requireOwners(t, "before the latest invalidation", initial[n], rules, sjawharOwns(path), false)
	}

	const legacy, newer, changed, renamed, incomplete = last - 4, last - 3, last - 2, last - 1, last
	recordCounts := func(n, count int) {
		t.Helper()
		var at time.Time
		if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		payload := fmt.Sprintf(`{"kind":"pr","repo":"acme/widgets","number":"%d","head_sha":"head-%d","base_ref":"main","updated_at":"%s","changed_files":"%d","additions":"0","deletions":"0"}`,
			n, n, at.Format(time.RFC3339Nano), count)
		if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, payload); err != nil || !wrote {
			t.Fatalf("record pull request #%d's counts: wrote=%t, err=%v", n, wrote, err)
		}
	}
	recordCounts(changed, 1)
	var countReadAt time.Time
	if err := r.pool.QueryRow(t.Context(), `
		select file_counts_read_at from pull_request_window_facts where repo = $1 and number = $2`,
		repo, changed).Scan(&countReadAt); err != nil {
		t.Fatal(err)
	}
	countFreeEvent := fmt.Sprintf(`{"kind":"pr","repo":"%s","action":"labeled","number":"%d","head_sha":"head-%d","base_ref":"main"}`, repo, changed, changed)
	if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, countFreeEvent); err != nil || !wrote {
		t.Fatalf("record pull request #%d's event without counts: wrote=%t, err=%v", changed, wrote, err)
	}
	var afterCountFreeEvent *time.Time
	if err := r.pool.QueryRow(t.Context(), `
		select file_counts_read_at from pull_request_window_facts where repo = $1 and number = $2`,
		repo, changed).Scan(&afterCountFreeEvent); err != nil {
		t.Fatal(err)
	}
	if afterCountFreeEvent == nil || !afterCountFreeEvent.Equal(countReadAt) {
		t.Errorf("event without counts changed the count timestamp from %v to %v", countReadAt, afterCountFreeEvent)
	}
	if why == "bootstrap" {
		recordCounts(legacy, 1)
	}
	var fileQueries atomic.Int32
	g.mu.Lock()
	g.slowQuery = func(_, query string) {
		if strings.Contains(query, "files(first:25)") {
			fileQueries.Add(1)
		}
	}
	g.base = after
	g.openPageSize = 100
	g.files[changed] = []any{file(changedPath, ""), file(secondPath, "")}
	g.files[renamed] = []any{file("docs/moved.md", path)}
	g.filesRefused = map[int]bool{incomplete: true}
	for _, pull := range g.pulls {
		number := pull["number"].(int)
		filename, status, hasNext := path, "MODIFIED", number == incomplete
		switch number {
		case changed:
			filename = changedPath
		case renamed:
			filename, status = "docs/moved.md", "RENAMED"
		}
		pull["baseRefOid"] = after
		pull["changedFiles"], pull["additions"], pull["deletions"] = 1, 0, 0
		pull["files"] = map[string]any{
			"totalCount": 1,
			"pageInfo":   map[string]any{"hasNextPage": hasNext},
			"nodes":      []any{map[string]any{"path": filename, "changeType": status}},
		}
		if number == changed {
			pull["changedFiles"] = 2
			files := pull["files"].(map[string]any)
			files["totalCount"] = 2
			files["nodes"] = append(files["nodes"].([]any), map[string]any{"path": secondPath, "changeType": "ADDED"})
		}
	}
	g.mu.Unlock()
	switch why {
	case "force-push":
		push := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "push", Delivery: "base-rewrite", Body: map[string]any{
			"ref": "refs/heads/main", "before": before, "after": after, "forced": true,
			"repository": map[string]any{"full_name": repo, "name": "widgets", "owner": map[string]any{"login": "acme"}},
		}})
		wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, push.Payload)
		if err != nil || !wrote {
			t.Fatalf("record base force-push: wrote=%t, err=%v", wrote, err)
		}
	case "bootstrap":
		migrateSavedWindowLists(t, r.pool)
		recordCounts(newer, 2)
		if _, err := r.pool.Exec(t.Context(), `
			update pull_request_window_facts set changed_files = 2, additions = 0, deletions = 0
			where repo = $1 and number = $2`, repo, legacy); err != nil {
			t.Fatal(err)
		}
	case "uncertain base":
		wrote, err := markWindowLostBaseMove(t.Context(), r.pool, repo, "main", before)
		if err != nil || !wrote {
			t.Fatalf("record an uncertain base: wrote=%t, err=%v", wrote, err)
		}
	}
	var metadataUpdatedAt time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&metadataUpdatedAt); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	for _, pull := range g.pulls {
		if pull["number"] == changed {
			pull["updatedAt"] = metadataUpdatedAt.Format(time.RFC3339Nano)
		}
	}
	g.mu.Unlock()
	var invalidated, catchUp int
	if err := r.pool.QueryRow(t.Context(), `
		select (select count(*) from pull_request_window_files where repo = $1) -
			(select count(*) from merge_window_current_file_lists where repo = $1),
			(select count(*) from (`+windowCatchUpFileLists+`) catch_up)`, repo).Scan(&invalidated, &catchUp); err != nil {
		t.Fatal(err)
	}
	wantCatchUp := len(initial)
	if why == "force-push" {
		wantCatchUp = 0
	}
	if invalidated != len(initial) || catchUp != wantCatchUp {
		t.Fatalf("%d invalidated and %d in catch-up, want %d and %d", invalidated, catchUp, len(initial), wantCatchUp)
	}
	wantFileQueries := int32(2)
	var changedHeadReads int
	if why == "uncertain base" {
		var uncertain, noPush bool
		var used int
		if err := r.pool.QueryRow(t.Context(), `
			select uncertain, pushed_at = '-infinity', (select used from merge_window_file_bootstrap_budget)
			from merge_window_base_force_pushes where repo = $1 and base_ref = 'main'`, repo).Scan(&uncertain, &noPush, &used); err != nil {
			t.Fatal(err)
		}
		if !uncertain || !noPush || used != windowFileBootstrapRequests {
			t.Fatalf("second uncertain base with no push and exhausted allowance: uncertain=%t, no push=%t, used=%d", uncertain, noPush, used)
		}
		if _, err := r.pool.Exec(t.Context(), `
			update merge_window_repositories set complete_read_at = clock_timestamp() where repo = $1`, repo); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.filesQueryRefused = true
		g.mu.Unlock()
		requireOwners(t, "a refused file query leaves the invalidated list unread", codeOwnersPass(t, r)[first], rules, nil, true)
		next := strings.Repeat("c", 40)
		g.mu.Lock()
		g.openLaterBase = next
		g.pulls[len(g.pulls)-1]["baseRefOid"] = next
		g.mu.Unlock()
		requireOwners(t, "the second pull page observed a later base than the first", codeOwnersPass(t, r)[first], rules, nil, true)
		g.mu.Lock()
		for _, pull := range g.pulls {
			pull["baseRefOid"] = next
		}
		g.pulls[len(g.pulls)-1]["baseRefOid"] = before
		g.pulls[0]["baseRefOid"] = before
		g.pulls[retired-first]["baseRefOid"] = oldSide
		g.pulls[movedMergeBase-first]["baseRefOid"] = before
		g.pulls[changedHead-first]["headRefOid"] = "different-head"
		g.filesRefused[changedHead] = true
		changedHeadReads = g.fileReads[changedHead]
		g.openLaterBase = ""
		g.base = next
		g.mu.Unlock()
		wantFileQueries = 5
	}
	refreshed := codeOwnersPass(t, r)
	uncertainReasons := map[int]string{
		retired:        "a base that no longer belongs to the live history",
		movedMergeBase: "a fast-forward that changes the merge base",
		changedHead:    "a response for a different pull request head",
	}
	if why == "uncertain base" && !acceptedLaggingBase.Load() {
		t.Fatal("the lagging base was not checked against the live tip")
	}
	if why == "uncertain base" {
		g.mu.Lock()
		reads := g.fileReads[changedHead] - changedHeadReads
		g.mu.Unlock()
		if reads != 1 {
			t.Fatalf("the new head fell back to REST %d times, want one", reads)
		}
	}
	if got := len(refreshed); got != len(initial) {
		t.Fatalf("snapshot after the push includes %d pull requests, want %d", got, len(initial))
	}
	var unread []int
	for n := first; n < changed; n++ {
		if (n == newer || n == legacy) && why == "bootstrap" {
			continue
		}
		if _, unproven := uncertainReasons[n]; unproven && why == "uncertain base" {
			continue
		}
		if slices.Contains(refreshed[n].Unread, mergewindow.UnreadCodeOwners) {
			unread = append(unread, n)
		}
	}
	if len(unread) != 0 {
		t.Fatalf("after one pass, %d of %d pull requests with unchanged files have unread code owners: %v", len(unread), changed-first, unread)
	}
	for n := first; n <= last; n++ {
		switch n {
		case changed:
			requireOwners(t, "two newly owned paths replace the counts preserved through the event without counts", refreshed[n], rules, []mergewindow.CodeOwnerSet{
				{Path: changedPath, Owners: []string{"@reviewer"}, Members: []string{"reviewer"}},
				{Path: secondPath, Owners: []string{"@editor"}, Members: []string{"editor"}},
			}, false)
		case incomplete:
			requireOwners(t, "a partial GraphQL list and a refused REST read prove nothing", refreshed[n], rules, nil, true)
		case renamed:
			if why == "uncertain base" {
				requireOwners(t, "a rename misses its previous path and the REST allowance is spent", refreshed[n], rules, nil, true)
			} else {
				requireOwners(t, "REST confirms the rename's previous path", refreshed[n], rules, sjawharOwns(path), false)
			}
		default:
			if (n == newer || n == legacy) && why == "bootstrap" {
				requireOwners(t, "conflicting counts written after invalidation keep the row unread", refreshed[n], rules, nil, true)
				continue
			}
			if reason, unproven := uncertainReasons[n]; unproven && why == "uncertain base" {
				requireOwners(t, reason, refreshed[n], rules, nil, true)
				continue
			}
			requireOwners(t, "after the push", refreshed[n], rules, sjawharOwns(path), false)
		}
	}
	if got := fileQueries.Load(); got != wantFileQueries {
		t.Fatalf("asked %d open-list queries with file paths, want %d", got, wantFileQueries)
	}
	codeOwnersPass(t, r)
	if got := fileQueries.Load(); got != wantFileQueries {
		t.Fatalf("the next complete pass repeated the file query while REST was still owed (%d queries)", got)
	}
	if why == "uncertain base" {
		if _, err := r.pool.Exec(t.Context(), `
			update merge_window_file_bootstrap_budget
			set last_admitted_at = clock_timestamp() - interval '1 hour 1 second'`); err != nil {
			t.Fatal(err)
		}
		requireOwners(t, "the reopened allowance reads the rename source", codeOwnersPass(t, r)[renamed], rules, sjawharOwns(path), false)
	}
	if why == "force-push" {
		newHeadEvent := fmt.Sprintf(`{"kind":"pr","repo":"%s","action":"synchronize","number":"%d","head_sha":"head-next","base_ref":"main"}`, repo, changed)
		if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, newHeadEvent); err != nil || !wrote {
			t.Fatalf("record the new head without counts: wrote=%t, err=%v", wrote, err)
		}
		var currentHead string
		var countsCleared bool
		if err := r.pool.QueryRow(t.Context(), `
			select head_sha, changed_files is null and additions is null and deletions is null and file_counts_read_at is null
			from pull_request_window_facts where repo = $1 and number = $2`, repo, changed).Scan(&currentHead, &countsCleared); err != nil {
			t.Fatal(err)
		}
		if currentHead != "head-next" || !countsCleared {
			t.Errorf("event without counts for head-next stored head %q, counts cleared=%t", currentHead, countsCleared)
		}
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
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","forced":"true","after":"replacement"}`); err != nil {
		t.Fatal(err)
	}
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
	refreshErr := refresh.readApprovedFiles(ctx, target, backlog, nil, nil, &windowPassCost{})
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
	if err := r.readApprovedFiles(ctx, target, []int{7}, nil, nil, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	if err := r.readHeadsFiles(ctx, target, heads, nil, nil, false, &windowPassCost{}); err != nil {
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
	if err := storetest.WithTestDeadline(t, &store.Store{Pool: pool}).Migrate(t.Context()); err != nil {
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
		if err := r.readApprovedFiles(t.Context(), target, []int{7}, nil, nil, &windowPassCost{}); err != nil {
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

// A former holder's read of the CODEOWNERS file at the old base, answered after its successor
// stored the new base's rules and owners, records nothing: the code owners stay those of the base
// the repository's rules were read at.
func TestACodeOwnersReadOfAHolderThatLostItsLeaseKeepsItsSuccessorsOwners(t *testing.T) {
	t.Parallel()
	const repo, oldOwners, newOwners = "acme/widgets", "skills/ @old-owner\n", "skills/ @new-owner\n"
	ctx := t.Context()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": oldOwners}, base: "base-a",
		withoutRateLedger: true}
	r := newCodeOwnersReconcile(t, g)
	formerLease, successorLease := windowLeases(t, r)
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	g.mu.Lock()
	g.slowQuery = func(_, query string) {
		if strings.Contains(query, "object(expression:") && held.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	g.mu.Unlock()
	former := loseWindowLease(t, r, formerLease, entered, sync.OnceFunc(func() { close(release) }), r.Pass)

	g.mu.Lock()
	g.base, g.codeOwners = "base-b", map[string]string{".github/CODEOWNERS": newOwners}
	g.mu.Unlock()
	successor := NewWindowReconcile(r.pool, r.github, &windowTestCI{}, r.repos, nil)
	successor.clock = clocktest.New(windowTestStart)
	if err := windowSuccessor(t, successor, successorLease, successor.Pass); err != nil {
		t.Fatalf("the successor's pass: %v", err)
	}
	recorded := func() string {
		t.Helper()
		var base, content string
		if err := r.pool.QueryRow(ctx, `select base_sha, content from merge_window_code_owners where repo = $1`, repo).Scan(&base, &content); err != nil {
			t.Fatalf("read the code owners: %v", err)
		}
		read, err := ReadWindow(ctx, r.pool, repo)
		if err != nil || read.Repository == nil {
			t.Fatalf("read the repository: %+v, %v", read.Repository, err)
		}
		return fmt.Sprintf("repository base %s, code owners base %s content %q", read.Repository.BaseSHA, base, content)
	}
	want := fmt.Sprintf("repository base base-b, code owners base base-b content %q", newOwners)
	if got := recorded(); got != want {
		t.Fatalf("control: the successor's pass recorded %s, want %s", got, want)
	}

	g.mu.Lock()
	g.base, g.codeOwners = "base-a", map[string]string{".github/CODEOWNERS": oldOwners}
	g.mu.Unlock()
	former.refused(t)
	if got := recorded(); got != want {
		t.Fatalf("after the former holder's late CODEOWNERS read at base-a: %s, want its successor's %s", got, want)
	}
}

// A former holder's file list of a pull request's head, answered after its successor stored the
// list of the head the pull request moved to, records nothing, whether a pass or a refresh read it.
func TestAFileListReadOfAHolderThatLostItsLeaseKeepsItsSuccessorsList(t *testing.T) {
	t.Parallel()
	for _, refresh := range []bool{false, true} {
		name := "pass"
		if refresh {
			name = "refresh"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const repo, oldPath, newPath = "acme/widgets", "skills/old/SKILL.md", "skills/new/SKILL.md"
			ctx := t.Context()
			g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
				files: map[int][]any{9: {file(oldPath, "")}}, withoutRateLedger: true}
			r := newCodeOwnersReconcile(t, g)
			codeOwnersPass(t, r)
			seedWindowHead(t, ctx, r.pool, repo, 9, "main")
			g.mu.Lock()
			g.pulls = append(g.pulls, windowTestPull(9, "main"))
			g.mu.Unlock()
			read := func(r *WindowReconcile) func(context.Context) error {
				if refresh {
					return r.Refresh
				}
				return r.Pass
			}
			if refresh {
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo},
					`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"9","head_sha":"head-9","author":"alice","state":"approved","review_id":"9","commit_id":"head-9","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
					t.Fatal(err)
				}
			}
			formerLease, successorLease := windowLeases(t, r)
			entered, release := make(chan struct{}), make(chan struct{})
			var held atomic.Bool
			g.mu.Lock()
			g.slowFiles = func(number int) {
				if number == 9 && held.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			g.mu.Unlock()
			former := loseWindowLease(t, r, formerLease, entered, sync.OnceFunc(func() { close(release) }), read(r))

			g.mu.Lock()
			g.pulls[2]["headRefOid"], g.files[9] = "head-9b", []any{file(newPath, "")}
			g.mu.Unlock()
			if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: repo, Number: 9, HeadSHA: "head-9b", HeadRef: "branch-9", BaseRef: "main", State: "open"}); err != nil {
				t.Fatal(err)
			}
			if refresh {
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo},
					`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"9","head_sha":"head-9b","author":"bob","state":"approved","review_id":"91","commit_id":"head-9b","submitted_at":"2026-01-01T00:01:00Z"}`); err != nil {
					t.Fatal(err)
				}
			}
			successor := NewWindowReconcile(r.pool, r.github, &windowTestCI{}, r.repos, nil)
			successor.clock = clocktest.New(windowTestStart)
			if err := windowSuccessor(t, successor, successorLease, read(successor)); err != nil {
				t.Fatalf("the successor's %s: %v", name, err)
			}
			recorded := func() string {
				t.Helper()
				var head string
				var files []string
				if err := r.pool.QueryRow(ctx, `select head_sha, files from pull_request_window_files where repo = $1 and number = 9`, repo).Scan(&head, &files); err != nil {
					t.Fatalf("read #9's file list: %v", err)
				}
				return fmt.Sprintf("head %s, files %v", head, files)
			}
			want := "head head-9b, files [" + newPath + "]"
			if got := recorded(); got != want {
				t.Fatalf("control: the successor's %s recorded %s, want %s", name, got, want)
			}

			g.mu.Lock()
			g.files[9], g.moved = []any{file(oldPath, "")}, map[int]string{9: "head-9"}
			g.mu.Unlock()
			former.refused(t)
			if got := recorded(); got != want {
				t.Fatalf("after the former holder's late list of head-9: %s, want its successor's %s", got, want)
			}
		})
	}
}
