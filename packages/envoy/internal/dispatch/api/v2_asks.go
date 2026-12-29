package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	askMarkAuthority = authorityRule{
		Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{model.ScopePerson},
	}
	askWaitingOnMeAuthority = authorityRule{
		Where: authorityWhere{In: partQuery, Name: "waiting_on"}, Value: "me", Scopes: routeScopeSet{model.ScopePerson},
	}
	askAskedOfAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "asked_of"}, Scopes: routeScopeSet{model.ScopePerson},
	}
	askAnsweredAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "state"}, Value: "answered", Scopes: routeScopeSet{model.ScopePerson},
	}
	askDeclinedAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "state"}, Value: "declined", Scopes: routeScopeSet{model.ScopePerson},
	}
)

var (
	askInvalidRefusal      = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

func askOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, valuePastBoundRefusal, anchorInvalidRefusal, artifactNotDocumentRefusal,
		askInvalidRefusal, assigneeNotSignedInRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

var (
	followerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	followerSessionTokenRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionNotToken, Code: apicode.FollowerInput}
	followOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

const askRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

func missingAskV2(id string) error { return askroutes.NoAsk(id) }

func v2AskIDs() *idRoute { return &idRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

var v2AskList = listBounds{}

func (s *server) requireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	err := pgx.ErrNoRows
	if !access.HidesIssue(r.Context(), key) {
		err = s.refuseMissingIssueOnPool(r.Context(), key)
	}
	if err != nil {
		s.writeHandlerError(w, r, issueNotFoundOf(err, key))
		return false
	}
	return true
}

func queueIssueHeldV2(ctx context.Context, b *pgx.Batch, key string) error {
	if access.HidesIssue(ctx, key) {
		return issueNotFoundV2(key)
	}
	b.Queue(issueHeldQuery, key).QueryRow(func(row pgx.Row) error {
		var held bool
		if err := row.Scan(&held); err != nil {
			return fmt.Errorf("read whether the issue exists: %w", err)
		}
		if !held {
			return issueNotFoundV2(key)
		}
		return nil
	})
	return nil
}

func issueNotFoundV2(key string) error {
	return errorf(apicode.IssueNotFound, "no issue %s", key)
}
