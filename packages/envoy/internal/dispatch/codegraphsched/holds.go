package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	HoldReplacement = "hold-replacement"
	HoldRetirement  = "hold-retirement"
)

// HoldScope identifies one test chain or one test engine.
type HoldScope struct {
	Kind         string `json:"kind" required:"true" enum:"hold-replacement,hold-retirement"`
	Test         bool   `json:"test" required:"true"`
	RepositoryID int64  `json:"repository_id,omitempty"`
	EngineHash   string `json:"engine_hash" required:"true"`
}

// HoldStatus reports the deadline and open object writers at the time of the read.
type HoldStatus struct {
	HoldScope
	ExpiresAt   *time.Time  `json:"expires_at"`
	Active      bool        `json:"active"`
	Drained     bool        `json:"drained"`
	EngineState EngineState `json:"engine_state" enum:"preparing,active,retired,broken"`
	WriterJobs  []string    `json:"writer_jobs"`
}

// Validate checks that the request names the exact scope the hold requires.
func (scope HoldScope) Validate() error {
	if !scope.Test || !hashPattern.MatchString(scope.EngineHash) {
		return fmt.Errorf("%w: a hold requires test=true and an exact engine hash", ErrInvalid)
	}
	switch scope.Kind {
	case HoldReplacement:
		if scope.RepositoryID > 0 {
			return nil
		}
	case HoldRetirement:
		if scope.RepositoryID == 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: hold-replacement needs a repository ID and hold-retirement names only an engine", ErrInvalid)
}

// SetHold records a deadline for the exact test chain or disposable test engine.
func (a *Admin) SetHold(ctx context.Context, scope HoldScope, seconds int, disposable bool) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if seconds <= 0 || int64(seconds) > int64((1<<63-1)/time.Second) {
		return fmt.Errorf("%w: hold duration must be a positive number of seconds", ErrInvalid)
	}
	if disposable != (scope.Kind == HoldRetirement) {
		return fmt.Errorf("%w: hold-retirement requires an explicitly disposable test engine", ErrInvalid)
	}
	return a.write(ctx, true, func(tx pgx.Tx) error {
		until := a.now().Add(time.Duration(seconds) * time.Second).UTC()
		if scope.Kind == HoldRetirement {
			var registeredInProduction bool
			if err := tx.QueryRow(ctx, `select exists (select from codegraph_engines where not test and hash = $1)
				and exists (select from codegraph_engines where test and hash = $1)`, scope.EngineHash).Scan(&registeredInProduction); err != nil {
				return err
			}
			if registeredInProduction {
				return fmt.Errorf("%w: engine hash is enrolled in production", ErrConflict)
			}
		}
		return writeHoldDeadline(ctx, tx, scope, &until)
	})
}

// ClearHold clears the deadline without discarding the queued work it held.
func (a *Admin) ClearHold(ctx context.Context, scope HoldScope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return a.write(ctx, true, func(tx pgx.Tx) error { return writeHoldDeadline(ctx, tx, scope, nil) })
}

func writeHoldDeadline(ctx context.Context, db queries, scope HoldScope, until *time.Time) error {
	if scope.Kind == HoldRetirement {
		updated, err := db.Exec(ctx, `update codegraph_engines set retirement_hold_until = $2 where test and hash = $1`, scope.EngineHash, until)
		if err == nil && updated.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	}
	updated, err := db.Exec(ctx, `update codegraph_chains c set replacement_hold_until = $3
		from codegraph_sources s where c.test and (c.test, c.repository_id) = (s.test, s.repository_id)
		and c.repository_id = $1 and c.engine_hash = $2 and ($3::timestamptz is null or (s.enabled and not s.authorization_only))`, scope.RepositoryID, scope.EngineHash, until)
	if err == nil && updated.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// InspectHold distinguishes queued attempts from writers already admitted for submission.
func (a *Admin) InspectHold(ctx context.Context, scope HoldScope) (HoldStatus, error) {
	status := HoldStatus{HoldScope: scope}
	if err := scope.Validate(); err != nil {
		return status, err
	}
	err := a.reader().QueryRow(ctx, `
		select case when $2::bigint = 0 then e.retirement_hold_until else c.replacement_hold_until end,
		       e.state, array(
			   select a.job_name from codegraph_chains target
			   join codegraph_runs r using (test, chain_id)
			   join codegraph_attempts a using (run_id)
			   where target.test and target.engine_hash = e.hash and ($2 = 0 or target.repository_id = $2)
			     and r.state = 'open' and a.finished_at is null
			     and r.kind in ('update', 'full', 'initialize-index', 'retire', 'bucket-gc', 'withdraw')
			     and (a.job_create_started_at is not null or a.job_created_at is not null)
			   order by a.job_name)
		from codegraph_engines e left join codegraph_chains c
		  on c.test = e.test and c.engine_hash = e.hash and c.repository_id = $2
		where e.test and e.hash = $1 and ($2 = 0 or c.chain_id is not null)`, scope.EngineHash, scope.RepositoryID).
		Scan(&status.ExpiresAt, &status.EngineState, &status.WriterJobs)
	if err != nil {
		return status, notFound(err)
	}
	if status.WriterJobs == nil {
		status.WriterJobs = []string{}
	}
	status.Active = status.ExpiresAt != nil && a.now().Before(*status.ExpiresAt)
	status.Drained = len(status.WriterJobs) == 0
	return status, nil
}

func holdKind(kind JobKind) string {
	switch kind {
	case KindUpdate, KindFull, KindInitializeIndex:
		return HoldReplacement
	case KindRetire, KindBucketGC:
		return HoldRetirement
	default:
		return ""
	}
}

func jobHeld(ctx context.Context, db queries, test bool, chainID string, kind JobKind, now time.Time) (bool, error) {
	hold := holdKind(kind)
	if !test || hold == "" {
		return false, nil
	}
	var held bool
	err := db.QueryRow(ctx, `select exists (
		select from codegraph_chains c join codegraph_engines e on (c.test, c.engine_hash) = (e.test, e.hash)
		where c.test and c.chain_id = $1
		  and case when $2 = 'hold-replacement' then c.replacement_hold_until else e.retirement_hold_until end > $3
	)`, chainID, hold, now).Scan(&held)
	return held, err
}

var errWriterDeferred = errors.New("CodeGraph writer is held or no longer queued")

func (s *Scheduler) permitWriter(ctx context.Context, request JobRequest, ownsLease func() error, retirementReadbacks []string) func() error {
	build := buildKind(request.Kind)
	if !build && request.Kind != KindInitializeIndex && request.Kind != KindRetire && (!request.Test || (holdKind(request.Kind) == "" && request.Kind != KindWithdraw)) {
		return ownsLease
	}
	admitted := false
	return func() error {
		if err := ownsLease(); err != nil {
			return err
		}
		if admitted {
			if build {
				allowed, err := submissionAllowed(ctx, s.db, request)
				if err != nil {
					return err
				}
				if !allowed {
					return errWriterDeferred
				}
				return ownsLease()
			}
			return nil
		}
		err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, request.Test); err != nil {
				return err
			}
			now := s.now().UTC()
			if held, err := jobHeld(ctx, tx, request.Test, request.ChainID, request.Kind, now); err != nil {
				return err
			} else if held {
				return errWriterDeferred
			}
			if build || request.Kind == KindInitializeIndex {
				if allowed, err := submissionAllowed(ctx, tx, request); err != nil {
					return err
				} else if !allowed {
					return errWriterDeferred
				}
			}
			if request.Kind == KindRetire {
				chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, request.Test, request.ChainID))
				if err != nil {
					return err
				}
				if !sameIndexStorage(chain, request) {
					return errWriterDeferred
				}
				if needed, err := retirementNeeded(ctx, tx, chain); err != nil {
					return err
				} else if !needed {
					return errWriterDeferred
				}
				if exists, err := openRetirementAtAddress(ctx, tx, request, request.RunID); err != nil {
					return err
				} else if exists {
					return errWriterDeferred
				}
				if ready, err := retirementReady(ctx, tx, chain.Chain, retirementReadbacks); err != nil {
					return err
				} else if !ready {
					return errWriterDeferred
				}
			}
			updated, err := tx.Exec(ctx, `update codegraph_attempts a set job_create_started_at = $2
				from codegraph_runs r where a.run_id = r.run_id and r.test = $3 and r.state = 'open'
				  and a.job_name = $1 and a.finished_at is null and a.job_created_at is null
				  and not (a.request ? 'JobMismatch')`, request.Name, now, request.Test)
			if err == nil && updated.RowsAffected() == 0 {
				return errWriterDeferred
			}
			return err
		})
		if err != nil {
			return err
		}
		admitted = true
		return ownsLease()
	}
}
