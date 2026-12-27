package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestACopyOfAReleaseOneCommentNamesItsSends(t *testing.T) {
	t.Parallel()
	const mentioned, claimant = "s-sends-mentioned", "s-sends-claimant"
	targets := []string{"role:sends-reviewer", "session:" + mentioned}
	listener := newStandInListener(t, map[string]string{mentioned: answersStored, claimant: answersStored}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
	comment := rig.mention(t, "Which region goes first?", nil, targets...)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	rig.runRelay(t, nil)
	waitFor(t, "the comment's event published", func() bool {
		return publishedAt(t, rig.database, created) != nil
	})

	var copies [][]contracts.DispatchCommentSend
	rig.published.mu.Lock()
	items := slices.Clone(rig.published.items)
	rig.published.mu.Unlock()
	for _, item := range items {
		if item.Topic != contracts.LegacyAgentSubject(claimant) {
			continue
		}
		var frame struct {
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
			CommentSends []contracts.DispatchCommentSend `json:"comment_sends"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
			t.Fatalf("decode the copy %s: %v", item.Payload, err)
		}
		if frame.Payload.ID == comment {
			copies = append(copies, frame.CommentSends)
		}
	}
	if len(copies) != 1 {
		t.Fatalf("the claimant has %d copies of the comment, want one", len(copies))
	}
	var named []string
	for _, send := range copies[0] {
		named = append(named, fmt.Sprintf("%s %s %d %s %s", send.CommentID, send.Target, send.Attempt, send.Mode, send.EventKey))
	}
	slices.Sort(named)
	var want []string
	for _, target := range targets {
		want = append(want, fmt.Sprintf("%s %s 1 steer dispatch-%d", comment, target, created))
	}
	if !slices.Equal(named, want) {
		t.Errorf("the claimant's copy names the sends %q, want %q", named, want)
	}
}
