package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SendAllowance is a share of GitHub REST sends that every Dispatch process counts against: at
// most PerHour sends in any sliding hour, counted in github_send_allowances under Name on the
// database's clock. A process asks for one permit before each send
// (githubapp.WithRESTRequestPermit), and each permit is one statement under the share's row lock,
// so two processes never admit the same last send.
//
// The share has two kinds of caller. A first caller (Permit) counts against the hour alone. A last
// caller (PermitLast) also yields while a first caller holds the share's priority (HoldPriority):
// the check of the priority and the count of the send are the same statement, so a first caller
// that takes the priority before a last caller's permit is counted wins the sends that are left.
type SendAllowance struct {
	Pool    *store.Pool
	Name    string
	PerHour int
}

const (
	// ResultsComparisonAllowance is the share of the results reads' comparison misses (caller
	// results).
	ResultsComparisonAllowance = "results_comparison"
	// ResultsRepairAllowance is the share of the delivery reconcile's re-reads of unread results facts
	// (caller results_repair, a first caller) and of the history fill (caller results_history_fill,
	// a last caller).
	ResultsRepairAllowance = "results_repair"
)

const (
	// ResultsComparisonSendsPerHour is the hour's sends of ResultsComparisonAllowance.
	ResultsComparisonSendsPerHour = 60
	// ResultsRepairSendsPerHour is the hour's sends of ResultsRepairAllowance.
	ResultsRepairSendsPerHour = 240
)

// ErrSendAllowanceSpent is a refused permit. It is not a failed read: a caller stores nothing for
// the read it could not send.
var ErrSendAllowanceSpent = errors.New("the GitHub send allowance is spent for this hour")

// AllowanceSpentError is a refused permit of the share Name, which wraps ErrSendAllowanceSpent.
// ByPriority is a last caller's permit refused while a first caller held the share's priority,
// and FreeAt is then when that priority ends; otherwise the hour is spent, and FreeAt is when its
// oldest send leaves the hour. Both are on the database's clock.
type AllowanceSpentError struct {
	Name       string
	FreeAt     time.Time
	ByPriority bool
}

func (e *AllowanceSpentError) Error() string {
	if e.ByPriority {
		return fmt.Sprintf("%s: %s is held for its first callers until %s", ErrSendAllowanceSpent, e.Name, e.FreeAt.UTC().Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("%s: %s frees a send at %s", ErrSendAllowanceSpent, e.Name, e.FreeAt.UTC().Format(time.RFC3339Nano))
}

func (e *AllowanceSpentError) Unwrap() error { return ErrSendAllowanceSpent }

const permitStatement = `
	insert into github_send_allowances as allowance (name, sends) values ($1, array[clock_timestamp()])
	on conflict (name) do update
	set sends = array(
		select send from unnest(allowance.sends) send where send > clock_timestamp() - interval '1 hour' order by send
	) || clock_timestamp()
	where cardinality(array(
		select send from unnest(allowance.sends) send where send > clock_timestamp() - interval '1 hour'
	)) < $2
		and (not $3::boolean or allowance.priority_until is null or allowance.priority_until <= clock_timestamp())`

// Permit admits one send of a first caller, or refuses it with an *AllowanceSpentError where the
// hour already holds PerHour sends.
func (a *SendAllowance) Permit(ctx context.Context) error {
	return a.permit(ctx, false)
}

// PermitLast admits one send of a last caller, or refuses it with an *AllowanceSpentError where the
// hour already holds PerHour sends or a first caller holds the share's priority (ByPriority).
func (a *SendAllowance) PermitLast(ctx context.Context) error {
	return a.permit(ctx, true)
}

func (a *SendAllowance) permit(ctx context.Context, last bool) error {
	if a.PerHour < 1 {
		return fmt.Errorf("the GitHub send allowance %s admits %d sends an hour, which permits none", a.Name, a.PerHour)
	}
	tag, err := a.Pool.Exec(ctx, permitStatement, a.Name, a.PerHour, last)
	if err != nil {
		return fmt.Errorf("take a permit of the GitHub send allowance %s: %w", a.Name, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return a.refusal(ctx, last)
}

func (a *SendAllowance) refusal(ctx context.Context, last bool) error {
	var held bool
	var priority, oldest *time.Time
	var now time.Time
	if err := a.Pool.QueryRow(ctx, `
		select coalesce(priority_until > clock_timestamp(), false), priority_until,
			(select min(send) from unnest(sends) send where send > clock_timestamp() - interval '1 hour'),
			clock_timestamp()
		from github_send_allowances where name = $1
	`, a.Name).Scan(&held, &priority, &oldest, &now); err != nil {
		return fmt.Errorf("read why the GitHub send allowance %s refused a permit: %w", a.Name, err)
	}
	refused := &AllowanceSpentError{Name: a.Name, FreeAt: now}
	switch {
	case last && held:
		refused.ByPriority, refused.FreeAt = true, *priority
	case oldest != nil:
		refused.FreeAt = oldest.Add(time.Hour)
	}
	return refused
}

// HoldPriority holds the share's priority for d from now on the database's clock: until then, or
// until ReleasePriority, a last caller's permit is refused. A first caller holds it while it has
// ready work, and holds it again before d passes to keep it; a holder that stops lets it end.
func (a *SendAllowance) HoldPriority(ctx context.Context, d time.Duration) error {
	return holdPriority(ctx, a.Pool, a.Name, d)
}

func holdPriority(ctx context.Context, db refs.Execer, name string, d time.Duration) error {
	if _, err := db.Exec(ctx, `
		insert into github_send_allowances as allowance (name, priority_until)
		values ($1, clock_timestamp() + $2::bigint * interval '1 microsecond')
		on conflict (name) do update set priority_until = excluded.priority_until
	`, name, d.Microseconds()); err != nil {
		return fmt.Errorf("hold the priority of the GitHub send allowance %s: %w", name, err)
	}
	return nil
}

// ReleasePriority ends the share's priority, so a last caller's permit counts against the hour
// alone again.
func (a *SendAllowance) ReleasePriority(ctx context.Context) error {
	if _, err := a.Pool.Exec(ctx, `update github_send_allowances set priority_until = null where name = $1`, a.Name); err != nil {
		return fmt.Errorf("release the priority of the GitHub send allowance %s: %w", a.Name, err)
	}
	return nil
}
