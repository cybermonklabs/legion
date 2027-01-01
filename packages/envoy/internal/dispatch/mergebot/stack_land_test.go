package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type stackWrites struct {
	mergebotgithub.LandWrites
	g *landingGitHub
}

func (w stackWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	return w.g.PostCheck(ctx, repo, post, beforeSend)
}

func (w stackWrites) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	return w.g.SquashMerge(ctx, repo, number, head, message, workflows)
}

type stackGrants struct{}

func (stackGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "stack-placeholder-" + profile}, nil
}

type stackReadHook struct {
	mergebot.LandWrites
	afterRead func()
}

func (w stackReadHook) StackOf(ctx context.Context, repo string, number int) (mergebot.GitHubStack, error) {
	stack, err := w.LandWrites.StackOf(ctx, repo, number)
	w.afterRead()
	return stack, err
}

type stackGitHub struct {
	t *testing.T
	g *landingGitHub

	mu          sync.Mutex
	writes      []string
	bodies      []map[string]any
	atCall      []map[string]string
	stackBodies []map[string]any
}

func (h *stackGitHub) serve(w http.ResponseWriter, r *http.Request) {
	repo := "/repos/" + stagingRepo
	path := r.URL.Path
	answer := func(status int, v any) {
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(v); err != nil {
			h.t.Errorf("encode the stand-in's answer: %v", err)
		}
	}
	permissions := map[string]string{"checks": "write", "contents": "write", "pull_requests": "write", "metadata": "read"}
	switch {
	case path == "/app":
		answer(http.StatusOK, map[string]any{"id": 42, "slug": "merge-bot-tests"})
		return
	case path == repo+"/installation":
		answer(http.StatusOK, map[string]any{"id": 7, "permissions": permissions})
		return
	case path == repo:
		answer(http.StatusOK, map[string]any{"id": 11, "full_name": stagingRepo})
		return
	case path == "/app/installations/7" && r.Method == http.MethodGet:
		answer(http.StatusOK, map[string]any{"id": 7, "permissions": permissions})
		return
	case path == "/app/installations/7/access_tokens" && r.Method == http.MethodPost:
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		answer(http.StatusCreated, map[string]any{"token": "ghs_stack", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
			"permissions": asked.Permissions, "repositories": []map[string]any{{"id": 11, "full_name": stagingRepo}}})
		return
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.mu.Lock()
		h.writes = append(h.writes, r.Method+" "+path)
		h.mu.Unlock()
	}
	tail, _ := strings.CutPrefix(path, repo+"/pulls/")
	parts := strings.Split(tail, "/")
	number, _ := strconv.Atoi(parts[0])
	switch {
	case r.Method == http.MethodPut && len(parts) == 2 && parts[1] == "merge-async":
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			h.t.Errorf("decode the merge-async body %q: %v", body, err)
		}
		sha, _ := fields["sha"].(string)
		h.mu.Lock()
		h.bodies = append(h.bodies, fields)
		h.atCall = append(h.atCall, h.g.layerChecks(number))
		h.mu.Unlock()
		message, _ := fields["commit_message"].(string)
		id, err := h.g.MergeStack(r.Context(), stagingRepo, number, sha, message, false)
		var refusal *mergebot.MergeRefusal
		switch {
		case errors.As(err, &refusal):
			answer(http.StatusUnprocessableEntity, map[string]any{"message": refusal.Reason})
			return
		case err != nil:
			answer(http.StatusBadGateway, map[string]any{"message": err.Error()})
			return
		}
		if _, action := fields["merge_action"]; action {
			h.g.failRequest(id, "Enqueuer is not authorized to merge")
		} else if fields["merge_method"] != "squash" {
			h.g.failRequest(id, "the branch's rules allow squash merges alone")
		}
		answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": id, "merge_method": fields["merge_method"], "merge_action": "default"}})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "merge-async":
		state, err := h.g.StackMerge(r.Context(), stagingRepo, number, parts[2])
		if err != nil {
			answer(http.StatusNotFound, map[string]any{"message": err.Error()})
			return
		}
		answer(http.StatusOK, map[string]any{"status": state.Status, "details": map[string]any{"message": state.Message, "sha": state.Commit}})
	case r.Method == http.MethodPost && strings.HasPrefix(path, repo+"/stacks/") && strings.HasSuffix(path, "/unstack"):
		stack, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, repo+"/stacks/"), "/unstack"))
		h.g.unstack(stack)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && path == repo+"/stacks":
		number, err := strconv.Atoi(r.URL.Query().Get("pull_request"))
		if err != nil || number <= 0 {
			h.t.Errorf("the stack read %s names no pull request: %v", r.URL, err)
			answer(http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request"})
			return
		}
		stack, err := h.g.StackOf(r.Context(), stagingRepo, number)
		if err != nil {
			answer(http.StatusBadGateway, map[string]any{"message": err.Error()})
			return
		}
		if stack.Number == 0 {
			answer(http.StatusOK, []any{})
			return
		}
		answer(http.StatusOK, []any{h.g.stackAnswer(stack.Number)})
	case r.Method == http.MethodPost && (path == repo+"/stacks" || strings.HasPrefix(path, repo+"/stacks/") && strings.HasSuffix(path, "/add")):
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			h.t.Errorf("decode the stack body %q: %v", body, err)
		}
		h.mu.Lock()
		h.stackBodies = append(h.stackBodies, fields)
		h.mu.Unlock()
		var request struct {
			PullRequests []int `json:"pull_requests"`
		}
		if err := json.Unmarshal(body, &request); err != nil || len(request.PullRequests) == 0 {
			h.t.Errorf("the stack body %q names no list of pull request numbers: %v", body, err)
			answer(http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request"})
			return
		}
		layers := request.PullRequests
		status, stack := http.StatusCreated, 0
		var err error
		if path == repo+"/stacks" {
			stack, err = h.g.CreateStack(r.Context(), stagingRepo, layers, false)
		} else {
			status = http.StatusOK
			if stack, err = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, repo+"/stacks/"), "/add")); err != nil {
				h.t.Errorf("the stack addition %s names no stack number: %v", path, err)
				answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
				return
			}
			err = h.g.AddToStack(r.Context(), stagingRepo, stack, layers, false)
		}
		var refusal *mergebot.MergeRefusal
		switch {
		case errors.As(err, &refusal):
			answer(http.StatusUnprocessableEntity, map[string]any{"message": refusal.Reason})
		case err != nil:
			answer(http.StatusBadGateway, map[string]any{"message": err.Error()})
		default:
			answer(status, h.g.stackAnswer(stack))
		}
	default:
		githubtest.Unexpected(h.t, w, r)
	}
}

func (g *landingGitHub) stackAnswer(stack int) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, held := g.stackNumbered(stack)
	var layers []any
	for _, n := range held {
		p := g.pulls[n]
		state, merged := "open", any(nil)
		if p.merged || p.closed {
			state = "closed"
		}
		if p.merged {
			merged = "2027-01-01T00:00:00Z"
		}
		layers = append(layers, map[string]any{"number": n, "state": state, "merged_at": merged})
	}
	return map[string]any{"number": stack, "base": map[string]any{"ref": g.stackTrunk(stack)}, "open": len(layers) > 0, "pull_requests": layers}
}

func (h *stackGitHub) stackRequests() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.stackBodies)
}

func (g *landingGitHub) layerChecks(top int) map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	checks := map[string]string{}
	for _, layer := range g.through(top) {
		head := g.pulls[layer].head
		checks[head] = g.checks[head]
	}
	return checks
}

func (g *landingGitHub) failRequest(id, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests[id].status, g.requests[id].reason = mergebot.StackMergeFailed, reason
}

func (g *landingGitHub) unstack(stack int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for top, layers := range g.stacks {
		if layers[0] == stack {
			delete(g.stacks, top)
		}
	}
}

func (h *stackGitHub) record() (writes []string, bodies []map[string]any, atCall []map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.writes), slices.Clone(h.bodies), slices.Clone(h.atCall)
}

func newStackLandRig(t *testing.T) (*stagingRig, *landingGitHub, *stackGitHub) {
	t.Helper()
	r, g := newLandingRig(t, 2, 3)
	return r, g, wireStackStandIn(t, r, g)
}

func wireStackStandIn(t *testing.T, r *stagingRig, g *landingGitHub) *stackGitHub {
	t.Helper()
	h := &stackGitHub{t: t, g: g}
	base := githubtest.Server(t, githubtest.Spec{Handle: h.serve})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.stack", ID: mergewindow.MergeBotApp, PEM: pem}, base)
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	r.b.Writes = stackWrites{LandWrites: mergebotgithub.NewLandWrites(client, r.p, stackGrants{}), g: g}
	return h
}

func landStack(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	g.pending = 1
	r.landSteps(t, g, 4)
}

func oneBody(t *testing.T, h *stackGitHub) map[string]any {
	t.Helper()
	writes, bodies, _ := h.record()
	if len(bodies) != 1 {
		t.Fatalf("the landing made %d merge-async calls, want 1: writes=%v", len(bodies), writes)
	}
	return bodies[0]
}

func TestMergeBotStackLandsWithNoMergeQueueAction(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if action, sent := oneBody(t, h)["merge_action"]; sent || !landed(t, r) {
		t.Fatalf("merge_action %v sent=%t; staging=%+v failure=%q calls=%v", action, sent, r.first(t), landingFailure(t, r), g.calls)
	}
}

func TestMergeBotStackLandsThroughItsTopLayerAlone(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	writes, _, _ := h.record()
	if want := []string{"PUT /repos/" + stagingRepo + "/pulls/3/merge-async"}; !slices.Equal(writes, want) {
		t.Fatalf("stack writes = %v, want %v", writes, want)
	}
	if got, want := g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}; !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("merges = %v, want %v; staging=%+v failure=%q", got, want, r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotStackLandsSquashed(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if method := oneBody(t, h)["merge_method"]; method != "squash" || !landed(t, r) {
		t.Fatalf("merge_method %v; staging=%+v failure=%q", method, r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotStackLandsPinnedToTheTopLayersTestedHead(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if sha := oneBody(t, h)["sha"]; sha != "head-3" || !landed(t, r) {
		t.Fatalf("sha %v, want head-3; staging=%+v failure=%q", sha, r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotStackLandsWithBothLayersInItsTrailers(t *testing.T) {
	r, g, h := newStackLandRig(t)
	staging := r.first(t)
	if staging.Tester != mergebot.TesterBuild || len(staging.Pushes) != 1 || staging.Pushes[0].Run != 0 {
		t.Fatalf("want one build-service push without a GitHub run, got %+v", staging)
	}
	want := fmt.Sprintf("Train-Run: build:%s/%d\nTrain-Member: #2 head-2\nTrain-Member: #3 head-3",
		staging.ID, staging.Pushes[0].N)
	landStack(t, r, g)
	if body := oneBody(t, h); body["commit_message"] != want || !landed(t, r) {
		t.Fatalf("merge-async body = %v, want commit_message %q; failure=%q", body, want, landingFailure(t, r))
	}
}

func TestMergeBotStackLandsAfterASuccessOnEveryLayer(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	oneBody(t, h)
	_, _, atCall := h.record()
	if want := map[string]string{"head-2": "success", "head-3": "success"}; fmt.Sprint(atCall[0]) != fmt.Sprint(want) || !landed(t, r) {
		t.Fatalf("merge-bot at the call = %v, want %v; staging=%+v failure=%q", atCall[0], want, r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotStackLandsOnlyWhereTheLastMergeLeftMain(t *testing.T) {
	r, g, h := newStackLandRig(t)
	first := true
	g.onMerge = func() {
		if first {
			first = false
			g.commitN++
			sha := fmt.Sprintf("outside-%d", g.commitN)
			g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
			g.main = sha
		}
	}
	r.step(t)
	writes, _, _ := h.record()
	if len(writes) != 0 || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) || g.check("head-2") == "success" || g.check("head-3") == "success" {
		t.Fatalf("with main moved: stack writes=%v merges=%v head-2 %q head-3 %q", writes, g.merges(), g.check("head-2"), g.check("head-3"))
	}
	if landed(t, r) || !strings.Contains(landingFailure(t, r), "main") {
		t.Fatalf("the group did not stop: staging=%+v failure=%q", r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotStackLandsAsOneJournalEntry(t *testing.T) {
	r, g, _ := newStackLandRig(t)
	landStack(t, r, g)
	want := []string{
		"success_posted confirmed=true #1@head-1=squash-1-of-1",
		"success_posted confirmed=true #2@head-2=squash-2-of-2,#3@head-3=squash-3-of-3",
		"success_posted confirmed=true #4@head-4=squash-4-of-4",
	}
	if got := journal(t, r); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("journal =\n%s\nwant\n%s\nstaging=%+v failure=%q", strings.Join(got, "\n"), strings.Join(want, "\n"), r.first(t), landingFailure(t, r))
	}
}

func dropStackOf(g *landingGitHub, number int) {
	for top, layers := range g.stacks {
		if slices.Contains(layers, number) {
			delete(g.stacks, top)
		}
	}
}

func callIndex(g *landingGitHub, call string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Index(g.calls, call)
}

func TestMergeBotStackLandsOnlyAGitHubStackThatStillHoldsTheUnit(t *testing.T) {
	t.Run("the stack is gone before the unit starts", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		dropStackOf(g, 2)
		g.pending = 1
		r.landSteps(t, g, 8)
		made, posted := callIndex(g, "create stack [2 3]"), callIndex(g, "post #2 head-2 success")
		if !landed(t, r) || made < 0 || posted < made {
			t.Fatalf("a unit the window read as a stack GitHub no longer held: landed=%t failure=%q stack made at call %d, first success at call %d; want the bot to post nothing, make the stack again and land; calls=%v",
				landed(t, r), landingFailure(t, r), made, posted, g.calls)
		}
	})
	t.Run("the stack goes after the successes, before the merge call", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		dropped := false
		g.onPost = func(post githubapp.CheckRunPost) {
			if !dropped && post.HeadSHA == "head-3" && post.Conclusion == "success" {
				dropped = true
				dropStackOf(g, 2)
			}
		}
		g.pending = 1
		r.landSteps(t, g, 10)
		revoked, made := callIndex(g, "post #3 head-3 failure"), callIndex(g, "create stack [2 3]")
		merged := callIndex(g, "merge-async #3 head-3")
		if !dropped || !landed(t, r) || revoked < 0 || made < revoked || merged < made {
			t.Fatalf("a stack that went before the merge call: landed=%t failure=%q success revoked at call %d, stack made again at call %d, merge call at %d; want the successes revoked, no merge call until GitHub holds the stack again, and the landing to finish; calls=%v",
				landed(t, r), landingFailure(t, r), revoked, made, merged, g.calls)
		}
	})
	t.Run("GitHub's stack holds another layer below the unit", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		dropStackOf(g, 2)
		g.stacks[3] = []int{4, 2, 3}
		g.pending = 1
		r.landSteps(t, g, 4)
		if landed(t, r) || callIndex(g, "post #2 head-2 success") >= 0 || !strings.Contains(landingFailure(t, r), "holds") {
			t.Fatalf("a stack that holds another layer below the unit: landed=%t failure=%q; want the landing stopped before any success on the unit; calls=%v",
				landed(t, r), landingFailure(t, r), g.calls)
		}
	})
	t.Run("a lower layer closes unmerged after the successes", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA == "head-3" && post.Conclusion == "success" {
				g.pulls[2].closed = true
			}
		}
		g.pending = 1
		r.landSteps(t, g, 4)
		if landed(t, r) || callIndex(g, "merge-async #3 head-3") >= 0 || g.check("head-3") == "success" {
			t.Fatalf("a lower layer closed before the merge call: landed=%t failure=%q head-3=%q; want no merge call and head-3's success reset; calls=%v",
				landed(t, r), landingFailure(t, r), g.check("head-3"), g.calls)
		}
	})
	t.Run("a lower layer merges at another head after the successes", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA == "head-3" && post.Conclusion == "success" && !g.pulls[2].merged {
				g.pulls[2].head = "head-2-new"
				g.apply(2)
			}
		}
		g.pending = 1
		r.landSteps(t, g, 4)
		if landed(t, r) || callIndex(g, "merge-async #3 head-3") >= 0 || g.check("head-3") == "success" {
			t.Fatalf("a lower layer merged at another head before the merge call: landed=%t failure=%q head-3=%q; want no merge call and head-3's success taken back; calls=%v",
				landed(t, r), landingFailure(t, r), g.check("head-3"), g.calls)
		}
	})
	t.Run("a lower layer merges onto another main after the successes", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA == "head-3" && post.Conclusion == "success" && !g.pulls[2].merged {
				g.commitN++
				sha := fmt.Sprintf("outside-%d", g.commitN)
				g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
				g.main = sha
				g.apply(2)
			}
		}
		g.pending = 1
		r.landSteps(t, g, 4)
		if landed(t, r) || callIndex(g, "merge-async #3 head-3") >= 0 || g.check("head-3") == "success" {
			t.Fatalf("a lower layer merged onto another main before the merge call: landed=%t failure=%q head-3=%q; want no merge call and head-3's success taken back; calls=%v",
				landed(t, r), landingFailure(t, r), g.check("head-3"), g.calls)
		}
	})
	t.Run("a lower layer that auto-merges at its tested head lands with the unit", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.autoMerge[2] = true
		g.pending = 1
		r.landSteps(t, g, 6)
		if !landed(t, r) || callIndex(g, "auto-merge #2") < 0 || callIndex(g, "merge-async #3 head-3") < 0 {
			t.Fatalf("a lower layer auto-merged at its tested head on main: landed=%t failure=%q; want the merge call on #3 and the landing to finish; calls=%v",
				landed(t, r), landingFailure(t, r), g.calls)
		}
	})
}

// TestMergeBotStackCallsMergeOnlyWhileItsJudgmentStandsAfterTheLastStackRead changes the window's
// input while the landing reads the stack for the last time before the merge call: the landing
// makes no call and takes its successes back, and lands once the window judges again.
func TestMergeBotStackCallsMergeOnlyWhileItsJudgmentStandsAfterTheLastStackRead(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	reads := 0
	r.b.Writes = stackReadHook{LandWrites: g, afterRead: func() {
		if reads++; reads == 2 {
			if _, err := r.p.Exec(context.Background(), `update merge_window_passes set completed='changed' where repo=$1`, r.group.Repo); err != nil {
				t.Error(err)
			}
		}
	}}
	g.pending = 1
	r.landSteps(t, g, 2)
	if reads < 2 || callIndex(g, "merge-async #3 head-3") >= 0 || g.check("head-3") != "failure" || landed(t, r) {
		t.Fatalf("the window's input changed during the last stack read: reads=%d landed=%t head-3=%q; want no merge call and head-3's success taken back; calls=%v",
			reads, landed(t, r), g.check("head-3"), g.calls)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_window_passes set completed=$2 where repo=$1`, r.group.Repo, r.readiness.Evaluation.InputFingerprint); err != nil {
		t.Fatal(err)
	}
	r.landSteps(t, g, 4)
	if !landed(t, r) || callIndex(g, "merge-async #3 head-3") < 0 {
		t.Fatalf("once the window's input is the judged one again: landed=%t failure=%q; want the merge call and the landing to finish; calls=%v",
			landed(t, r), landingFailure(t, r), g.calls)
	}
}

// TestMergeBotStackStandInReadsAStackWithNoOpenLayerAsNone reads the stack of a landed unit
// through the stand-in, as GitHub answers it: no layer is open, so the stack is closed.
func TestMergeBotStackStandInReadsAStackWithNoOpenLayerAsNone(t *testing.T) {
	r, g, _ := newStackLandRig(t)
	landStack(t, r, g)
	if !landed(t, r) {
		t.Fatalf("setup: the unit did not land: failure=%q calls=%v", landingFailure(t, r), g.calls)
	}
	if stack, err := r.b.Writes.StackOf(t.Context(), stagingRepo, 2); err != nil || stack.Number != 0 {
		t.Fatalf("the stack of a landed unit reads %+v, %v; want none", stack, err)
	}
}
