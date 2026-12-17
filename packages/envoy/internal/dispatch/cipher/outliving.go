package cipher

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// unrevokedTokenSQL reads whether either personal token table holds an unrevoked token of $1, a
// canonical login. A token's owner is compared as model.CanonicalLogin spells it, the rule Dispatch
// reads a token's owner by, so a token that acts as the person counts and one that names another
// person does not.
var unrevokedTokenSQL = func() string {
	owner := model.CanonicalLoginSQL("owner")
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
	person = model.CanonicalLogin(person)
	var tokens bool
	if err := q.QueryRow(ctx, unrevokedTokenSQL, person).Scan(&tokens); err != nil {
		return false, fmt.Errorf("read whether %s holds an unrevoked personal token: %w", person, err)
	}
	if tokens || client == nil {
		return tokens, nil
	}
	access, err := client.PersonAccess(ctx, person)
	if err != nil {
		return false, err
	}
	return access.Any(), nil
}

// OutlivingAsk is Outliving on q and client as the question a sign-in of another Google account
// asks first.
func OutlivingAsk(q store.Queryer, client *Client) auth.OutlivingAsk {
	return func(ctx context.Context, email string) (bool, error) {
		return Outliving(ctx, q, client, email)
	}
}
