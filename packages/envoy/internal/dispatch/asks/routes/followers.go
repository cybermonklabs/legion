package routes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// AskFollowersRead are the sessions that follow an ask.
type AskFollowersRead struct {
	Followers []model.AskFollower `json:"followers"`
}

// ListFollowers lists the sessions that follow an ask, on /api/v1.
func (h *Routes) ListFollowers(w http.ResponseWriter, r *http.Request) {
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	followers, err := h.Asks.Reads.FollowersOfHeldUnchecked(r.Context(), id)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, AskFollowersRead{Followers: followers})
}

// Follow makes a session follow an ask, on /api/v1.
func (h *Routes) Follow(w http.ResponseWriter, r *http.Request) { h.changeFollower(w, r, true) }

// Unfollow makes a session follow an ask no longer, on /api/v1.
func (h *Routes) Unfollow(w http.ResponseWriter, r *http.Request) { h.changeFollower(w, r, false) }

func (h *Routes) changeFollower(w http.ResponseWriter, r *http.Request, follows bool) {
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	session, who, ok := h.Follower(w, r, follows, FollowedPost{Missing: asking.RefuseUnfollowing(false), Held: func() bool {
		held, err := h.Asks.Reads.Held(r.Context(), id)
		if err == nil && !held {
			err = asks.ErrNone
		}
		if err != nil {
			h.Kit.Refuse(w, r, err)
		}
		return err == nil
	}})
	if ok && h.writeFollower(w, r, who, asking.Follow{AskID: id, Session: session, Follows: follows}, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// FollowedPost is the post whose followers a request changes. Missing refuses a session that does not
// follow it. Held says whether the caller may change its followers, and has refused the request where
// they may not.
type FollowedPost struct {
	Missing error
	Held    func() bool
}

// Follower is the session that a request on /api/v1 makes a follower of post, or a follower no longer,
// and who asks for it. The followers of a comment's thread are named in the same way.
func (h *Routes) Follower(w http.ResponseWriter, r *http.Request, follows bool, post FollowedPost) (session string, who model.Actor, ok bool) {
	if session, ok = h.pathSession(w, r, follows); !ok {
		return "", model.Actor{}, false
	}
	if h.Kit.HidesRows(r.Context()) && !post.Held() {
		return "", model.Actor{}, false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return "", model.Actor{}, false
	}
	var input struct {
		Actor *model.Actor `json:"actor"`
	}
	optional := caller.Human || r.ContentLength == 0 && caller.Credential.Holds(model.ScopePerson)
	if !optional && !h.decode(w, r, &input) {
		return "", model.Actor{}, false
	}
	who, ok = h.admittedFollower(w, r, caller, session, input.Actor, follows, post)
	return session, who, ok
}

func (h *Routes) admittedFollower(
	w http.ResponseWriter, r *http.Request, caller Caller, session string, supplied *model.Actor, follows bool, post FollowedPost,
) (model.Actor, bool) {
	itself := !caller.Human && supplied != nil && supplied.Kind == "session" && supplied.ID == session
	if h.Kit.HidesRows(r.Context()) {
		if !h.seesFollower(w, r, caller, session, itself, follows, FollowedPost{Missing: post.Missing}) {
			return model.Actor{}, false
		}
		return h.followerWriter(w, r, caller, session, supplied)
	}
	who, ok := h.followerWriter(w, r, caller, session, supplied)
	return who, ok && h.seesFollower(w, r, caller, session, itself, follows, post)
}

func (h *Routes) seesFollower(
	w http.ResponseWriter, r *http.Request, caller Caller, session string, itself, follows bool, post FollowedPost,
) bool {
	seen, err := h.Kit.SeesFollower(r.Context(), caller, session, itself, follows)
	switch {
	case err == nil && seen:
		return true
	case post.Held != nil && !post.Held():
	case err != nil:
		h.Kit.RefuseEnvoy(w, r, err)
	case follows:
		h.refuse(w, r, apicode.FollowerInput, "this id cannot be added")
	default:
		h.Kit.Refuse(w, r, post.Missing)
	}
	return false
}

// FollowV2 makes a session follow an ask, on /api/v2.
func (h *Routes) FollowV2(w http.ResponseWriter, r *http.Request, supplied *model.Actor) {
	var following *model.AskFollower
	if !h.changeFollowerV2(w, r, true, supplied, func(session string) asking.ReadBack {
		return func(ctx context.Context, written *asks.Reads, id string) error {
			followers, err := written.FollowersUnchecked(ctx, id)
			if err != nil {
				return err
			}
			for index := range followers {
				if followers[index].SessionID == session {
					following = &followers[index]
					return nil
				}
			}
			return fmt.Errorf("a session follows ask %s, and its read of the followers finds no such row", id)
		}
	}) {
		return
	}
	h.Kit.Answer(w, http.StatusOK, *following)
}

// UnfollowV2 makes a session follow an ask no longer, on /api/v2.
func (h *Routes) UnfollowV2(w http.ResponseWriter, r *http.Request, supplied *model.Actor) {
	if h.changeFollowerV2(w, r, false, supplied, func(string) asking.ReadBack { return nil }) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Routes) changeFollowerV2(w http.ResponseWriter, r *http.Request, follows bool, supplied *model.Actor, read func(session string) asking.ReadBack) bool {
	caller, ok := h.caller(w, r)
	if !ok {
		return false
	}
	id, ok := h.heldAsk(w, r)
	if !ok {
		return false
	}
	session, ok := h.pathSession(w, r, follows)
	if !ok {
		return false
	}
	who, ok := h.admittedFollower(w, r, caller, session, supplied, follows, FollowedPost{Missing: asking.RefuseUnfollowing(false)})
	return ok && h.writeFollower(w, r, who, asking.Follow{AskID: id, Session: session, Follows: follows}, read(session))
}

func (h *Routes) pathSession(w http.ResponseWriter, r *http.Request, follows bool) (string, bool) {
	sent := r.PathValue("session_id")
	apiform.WarnLoneCR(r.Context(), "session_id", sent)
	session, err := FollowerSessionOf(sent, follows)
	if err != nil {
		h.Kit.Refuse(w, r, err)
	}
	return session, err == nil
}

// FollowerSessionOf is the session that a path names as a follower of an ask, or why it may not. follows is
// false for a session that is to follow the ask no longer.
func FollowerSessionOf(sent string, follows bool) (string, error) {
	session := strings.TrimSpace(sent)
	if session == "" {
		return "", apicode.Refuse(apicode.FollowerInput, "follower session id is required")
	}
	if follows && !native.ValidSubjectToken(session) {
		return "", apicode.Refuse(apicode.FollowerInput, "follower session id must be one literal notification address token")
	}
	return session, nil
}

func (h *Routes) writeFollower(w http.ResponseWriter, r *http.Request, who model.Actor, follow asking.Follow, read asking.ReadBack) bool {
	events, err := h.Asks.Follow(r.Context(), follow, who, read)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	h.Kit.Wrote(r.Context(), follow.AskID, nil, events...)
	return true
}

var errFollowerOfAnotherSession = errors.New("asks: a follower write reached its handler acting as a session other than the path's, which its caller rule refuses")

func (h *Routes) followerWriter(w http.ResponseWriter, r *http.Request, caller Caller, session string, supplied *model.Actor) (model.Actor, bool) {
	if caller.Human {
		return caller.Actor.Recorded(), true
	}
	itself, charged, err := h.Kit.Writer(r, supplied)
	if caller.Actor.Act == nil {
		itself.Act = nil
	}
	asPerson, err := FollowerActsAsPerson(itself, err, caller.Credential.Holds(model.ScopePerson), session)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, false
	}
	if !asPerson {
		if err := h.Kit.ChargeWriter(r, charged, supplied); err != nil {
			h.Kit.Refuse(w, r, err)
			return model.Actor{}, false
		}
		return itself, true
	}
	person, ok := h.person(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if err := h.Kit.MayNameSession(r.Context(), person, session); err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, false
	}
	return h.actingSession(w, r, person, supplied)
}

// FollowerActsAsPerson says whether a change of the follower session is its person's or the session's
// own, and refuses one that is neither. unnamed is why the request names no session to act as, or nil.
func FollowerActsAsPerson(itself model.Actor, unnamed error, holdsPerson bool, session string) (bool, error) {
	switch {
	case unnamed == nil && itself.ID == session:
		return false, nil
	case holdsPerson:
		return true, nil
	case unnamed != nil:
		return false, unnamed
	}
	return false, errFollowerOfAnotherSession
}
