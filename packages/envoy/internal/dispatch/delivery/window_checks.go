//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
)

// kept for one release: ci-polling-loops
type windowRunClass int

// kept for one release: ci-polling-loops
const (
	windowRunNeither windowRunClass = iota
	windowRunFailed
	windowRunCancelled
)

// kept for one release: ci-polling-loops
type windowRun struct {
	ref   cistore.CheckRunRef
	class windowRunClass
}

// kept for one release: ci-polling-loops
func windowCheckRuns(s cistore.Summary) map[string]windowRun {
	runs := make(map[string]windowRun, len(s.CheckRuns))
	for _, ref := range s.CheckRuns {
		class := windowRunNeither
		switch {
		case slices.Contains(s.Failed.Checks, ref.Name):
			class = windowRunFailed
		case slices.Contains(s.Cancelled.Checks, ref.Name):
			class = windowRunCancelled
		}
		runs[ref.Name] = windowRun{ref: ref, class: class}
	}
	return runs
}

// kept for one release: ci-polling-loops
func reduceWindowChecks(held *cistore.Summary, in cistore.Summary) cistore.Summary {
	if held == nil {
		return legacyWindowView(in.CheckRuns, mergeWindowAppRuns(nil, windowAppRuns(in), true), in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks,
			mergeWindowStatuses(nil, in.Statuses, false))
	}
	known := windowCheckRuns(*held)
	var higher, lower bool
	for _, ref := range in.CheckRuns {
		run, found := known[ref.Name]
		switch {
		case !found || ref.ID > run.ref.ID:
			higher = true
		case ref.ID < run.ref.ID:
			lower = true
		}
	}
	if higher || (!lower && in.Generation > held.Generation) {
		return applyWindowChecks(*held, known, in)
	}
	appRuns := windowViewAppRuns(held.CheckRuns, mergeWindowAppRuns(windowAppRuns(*held), windowAppRuns(in), false))
	statusNews := windowStatusNews(held.Statuses, in.Statuses)
	if !statusNews && slices.Equal(appRuns, held.CheckRunsByApp) {
		return *held
	}
	view := *held
	if statusNews {
		view.Statuses = mergeWindowStatuses(held.Statuses, in.Statuses, true)
	}
	view.CheckRunsByApp = appRuns
	return view
}

// kept for one release: ci-polling-loops
func windowAppRuns(s cistore.Summary) []cistore.CheckRunRef {
	if len(s.CheckRunsByApp) > 0 {
		return s.CheckRunsByApp
	}
	return s.CheckRuns
}

// kept for one release: ci-polling-loops
func mergeWindowAppRuns(held, incoming []cistore.CheckRunRef, incomingNewer bool) []cistore.CheckRunRef {
	type run struct {
		name string
		id   uint64
	}
	apps := make(map[run]uint64, len(held)+len(incoming))
	for _, ref := range slices.Concat(held, incoming) {
		if ref.AppID != 0 {
			apps[run{ref.Name, ref.ID}] = ref.AppID
		}
	}
	type key struct {
		name string
		app  uint64
	}
	keyOf := func(ref cistore.CheckRunRef) (key, cistore.CheckRunRef) {
		if ref.AppID == 0 {
			ref.AppID = apps[run{ref.Name, ref.ID}]
		}
		return key{ref.Name, ref.AppID}, ref
	}
	runs := make(map[key]cistore.CheckRunRef, len(held)+len(incoming))
	for _, ref := range held {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID {
			runs[k] = ref
		}
	}
	for _, ref := range incoming {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID || ref.ID == kept.ID && incomingNewer {
			runs[k] = ref
		}
	}
	if len(runs) == 0 {
		return nil
	}
	merged := slices.Collect(maps.Values(runs))
	slices.SortFunc(merged, func(a, b cistore.CheckRunRef) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
	return merged
}

// kept for one release: ci-polling-loops
func windowViewAppRuns(runs, appRuns []cistore.CheckRunRef) []cistore.CheckRunRef {
	appRuns = slices.DeleteFunc(slices.Clone(appRuns), func(ref cistore.CheckRunRef) bool {
		return ref.AppID == 0 && !slices.Contains(runs, ref)
	})
	if slices.Equal(runs, appRuns) || len(appRuns) == 0 {
		return nil
	}
	return appRuns
}

// kept for one release: ci-polling-loops
func applyWindowChecks(held cistore.Summary, known map[string]windowRun, in cistore.Summary) cistore.Summary {
	fence := known
	for name, run := range windowCheckRuns(in) {
		if kept, found := fence[name]; !found || run.ref.ID >= kept.ref.ID {
			fence[name] = run
		}
	}
	reported := map[string]bool{}
	for _, ref := range in.CheckRuns {
		reported[ref.Name] = true
	}
	for _, name := range slices.Concat(in.Failed.Checks, in.Cancelled.Checks) {
		reported[name] = true
	}
	kept := func(incoming, stored []string) []string {
		names := slices.Clone(incoming)
		for _, name := range stored {
			if !reported[name] {
				names = append(names, name)
			}
		}
		return names
	}
	decided := func(listed []string, class windowRunClass) []string {
		var names []string
		for _, name := range listed {
			if run, found := fence[name]; !found || run.class == class {
				names = append(names, name)
			}
		}
		for name, run := range fence {
			if run.class == class {
				names = append(names, name)
			}
		}
		return names
	}
	refs := make([]cistore.CheckRunRef, 0, len(fence))
	for _, run := range fence {
		refs = append(refs, run.ref)
	}
	return legacyWindowView(refs, mergeWindowAppRuns(windowAppRuns(held), windowAppRuns(in), true), in.Generation, in.Snapshot,
		decided(kept(in.Failed.Checks, held.Failed.Checks), windowRunFailed),
		decided(kept(in.Cancelled.Checks, held.Cancelled.Checks), windowRunCancelled),
		mergeWindowStatuses(held.Statuses, in.Statuses, false))
}

// kept for one release: ci-polling-loops
func legacyWindowView(runs, appRuns []cistore.CheckRunRef, generation uint64, snapshot string, failed, cancelled []string, statuses []cistore.StatusRef) cistore.Summary {
	runs = slices.Clone(runs)
	slices.SortFunc(runs, func(a, b cistore.CheckRunRef) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	set := func(names []string) cistore.StatusGroup {
		names = slices.Compact(slices.Sorted(slices.Values(names)))
		if names == nil {
			names = []string{}
		}
		return cistore.StatusGroup{Count: len(names), Checks: names}
	}
	return cistore.Summary{Kind: "checks", CheckRuns: runs, CheckRunsByApp: windowViewAppRuns(runs, appRuns), Generation: generation, Snapshot: snapshot,
		Failed: set(failed), Cancelled: set(cancelled), Statuses: statuses}
}

// kept for one release: ci-polling-loops
func windowStatusCreated(status cistore.StatusRef) time.Time {
	at, err := time.Parse(time.RFC3339Nano, status.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

// kept for one release: ci-polling-loops
func windowStatusNews(held, incoming []cistore.StatusRef) bool {
	for _, status := range incoming {
		i := slices.IndexFunc(held, func(h cistore.StatusRef) bool { return h.Context == status.Context })
		if i < 0 || windowStatusCreated(status).After(windowStatusCreated(held[i])) {
			return true
		}
	}
	return false
}

// kept for one release: ci-polling-loops
func mergeWindowStatuses(held, incoming []cistore.StatusRef, statusesOnly bool) []cistore.StatusRef {
	byContext := make(map[string]cistore.StatusRef, len(held)+len(incoming))
	for _, status := range held {
		byContext[status.Context] = status
	}
	for _, status := range incoming {
		if kept, found := byContext[status.Context]; found {
			created, keptCreated := windowStatusCreated(status), windowStatusCreated(kept)
			if keptCreated.After(created) || (statusesOnly && keptCreated.Equal(created)) {
				continue
			}
		}
		byContext[status.Context] = status
	}
	if len(byContext) == 0 {
		return nil
	}
	statuses := make([]cistore.StatusRef, 0, len(byContext))
	for _, status := range byContext {
		statuses = append(statuses, status)
	}
	slices.SortFunc(statuses, func(a, b cistore.StatusRef) int {
		switch {
		case a.Context < b.Context:
			return -1
		case a.Context > b.Context:
			return 1
		}
		return 0
	})
	return statuses
}

// kept for one release: ci-polling-loops
func recordLegacyWindowObservation(ctx context.Context, db windowDB, repo string, number int, head string, in cistore.Summary) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	tx, err := beginWindowWrite(ctx, db)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	first := reduceWindowChecks(nil, in)
	encoded, err := json.Marshal(first)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, first.FailedChecks())
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, tx.Commit(ctx)
	}
	var raw []byte
	var unread bool
	if err := tx.QueryRow(ctx, `
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread); err != nil {
		return false, err
	}
	var held cistore.Summary
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	view := reduceWindowChecks(&held, in)
	if !unread && windowViewsEqual(held, view) {
		return false, tx.Commit(ctx)
	}
	if encoded, err = json.Marshal(view); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, view.FailedChecks()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// kept for one release: ci-polling-loops
func recordLegacyWindowChecks(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	settlement, err := decodeLegacyWindowSettlement(e.fields)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	return recordLegacyWindowObservation(ctx, db, e.repo, number, e.p["sha"], settlement)
}

// kept for one release: ci-polling-loops
func decodeLegacyWindowSettlement(fields map[string]json.RawMessage) (cistore.Summary, error) {
	var settlement cistore.Summary
	for name, into := range map[string]any{
		"check_runs": &settlement.CheckRuns, "check_runs_by_app": &settlement.CheckRunsByApp,
		"generation": &settlement.Generation, "snapshot": &settlement.Snapshot,
		"failed": &settlement.Failed, "cancelled": &settlement.Cancelled, "statuses": &settlement.Statuses,
	} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, into); err != nil {
				return cistore.Summary{}, fmt.Errorf("window checks settlement's %s: %w", name, err)
			}
		}
	}
	return settlement, nil
}

func commitWindowObservation(ctx context.Context, tx pgx.Tx, then func(pgx.Tx) error, written *windowSource) error {
	var thenErr error
	if then != nil {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if thenErr = then(savepoint); thenErr != nil {
			if err := savepoint.Rollback(ctx); err != nil {
				return errors.Join(thenErr, err)
			}
		} else if err := savepoint.Commit(ctx); err != nil {
			return err
		}
	}
	if written != nil {
		// A sweep that is committing an observation of this head holds its facts row, which the
		// invalidation's own statement misses while the row still names another head or is new.
		created, err := lockChecksFacts(ctx, tx, windowEnvelope{repo: written.repo, p: written.p})
		if err != nil {
			return errors.Join(thenErr, err)
		}
		if created {
			// The new row makes a sweep's first write wait for the commit. Kept, its unread state would owe
			// a read of the pull request, with its check suites, from GitHub.
			_, err = tx.Exec(ctx, `delete from pull_request_window_facts where repo = $1 and number = $2::text::integer`, written.repo, written.p["number"])
		} else {
			err = invalidateWindowReadiness(ctx, tx, *written)
		}
		if err != nil {
			return errors.Join(thenErr, err)
		}
	}
	return errors.Join(thenErr, tx.Commit(ctx))
}

// kept for one release: ci-polling-loops
func windowViewsEqual(a, b cistore.Summary) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}
