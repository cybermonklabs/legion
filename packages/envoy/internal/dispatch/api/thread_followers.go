package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	if (&conversations.Server{Server: s.Server}).RefusedDirectPostWrite(w, r) {
		return
	}
	s.changeThreadFollower(w, r, true)
}

func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	if (&conversations.Server{Server: s.Server}).RefusedDirectPostWrite(w, r) {
		return
	}
	s.changeThreadFollower(w, r, false)
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID, actor, ok := s.askRoutes().Follower(w, r, follow)
	if !ok {
		return
	}

	ctx := r.Context()
	var comment model.Comment
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = s.LoadComment(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		own = core.OwnerOf(comment.IssueKey, comment.ArtifactID)
		return s.Deps.Events.LockOwners(ctx, tx, own.Event("", actor, nil))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	root, askID, err := conversations.ThreadRootOf(ctx, tx, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		core.WriteError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s /api/v1/asks/%s/followers/%s)",
			comment.ID, askID, verb, askID, r.Method, askID, sessionID))
		return
	}
	if root == "" {
		conversations.WriteThreadRootless(w, r, comment.ID)
		return
	}
	changed, err := conversations.SetThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !changed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	kind := model.ThreadFollowerRemoved
	if follow {
		kind = model.ThreadFollowerAdded
	}
	event, err := s.AppendEvent(ctx, tx, kind.New(own.Event("", actor, nil), actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	w.WriteHeader(http.StatusNoContent)
}
