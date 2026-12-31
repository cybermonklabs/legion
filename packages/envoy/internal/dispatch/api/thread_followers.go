package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, true)
}

func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, false)
}

func (s *server) changeThreadFollowerV1(w http.ResponseWriter, r *http.Request, follow bool) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	if (&conversations.Server{Server: s.Server}).RefusedDirectPostWrite(w, r) {
		return
	}
	sessionID, actor, ok := s.askRoutes().Follower(w, r, follow)
	if ok && s.changeThreadFollower(w, r, sessionID, actor, follow, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) followCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	var following conversations.CommentThreadFollower
	if s.changeThreadFollowerV2(w, r, true, func(ctx context.Context, tx pgx.Tx, root, sessionID, stamped string) error {
		followers, err := (&conversations.Server{Server: s.Server}).ReadCommentThreadFollowers(ctx, tx, root)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(followers, func(follower conversations.CommentThreadFollower) bool { return follower.SessionID == sessionID })
		if index < 0 {
			return fmt.Errorf("session %s follows the thread of comment %s, and the read of its followers finds no such session", sessionID, root)
		}
		following = followers[index]
		following.Title = cmp.Or(stamped, following.Title)
		return nil
	}) {
		core.WriteJSON(w, http.StatusOK, following)
	}
}

// The kept answer holds the title that its first caller saw, and the gate in front of a repeat judges the comment alone.
func (s *server) rereadFollowerTitle(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	var following conversations.CommentThreadFollower
	if err := json.Unmarshal(stored, &following); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept answer of a thread's follow: %w", err))
		return false
	}
	if following.Title == "" {
		return true
	}
	titles, err := s.SeenSessionTitles(r.Context(), s.Deps.Store.Pool, []string{following.SessionID})
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the title of session %s for a repeated follow: %w", following.SessionID, err))
		return false
	}
	if titles[following.SessionID] != "" {
		return true
	}
	start, end, _ := core.TopLevelMember(stored, "title")
	untitled := slices.Concat(stored[:start], []byte(`""`), stored[end:])
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	core.WriteJSON(w, http.StatusOK, json.RawMessage(s.RefreshWriteRecipients(r.Context(), untitled)))
	return false
}

func (s *server) unfollowCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	if s.changeThreadFollowerV2(w, r, false, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) changeThreadFollowerV2(w http.ResponseWriter, r *http.Request, follow bool, read threadFollowRead) bool {
	posts := &conversations.Server{Server: s.Server}
	if posts.RefusedDirectPostWrite(w, r) || !posts.RequireCommentV2(w, r, r.PathValue("id")) {
		return false
	}
	sessionID, actor, ok := s.askRoutes().FollowerV2(w, r, follow, core.V2Body[core.ActorInput](r).Actor)
	return ok && s.changeThreadFollower(w, r, sessionID, actor, follow, read)
}

type threadFollowRead func(ctx context.Context, tx pgx.Tx, root, sessionID, stamped string) error

func titleStoredAtCommit(actor model.Actor, sessionID string) string {
	if actor.Kind != "session" || actor.ID != sessionID || actor.Origin == nil {
		return ""
	}
	return actor.Origin.SessionTitle
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, sessionID string, actor model.Actor, follow bool, read threadFollowRead) bool {
	ctx := r.Context()
	var comment model.Comment
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = s.LoadComment(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		own = core.OwnerOf(comment.IssueKey, comment.ArtifactID)
		return s.Deps.Events.LockOwners(ctx, tx, own.Event(actor))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	root, err := followableThread(ctx, tx, core.RequestAPIVersion(r), comment.ID, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	changed, err := conversations.SetThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !changed {
		if read != nil {
			if err := read(ctx, tx, root, sessionID, ""); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
		}
		return true
	}
	kind := model.ThreadFollowerRemoved
	if follow {
		kind = model.ThreadFollowerAdded
	}
	event, err := s.AppendEvent(ctx, tx, kind.New(own.Event(actor), actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err == nil && read != nil {
		err = read(ctx, tx, root, sessionID, titleStoredAtCommit(actor, sessionID))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(ctx, event)
	return true
}

func followableThread(ctx context.Context, q core.Queryer, version core.ApiVersion, commentID, sessionID string, follow bool) (string, error) {
	root, askID, err := conversations.ThreadRootOf(ctx, q, commentID)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		verb, method := "unfollow", http.MethodDelete
		if follow {
			verb, method = "follow", http.MethodPut
		}
		return "", core.Errorf(apicode.AskThread,
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s %s/asks/%s/followers/%s)",
			commentID, askID, verb, askID, method, core.VersionPrefix(version), askID, sessionID)
	case root == "":
		return "", conversations.ThreadRootless(commentID)
	}
	return root, nil
}
