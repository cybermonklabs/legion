//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-3663
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-3663
package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	mergedHeadSourceMerge      = "merge"
	mergedHeadSourceSettlement = "settlement"
)

const (
	mergedHeadHandBackLine = "dispatch delivery: the CI runs of a merged pull request's final head were not kept; handing the envelope back"
	mergedHeadOverflowLine = "dispatch delivery: the CI record of a merged pull request's final head overflowed, so Dispatch keeps none of its runs"
	mergedHeadNoBucketLine = "dispatch delivery: NATS answers that it holds no CI bucket, so Dispatch keeps none of a merged pull request's final head's runs"
)

var errMergedHeadCINotKept = errors.New("the CI runs of a merged pull request's final head were not kept")

func newMergedHeadRecords(natsClient *bus.Client, c clock.Clock) CIRecords {
	if natsClient == nil {
		return nil
	}
	return cistore.NewClientReader(natsClient, cistore.WithSettlerLookup(), cistore.WithReaderClock(c))
}

func (w pullRequestWriter) keepMergedHeadCI(ctx context.Context, repo string, number int, sha, source string) error {
	if w.mergedHeadRecords == nil {
		return nil
	}
	merged, err := deliverystore.MergedHeadHeld(ctx, w.pool, repo, number, sha)
	if err != nil {
		return fmt.Errorf("%w: read whether %s#%d merged at %s: %w", errMergedHeadCINotKept, repo, number, sha, err)
	}
	if !merged {
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	record, held, err := w.mergedHeadRecords.Head(ctx, owner, name, strconv.Itoa(number), sha)
	var overflow *cistore.OverflowError
	switch {
	case errors.As(err, &overflow):
		w.log.Warn(mergedHeadOverflowLine, "repo", repo, "number", number, "sha", sha)
		return nil
	case bus.BucketMissing(err):
		w.log.Warn(mergedHeadNoBucketLine, "bucket", bus.CIStateBucket, "repo", repo, "number", number, "sha", sha,
			"source", source, "error", err)
		return nil
	case err != nil:
		return fmt.Errorf("%w: read the CI record of %s#%d at %s: %w", errMergedHeadCINotKept, repo, number, sha, err)
	case !held:
		return nil
	}
	if err := RecordMergedHeadCI(ctx, w.pool, repo, number, sha, record, source); err != nil {
		return fmt.Errorf("%w: %w", errMergedHeadCINotKept, err)
	}
	return nil
}

// RecordMergedHeadCI folds a listener record into the retained checks of a merged final head.
func RecordMergedHeadCI(ctx context.Context, pool *store.Pool, repo string, number int, sha string, record cistore.State, source string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("open the write of the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := deliverystore.LockMergedHeadCI(ctx, tx, repo, sha); err != nil {
		return fmt.Errorf("lock the kept CI runs of %s at %s: %w", repo, sha, err)
	}
	merged, err := deliverystore.MergedHeadHeld(ctx, tx, repo, number, sha)
	if err != nil {
		return fmt.Errorf("read whether %s#%d merged at %s: %w", repo, number, sha, err)
	}
	if !merged {
		return nil
	}
	stored, _, err := MergedHeadCI(ctx, tx, repo, sha)
	if err != nil {
		return err
	}
	folded := cistore.MergeStates(stored, cistore.State{Checks: record.Checks})
	var runs deliverydata.MergedHeadRunsWrite
	for key, check := range folded.Checks {
		check = keptCheck(check)
		if held, ok := stored.Checks[key]; ok && held == check {
			continue
		}
		runs.Append(deliverydata.MergedHeadRun{
			Key: key, Name: check.Name, CheckRunID: uint64(check.CheckRunID), Status: check.Status,
			Conclusion: check.Conclusion, URL: check.URL, AppID: check.AppID, ObservedAt: check.ObservedAt,
		})
	}
	if len(runs.Keys) == 0 {
		return nil
	}
	if err := deliverystore.RecordMergedHeadRuns(ctx, tx, repo, number, sha, source, runs); err != nil {
		return fmt.Errorf("write the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}

// MergedHeadCI returns the retained checks in the listener reader's state shape.
func MergedHeadCI(ctx context.Context, q store.Queryer, repo, sha string) (cistore.State, bool, error) {
	runs, err := deliverystore.MergedHeadRuns(ctx, q, repo, sha)
	if err != nil {
		return cistore.State{}, false, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	kept := cistore.State{Owner: owner, Repo: name, SHA: sha, Checks: make(map[string]cistore.Check, len(runs))}
	for _, run := range runs {
		check := cistore.Check{
			Name: run.Name, Status: run.Status, Conclusion: run.Conclusion, URL: run.URL,
			AppID: run.AppID, ObservedAt: run.ObservedAt,
		}
		assignMergedHeadRunID(&check.CheckRunID, run.CheckRunID)
		kept.Checks[run.Key] = check
	}
	return kept, len(kept.Checks) > 0, nil
}

func assignMergedHeadRunID[T ~uint64](dest *T, id uint64) {
	*dest = T(id)
}

func keptCheck(check cistore.Check) cistore.Check {
	return cistore.Check{Name: check.Name, CheckRunID: check.CheckRunID, URL: check.URL, Status: check.Status,
		Conclusion: check.Conclusion, ObservedAt: check.ObservedAt, AppID: check.AppID}
}
