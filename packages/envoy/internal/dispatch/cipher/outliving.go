package cipher

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
)

// Outliving answers whether person has access that outlives their browser session: an unrevoked
// personal token in agent_tokens or agent_read_tokens, read from q, or at the broker a live
// machine login of their own, an unrevoked sign-in on a machine, an exchange entry that names
// them or a Kubernetes account BROKER_POD_OPERATORS maps to them (PersonAccess, bounded by the
// client's CallTimeout). A token answers true without asking the broker. A nil client
// (DISPATCH_AGENT_SECRETS_URL unset) leaves the tables' answer alone. An error means the question
// cannot be asked, and every caller reads it as such access.
func Outliving(ctx context.Context, q store.Queryer, client *Client, person string) (bool, error) {
	person = fold.Login(person)
	// An owner is matched with the white space around it trimmed and its case ignored, so a token an
	// earlier build stored under another spelling of the address still counts: a token missed here
	// lets a sign-out forget the refresh token of a person whose token still works.
	var tokens bool
	if err := q.QueryRow(ctx, `
		select exists (
			select 1 from agent_tokens
			where lower(btrim(owner, E' \t\n\x0b\f\r')) = lower($1) and revoked_at is null
		) or exists (
			select 1 from agent_read_tokens
			where lower(btrim(owner, E' \t\n\x0b\f\r')) = lower($1) and revoked_at is null
		)
	`, person).Scan(&tokens); err != nil {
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
