package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

func (w stackWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	return w.g.PostCheck(ctx, repo, post)
}

func (w stackWrites) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	return w.g.SquashMerge(ctx, repo, number, head, message, workflows)
}

type pullReads struct {
	*landingGitHub
	reads mergebotgithub.Reads
}

func (p pullReads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	return p.reads.PullRequest(ctx, repo, number)
}

type stackGrants struct{}

func (stackGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "stack-placeholder-" + profile}, nil
}

type stackGitHub struct {
	t    *testing.T
	g    *landingGitHub
	base string

	mu     sync.Mutex
	writes []string
	bodies []map[string]any
	atCall []map[string]string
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
		id, err := h.g.MergeStack(r.Context(), stagingRepo, number, sha, false)
		var refusal *mergebot.MergeRefusal
		switch {
		case errors.As(err, &refusal):
			answer(http.StatusUnprocessableEntity, map[string]any{"message": refusal.Reason})
			return
		case err != nil:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		if _, action := fields["merge_action"]; action {
			h.g.failRequest(id, "Enqueuer is not authorized to merge")
		} else if fields["merge_method"] != "squash" {
			h.g.failRequest(id, "the branch's rules allow squash merges alone")
		}
		answer(http.StatusAccepted, map[string]any{"status": "pending", "uuid": id, "message": "Merge request enqueued."})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "merge-async":
		state, err := h.g.StackMerge(r.Context(), stagingRepo, number, parts[2])
		if err != nil {
			answer(http.StatusNotFound, map[string]any{"message": err.Error()})
			return
		}
		answer(http.StatusOK, map[string]any{"status": state.Status, "details": map[string]any{"message": state.Message, "sha": state.Commit}})
	case r.Method == http.MethodGet && len(parts) == 1:
		if pull := h.g.pullAnswer(number); pull != nil {
			answer(http.StatusOK, pull)
		} else {
			answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
	case r.Method == http.MethodPost && strings.HasPrefix(path, repo+"/stacks/") && strings.HasSuffix(path, "/unstack"):
		stack, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, repo+"/stacks/"), "/unstack"))
		h.g.unstack(stack)
		w.WriteHeader(http.StatusNoContent)
	default:
		githubtest.Unexpected(h.t, w, r)
	}
}

func (g *landingGitHub) layerChecks(top int) map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	checks := map[string]string{}
	for _, layer := range g.stacks[top] {
		head := g.pulls[layer].head
		checks[head] = g.checks[head]
	}
	return checks
}

func (g *landingGitHub) pullAnswer(number int) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.pulls[number]
	if !ok {
		return nil
	}
	state := "open"
	if p.closed {
		state = "closed"
	}
	pull := map[string]any{"number": number, "state": state, "merged": p.merged, "merged_at": nil, "merge_commit_sha": nil,
		"head": map[string]any{"sha": p.head}, "base": map[string]any{"ref": p.base, "repo": map[string]any{"full_name": stagingRepo}}}
	if !p.mergedAt.IsZero() {
		pull["merged_at"] = p.mergedAt.UTC().Format(time.RFC3339Nano)
	}
	if p.mergeCommit != "" {
		pull["merge_commit_sha"] = p.mergeCommit
	}
	return pull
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

const standInBase = "http://github.stand-in.invalid"

func newStandInGitHub(t *testing.T, g *landingGitHub) (*stackGitHub, *githubapp.Client) {
	t.Helper()
	h := &stackGitHub{t: t, g: g, base: standInBase}
	listening := githubtest.Serve(t, githubtest.Spec{Handle: h.serve}).Listener.Addr().String()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, listening)
	}
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.stack", ID: mergewindow.MergeBotApp, PEM: pem}, h.base,
		githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return h, client
}

func newStackLandRig(t *testing.T) (*stagingRig, *landingGitHub, *stackGitHub) {
	t.Helper()
	r, g := newLandingRig(t, 2, 3)
	h, client := newStandInGitHub(t, g)
	r.b.Writes = stackWrites{LandWrites: mergebotgithub.NewLandWrites(client, r.p, stackGrants{}), g: g}
	return r, g, h
}

func landStack(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	g.pending = 1
	for range 3 {
		r.step(t)
	}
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

func TestMergeBotStackLandsNothingMoreOnceGitHubFailsItsMerge(t *testing.T) {
	for _, text := range gitHubTexts(0) {
		t.Run(text.name, func(t *testing.T) {
			r, g, _ := newStackLandRig(t)
			g.pending = 1
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
				t.Fatalf("merges = %v, want #1 merged and the stack's merge asked for", got)
			}
			g.failRequest("request-1", text.text)
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || landed(t, r) ||
				g.check("head-2") != "failure" || g.check("head-3") != "failure" || g.check("head-4") != "" {
				t.Fatalf("after the failed stack merge: merges=%v staging=%+v head-2 %q head-3 %q head-4 %q",
					got, r.first(t), g.check("head-2"), g.check("head-3"), g.check("head-4"))
			}
			const failed = "GitHub failed the stack merge of #3: "
			requireFailureStored(t, r, 2, failed+text.stored, failed+text.stored)
			for _, head := range []string{"head-2", "head-3"} {
				requirePostedAsGiven(t, g, head, failed+text.text)
			}
		})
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
