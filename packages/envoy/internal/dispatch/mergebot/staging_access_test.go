package mergebot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// accessRecorder is the bot's StagingTokens, keeping whether each access asked for workflows.
type accessRecorder struct {
	mu    sync.Mutex
	asked []bool
}

func (a *accessRecorder) StagingAccess(_ context.Context, _ string, workflows bool) (StagingAccess, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, workflows)
	return StagingAccess{Token: "placeholder", Proxy: &conflicts.Proxy{URL: "http://agent-secrets:password@proxy.test:3128", CA: "authority"}}, nil
}

// memberChanges answers each member's changed files from changes, or err, counting the reads.
type memberChanges struct {
	StagingReads
	changes map[int]MemberChange
	err     error
	reads   *int
}

func (m memberChanges) Changes(_ context.Context, _ string, number int, _ string) (MemberChange, error) {
	if m.reads != nil {
		*m.reads++
	}
	return m.changes[number], m.err
}

// A staging's push takes the workflows profile exactly when a member's change leaves, adds or
// removes a file under .github/workflows/, read from the members' changed files, and its request
// carries the access's token and proxy. A list GitHub cut short, or one not of the member's head,
// takes the workflows profile, since no read decides it; one that cannot be read builds no request
// and asks for no access. No push takes the plain profile on a list no read decided.
func TestMergeBotStagingAccessFollowsTheMembersChangedFiles(t *testing.T) {
	members := []Member{{Number: 1, Head: "aaaa"}, {Number: 2, Head: "bbbb"}}
	for _, row := range []struct {
		name      string
		changes   map[int]MemberChange
		err       error
		workflows bool
		refused   bool
	}{
		{name: "no member changes a workflow", changes: map[int]MemberChange{1: {Files: []string{"README.md"}}, 2: {Files: []string{"src/main.go"}}}},
		{name: "a member changes a workflow", changes: map[int]MemberChange{1: {Files: []string{"README.md"}}, 2: {Files: []string{".github/workflows/ci.yaml"}}}, workflows: true},
		{name: "a member adds a workflow", changes: map[int]MemberChange{1: {Added: []string{".github/workflows/new.yaml"}}, 2: {}}, workflows: true},
		{name: "a member removes a workflow", changes: map[int]MemberChange{1: {Removed: []string{".github/workflows/old.yaml"}}, 2: {}}, workflows: true},
		{name: "a file beside the workflows directory", changes: map[int]MemberChange{1: {Files: []string{".github/workflows.md", ".github/CODEOWNERS"}}, 2: {}}},
		{name: "a list cut short or not of its head", changes: map[int]MemberChange{1: {Files: []string{"README.md"}}, 2: {Truncated: true}}, workflows: true},
		{name: "a list that cannot be read", err: errors.New("GitHub answered 502"), refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tokens := &accessRecorder{}
			b := &Bot{Tokens: tokens, StagingGitHub: memberChanges{changes: row.changes, err: row.err}}
			req, ok := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: members})
			if row.refused {
				if ok || len(tokens.asked) != 0 {
					t.Fatalf("an unread change list built a request (%v) and asked for access %v", ok, tokens.asked)
				}
				return
			}
			if !ok || len(tokens.asked) != 1 || tokens.asked[0] != row.workflows {
				t.Fatalf("request built %v, access asked %v; want one access with workflows %v", ok, tokens.asked, row.workflows)
			}
			if req.Token != "placeholder" || req.Proxy == nil || req.Proxy.URL != "http://agent-secrets:password@proxy.test:3128" || req.Proxy.CA != "authority" {
				t.Fatalf("request carries token %q and proxy %v; want the access's", req.Token, req.Proxy)
			}
		})
	}
}

// Each decision reads the members' change lists again: GitHub lists a pull request's files as a
// diff against its base, which can change while its head does not, so a head whose list gains a
// workflow file after its base changed takes the workflows access at the next write. A read that
// fails decides nothing, so the next write reads again.
func TestMergeBotWorkflowsDecisionIsReadForEachWrite(t *testing.T) {
	reads := 0
	changes := map[int]MemberChange{1: {Files: []string{"README.md"}}}
	b := &Bot{StagingGitHub: memberChanges{changes: changes, reads: &reads}}
	members := []Member{{Number: 1, Head: "aaaa"}}
	if workflows, err := b.membersChangeWorkflows(t.Context(), "acme/widgets", members); err != nil || workflows {
		t.Fatalf("workflows = %v, %v; want false", workflows, err)
	}
	changes[1] = MemberChange{Files: []string{"README.md", ".github/workflows/ci.yaml"}}
	if workflows, err := b.membersChangeWorkflows(t.Context(), "acme/widgets", members); err != nil || !workflows {
		t.Fatalf("the same head, its list now holding a workflow file, decided workflows = %v, %v; want true", workflows, err)
	}
	if reads != 2 {
		t.Fatalf("two decisions read the head's change list %d times; want twice", reads)
	}
	failing := &Bot{StagingGitHub: memberChanges{err: errors.New("GitHub answered 502"), reads: &reads}}
	reads = 0
	for range 2 {
		if _, err := failing.membersChangeWorkflows(t.Context(), "acme/widgets", members); err == nil {
			t.Fatal("a failed read decided the access")
		}
	}
	if reads != 2 {
		t.Fatalf("a failed read was kept: %d reads for two writes; want two", reads)
	}
}

// endedStagings is the staging store as finishStagings reads it: ended stagings whose refs remain.
type endedStagings struct {
	StagingStore
	ended []Staging
}

func (s endedStagings) StagingRefsToDelete(context.Context, string, time.Duration) ([]Staging, error) {
	return s.ended, nil
}
func (endedStagings) RecordStagingRefsDeleted(context.Context, string, uuid.UUID) error { return nil }

// refDeletes is the conflict worker as a ref delete reaches it, keeping each request.
type refDeletes struct {
	StagingBuilder
	requests []conflicts.DeleteRefsRequest
}

func (d *refDeletes) DeleteStagingRefs(_ context.Context, req conflicts.DeleteRefsRequest) error {
	d.requests = append(d.requests, req)
	return nil
}

// A ref delete takes the plain access, through its proxy, whatever its staging's members change,
// and reads no change list: GitHub needs no workflows permission to delete a ref.
func TestMergeBotRefDeletesTakeThePlainAccess(t *testing.T) {
	tokens := &accessRecorder{}
	reads := 0
	deletes := &refDeletes{}
	ended := Staging{Repo: "acme/widgets", ID: uuid.New(), Members: []Member{{Number: 1, Head: "aaaa"}}, Pushes: []StagingPush{{N: 1, Ref: "automation/merge-bot/x/1"}}}
	b := &Bot{Tokens: tokens, Builder: deletes, Stagings: endedStagings{ended: []Staging{ended}},
		StagingGitHub: memberChanges{changes: map[int]MemberChange{1: {Files: []string{".github/workflows/ci.yaml"}}}, reads: &reads}}
	if err := b.finishStagings(t.Context(), "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	if len(tokens.asked) != 1 || tokens.asked[0] || reads != 0 {
		t.Fatalf("ref delete asked for access %v after %d change reads; want one plain access and no read", tokens.asked, reads)
	}
	if len(deletes.requests) != 1 || deletes.requests[0].Token != "placeholder" || deletes.requests[0].Proxy == nil || deletes.requests[0].Proxy.CA != "authority" {
		t.Fatalf("ref delete requests %+v; want one carrying the access's token and proxy", deletes.requests)
	}
}

// fetchRecorder is the conflict worker as an order's forward-merge proof reaches it.
type fetchRecorder struct {
	requests []conflicts.ForwardMergeRequest
}

func (f *fetchRecorder) ForwardMerges(_ context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	f.requests = append(f.requests, req)
	return conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{Pair: req.Pairs[0], BaseMergesOnly: true}}}, nil
}

// The forward-merge proof fetches and pushes nothing, so it takes the plain access, and its fetch
// carries that access's token through its proxy.
func TestMergeBotForwardMergeFetchTakesThePlainAccess(t *testing.T) {
	tokens := &accessRecorder{}
	worker := &fetchRecorder{}
	if covered, err := personOrderHeadCovered(t.Context(), "cybermonklabs/legion", "base", "a", "b", worker, tokens); err != nil || !covered {
		t.Fatalf("covered = %v, %v; want true", covered, err)
	}
	if len(tokens.asked) != 1 || tokens.asked[0] {
		t.Fatalf("forward-merge fetch asked for access %v; want one plain access", tokens.asked)
	}
	if len(worker.requests) != 1 || worker.requests[0].FetchToken != "placeholder" || worker.requests[0].Proxy == nil || worker.requests[0].Proxy.CA != "authority" {
		t.Fatalf("forward-merge requests %+v; want one carrying the access's token and proxy", worker.requests)
	}
}
