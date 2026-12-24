package cipher

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
)

var unrevokedTokenSQL = func() string {
	owner := fold.LoginSQL("owner")
	return `select exists (select 1 from agent_tokens where ` + owner + ` = $1 and revoked_at is null)
		or exists (select 1 from agent_read_tokens where ` + owner + ` = $1 and revoked_at is null)`
}()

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

func OutlivingAsk(q store.Queryer, client *Client) auth.OutlivingAsk {
	return func(ctx context.Context, email string) (bool, error) {
		return Outliving(ctx, q, client, email)
	}
}

func PassOutlivingAsk(q store.Queryer, client *Client) auth.PassOutlivingAsk {
	return func(ctx, beforeStart context.Context, person string, mayStart func() bool) (bool, error) {
		return outliving(ctx, beforeStart, q, client, person, mayStart)
	}
}
