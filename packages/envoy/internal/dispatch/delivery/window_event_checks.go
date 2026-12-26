package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func windowView(head cievents.Head, verdictAppID string) cievents.WindowChecks {
	view := cievents.WindowView(head, verdictAppID)
	for _, set := range []map[string]string{view.Passed, view.Failed, view.Running, view.NotPassed} {
		maps.DeleteFunc(set, func(name, _ string) bool { return mergewindow.IsMergeOutputCheck(name) })
	}
	view.AppRuns = slices.DeleteFunc(view.AppRuns, func(run cievents.RunRef) bool { return mergewindow.IsMergeOutputCheck(run.Name) })
	return view
}

func readWindowEvidence(ctx context.Context, q store.Queryer, repo, sha string) (json.RawMessage, error) {
	return deliverystore.ReadWindowEvidence(ctx, q, repo, sha)
}

func readWindowRecord(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha, verdictAppID string) (cievents.Head, cievents.WindowChecks, error) {
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	evidence, err := readWindowEvidence(ctx, tx, repo, sha)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	switch reader.(type) {
	case cievents.StoreReader, *cievents.StoreReader:
		reader = cievents.StoreReader{Queryer: tx}
	}
	head, err := reader.Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return head, cievents.WindowChecks{}, err
	}
	view := windowView(head, verdictAppID)
	view.Evidence = evidence
	return head, view, tx.Commit(ctx)
}

func windowCheckLists(view cievents.WindowChecks) (failed, passed, running, strict []string) {
	failed = slices.Sorted(maps.Keys(view.Failed))
	if failed == nil {
		failed = []string{}
	}
	passed, running = slices.Sorted(maps.Keys(view.Passed)), slices.Sorted(maps.Keys(view.Running))
	for _, name := range passed {
		if view.Passed[name] == "success" {
			strict = append(strict, name)
		}
	}
	return failed, passed, running, strict
}

func windowPullRequestCheckRuns(view cievents.WindowChecks) []mergewindow.CheckRun {
	var runs []mergewindow.CheckRun
	for _, ref := range view.AppRuns {
		if _, unread := view.NotPassed[ref.Name]; unread {
			continue
		}
		conclusion := ref.Conclusion
		if ref.Status != string(cievidence.RunCompleted) {
			conclusion = ""
		}
		class := cievidence.Conclusion(conclusion).Class()
		runs = append(runs, mergewindow.CheckRun{Name: ref.Name, Conclusion: conclusion, App: ref.AppID,
			Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled})
	}
	return runs
}

func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	failed, _, _, _ := windowCheckLists(in)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	inserted, err := deliverystore.InsertEventWindowChecks(ctx, tx, repo, number, head, encoded, failed)
	if err != nil {
		return false, err
	}
	if inserted {
		return true, commitWindowObservation(ctx, tx, then)
	}
	found, replace, unread, err := deliverystore.LockEventWindowChecks(ctx, tx, repo, number, head, encoded)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	current, err := deliverystore.EventWindowEvidenceCurrent(ctx, tx, repo, head, encoded)
	if err != nil {
		return false, fmt.Errorf("check freshness of %s#%d at %s: %w", repo, number, head, err)
	}
	if !current {
		return false, nil
	}
	switch {
	case replace:
		err = deliverystore.ReplaceEventWindowChecks(ctx, tx, repo, number, head, encoded, failed)
	case unread:
		err = deliverystore.MarkEventWindowChecksRead(ctx, tx, repo, number, head)
	}
	if err != nil {
		return false, err
	}
	return replace || unread, commitWindowObservation(ctx, tx, then)
}
