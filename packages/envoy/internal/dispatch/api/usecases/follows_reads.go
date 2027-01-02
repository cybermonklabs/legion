package usecases

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

var (
	askLeavesQuery     = recipients.AskLeaves("$1::text[]")
	threadFollowsQuery = `select session_id, since from (` + recipients.ThreadFollows("$1") + `) as f where follows`
)

func (s *Server) followers(ctx context.Context, tx pgx.Tx, node follows.FollowNode) ([]follows.Follow, error) {
	if node.Kind == graphstore.KindAsk {
		return followersOfAsk(ctx, tx, node.ID)
	}
	root, askID, err := conversationkit.ThreadRootOf(ctx, tx, node.ID)
	switch {
	case err != nil:
		return nil, err
	case askID != "":
		return followersOfAsk(ctx, tx, askID)
	case root == "":
		return nil, conversations.ThreadRootless(node.ID)
	}
	followers, err := (&conversations.Server{Server: s.Server}).ReadCommentThreadFollowers(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	since, err := followedSince(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	rows := make([]follows.Follow, len(followers))
	for index, follower := range followers {
		rows[index] = follows.Follow{
			Agent: follower.SessionID, Node: follows.FollowNode{Kind: graphstore.KindComment, ID: root},
			How: follower.How, Since: since[follower.SessionID],
		}
	}
	return rows, nil
}

func followedSince(ctx context.Context, tx pgx.Tx, root string) (map[string]*time.Time, error) {
	rows, err := tx.Query(ctx, threadFollowsQuery, root)
	if err != nil {
		return nil, fmt.Errorf("read since when the thread of %s is followed: %w", root, err)
	}
	since := map[string]*time.Time{}
	var session string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&session, &at}, func() error {
		since[session] = new(at)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read since when the thread of %s is followed: %w", root, err)
	}
	return since, nil
}

func followersOfAsk(ctx context.Context, tx pgx.Tx, askID string) ([]follows.Follow, error) {
	facts, err := asks.FactsUnchecked(ctx, tx, askID)
	if err != nil {
		return nil, err
	}
	followers, err := asks.FollowersUnchecked(ctx, tx, askID)
	if err != nil {
		return nil, err
	}
	node := follows.FollowNode{Kind: graphstore.KindAsk, ID: askID}
	rows := make([]follows.Follow, 0, len(followers))
	silent := map[string]bool{}
	for index := range followers {
		rows = append(rows, follows.Follow{Agent: followers[index].SessionID, Node: node, How: recipients.HowExplicit, Since: &followers[index].Since})
		silent[followers[index].SessionID] = true
	}
	if facts.IssueKey == nil {
		return rows, nil
	}
	credited, err := conversations.SpecReach(ctx, tx, *facts.IssueKey)
	if err != nil || len(credited) == 0 {
		return rows, err
	}
	left, err := tx.Query(ctx, askLeavesQuery, []string{askID})
	if err != nil {
		return nil, fmt.Errorf("read who left the thread of ask %s: %w", askID, err)
	}
	var session string
	if _, err := pgx.ForEachRow(left, []any{nil, &session}, func() error {
		silent[session] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read who left the thread of ask %s: %w", askID, err)
	}
	for _, session := range credited {
		if !silent[session] {
			rows = append(rows, follows.Follow{Agent: session, Node: node, How: recipients.HowSpec})
		}
	}
	return rows, nil
}

func followedBy(ctx context.Context, tx pgx.Tx, agent string, viewer model.Viewer) ([]follows.Follow, error) {
	followed, err := graphstore.FollowsOf(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	if !access.SeesEveryRow(viewer) {
		ids := make([]string, len(followed))
		for index, each := range followed {
			ids[index] = each.ID
		}
		seen, err := core.SeenThreads(ctx, tx, ids, viewer)
		if err != nil {
			return nil, err
		}
		followed = slices.DeleteFunc(followed, func(each graphstore.Followed) bool { return !seen[each.ID] })
	}
	rows := make([]follows.Follow, len(followed))
	for index, each := range followed {
		rows[index] = follows.Follow{Node: follows.FollowNode{Kind: each.Kind, ID: each.ID}, How: recipients.HowExplicit, Since: &followed[index].At}
	}
	return rows, nil
}
