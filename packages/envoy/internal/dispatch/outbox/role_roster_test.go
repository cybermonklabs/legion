package outbox

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/sessiontiming"
)

type roleRoster struct {
	mu       sync.Mutex
	holders  map[string]envoy.RoleHolder
	sessions map[string]envoy.Session
}

func newRoster() *roleRoster {
	return &roleRoster{holders: map[string]envoy.RoleHolder{}, sessions: map[string]envoy.Session{}}
}

func (r *roleRoster) Holder(_ context.Context, role string) (envoy.RoleHolder, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	holder, held := r.holders[role]
	if !held {
		return envoy.RoleHolder{}, envoy.ErrNoRoleHolder
	}
	return holder, nil
}

func (r *roleRoster) Session(_ context.Context, sessionID string) (envoy.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	session, known := r.sessions[sessionID]
	if !known {
		return envoy.Session{}, envoy.ErrNotFound
	}
	return session, nil
}

func (r *roleRoster) claim(role, sessionID string) {
	r.mu.Lock()
	holder := r.holders[role]
	if holder.SessionID != sessionID {
		holder = envoy.RoleHolder{SessionID: sessionID, Epoch: holder.Epoch + 1}
	}
	r.holders[role] = holder
	r.mu.Unlock()
	r.live(sessionID)
}

func (r *roleRoster) live(sessionID string) {
	r.put(envoy.Session{SessionID: sessionID, State: envoy.StateLive, LastSeen: roleRigNow().UnixMilli()})
}

func (r *roleRoster) silent(sessionID string) {
	r.put(envoy.Session{SessionID: sessionID, State: envoy.StateUnresponsive, LastSeen: roleRigNow().Add(-sessiontiming.LiveWindow - time.Minute).UnixMilli()})
}

func (r *roleRoster) put(session envoy.Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[session.SessionID] = session
}

func (r *roleRoster) gone(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionID)
}

func (r *roleRoster) serve(deps *Deps, publisher Publisher) {
	deps.RoleHolders, deps.Sessions, deps.RoleSender = r, r, &rigRoleSends{publisher: publisher, roster: r}
}
