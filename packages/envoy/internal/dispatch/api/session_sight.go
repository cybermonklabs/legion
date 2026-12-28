package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const unreadDeliverySight = "could not read the receiving registration's access: "

type recipientCheckKey struct{}

type recipientCheck map[string]model.Actor

func (s *server) receivingActor(ctx context.Context, sessionID string) (model.Actor, error) {
	unknown := model.Actor{Kind: "session", ID: sessionID}
	if sessionID == "" || s.deps.Envoy == nil {
		return unknown, nil
	}
	registration, err := s.deps.Envoy.SessionAccess(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return unknown, nil
	}
	if err != nil {
		return unknown, err
	}
	credential := registration.Credential
	if credential == nil {
		return unknown, nil
	}
	return access.RecipientActor(sessionID, credential.Person, credential.Projects, credential.Broker, credential.HeldTo), nil
}

func (s *server) callerSeesSession(ctx context.Context, sessionID string) (bool, error) {
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); !carried {
		return true, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	var visible bool
	err = s.deps.Store.Pool.QueryRow(ctx, `select `+access.SessionClause("$1::text", "$2"),
		sessionID, access.VisibilityArgument(viewer)).Scan(&visible)
	return visible, err
}

func (s *server) prepareRecipientCheck(ctx context.Context, targets []string) (context.Context, error) {
	if len(targets) == 0 {
		return ctx, nil
	}
	required, err := access.RecipientAccessRequired(ctx, s.deps.Store.Pool)
	if err != nil || !required {
		return ctx, err
	}
	prepared := make(recipientCheck, len(targets))
	if prior, ok := ctx.Value(recipientCheckKey{}).(recipientCheck); ok {
		for target, actor := range prior {
			prepared[target] = actor
		}
	}
	for _, target := range targets {
		if _, held := prepared[target]; held {
			continue
		}
		sessionID, literalSession := strings.CutPrefix(target, "session:")
		if !literalSession || !native.ValidSubjectToken(sessionID) {
			route, err := model.ParseRoute(target)
			if err != nil {
				return ctx, err
			}
			sessionID = route.ID
			if route.Kind == "role" {
				resolved := s.resolveMentionTarget(ctx, target, "btw")
				sessionID = resolved.attemptSessionID
			}
		}
		prepared[target] = model.Actor{Kind: "session", ID: sessionID}
		if sessionID == "" {
			continue
		}
		actor, err := s.receivingActor(ctx, sessionID)
		if err != nil {
			return ctx, errorf(apicode.EnvoyUnavailable, "%s%s", unreadDeliverySight, err)
		}
		visible, err := s.callerSeesSession(ctx, sessionID)
		if err != nil {
			return ctx, err
		}
		if visible {
			prepared[target] = actor
		}
	}
	return context.WithValue(ctx, recipientCheckKey{}, prepared), nil
}

func (s *server) prepareRecipientRequest(w http.ResponseWriter, r *http.Request, targets []string) (*http.Request, bool) {
	ctx, err := s.prepareRecipientCheck(r.Context(), targets)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	return r.WithContext(ctx), true
}

func (s *server) refuseStoredRecipients(ctx context.Context, q store.Queryer, table, id string, targets []string, action string) error {
	if len(targets) == 0 {
		return nil
	}
	required, err := access.RecipientAccessRequired(ctx, q)
	if err != nil || !required {
		return err
	}
	scoped, err := access.RecipientStoredHasProject(ctx, q, table, id)
	if err != nil || !scoped {
		return err
	}
	prepared, _ := ctx.Value(recipientCheckKey{}).(recipientCheck)
	for _, target := range targets {
		actor, held := prepared[target]
		if !held {
			return errorf(apicode.EnvoyUnavailable, "%sthe receiving credential was not prepared before the write", unreadDeliverySight)
		}
		if actor.Credential == nil {
			continue
		}
		allowed, err := access.RecipientMayReadStored(ctx, q, actor, table, id)
		if err != nil {
			return err
		}
		if !allowed {
			return errorf(apicode.SessionOutsideProject, "session %s cannot %s", actor.ID, action)
		}
	}
	return nil
}

func sessionTarget(actor model.Actor) []string {
	if actor.Kind != "session" || actor.ID == "" {
		return nil
	}
	return []string{"session:" + actor.ID}
}

func postRecipientTable(post listenerwire.DispatchPost) (string, error) {
	switch post.Kind {
	case listenerwire.DispatchPostComment:
		return "comments", nil
	case listenerwire.DispatchPostMessage:
		return "messages", nil
	default:
		return "", fmt.Errorf("unknown Dispatch post kind %q", post.Kind)
	}
}

func (s *server) postRecipientAccess(ctx context.Context, post listenerwire.DispatchPost, sessionID string) (bool, error) {
	system := s.deps.System
	if system == nil || system.Pool == nil {
		return false, errors.New("recipient authorization requires a system store")
	}
	q := system.Pool
	required, err := access.RecipientAccessRequired(ctx, q)
	if err != nil || !required {
		return !required && err == nil, err
	}
	table, err := postRecipientTable(post)
	if err != nil {
		return false, err
	}
	actor, err := s.receivingActor(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return access.RecipientMayReadStored(ctx, q, actor, table, post.ID)
}

func (s *server) postRecipientFailure(ctx context.Context, post listenerwire.DispatchPost, sessionID string) string {
	allowed, err := s.postRecipientAccess(ctx, post, sessionID)
	if err != nil {
		return unreadDeliverySight + err.Error()
	}
	if !allowed {
		return contracts.NoLiveSession + " " + sessionID
	}
	return ""
}
