package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	apiasks "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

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
		routing.WriteJSON(w, http.StatusOK, following)
	}
}

// The kept answer holds the title that its first caller saw, and the gate in front of a repeat judges the comment alone.
func (s *server) rereadFollowerTitle(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	var following conversations.CommentThreadFollower
	if err := json.Unmarshal(stored, &following); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept answer of a thread's follow: %w", err))
		return nil, false
	}
	if following.Title == "" {
		return stored, true
	}
	titles, err := s.SeenSessionTitles(r.Context(), s.Deps.Store.Pool, []string{following.SessionID})
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the title of session %s for a repeated follow: %w", following.SessionID, err))
		return nil, false
	}
	if titles[following.SessionID] != "" {
		return stored, true
	}
	start, end, _ := core.TopLevelMember(stored, "title")
	untitled := slices.Concat(stored[:start], []byte(`""`), stored[end:])
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	routing.WriteJSON(w, http.StatusOK, json.RawMessage(s.RefreshWriteRecipients(r.Context(), untitled)))
	return nil, false
}

func (s *server) unfollowCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	if s.changeThreadFollowerV2(w, r, false, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) changeThreadFollowerV2(w http.ResponseWriter, r *http.Request, follow bool, read conversations.ThreadFollowRead) bool {
	if !(&conversations.Server{Server: s.Server}).RequireCommentV2(w, r, r.PathValue("id")) {
		return false
	}
	sessionID, actor, ok := apiasks.Of(s.Server).AskRoutes().FollowerV2(w, r, follow, core.V2Body[core.ActorInput](r).Actor)
	return ok && conversations.Of(s.Server).ChangeThreadFollower(w, r, sessionID, actor, follow, read)
}
