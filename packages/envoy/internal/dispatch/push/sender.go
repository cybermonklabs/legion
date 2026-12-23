package push

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	holdName       = "push-sender"
	compareGap     = 2 * time.Second
	comparePeriod  = time.Minute
	deliveryAge    = 24 * time.Hour
	membershipAge  = time.Hour
	lastRequestAge = 30 * 24 * time.Hour
	requestTimeout = 3 * time.Second
)

var holdOptions = duty.HoldOptions{TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second}

var (
	ErrMembershipEnded       = errors.New("push recipient's membership ended")
	ErrMembershipUnavailable = errors.New("push recipient's membership could not be confirmed")
)

func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll(holdName, holdName+" renewal")
}

type WaitingPair struct {
	AskID, Login, ProjectKey   string
	IssueKey, IssueTitle       *string
	DocumentSlug, DocumentName *string
	Question                   string
	AsOf                       time.Time
}

type Config struct {
	DB interface {
		store.Queryer
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}
	Leases                                        duty.Holds
	WaitingPairs                                  func(context.Context, store.Queryer, []string, time.Time) ([]WaitingPair, error)
	AskWaitsOn                                    func(context.Context, store.Queryer, string, string, time.Time) (bool, error)
	ConfirmMembership                             func(context.Context, string) error
	Key                                           *ecdsa.PrivateKey
	CanonicalOrigin                               string
	ServedOrigins, FormerOrigins, EndpointOrigins []string
	Client                                        *http.Client
	Clock                                         clock.Clock
	Logger                                        *slog.Logger
	Events, Released                              <-chan struct{}
}

type Sender struct{ cfg Config }

func NewSender(cfg Config) *Sender {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Sender{cfg: cfg}
}

func (s *Sender) Run(ctx context.Context) {
	if s.cfg.Key == nil {
		return
	}
	holder := uuid.New()
	for ctx.Err() == nil {
		try, cancel := context.WithTimeout(ctx, holdOptions.Renew)
		hold, err := duty.TryHold(try, s.cfg.Leases, holdName, holder, holdOptions)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.cfg.Logger.Warn("dispatch: could not take the push sender hold", "error", err)
		}
		if hold != nil {
			s.runHeld(ctx, hold)
			releasing, end := context.WithTimeout(context.WithoutCancel(ctx), holdOptions.Renew)
			if err := hold.Release(releasing); err != nil {
				s.cfg.Logger.Warn("dispatch: could not release the push sender hold", "error", err)
			}
			end()
		}
		if ctx.Err() != nil {
			break
		}
		timer := s.cfg.Clock.NewTimer(holdOptions.TTL)
		select {
		case <-ctx.Done():
		case <-s.cfg.Released:
		case <-timer.C():
		}
		timer.Stop()
	}
}

func (s *Sender) runHeld(ctx context.Context, hold *duty.Hold) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-hold.Lost():
			cancel()
		case <-ctx.Done():
		}
	}()

	clk := s.cfg.Clock
	compareAt := clk.Now()
	var lastCompare, sendAt time.Time
	events := s.cfg.Events
	for ctx.Err() == nil {
		now := clk.Now()
		var pairs []WaitingPair
		compared := !compareAt.After(now)
		if compared {
			select {
			case <-events:
			default:
			}
			lastCompare, compareAt = now, now.Add(comparePeriod)
			var err error
			pairs, err = s.reconcile(ctx, now)
			if err != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("dispatch: could not compare the push sender's waits", "error", err)
				compareAt = now.Add(compareGap)
			}
		}
		if ctx.Err() == nil && (compared || !sendAt.IsZero() && !sendAt.After(now)) {
			var err error
			sendAt, err = s.sendDue(ctx, pairs)
			if err != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("dispatch: could not process the push sender's deliveries", "error", deliveryErrorClass(err))
				sendAt = clk.Now().Add(compareGap)
			}
		}
		at := compareAt
		if !sendAt.IsZero() && sendAt.Before(at) {
			at = sendAt
		}
		// Once a compare is due on a wake, subsequent notices need no read until it starts.
		wake := events
		if !compareAt.After(lastCompare.Add(compareGap)) {
			wake = nil
		}
		timer := clk.NewTimerAt(at)
		select {
		case <-ctx.Done():
		case _, open := <-wake:
			if open {
				compareAt = lastCompare.Add(compareGap)
			} else {
				events = nil
			}
		case <-timer.C():
		}
		timer.Stop()
	}
}

// Delivery errors cross the device-credential path, so log only recognized error classes.
func deliveryErrorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	}
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) {
		return "PostgreSQL SQLSTATE " + dbErr.SQLState()
	}
	return "delivery error"
}
