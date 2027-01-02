package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type runGrant struct {
	Kind       string
	Login      string
	Generation int64
	ExpiresAt  time.Time
	TokenID    string
	Scope      []string
}

func (s *server) runGrantFor(r *http.Request, actor model.Actor, human bool) (runGrant, error) {
	g, err := s.goingGrantFor(r, actor, human)
	if err != nil {
		return runGrant{}, err
	}
	switch g.kind {
	case goingGrantSignIn:
		return runGrant{Kind: "signin", Login: g.login, Generation: *g.generation, ExpiresAt: *g.expires}, nil
	case goingGrantToken:
		if !actor.Credential.Holds(model.ScopePerson) || actor.Credential.ReadOnly {
			return runGrant{}, errRunNeedsPersonCredential()
		}
		return runGrant{Kind: "token", Login: g.login, TokenID: *g.token, Scope: actor.Credential.Scopes}, nil
	default:
		return runGrant{}, errRunNeedsPersonCredential()
	}
}

func (s *server) actorForGrant(ctx context.Context, g runGrant) (model.Actor, error) {
	pool := s.deps.Store.Pool
	actor := model.Actor{Kind: "user", ID: g.Login, Proven: true}
	var err error
	switch g.Kind {
	case "signin":
		grant := goingGrant{kind: goingGrantSignIn, login: g.Login, generation: &g.Generation, expires: &g.ExpiresAt}
		err = s.goingSignInStands(ctx, pool, grant, false, currentGoingMembership)
		actor.Credential = personCredential
	case "token":
		if _, parseErr := uuid.Parse(g.TokenID); parseErr != nil {
			return model.Actor{}, errorf(apicode.Unauthorized, "invalid harness run token grant")
		}
		var owner, name string
		var scopes, projects []string
		var revoked, expired bool
		var expires time.Time
		err = pool.QueryRow(ctx, `select owner, name, scopes, projects, revoked_at is not null, expires_at <= clock_timestamp(), expires_at
			from agent_tokens where id = $1`, g.TokenID).Scan(&owner, &name, &scopes, &projects, &revoked, &expired, &expires)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || err == nil && (revoked || model.CanonicalLogin(owner) != g.Login):
			err = goingGrantEnded{Reason: goingGrantTokenRevoked}
		case err == nil && expired:
			err = goingGrantEnded{Reason: goingGrantTokenExpired}
		case err == nil:
			err = s.goingMembershipStands(ctx, pool, g.Login, currentGoingMembership)
		}
		scopes = slices.DeleteFunc(scopes, func(scope string) bool { return !slices.Contains(g.Scope, scope) })
		actor.Credential = &model.Credential{TokenID: g.TokenID, TokenName: name, Scopes: scopes, Projects: projects, TokenExpiresAt: expires}
		actor.Owner = &owner
		if err == nil && !actor.Credential.Holds(model.ScopePerson) {
			return model.Actor{}, errorf(apicode.Unauthorized, "the harness run token no longer holds the person scope")
		}
	default:
		return model.Actor{}, errorf(apicode.Unauthorized, "invalid harness run grant kind")
	}
	var ended goingGrantEnded
	if errors.As(err, &ended) {
		err = errorf(apicode.Unauthorized, "%s", ended.Error())
	}
	return actor, err
}
