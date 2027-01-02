package envoylogin

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// freshFor is how long what one copy has written counts as so now for the others.
const freshFor = 10 * time.Second

// contacts is what the copies of the program tell each other about the address at which each asks the broker. Its times
// are those of the login's database, since the clocks of two copies can be minutes apart.
type contacts struct {
	pool   *pgxpool.Pool
	table  string
	broker string
}

// answered stores that the broker answered this copy now.
func (c contacts) answered(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `insert into `+c.table+` (broker_url, answered_at) values ($1, clock_timestamp())
		on conflict (broker_url) do update set answered_at = excluded.answered_at`, c.broker); err != nil {
		return fmt.Errorf("store that the broker answered: %w", err)
	}
	return nil
}

// passed stores that a copy with this address has passed all its looks with the broker's part in them.
func (c contacts) passed(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `update `+c.table+` set passed_at = clock_timestamp() where broker_url = $1 and passed_at is null`, c.broker); err != nil {
		return fmt.Errorf("store that the looks passed with this address of the broker: %w", err)
	}
	return nil
}

// known is whether a copy with this address has passed all its looks before.
func (c contacts) known(ctx context.Context) (known bool, err error) {
	if err := c.pool.QueryRow(ctx, `select exists (select from `+c.table+` where broker_url = $1 and passed_at is not null)`, c.broker).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether the looks passed before with this address of the broker: %w", err)
	}
	return known, nil
}

// answersAny is whether the broker answered any copy, at any address, in the last freshFor.
func (c contacts) answersAny(ctx context.Context) (answers bool, err error) {
	if err := c.pool.QueryRow(ctx, `select exists (select from `+c.table+` where answered_at > clock_timestamp() - $1::interval)`, freshFor).Scan(&answers); err != nil {
		return false, fmt.Errorf("read when the broker last answered: %w", err)
	}
	return answers, nil
}
