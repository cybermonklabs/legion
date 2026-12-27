package prclose

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/prclose/prclosestore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ruleDone    = "done"
	ruleBacklog = "backlog"
	ruleIdle    = "idle"
	backlogWait = time.Hour
	idleAfter   = 7 * 24 * time.Hour
)

var Rules = []string{ruleDone, ruleBacklog, ruleIdle}

type candidate = prclosestore.Candidate

func (c *Closer) storeEligible(ctx context.Context, row *candidate, now time.Time) (bool, error) {
	snapshot, err := c.records.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	defer snapshot.Close(ctx)
	idle := row.Rule == ruleIdle
	var root *prclosestore.Root
	if idle {
		var advances bool
		advances, root, err = snapshot.IdleIssue(ctx, row)
		if err == nil && (!advances || row.Status == ruleDone || row.Status == ruleBacklog) {
			return false, nil
		}
	} else {
		var currentEntry *int64
		var enteredAt time.Time
		currentEntry, enteredAt, err = snapshot.StatusIssue(ctx, row)
		if err == nil {
			if row.Status != row.Rule || !sameEntry(row.EntryEvent, currentEntry) ||
				(row.Rule == ruleBacklog && enteredAt.After(now.Add(-backlogWait))) {
				return false, nil
			}
			if row.Attempt.ID == 0 {
				row.EnteredAt = enteredAt
			}
		}
	}
	if errors.Is(err, prclosestore.ErrNoIssue) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	busy, err := legionBusy(ctx, snapshot.Queryer(), row.Project, row.Issue, idle)
	if err != nil || busy {
		return false, err
	}
	if idle && root != nil {
		busy, err = legionBusy(ctx, snapshot.Queryer(), root.Project, root.Issue, true)
		if err != nil || busy {
			return false, err
		}
	}
	return true, snapshot.Commit(ctx)
}

func sameEntry(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func legionBusy(ctx context.Context, q store.Queryer, project, issue string, idle bool) (bool, error) {
	if _, err := legion.GetSettings(ctx, q, project); errors.Is(err, legion.ErrNoSettings) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	current, err := legion.ReadIssue(ctx, q, project, issue)
	if err != nil {
		return false, err
	}
	if current.Recorded && current.State.Phase != legion.PhaseDone {
		return true, nil
	}
	if a := current.Admission; idle && a != nil {
		_, _, waiting := a.Place(issue)
		return slices.Contains(a.Active, issue) || waiting ||
			slices.ContainsFunc(a.Blocked, func(b legion.BlockedIssue) bool { return b.Issue == issue }), nil
	}
	return false, nil
}
