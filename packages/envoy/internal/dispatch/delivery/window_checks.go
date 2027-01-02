package delivery

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type CIRecords interface {
	Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error)
}

func readWindowCIRecord(ctx context.Context, log *slog.Logger, reader CIRecords, owner, repo, number, sha string) (cistore.State, error) {
	state, _, err := reader.Head(ctx, owner, repo, number, sha)
	if err != nil {
		store.ReportDeadline(ctx, log, intakeMessageTimeout, "the CI record of a head")
	}
	return state, err
}

type windowRunClass int

const (
	windowRunNeither windowRunClass = iota
	windowRunFailed
	windowRunCancelled
)

type windowRun struct {
	ref   cistore.CheckRunRef
	class windowRunClass
}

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

func reduceWindowChecks(held *cistore.Summary, in cistore.Summary) cistore.Summary {
	if held == nil {
		return legacyWindowView(in.CheckRuns, mergeWindowAppRuns(nil, windowAppRuns(in), true), in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks,
			mergeWindowStatuses(nil, in.Statuses, false))
	}
	if in.Generation == held.Generation {
		saved, read := statusesBothGive(*held, in)
		held, in = &saved, read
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

func statusesBothGive(held, in cistore.Summary) (cistore.Summary, cistore.Summary) {
	type run struct {
		name string
		id   uint64
	}
	without := map[run]bool{}
	for _, ref := range slices.Concat(held.CheckRuns, held.CheckRunsByApp, in.CheckRuns, in.CheckRunsByApp) {
		without[run{ref.Name, ref.ID}] = without[run{ref.Name, ref.ID}] || ref.Status == ""
	}
	for _, refs := range []*[]cistore.CheckRunRef{&held.CheckRuns, &held.CheckRunsByApp, &in.CheckRuns, &in.CheckRunsByApp} {
		*refs = slices.Clone(*refs)
		for i, ref := range *refs {
			if without[run{ref.Name, ref.ID}] {
				(*refs)[i].Status = ""
			}
		}
	}
	return held, in
}

func windowCheckResults(s cistore.Summary) (failed, passed, running, strict []string) {
	type result struct {
		produced, failed, notPassed, notStrict, running bool
	}
	results := make(map[string]result, len(s.CheckRuns)+len(s.Statuses)+len(s.Failed.Checks)+len(s.Cancelled.Checks))
	for _, name := range s.Failed.Checks {
		results[name] = result{failed: true}
	}
	for _, name := range s.Cancelled.Checks {
		results[name] = result{failed: true}
	}
	newest := make(map[string]uint64, len(s.CheckRuns))
	for _, run := range s.CheckRuns {
		newest[run.Name] = run.ID
	}
	for _, run := range windowAppRuns(s) {
		class := cievidence.Conclusion(run.Conclusion).Class()
		r := results[run.Name]
		r.produced = true
		if id, found := newest[run.Name]; !found || id != run.ID {
			r.failed = r.failed || class == cievidence.ClassFail || class == cievidence.ClassCancelled
		}
		r.notPassed = r.notPassed || !(class == cievidence.ClassPass || class == cievidence.ClassNoResult)
		r.notStrict = r.notStrict || class != cievidence.ClassPass
		r.running = r.running || class == cievidence.ClassNotCompleted
		results[run.Name] = r
	}
	for _, status := range s.Statuses {
		r := results[status.Context]
		r.produced = true
		r.failed = r.failed || status.State == "failure" || status.State == "error"
		r.notPassed = r.notPassed || status.State != "success"
		r.notStrict = r.notStrict || status.State != "success"
		r.running = r.running || status.State == "pending"
		results[status.Context] = r
	}
	failed = []string{}
	for _, name := range slices.Sorted(maps.Keys(results)) {
		r := results[name]
		switch {
		case r.failed:
			failed = append(failed, name)
		case r.running:
			running = append(running, name)
		case !r.notPassed:
			passed = append(passed, name)
		}
		if r.produced && !r.notStrict {
			strict = append(strict, name)
		}
	}
	return failed, passed, running, strict
}

func windowStatuses(s cistore.Summary) []mergewindow.CommitStatus {
	if len(s.Statuses) == 0 {
		return nil
	}
	statuses := make([]mergewindow.CommitStatus, len(s.Statuses))
	for index, status := range s.Statuses {
		statuses[index] = mergewindow.CommitStatus{Context: status.Context, State: status.State}
	}
	return statuses
}
func legacyWindowCheckRuns(s cistore.Summary) []mergewindow.CheckRun {
	refs := windowAppRuns(s)
	if len(refs) == 0 {
		return nil
	}
	runs := make([]mergewindow.CheckRun, len(refs))
	for k, ref := range refs {
		class := cievidence.Conclusion(ref.Conclusion).Class()
		runs[k] = mergewindow.CheckRun{Name: ref.Name, Conclusion: ref.Conclusion, App: int64(ref.AppID),
			Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled, Running: ref.Status == "queued" || ref.Status == "in_progress"}
	}
	return runs
}

func windowAppRuns(s cistore.Summary) []cistore.CheckRunRef {
	if len(s.CheckRunsByApp) > 0 {
		return s.CheckRunsByApp
	}
	return s.CheckRuns
}

func windowSettlementAppRuns(settlement []byte) ([]cistore.CheckRunRef, error) {
	var s cistore.Summary
	if err := json.Unmarshal(settlement, &s); err != nil {
		return nil, err
	}
	return windowAppRuns(s), nil
}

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

func windowViewAppRuns(runs, appRuns []cistore.CheckRunRef) []cistore.CheckRunRef {
	appRuns = slices.DeleteFunc(slices.Clone(appRuns), func(ref cistore.CheckRunRef) bool {
		return ref.AppID == 0 && !slices.Contains(runs, ref)
	})
	if slices.Equal(runs, appRuns) || len(appRuns) == 0 {
		return nil
	}
	return appRuns
}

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

func windowStatusCreated(status cistore.StatusRef) time.Time {
	at, err := time.Parse(time.RFC3339Nano, status.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

func windowStatusNews(held, incoming []cistore.StatusRef) bool {
	for _, status := range incoming {
		i := slices.IndexFunc(held, func(h cistore.StatusRef) bool { return h.Context == status.Context })
		if i < 0 || windowStatusCreated(status).After(windowStatusCreated(held[i])) {
			return true
		}
	}
	return false
}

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

func windowCheckRulesOf(ctx context.Context, tx pgx.Tx, repo string) (required []string, apps map[string][]int64, known bool, err error) {
	if rules, read := ctx.Value(windowCheckRulesKey{}).(windowCheckRules); read && strings.EqualFold(rules.repo, repo) {
		return rules.required, rules.apps, true, nil
	}
	err = tx.QueryRow(ctx, `select required_checks, coalesce(required_check_apps, '{}'::jsonb) from merge_window_repositories where repo = $1`, repo).Scan(&required, &apps)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("read the required checks of %s: %w", repo, err)
	}
	return required, apps, true, nil
}

type windowCheckRules struct {
	repo     string
	required []string
	apps     map[string][]int64
}

type windowCheckRulesKey struct{}

func withWindowCheckRules(ctx context.Context, rules windowCheckRules) context.Context {
	return context.WithValue(ctx, windowCheckRulesKey{}, rules)
}

type windowReadAtKey struct{}

func withWindowReadAt(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, windowReadAtKey{}, at)
}

func windowObservedAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(windowReadAtKey{}).(time.Time); ok {
		return at
	}
	return time.Now()
}

type lockedWindowFirstRead struct {
	records   []byte
	startedAt *time.Time
}

func recordWindowFirstCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head string, read mergewindow.CheckReads) (bool, error) {
	return mergeWindowFirstCheckRead(ctx, tx, repo, number, head, read, nil)
}

// A nil firstRead means the history still needs to be locked. A locked read
// with nil records means no row was visible at the lock statement's snapshot.
func mergeWindowFirstCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head string, read mergewindow.CheckReads, firstRead *lockedWindowFirstRead) (bool, error) {
	required, apps, known, err := windowCheckRulesOf(ctx, tx, repo)
	if err != nil {
		return false, err
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		return false, err
	}
	var start *time.Time
	if at, started := mergewindow.RequiredCheckStartedAt(repo, read, required, apps); known && started {
		start = &at
	}
	lock := func() (lockedWindowFirstRead, error) {
		var row lockedWindowFirstRead
		err := tx.QueryRow(ctx, `select records, required_check_started_at from pull_request_window_check_first_reads
			where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&row.records, &row.startedAt)
		return row, err
	}
	var row lockedWindowFirstRead
	if firstRead != nil {
		row = *firstRead
	} else {
		row, err = lock()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}
	if row.records == nil {
		tag, err := tx.Exec(ctx, `insert into pull_request_window_check_first_reads (repo, number, head_sha, records, required_check_started_at)
			values ($1, $2, $3, $4, $5) on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, start)
		if err != nil || tag.RowsAffected() == 1 {
			return tag.RowsAffected() == 1, err
		}
		row, err = lock()
		if err != nil {
			return false, err
		}
	}
	raw, heldStart := row.records, row.startedAt
	var held mergewindow.CheckReads
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, err
	}
	merged := held.Merge(read)
	if heldStart == nil && known {
		if at, started := mergewindow.RequiredCheckStartedAt(repo, merged, required, apps); started {
			start = &at
		}
	}
	encoded, err = json.Marshal(merged)
	if err != nil {
		return false, err
	}
	if (start == nil || heldStart != nil && !start.Before(*heldStart)) && equalFirstReadRecords(raw, encoded) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update pull_request_window_check_first_reads
		set records = $4, updated_at = now(), required_check_started_at = least(required_check_started_at, $5::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3
		and (records is distinct from $4::jsonb or $5::timestamptz is not null and (required_check_started_at is null or $5 < required_check_started_at))`,
		repo, number, head, encoded, start)
	return tag.RowsAffected() != 0, err
}

// equalFirstReadRecords accepts PostgreSQL's object key ordering while retaining fields
// that decoding CheckReads can drop. Keep numeric spellings to avoid rounding values.
func equalFirstReadRecords(stored, merged []byte) bool {
	var compact bytes.Buffer
	if err := json.Compact(&compact, stored); err != nil {
		return false
	}
	if bytes.Equal(compact.Bytes(), merged) {
		return true
	}
	left := json.NewDecoder(&compact)
	right := json.NewDecoder(bytes.NewReader(merged))
	left.UseNumber()
	right.UseNumber()
	var a, b any
	return left.Decode(&a) == nil && right.Decode(&b) == nil && reflect.DeepEqual(a, b)
}

func recordLegacyWindowObservation(ctx context.Context, db windowDB, repo string, number int, head string, in cistore.Summary, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	tx, err := beginWindowWrite(ctx, db)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	at := windowObservedAt(ctx)
	stamp := mergewindow.CheckReads{}.Add(legacyWindowCheckRuns(in), windowStatuses(in), at)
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
		if _, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp); err != nil {
			return false, err
		}
		return true, commitWindowObservation(ctx, tx, then)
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
	advanced, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp)
	if err != nil {
		return false, err
	}
	if !unread && windowViewsEqual(held, view) {
		return advanced, commitWindowObservation(ctx, tx, then)
	}
	if encoded, err = json.Marshal(view); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, view.FailedChecks()); err != nil {
		return false, err
	}
	return true, commitWindowObservation(ctx, tx, then)
}

func recordLegacyWindowChecks(ctx context.Context, db windowDB, e windowEnvelope, check mergewindow.ApprovalCheck) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	settlement, err := decodeLegacyWindowSettlement(e.fields)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	var asked bool
	var ask func(pgx.Tx) error
	if check.Name != "" {
		if i := slices.IndexFunc(settlement.CheckRuns, func(run cistore.CheckRunRef) bool { return run.Name == check.Name }); i >= 0 {
			ref := settlement.CheckRuns[i]
			ask = func(tx pgx.Tx) (err error) {
				event, err := cievents.Serving(ctx, tx)
				if err != nil || event {
					return err
				}
				asked, err = askWindowApprovalCheckRead(ctx, tx, e.repo, number, e.p["sha"], check.Name,
					cievents.RunRef{ID: int64(ref.ID), Name: ref.Name, Conclusion: ref.Conclusion})
				return err
			}
		}
	}
	wrote, err := recordLegacyWindowObservation(ctx, db, e.repo, number, e.p["sha"], settlement, ask)
	return wrote || asked && err == nil, err
}

func decodeLegacyWindowSettlement(fields map[string]json.RawMessage) (cistore.Summary, error) {
	var settlement cistore.Summary
	for _, field := range []struct {
		name string
		into any
	}{
		{"check_runs", &settlement.CheckRuns}, {"check_runs_by_app", &settlement.CheckRunsByApp},
		{"generation", &settlement.Generation}, {"snapshot", &settlement.Snapshot},
		{"failed", &settlement.Failed}, {"cancelled", &settlement.Cancelled}, {"statuses", &settlement.Statuses},
	} {
		name, into := field.name, field.into
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, into); err != nil {
				return cistore.Summary{}, fmt.Errorf("window checks settlement's %s: %w", name, err)
			}
		}
	}
	return settlement, nil
}

func commitWindowObservation(ctx context.Context, tx pgx.Tx, then func(pgx.Tx) error) error {
	if then == nil {
		return tx.Commit(ctx)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if thenErr := then(savepoint); thenErr != nil {
		if err := savepoint.Rollback(ctx); err != nil {
			return errors.Join(thenErr, err)
		}
		return errors.Join(thenErr, tx.Commit(ctx))
	}
	// Committing the observation also closes the cleanup savepoint.
	return tx.Commit(ctx)
}

func windowViewsEqual(a, b cistore.Summary) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}
