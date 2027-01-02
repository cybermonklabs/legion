package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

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

type memberChanges struct {
	StagingReads
	changes   map[int]MemberChange
	err       error
	reads     *int
	main      string
	mainErr   error
	trees     map[string]string
	treeErr   error
	mainReads *int
	treeReads *int
}

func (m memberChanges) Changes(_ context.Context, _ string, number int, _ string) (MemberChange, error) {
	if m.reads != nil {
		*m.reads++
	}
	return m.changes[number], m.err
}

func (m memberChanges) BranchHead(_ context.Context, _ string, branch string) (string, error) {
	if m.mainReads != nil {
		*m.mainReads++
	}
	if branch != "main" {
		return "", fmt.Errorf("read branch %q", branch)
	}
	return cmp.Or(m.main, "base"), m.mainErr
}

func (m memberChanges) WorkflowsTree(_ context.Context, _ string, sha string) (string, error) {
	if m.treeReads != nil {
		*m.treeReads++
	}
	tree, held := m.trees[sha]
	if !held {
		tree = "workflows"
	}
	return tree, m.treeErr
}

func holdDefaultBranch(b *Bot, repo, branch string) {
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: branch}, mergewindow.Evaluation{})
}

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
			holdDefaultBranch(b, "acme/widgets", "main")
			req, _, outcome := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: members})
			ok := outcome == accessGiven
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

// TestMergeBotStagingAccessFollowsTheBaseAgainstTheDefaultBranch: GitHub asks for the workflows
// permission for a staging push whose workflow files differ from those at the default branch's
// head, also where no member changes one, as on a base that main left by a workflow change. So a
// write of a staging on such a base takes the _WORKFLOWS profile, and one on main's head, or on a
// base whose workflows directory main still holds, the plain one. A member that changes a workflow
// decides it with no read of main. Where main or a workflows directory cannot be read, or the bot
// holds no default branch, no read decides it, and the write takes the _WORKFLOWS profile.
//
// It fails where a staging on a base behind main's workflows asks for the plain profile.
func TestMergeBotStagingAccessFollowsTheBaseAgainstTheDefaultBranch(t *testing.T) {
	t.Parallel()
	members := []Member{{Number: 1, Head: "aaaa"}, {Number: 2, Head: "bbbb"}}
	plain := map[int]MemberChange{1: {Files: []string{"README.md"}}, 2: {Files: []string{"src/main.go"}}}
	moved := map[string]string{"base": "workflows-1", "main-2": "workflows-2"}
	for _, row := range []struct {
		name                 string
		noBranch             bool
		changes              map[int]MemberChange
		reads                memberChanges
		workflows            bool
		mainReads, treeReads int
	}{
		{name: "main at the base", changes: plain, mainReads: 1},
		{name: "main moved with the same workflows", changes: plain, reads: memberChanges{main: "main-2", trees: map[string]string{"base": "workflows-1", "main-2": "workflows-1"}}, mainReads: 1, treeReads: 2},
		{name: "main moved past a workflow change", changes: plain, reads: memberChanges{main: "main-2", trees: moved}, workflows: true, mainReads: 1, treeReads: 2},
		{name: "main added the workflows directory", changes: plain, reads: memberChanges{main: "main-2", trees: map[string]string{"base": "", "main-2": "workflows-2"}}, workflows: true, mainReads: 1, treeReads: 2},
		{name: "a member changes a workflow", changes: map[int]MemberChange{1: {Files: []string{".github/workflows/ci.yaml"}}, 2: {}}, reads: memberChanges{main: "main-2", trees: moved}, workflows: true},
		{name: "no default branch held", noBranch: true, changes: plain, workflows: true},
		{name: "main unreadable", changes: plain, reads: memberChanges{mainErr: errors.New("GitHub answered 502")}, workflows: true, mainReads: 1},
		{name: "a workflows directory unreadable", changes: plain, reads: memberChanges{main: "main-2", trees: moved, treeErr: errors.New("GitHub answered 502")}, workflows: true, mainReads: 1, treeReads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mainReads, treeReads := 0, 0
			reads := row.reads
			reads.changes, reads.mainReads, reads.treeReads = row.changes, &mainReads, &treeReads
			tokens := &accessRecorder{}
			b := &Bot{Tokens: tokens, StagingGitHub: reads}
			if !row.noBranch {
				holdDefaultBranch(b, "acme/widgets", "main")
			}
			_, _, outcome := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: members})
			ok := outcome == accessGiven
			if !ok || len(tokens.asked) != 1 || tokens.asked[0] != row.workflows {
				t.Fatalf("request built %v, access asked %v; want one access with workflows %v", ok, tokens.asked, row.workflows)
			}
			if mainReads != row.mainReads || treeReads != row.treeReads {
				t.Fatalf("read main %d times and a workflows directory %d times; want %d and %d", mainReads, treeReads, row.mainReads, row.treeReads)
			}
		})
	}
}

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

type endedStagings struct {
	StagingStore
	ended []Staging
}

func (s endedStagings) StagingRefsToDelete(context.Context, string, time.Duration) ([]Staging, error) {
	return s.ended, nil
}
func (endedStagings) RecordStagingRefsDeleted(context.Context, string, uuid.UUID) error { return nil }

type refDeletes struct {
	StagingBuilder
	requests []conflicts.DeleteRefsRequest
}

func (d *refDeletes) DeleteStagingRefs(_ context.Context, req conflicts.DeleteRefsRequest) error {
	d.requests = append(d.requests, req)
	return nil
}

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
