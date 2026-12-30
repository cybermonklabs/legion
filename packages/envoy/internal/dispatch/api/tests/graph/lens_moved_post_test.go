//go:build testhooks

package graph_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestALensPlacedOnAMessageStandsOnItsComment: an older build stored a lens on a post, and on a
// block of it, under the message's name. A read of the lenses on that post or block, by either
// address, lists that lens and one put on it now by each address once, each on the comment.
// Production change that fails it: a read by the comment's name alone, which loses each lens
// placed before the post moved, or a lens stored under the message block's kind and the comment
// block's id, which no read finds.
func TestALensPlacedOnAMessageStandsOnItsComment(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	post := apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "The first remark.\n\nThe second remark."}, "alice")
	for _, held := range []struct{ name, end, toKind, toID string }{
		{"the post", post.ID, "message", post.ID},
		{"its block", post.ID + "#b-b2", "message_block", "message/" + post.ID + "#b2"},
	} {
		comment, message := "dispatch://"+rig.Issue+"/comment/"+held.end, "dispatch://"+rig.Issue+"/message/"+held.end
		older := rig.Invoke(comment, "botec", "alice", nil).Address
		byComment := rig.Invoke(comment, "trade-off", "alice", nil).Address
		byMessage := rig.Invoke(message, "trade-off", "alice", nil).Address
		apitest.MovePartOf(t, rig.Database, rig.Issue, graphstore.KindLens, strings.TrimPrefix(older, "dispatch://lens/"), held.toKind, held.toID, false)
		want := []string{older, byComment, byMessage}
		slices.Sort(want)
		for _, address := range []string{comment, message} {
			var got []string
			for _, lens := range rig.Lenses(address, "bob").Lenses {
				got = append(got, lens.Address)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("the lenses on %s, read at %s, are %v, want %v", held.name, address, got, want)
			}
		}
		for _, lens := range want {
			if on := testserver.LensOn(rig.Lenses(lens, "bob")); on != comment {
				t.Errorf("the lens %s on %s reads on %s, want %s", lens, held.name, on, comment)
			}
		}
	}
}
