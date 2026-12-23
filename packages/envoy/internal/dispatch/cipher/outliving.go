package cipher

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
)

// unrevokedTokenSQL reads whether either personal token table holds an unrevoked token of $1, a
// login fold.Login folded. A token's owner is compared as fold.Login spells it, the rule Dispatch
// reads a token's owner by (model.CanonicalLogin), so a token that acts as the person counts and
// one that names another person does not.
var unrevokedTokenSQL = func() string {
	owner := fold.LoginSQL("owner")
	return `select exists (select 1 from agent_tokens where ` + owner + ` = $1 and revoked_at is null)
		or exists (select 1 from agent_read_tokens where ` + owner + ` = $1 and revoked_at is null)`
}()

// Outliving answers whether person has access that outlives their browser session: an unrevoked
// personal token in agent_tokens or agent_read_tokens, read from q, or at the broker a live
// machine login of their own, an unrevoked sign-in on a machine, an exchange entry that names
// them or a Kubernetes account BROKER_POD_OPERATORS maps to them (PersonAccess, bounded by the
// client's CallTimeout). A token answers true without asking the broker. A nil client
// (DISPATCH_AGENT_SECRETS_URL unset) leaves the tables' answer alone. An error means the question
// cannot be asked, and every caller reads it as such access.
func Outliving(ctx context.Context, q store.Queryer, client *Client, person string) (bool, error) {
	return outliving(ctx, ctx, q, client, person, nil)
}

func outliving(ctx, beforeStart context.Context, q store.Queryer, client *Client, person string, mayStart func() bool) (bool, error) {
	person = fold.Login(person)
	var tokens bool
	if err := q.QueryRow(beforeStart, unrevokedTokenSQL, person).Scan(&tokens); err != nil {
		if mayStart != nil && !mayStart() {
			return false, auth.ErrOutlivingStartWindow
		}
		return false, fmt.Errorf("read whether %s holds an unrevoked personal token: %w", person, err)
	}
	if tokens || client == nil {
		return tokens, nil
	}
	if mayStart != nil && !mayStart() {
		return false, auth.ErrOutlivingStartWindow
	}
	access, err := client.PersonAccess(ctx, person)
	if err != nil {
		return false, err
	}
	return access.Any(), nil
}

// OutlivingAsk binds the query source for sign-out.
func OutlivingAsk(q store.Queryer, client *Client) auth.OutlivingAsk {
	return func(ctx context.Context, email string) (bool, error) {
		return Outliving(ctx, q, client, email)
	}
}

// PassOutlivingAsk binds the query source for the membership pass's two budgets.
func PassOutlivingAsk(q store.Queryer, client *Client) auth.PassOutlivingAsk {
	return func(ctx, beforeStart context.Context, person string, mayStart func() bool) (bool, error) {
		return outliving(ctx, beforeStart, q, client, person, mayStart)
	}
}
