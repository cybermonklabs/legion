package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type checkedPull struct {
	head    string
	files   []string
	unshown int
	failing bool
}

type stagingCheckRig struct {
	*stagingRig
	changes mergebotgithub.Reads

	mu              sync.Mutex
	pulls           map[int]*checkedPull
	requests        int
	asked           []bool
	refuseWorkflows bool
}

type stagingCheckReads struct {
	*stagingReads
	rig *stagingCheckRig
}

func (g stagingCheckReads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	return g.rig.changes.Changes(ctx, repo, number, head)
}

func (r *stagingCheckRig) StagingAccess(_ context.Context, _ string, workflows bool) (mergebot.StagingAccess, error) {
	r.asked = append(r.asked, workflows)
	if workflows && r.refuseWorkflows {
		return mergebot.StagingAccess{}, errors.New("the broker grants no workflows permission")
	}
	return mergebot.StagingAccess{Token: "test-token"}, nil
}

func newStagingCheckRig(t *testing.T) *stagingCheckRig {
	t.Helper()
	r := &stagingCheckRig{stagingRig: newStagingRig(t), pulls: map[int]*checkedPull{}}
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.staging", PEM: pem}, githubtest.Server(t, githubtest.Spec{Handle: r.serve(t)}))
	if err != nil {
		t.Fatal(err)
	}
	r.changes = mergebotgithub.New(client)
	r.g.noRuns = true
	r.b.StagingGitHub, r.b.Tokens = stagingCheckReads{r.g, r}, r
	r.group.Size, r.group.Members = 8, nil
	for number := 1; number <= 8; number++ {
		head := fmt.Sprintf("head-%d", number)
		r.group.Members = append(r.group.Members, mergebot.Member{Number: number, Head: head})
		r.pulls[number] = &checkedPull{head: head, files: []string{fmt.Sprintf("src/%d.go", number)}}
	}
	r.recordGroup(t)
	return r
}

func (r *stagingCheckRig) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var answer any
		var number int
		path := req.URL.Path
		switch _, err := fmt.Sscanf(path, "/repos/"+stagingRepo+"/pulls/%d", &number); {
		case strings.HasSuffix(path, "/installation"), path == "/app/installations/1":
			answer = map[string]any{"id": 1, "permissions": map[string]string{"metadata": "read", "pull_requests": "read"}}
		case strings.HasSuffix(path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			answer = map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour)}
		case err != nil || r.pulls[number] == nil:
			t.Errorf("unexpected GitHub request %s %s", req.Method, req.URL)
			http.NotFound(w, req)
			return
		default:
			r.requests++
			pull := r.pulls[number]
			if pull.failing {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			if strings.HasSuffix(path, "/files") {
				files := make([]map[string]any, len(pull.files))
				for i, name := range pull.files {
					files[i] = map[string]any{"filename": name, "status": "modified"}
				}
				answer = files
				break
			}
			answer = map[string]any{"number": number, "state": "open", "changed_files": len(pull.files) + pull.unshown,
				"head": map[string]any{"sha": pull.head}, "base": map[string]any{"ref": "main"}}
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}
}

func (r *stagingCheckRig) gitHub(use func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	use()
}

func (r *stagingCheckRig) pend(t *testing.T, input string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending = $2 where repo = $1`, stagingRepo, input); err != nil {
		t.Fatal(err)
	}
}

func (r *stagingCheckRig) wantStep(t *testing.T, what string, requests int) {
	t.Helper()
	var made int
	r.asked = nil
	r.gitHub(func() { r.requests = 0 })
	r.step(t)
	r.gitHub(func() { made = r.requests })
	if made != requests {
		t.Fatalf("%s: the step asked GitHub for %d answers, want %d\n%s", what, made, requests, r.logs.String())
	}
}

func (r *stagingCheckRig) wantStagings(t *testing.T, want int) {
	t.Helper()
	if all := r.all(t); len(all) != want {
		t.Fatalf("%d stagings started, want %d\n%s", len(all), want, r.logs.String())
	}
}

func (r *stagingCheckRig) refusals(t *testing.T) []string {
	t.Helper()
	var lines []string
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, "a staging may not start") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestARefusedStagingStartAsksForItsMembersOnce(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	r.pend(t, "an input that the window has not decided on")
	r.wantStep(t, "the first refused start of 8 members", 24)
	for range 9 {
		r.wantStep(t, "a later refused start", 0)
	}
	r.wantStagings(t, 0)
	if lines := r.refusals(t); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("reason=%q", string(mergebot.RefusedInputAhead))) ||
		!strings.Contains(lines[0], "group="+r.group.ID.String()) {
		t.Fatalf("ten refused starts logged %q, want one line with the cause and the group %s", lines, r.group.ID)
	}
}

func TestAMemberWithANewHeadIsAskedAgain(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	r.pend(t, "an input that the window has not decided on")
	r.wantStep(t, "the first refused start", 24)
	for _, head := range []string{"head-3-new", "head-3"} {
		r.group.Members[2].Head = head
		r.gitHub(func() { r.pulls[3].head = head })
		r.recordGroup(t)
		r.pend(t, "an input that the window has not decided on")
		r.wantStep(t, "a start with #3 at "+head, 3)
		r.wantStep(t, "the same start again", 0)
	}
}

func TestAStagingAndALandingReadTheirMembersFromGitHub(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	access := &stagingCheckRig{}
	g := wireLandingGitHub(r)
	reads, workflow := 0, map[int]bool{}
	restartReading(r, landingChanges{landingGitHub: g, workflow: workflow, read: func() { reads++ }})
	r.b.Tokens = access
	r.b.Modes[stagingRepo], r.group.Mode = mergebot.ModeLand, mergebot.ModeLand
	r.recordGroup(t)
	if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending = 'another input' where repo = $1`, stagingRepo); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r.step(t)
	}
	if reads != 4 || !slices.Equal(access.asked, []bool{false, false}) || len(r.all(t)) != 0 {
		t.Fatalf("two refused starts read %d lists, asked for access to workflows %v and started %d stagings; want 4, two times false and 0", reads, access.asked, len(r.all(t)))
	}

	workflow[1] = true
	if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending = '' where repo = $1`, stagingRepo); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if !landed(t, r) || !slices.Equal(access.asked, []bool{false, false, false, true, true}) || !slices.Equal(g.workflows, []bool{true, false, false, false}) {
		t.Fatalf("after #1's list changed at its head, the checks, the build and the push asked for access to workflows %v and the merges %v for %v; want the kept answer in the checks alone: staging=%+v logs=%s",
			access.asked, g.merges(), g.workflows, r.first(t), r.logs.String())
	}
}

func TestTheBuildOfAStagingReadsItsMembersAfterAKeptAnswer(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	r.pend(t, "an input that the window has not decided on")
	r.wantStep(t, "the refused start", 24)

	r.gitHub(func() { r.pulls[8].files = []string{".github/workflows/ci.yaml"} })
	r.pend(t, "")
	r.wantStep(t, "the start, the build and the push", 48)
	r.wantStagings(t, 1)
	if want := []bool{false, true, true}; !slices.Equal(r.asked, want) || r.builder.calls != 2 {
		t.Fatalf("the check, the build and the push asked for access to workflows %v in %d builds; want %v in 2: the list at the head changed since the check's first read",
			r.asked, r.builder.calls, want)
	}
}

func TestAnIncompleteAnswerAboutAMemberIsNotKept(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	r.pend(t, "an input that the window has not decided on")
	r.gitHub(func() { r.pulls[2].unshown = 1 })
	r.wantStep(t, "a list cut short", 6)
	r.wantStep(t, "a list cut short, again", 3)
	if !slices.Equal(r.asked, []bool{true}) {
		t.Fatalf("a list cut short asked for access to workflows %v, want true", r.asked)
	}
	r.gitHub(func() { r.pulls[2].unshown, r.pulls[2].failing = 0, true })
	r.wantStep(t, "a failed read", 1)
	r.wantStep(t, "a failed read, again", 1)
	if len(r.asked) != 0 {
		t.Fatalf("a failed read asked for access %v", r.asked)
	}
	r.gitHub(func() { r.pulls[2].failing = false })
	r.wantStep(t, "the whole list and the members after it", 21)
	r.wantStep(t, "the same start again", 0)
}

func TestAKeptWorkflowChangeDoesNotKeepAStartRefused(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	r.refuseWorkflows = true
	r.gitHub(func() { r.pulls[8].files = []string{".github/workflows/ci.yaml"} })
	r.wantStep(t, "a start without the workflows permission", 24)
	r.wantStagings(t, 0)

	r.gitHub(func() { r.pulls[8].files = []string{"src/8.go"} })
	r.wantStep(t, "the check of one member, the build and the push", 51)
	r.wantStagings(t, 1)
}

func TestARefusedStartIsLoggedAgainForAnotherCauseOrGroup(t *testing.T) {
	t.Parallel()
	r := newStagingCheckRig(t)
	judge := func(by int) {
		t.Helper()
		if _, err := r.p.Exec(t.Context(), `update merge_bot_judgements set judgement = judgement + $2 where repo = $1`, stagingRepo, by); err != nil {
			t.Fatal(err)
		}
	}
	var want []string
	wantLine := func(cause mergebot.StagingRefusedError) {
		t.Helper()
		want = append(want, fmt.Sprintf("reason=%q group=%s", string(cause), r.group.ID))
		for range 3 {
			r.step(t)
		}
		if lines := r.refusals(t); !slices.EqualFunc(lines, want, strings.Contains) {
			t.Fatalf("the refused starts logged %q, want one line for each of %q", lines, want)
		}
	}
	r.pend(t, "an input that the window has not decided on")
	wantLine(mergebot.RefusedInputAhead)
	judge(1)
	wantLine(mergebot.RefusedNotJudged)
	judge(-1)
	wantLine(mergebot.RefusedInputAhead)
	r.group.Members = r.group.Members[1:]
	r.recordGroup(t)
	r.pend(t, "an input that the window has not decided on")
	wantLine(mergebot.RefusedInputAhead)
}
