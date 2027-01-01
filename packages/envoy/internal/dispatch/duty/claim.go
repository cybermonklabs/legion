package duty

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	takeClaim = takeHold + `, clock_timestamp()`
	endClaim  = deleteHold
)

// Claim is a name taken for one bounded piece of work, under a holder of its own. Nothing renews it,
// and End wakes no standby: HoldReleasedChannel wakes those of every duty, and nobody waits for a
// claim. StartedAt is the take's time on the database's clock.
type Claim struct {
	StartedAt time.Time
	name      string
	holder    uuid.UUID
}

// TakeClaim takes name for ttl, and answers false while another holder holds it live. db can be a
// transaction. A take that ends in an error can have committed with its answer lost, so the claim
// comes back with the error too, for the caller to End. The name follows TryHold's rule on what
// stands before its first colon.
func TakeClaim(ctx context.Context, db LeaseReader, name string, ttl time.Duration) (Claim, bool, error) {
	c := Claim{name: name, holder: newWriteID()}
	err := db.QueryRow(ctx, takeClaim, name, c.holder, "", ttl.Seconds(), false, c.holder).Scan(nil, nil, &c.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("take the claim %q: %w", name, err)
	}
	return c, true, nil
}

// Check is CheckHolder of this claim, and keeps its row from every other holder until tx ends.
func (c Claim) Check(ctx context.Context, tx pgx.Tx) error {
	return CheckHolder(ctx, tx, c.name, c.holder, true)
}

// End frees the name while the claim still holds it, and leaves a later holder's row alone.
func (c Claim) End(ctx context.Context, db LeaseReader) error {
	var name string
	err := db.QueryRow(ctx, endClaim, c.name, c.holder, c.holder).Scan(&name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("end the claim %q: %w", c.name, err)
	}
	return nil
}
