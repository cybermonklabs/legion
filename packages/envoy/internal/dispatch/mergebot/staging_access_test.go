package mergebot

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// accessRecorder is the bot's StagingTokens, keeping whether each access asked for workflows.
type accessRecorder struct{ asked []bool }

func (a *accessRecorder) StagingAccess(_ context.Context, _ string, workflows bool) (StagingAccess, error) {
	a.asked = append(a.asked, workflows)
	return StagingAccess{Token: "placeholder", Proxy: &conflicts.Proxy{URL: "http://agent-secrets:placeholder@proxy.test:3128", CA: "authority"}}, nil
}

// memberChanges answers each member's changed files from changes, or err.
type memberChanges struct {
	StagingReads
	changes map[int]MemberChange
	err     error
}

func (m memberChanges) Changes(_ context.Context, _ string, number int, _ string) (MemberChange, error) {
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
			if req.Token != "placeholder" || req.Proxy == nil || req.Proxy.URL != "http://agent-secrets:placeholder@proxy.test:3128" {
				t.Fatalf("request carries token %q and proxy %v; want the access's", req.Token, req.Proxy)
			}
		})
	}
}
