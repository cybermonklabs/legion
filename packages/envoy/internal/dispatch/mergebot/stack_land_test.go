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
	"github.com/sjawhar/envoy/internal/githubtest"
)

// stackWrites are the landing's writes with a stack's merge sent as the bot's App client sends it
// (mergebotgithub.LandWrites), to stackGitHub; merge-bot posts and the merge of a pull request alone
// go to the stand-in directly.
type stackWrites struct {
	mergebotgithub.LandWrites
	g *landingGitHub
}

func (w stackWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	return w.g.PostCheck(ctx, repo, post)
}

func (w stackWrites) SquashMerge(ctx context.Context, repo string, number int, head string, workflows bool) (string, error) {
	return w.g.SquashMerge(ctx, repo, number, head, workflows)
}

// pullReads are the landing's reads with each read of a pull request sent as the bot's App client
// sends it (mergebotgithub.Reads, through delivery.FetchPullRequestEnd), to stackGitHub, which
// answers from the stand-in's pull requests; every other read goes to the stand-in directly.
type pullReads struct {
	*landingGitHub
	reads mergebotgithub.Reads
}

func (p pullReads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	return p.reads.PullRequest(ctx, repo, number)
}

// stackGrants is the broker's session as the stack's merge sees it: each profile's grant carries a
// placeholder of its own, which the stand-in GitHub takes as it takes any token.
type stackGrants struct{}

func (stackGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "stack-placeholder-" + profile}, nil
}

// stackGitHub is GitHub's REST API in front of the stand-in GitHub for a stack's merge, PUT
// /pulls/{top}/merge-async and the read of its request, and for the read of a pull request, GET
// /pulls/{number}. Every request but a read and the App's token mint is a write and is recorded
// with its body, so a call GitHub would take that the landing must not make, an unstack among them,
// shows. As GitHub does, it runs a stack merge only on the top layer of an open stack at that
// layer's head (landingGitHub.MergeStack), fails the merge_queue action for an App
// (stack-merge-async-probe: "Enqueuer is not authorized to merge"), and, under rules that take
// squash merges alone, a call with no merge_method squash. It answers an unstack as GitHub does:
// the stack's layers then stand alone.
type stackGitHub struct {
	t *testing.T
	g *landingGitHub
	// base is the address the App client sends the stand-in's requests to (standInBase), which the
	// client's error of an answer names.
	base string

	mu     sync.Mutex
	writes []string
	bodies []map[string]any
	// atCall is the App's merge-bot on each layer of the named stack at each merge-async call.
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
			// GitHub's answer of a 5xx is its body as GitHub sends it, no JSON of the bot's.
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

// layerChecks is the App's merge-bot at the head of each layer of the stack whose top layer is top.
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

// pullAnswer is GitHub's answer to a read of pull request number, from the stand-in's state of it,
// or nil where the stand-in holds no such pull request. A merge commit id is GitHub's text, sent as
// GitHub sends it in JSON.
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

// failRequest makes stack merge request id read failed with reason, GitHub's message, and merge
// nothing.
func (g *landingGitHub) failRequest(id, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests[id].status, g.requests[id].reason = mergebot.StackMergeFailed, reason
}

// unstack takes apart the GitHub stack whose number, its lowest layer's, is stack.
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

// standInBase is the address the App client sends stackGitHub's requests to, whatever port the
// stand-in listens on, so a text that names it, such as a stored error of a stack merge call, is
// the same in every run and the tree comparison pairs B's rows with H's.
const standInBase = "http://github.stand-in.invalid"

// newStandInGitHub is stackGitHub in front of g, over HTTP, and the App client cmd/dispatch builds
// the bot's reads and writes with, sending to it at standInBase.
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
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.stack", ID: mergebot.MergeBotApp, PEM: pem}, h.base,
		githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return h, client
}

// newStackLandRig is a landing rig whose group of four, #1 and #4 alone and #2 under #3 as one
// GitHub stack, has passed its staging, with the stack's merge sent over HTTP to stackGitHub
// through the App client and adapter cmd/dispatch builds the bot's writes with.
func newStackLandRig(t *testing.T) (*stagingRig, *landingGitHub, *stackGitHub) {
	t.Helper()
	r, g := newLandingRig(t, 2, 3)
	h, client := newStandInGitHub(t, g)
	r.b.Writes = stackWrites{LandWrites: mergebotgithub.NewLandWrites(client, r.p, stackGrants{}), g: g}
	return r, g, h
}

// landStack steps the rig's bot until GitHub has run the stack's merge and the group could land.
func landStack(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	g.pending = 1
	for range 3 {
		r.step(t)
	}
}

// oneBody is the body of the one merge-async call the landing made.
func oneBody(t *testing.T, h *stackGitHub) map[string]any {
	t.Helper()
	writes, bodies, _ := h.record()
	if len(bodies) != 1 {
		t.Fatalf("the landing made %d merge-async calls, want 1: writes=%v", len(bodies), writes)
	}
	return bodies[0]
}

// The stack's merge sends no merge_action: GitHub's merge queue path refuses an App the merge_queue
// action, and the bot's route has no queue.
func TestMergeBotStackLandsWithNoMergeQueueAction(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if action, sent := oneBody(t, h)["merge_action"]; sent || !landed(t, r) {
		t.Fatalf("merge_action %v sent=%t; staging=%+v failure=%q calls=%v", action, sent, r.first(t), landingFailure(t, r), g.calls)
	}
}

// The stack merges through one call on its top layer: no merge call names a lower layer, by the
// merge API or by merge-async.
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

// A native stack needs no unstack (stack-layers-merged-probe, arm f1b): the landing writes nothing
// to GitHub for the stack but its merge-async call.
func TestMergeBotStackLandsWithNoUnstackCall(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	writes, _, _ := h.record()
	for _, write := range writes {
		if !strings.HasSuffix(write, "/merge-async") {
			t.Fatalf("the landing sent %q; writes=%v", write, writes)
		}
	}
	if len(writes) == 0 || !landed(t, r) {
		t.Fatalf("the stack did not land through its merge-async call: writes=%v staging=%+v failure=%q", writes, r.first(t), landingFailure(t, r))
	}
}

// The stack's merge asks for squash: with no merge_method GitHub makes merge commits
// (stack-layers-merged-probe, arm f1), which legion's rules refuse.
func TestMergeBotStackLandsSquashed(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if method := oneBody(t, h)["merge_method"]; method != "squash" || !landed(t, r) {
		t.Fatalf("merge_method %v; staging=%+v failure=%q", method, r.first(t), landingFailure(t, r))
	}
}

// The stack's merge is pinned to the head the staging tested of its top layer.
func TestMergeBotStackLandsPinnedToTheTopLayersTestedHead(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	if sha := oneBody(t, h)["sha"]; sha != "head-3" || !landed(t, r) {
		t.Fatalf("sha %v, want head-3; staging=%+v failure=%q", sha, r.first(t), landingFailure(t, r))
	}
}

// When the bot asks for the stack's merge, merge-bot from its App already passes on every layer's
// head, the lowest included: GitHub runs the stack's merge only where it passes on each.
func TestMergeBotStackLandsAfterASuccessOnEveryLayer(t *testing.T) {
	r, g, h := newStackLandRig(t)
	landStack(t, r, g)
	oneBody(t, h)
	_, _, atCall := h.record()
	if want := map[string]string{"head-2": "success", "head-3": "success"}; fmt.Sprint(atCall[0]) != fmt.Sprint(want) || !landed(t, r) {
		t.Fatalf("merge-bot at the call = %v, want %v; staging=%+v failure=%q", atCall[0], want, r.first(t), landingFailure(t, r))
	}
}

// The bot asks for the stack's merge only while main is where its last merge left it. Here main
// moves right after the bot's merge of #1: no layer gets merge-bot success, no call merges the
// stack, and the group stops.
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

// GitHub fails the stack's merge with a message, which its read of the request carries to the bot
// through the App client as GitHub wrote it. Nothing more merges. In each form the message takes,
// the stack's journal row, the landing's failure and the staging's discard store it with each lone
// carriage return a line feed, and merge-bot failure on each layer says it as GitHub wrote it.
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

// The journal holds the stack's unit as one entry, its layers bottom first, each confirmed with its
// squash commit.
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
