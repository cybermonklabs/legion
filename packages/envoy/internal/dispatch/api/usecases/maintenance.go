package usecases

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apigoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dpopreplay"
)

// MaintenanceSweepInterval is how often one process deletes the Idempotency-Keys and spent DPoP
// proofs past their windows, and how often one process settles the deliveries a process that died
// left owed that nothing can send any more (RunDeliveryResume). Nothing here
// is in a request's latency budget: a key is read by a repeat long before it is swept, a proof
// record only refuses a replay until its window ends, and an owed delivery is one whose sender
// already died, so a minute of delay costs nothing a caller can see, and a minutes-scale interval
// keeps these statements off any tight loop in production.
const MaintenanceSweepInterval = time.Minute

const maintenanceLease = "suggestion-outcomes"

func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases)
}

func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := core.WithSweepCutoff(ctx, c, interval)
		defer stop()
		maintenancePass(pass, pool)
	})
}

func maintenancePass(ctx context.Context, pool *store.Pool) {
	search.InstallWriteCountsTriggers(ctx, pool)
	if err := core.RunSweep(ctx, "idempotency keys", func() error { return platform.SweepRequestKeys(ctx, pool) }); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "invocations", func() error { return platform.SweepRequestInvocations(ctx, pool) }); err != nil {
		slog.Warn("dispatch: invocation sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "DPoP proofs", func() error { return sweepDPoPProofs(ctx, pool) }); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "issue continuations", func() error { return apiissues.SweepIssueContinuations(ctx, pool) }); err != nil {
		slog.Warn("dispatch: issue continuation sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "going requests", func() error { return apigoing.SweepGoingRequests(ctx, pool, nil) }); err != nil {
		slog.Warn("dispatch: going request sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "command-bar run recovery", func() error { return goingrun.Recover(ctx, pool) }); err != nil {
		slog.Warn("dispatch: command-bar run recovery failed", "error", err)
	}
	if err := core.RunSweep(ctx, "command-bar run retention", func() error { return goingrun.Sweep(ctx, pool) }); err != nil {
		slog.Warn("dispatch: command-bar run retention sweep failed", "error", err)
	}
	var repaired int
	if err := core.RunSweep(ctx, "meaning vector owner repair", func() (err error) {
		repaired, err = store.RepairMeaningVectorOwners(ctx, pool, store.MeaningVectorOwnerRepairBatch)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) && store.ReadSQLState(err).PgError() == nil {
			slog.Warn("dispatch: meaning vector owner repair failed", "error", err)
		} else {
			slog.Error("dispatch: meaning vector owner repair failed", "error", err)
		}
	} else if repaired > 0 {
		slog.Info("dispatch: meaning vector owners repaired", "count", repaired)
	}
	var deleted int64
	if err := core.RunSweep(ctx, "stale meaning vector copies", func() (err error) {
		deleted, _, err = store.SweepStaleMeaningVectorCopies(ctx, pool)
		return err
	}); err != nil {
		slog.Warn("dispatch: stale meaning vector copy sweep failed; a later pass resumes it", "error", err)
	} else if deleted > 0 {
		slog.Info("dispatch: stale meaning vector copies deleted", "count", deleted)
	}
	if err := core.RunSweep(ctx, "search records", func() error { return search.SweepSearchRecords(ctx, pool) }); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
	if err := core.RunSweep(ctx, "embeddings write counts", func() error {
		_, _, err := store.SweepEmbeddingsWriteCounts(ctx, pool, store.EmbeddingsWriteCountsSweepLimit)
		return err
	}); err != nil {
		slog.Warn("dispatch: embeddings write counts sweep failed", "error", err)
	}
	deleteUnlistedRecipients(ctx, pool)
	var marked int
	if err := core.RunSweep(ctx, "meaning vector repeats", func() (err error) {
		marked, err = store.MarkMeaningVectorRepeats(ctx, pool)
		return err
	}); err != nil {
		slog.Warn("dispatch: meaning vector repeat pass failed; a later pass resumes it", "error", err)
	} else if marked > 0 {
		slog.Info("dispatch: meaning vector repeats marked", "owners", marked)
	}
}

func sweepDPoPProofs(ctx context.Context, pool *store.Pool) error {
	cut := false
	_, err := dpopreplay.NewDPoPProofs(pool).Sweep(ctx, func() bool {
		cut = core.SweepStopped(ctx)
		return cut
	})
	if err == nil && cut {
		return core.ErrSweepCutoff
	}
	return err
}

func deleteUnlistedRecipients(ctx context.Context, pool *store.Pool) {
	// A write's recipients answer reads the mark and the rows only when an Idempotency-Key replays
	// it, and a key answers for IdempotencyKeyTTL from its row, which is made before its write.
	var deleted int64
	if err := core.RunSweep(ctx, "unlisted recipients", func() (err error) {
		cut := false
		deleted, err = store.DeleteUnlistedRecipients(ctx, pool, time.Now().Add(-contracts.IdempotencyKeyTTL-time.Hour), func() bool {
			cut = core.SweepStopped(ctx)
			return cut
		})
		if err == nil && cut {
			return core.ErrSweepCutoff
		}
		return err
	}); err != nil {
		slog.Warn("dispatch: the deletion of the recipients' rows no answers read lists failed", "error", err)
	}
	if deleted > 0 {
		slog.Info("dispatch: deleted the recipients' rows no answers read lists", "rows", deleted)
	}
}
