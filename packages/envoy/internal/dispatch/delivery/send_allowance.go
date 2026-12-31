package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SendAllowance is a share of GitHub sends that every Dispatch process counts against: at most
// PerHour sends in any sliding hour, counted in github_send_allowances under Name on the
// database's clock. A process asks for one permit before each send
// (githubapp.WithRESTRequestPermit), and each permit is one statement under the share's row lock,
// so two processes never admit the same last send. Permit admits a send while the hour holds fewer
// than PerHour sends. The results reads' shares are in results_send_limits.go.
type SendAllowance struct {
	Pool    *store.Pool
	Name    string
	PerHour int
}

// ErrSendAllowanceSpent is a refused permit. It is not a failed read: a caller stores nothing for
// the read it could not send.
var ErrSendAllowanceSpent = errors.New("the GitHub send allowance is spent for this hour")

// AllowanceSpentError is a refused permit of the share Name, which wraps ErrSendAllowanceSpent.
// FreeAt is when enough of the hour's sends will have left it for the refused permit to be
// admitted, on the database's clock: for Permit, an hour after the hour's oldest send.
type AllowanceSpentError struct {
	Name   string
	FreeAt time.Time
}

func (e *AllowanceSpentError) Error() string {
	return fmt.Sprintf("%s: %s frees a send at %s", ErrSendAllowanceSpent, e.Name, e.FreeAt.UTC().Format(time.RFC3339Nano))
}

func (e *AllowanceSpentError) Unwrap() error { return ErrSendAllowanceSpent }

// permitStatement admits one send of the share $1 while its hour holds fewer than $2 sends: it
// drops the sends older than an hour and appends the new one, in one statement under the share's
// row lock. A share with no row yet admits its first send.
const permitStatement = `
	insert into github_send_allowances as allowance (name, sends) values ($1, array[clock_timestamp()])
	on conflict (name) do update
	set sends = array(
		select send from unnest(allowance.sends) send where send > clock_timestamp() - interval '1 hour' order by send
	) || clock_timestamp()
	where cardinality(array(
		select send from unnest(allowance.sends) send where send > clock_timestamp() - interval '1 hour'
	)) < $2`

// Permit admits one send, or refuses it with an *AllowanceSpentError where the hour already holds
// PerHour sends.
func (a *SendAllowance) Permit(ctx context.Context) error {
	if a.PerHour < 1 {
		return fmt.Errorf("the GitHub send allowance %s admits %d sends an hour, which permits none", a.Name, a.PerHour)
	}
	return a.permit(ctx, a.PerHour)
}

func (a *SendAllowance) permit(ctx context.Context, below int) error {
	tag, err := a.Pool.Exec(ctx, permitStatement, a.Name, below)
	if err != nil {
		return fmt.Errorf("take a permit of the GitHub send allowance %s: %w", a.Name, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return a.refusal(ctx, below)
}

// refusal is the refused permit of a share whose hour held below sends or more: it is free once
// all but below - 1 of the hour's sends have left it, an hour after the newest of those that
// leave. Where they have left already, it is free now.
func (a *SendAllowance) refusal(ctx context.Context, below int) error {
	var sends []time.Time
	var now time.Time
	if err := a.Pool.QueryRow(ctx, `
		select array(select send from unnest(sends) send where send > clock_timestamp() - interval '1 hour' order by send),
			clock_timestamp()
		from github_send_allowances where name = $1
	`, a.Name).Scan(&sends, &now); err != nil {
		return fmt.Errorf("read why the GitHub send allowance %s refused a permit: %w", a.Name, err)
	}
	refused := &AllowanceSpentError{Name: a.Name, FreeAt: now}
	if leaves := len(sends) - below; leaves >= 0 {
		refused.FreeAt = sends[leaves].Add(time.Hour)
	}
	return refused
}
