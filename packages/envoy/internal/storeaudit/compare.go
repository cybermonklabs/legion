package storeaudit

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
)

type recordKey struct {
	run   string
	build Build
}

func (k recordKey) String() string { return k.run + " " + string(k.build) }

// CompareReports holds the storeaudit build to the untagged one over the records of both: each run
// the register calls for (ExpectedPairs) leaves one record in each build, and the two show the same
// set of store requests over the whole run, or were both skipped for one of the two reasons that a
// run needs no process. How often a run sent a request is no part of it, since that follows the
// scheduling. Each record must be of manifest's binary of its own build and root before anything it
// shows is read, so equal requests, or equal skips, of other bytes prove nothing. It joins an error
// for each record and each pair that fails.
func CompareReports(manifest *BuildManifest, list storesites.List, release storesites.Release, records []ReportRecord) error {
	digest, err := manifest.Digest()
	if err != nil {
		return err
	}
	pairs, err := ExpectedPairs(list)
	if err != nil {
		return err
	}
	expected := map[recordKey]RunSelection{}
	for _, pair := range pairs {
		expected[recordKey{pair.Untagged.ID, Untagged}] = pair.Untagged
		expected[recordKey{pair.Tagged.ID, Tagged}] = pair.Tagged
	}
	var problems []error
	left := map[recordKey]int{}
	valid := map[recordKey]ReportRecord{}
	for _, record := range records {
		build, _ := record.side()
		key := recordKey{record.Run.ID, build}
		run, ok := expected[key]
		if !ok {
			problems = append(problems, fmt.Errorf("%s: the register calls for no such run", key))
			continue
		}
		if left[key]++; left[key] > 1 {
			continue
		}
		if err := checkRecord(manifest, digest, list, release, run, record); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", key, err))
			continue
		}
		valid[key] = record
	}
	for key := range expected {
		if left[key] != 1 {
			problems = append(problems, fmt.Errorf("%s: the run left %d records, want 1", key, left[key]))
		}
	}
	for _, pair := range pairs {
		untagged, hasUntagged := valid[recordKey{pair.Untagged.ID, Untagged}]
		tagged, hasTagged := valid[recordKey{pair.Tagged.ID, Tagged}]
		if !hasUntagged || !hasTagged {
			continue
		}
		if err := comparePair(untagged, tagged); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", pair.Untagged.ID, err))
		}
	}
	for key, record := range valid {
		if record.Skip == nil || record.Skip.Reason != SkipSameGrant {
			continue
		}
		run := record.Run
		stands := recordKey{runID(run.Scenario, run.Process, run.Variant, GrantRelease), key.build}
		if of, ok := valid[stands]; !ok || of.Report == nil || !slices.Equal(of.Report.Stores, record.Skip.Stores) {
			problems = append(problems, fmt.Errorf("%s: no valid report of %s, on a hub of the same stores, stands for the skipped run", key, stands))
		}
	}
	slices.SortFunc(problems, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(problems...)
}

func checkRecord(manifest *BuildManifest, digest string, list storesites.List, release storesites.Release, run RunSelection, record ReportRecord) error {
	if (record.Report == nil) == (record.Skip == nil) {
		return errors.New("the record holds not exactly one of a report and a skip")
	}
	p, err := ProcessOf(list, run.Process)
	if err != nil {
		return err
	}
	root, err := CommandRoot(p.Command)
	if err != nil {
		return err
	}
	build, identity := record.side()
	if identity.Root != root {
		return fmt.Errorf("the binary is of the root %q, want %s", identity.Root, root)
	}
	if err := manifest.holds(identity, build, digest); err != nil {
		return err
	}
	if !reflect.DeepEqual(record.Run, run) {
		return fmt.Errorf("the record is of the run %+v, and the register gives %+v", record.Run, run)
	}
	if record.Skip != nil {
		return checkSkip(list, release, p, run, *record.Skip)
	}
	return checkReport(list, p, run, record.Report)
}

func checkHubStores(run RunSelection, stores []string) error {
	for i, store := range stores {
		if store == "" || i > 0 && stores[i-1] >= store {
			return fmt.Errorf("the hub's stores are not sorted unique names: %q", stores)
		}
	}
	switch {
	case run.Scenario == ScenarioEmpty && len(stores) != 0:
		return fmt.Errorf("the empty hub holds stores: %q", stores)
	case run.Scenario == ScenarioMissing && slices.Contains(stores, run.Variant):
		return fmt.Errorf("the hub holds the store %s whose absence the run requires", run.Variant)
	}
	return nil
}

func checkSkip(list storesites.List, release storesites.Release, p storesites.Process, run RunSelection, skip Skip) error {
	if err := checkHubStores(run, skip.Stores); err != nil {
		return err
	}
	switch skip.Reason {
	case SkipSameGrant:
		if run.Grant != GrantLessAbsent || run.Scenario == ScenarioOwn {
			return fmt.Errorf("the run is skipped as one whose reduced grant is the release's, and it takes no such skip")
		}
		_, removed, err := ReducedGrant(list, release, p, run.Settings, skip.Stores)
		if err != nil {
			return err
		}
		if len(removed) > 0 {
			return fmt.Errorf("the run is skipped as one whose reduced grant is the release's, and on a hub of %v the grant loses %v", skip.Stores, removed)
		}
	case SkipNoGatedWrite:
		if run.Scenario != ScenarioControl {
			return fmt.Errorf("the run is skipped as a control with no write to see, and it is no control")
		}
		if writes := GatedWrites(list, run.Process, run.Settings); len(writes) > 0 {
			return fmt.Errorf("the control is skipped as one with no write to see, and the register names %v", writes)
		}
	default:
		return fmt.Errorf("the run is skipped for no reason the audit has: %q", skip.Reason)
	}
	return nil
}

func checkReport(list storesites.List, p storesites.Process, run RunSelection, report *Report) error {
	grant, _, _ := strings.Cut(report.Grant, ",")
	switch {
	case !report.Complete:
		return errors.New("the run did not reach its end")
	case report.Process != run.Process || !slices.Equal(report.Command, p.Command):
		return fmt.Errorf("the run is of %s %q, want %s %q", report.Process, report.Command, run.Process, p.Command)
	case !maps.Equal(report.Settings, run.Settings):
		return fmt.Errorf("the run's settings are %s, want %s", storesites.Settings(report.Settings), run.Settings)
	case report.Hub != run.Hub:
		return fmt.Errorf("the run's hub is %q, want %q", report.Hub, run.Hub)
	case grant != run.Grant:
		return fmt.Errorf("the run's grant is %q, want %s", report.Grant, run.Grant)
	case len(report.ObservationProblems) > 0:
		return fmt.Errorf("the run's observations are not all classified: %q", report.ObservationProblems)
	case len(report.AccountProblems) > 0:
		return fmt.Errorf("the run's account was not its own: %q", report.AccountProblems)
	case len(report.Starts) != RunStarts:
		return fmt.Errorf("the run has %d starts, want %d", len(report.Starts), RunStarts)
	case len(report.Operations) == 0:
		return errors.New("the run shows no store request, so it holds the other build's to nothing")
	}
	if err := checkHubStores(run, report.Stores); err != nil {
		return err
	}
	if setting, ok := TimingSettings[p.Command[0]]; ok && (len(report.Timing) != 1 || report.Timing[setting] != PeriodCap.String()) {
		return fmt.Errorf("the rig's timing settings are %v, want only %s=%s", report.Timing, setting, PeriodCap)
	}
	for i, operation := range report.Operations {
		if err := operation.Validate(); err != nil {
			return fmt.Errorf("the run's store requests do not decode: %w", err)
		}
		if slices.Contains(report.Operations[:i], operation) {
			return fmt.Errorf("the run's set of store requests names %s twice", operation)
		}
	}
	required, err := Requirements(list, p, run)
	if err != nil {
		return err
	}
	var events []string
	if report.Starts[0].ServedAfter != "" {
		events = required.Events
	}
	if drove := slices.Sorted(slices.Values(report.EventNames())); !slices.Equal(drove, events) {
		return fmt.Errorf("the run drove the events %q, want %q", drove, events)
	}
	for i, start := range report.Starts {
		served := start.ServedAfter != ""
		if required.Serves && !served {
			return fmt.Errorf("start %d reached no serving point, which each start of the run must", i+1)
		}
		barrier := ObservationBarrier(served, i == 0 && len(events) > 0, required.Named)
		if err := checkStart(start, report.Build, required, barrier); err != nil {
			return fmt.Errorf("start %d: %w", i+1, err)
		}
		if report.Build == Tagged && i == 0 && slices.Contains(events, "reconnect") &&
			!slices.ContainsFunc(start.Gates, func(gate RecorderGate) bool { return gate.Event == "reconnect" }) {
			return errors.New("the tagged start drove reconnect without a recorder gate")
		}
	}
	if len(events) > 0 {
		start := report.Starts[0]
		completed, err := time.Parse(time.RFC3339Nano, start.EventsCompleted)
		if err != nil {
			return fmt.Errorf("the start gives no completion time of its events: %w", err)
		}
		ended, err := time.Parse(time.RFC3339Nano, start.Ended)
		if err != nil {
			return fmt.Errorf("the start gives no end time: %w", err)
		}
		if completed.After(ended) {
			return errors.New("events completed after the start ended")
		}
		if start.Observation.Barrier == BarrierEvents {
			reached, err := time.Parse(time.RFC3339Nano, start.Observation.Reached)
			if err != nil {
				return fmt.Errorf("the start gives no time of its barrier: %w", err)
			}
			if completed.After(reached) {
				return errors.New("events completed after the start's observation barrier")
			}
		}
	}
	floor, err := OwnHubFloor(p, run)
	if err != nil {
		return err
	}
	var planned, served time.Duration
	for _, start := range report.Starts {
		planned += start.Observation.Plan.Window
		served += start.Observation.Served
	}
	if planned < floor {
		return fmt.Errorf("own-hub observation plans total %s, less than the register's readiness floor of %s", planned, floor)
	}
	if served < floor {
		return fmt.Errorf("own-hub starts served for %s together, less than the register's readiness floor of %s", served, floor)
	}
	return nil
}

func checkStart(start StartReport, build Build, required RunRequirements, barrier string) error {
	observed, least := start.Observation, required.Plan(barrier == BarrierNamed)
	if observed.Barrier != barrier {
		return fmt.Errorf("the start's window follows the barrier %q, want %s", observed.Barrier, barrier)
	}
	reached, err := time.Parse(time.RFC3339Nano, observed.Reached)
	if err != nil {
		return fmt.Errorf("the start gives no time of its barrier: %w", err)
	}
	served := start.ServedAfter != ""
	switch {
	case required.Read && served && !start.ReadinessRead:
		return errors.New("the start served without the required readiness observation")
	case required.Read && served && build == Untagged && start.ReadinessReads <= 0:
		return errors.New("the untagged start served without a readiness read")
	case observed.Plan.Window < least.Window:
		return fmt.Errorf("the start plans a window of %s after its barrier %s, less than the run's %s", observed.Plan.Window, barrier, least.Window)
	case served && observed.Plan.Serving < least.Serving:
		return fmt.Errorf("the start plans %s after its serving point, less than the run's %s", observed.Plan.Serving, least.Serving)
	case least.Retries && !observed.Plan.Retries:
		return fmt.Errorf("the start plans no wait for the retries of its driven events %q", required.RetryEvents)
	case start.Exited && served && (barrier != BarrierNamed || required.Read):
		return fmt.Errorf("the process served and ended by itself with code %d, in its window after its barrier %s", start.ExitCode, barrier)
	}
	if !start.EndedItsStart() {
		if observed.Lasted < observed.Plan.Window {
			return fmt.Errorf("the start ran on %s after its barrier %s, less than its window of %s", observed.Lasted, observed.Barrier, observed.Plan.Window)
		}
		if served && observed.Served < observed.Plan.Serving {
			return fmt.Errorf("the start ran on %s after its serving point, less than %s", observed.Served, observed.Plan.Serving)
		}
		if observed.Plan.Retries {
			if len(start.Retries) == 0 || len(start.Retries) != len(required.RetryEvents) {
				return fmt.Errorf("the start shows %d retry proofs for its driven events %q", len(start.Retries), required.RetryEvents)
			}
			for i, event := range required.RetryEvents {
				if kind, _ := EventRetry(event); !start.Retries[i].CompleteFor(kind) {
					return fmt.Errorf("the start ended before two retries of its driven event %s: %+v", event, start.Retries[i])
				}
			}
		}
	}
	if build != Tagged && len(start.Gates) > 0 {
		return fmt.Errorf("the %s build has no recorder, and the start reports its gate: %+v", build, start.Gates)
	}
	for _, gate := range start.Gates {
		previous := time.Time{}
		for _, moment := range []string{gate.Closed, gate.Drained, gate.Opened} {
			at, err := time.Parse(time.RFC3339Nano, moment)
			if err != nil || at.Before(previous) || at.After(reached) {
				return fmt.Errorf("the recorder's gate is not an interval before the start's window at %s: %+v", observed.Reached, gate)
			}
			previous = at
		}
	}
	return nil
}

func comparePair(untagged, tagged ReportRecord) error {
	switch {
	case untagged.Skip != nil && tagged.Skip != nil:
		if untagged.Skip.Reason != tagged.Skip.Reason || !slices.Equal(untagged.Skip.Stores, tagged.Skip.Stores) {
			return fmt.Errorf("the builds skip the run otherwise: %q on a hub of %v, and %q on one of %v",
				untagged.Skip.Reason, untagged.Skip.Stores, tagged.Skip.Reason, tagged.Skip.Stores)
		}
		return nil
	case untagged.Skip != nil || tagged.Skip != nil:
		return errors.New("one build made the run and the other skipped it")
	}
	first, second := untagged.Report, tagged.Report
	switch {
	case first.Grant != second.Grant:
		return fmt.Errorf("the grants differ: %q and %q", first.Grant, second.Grant)
	case !slices.Equal(first.Stores, second.Stores):
		return fmt.Errorf("the hubs held other stores: %v and %v", first.Stores, second.Stores)
	case !maps.Equal(first.Timing, second.Timing):
		return fmt.Errorf("the rig's timing settings differ: %v and %v", first.Timing, second.Timing)
	case !slices.Equal(first.EventNames(), second.EventNames()):
		return fmt.Errorf("the runs drove other events: %q and %q", first.EventNames(), second.EventNames())
	}
	for i := range first.Starts {
		a, b := first.Starts[i], second.Starts[i]
		switch {
		case a.Exited != b.Exited || a.Exited && a.ExitCode != b.ExitCode:
			return fmt.Errorf("start %d ended otherwise: by itself %t with code %d, and %t with %d", i+1, a.Exited, a.ExitCode, b.Exited, b.ExitCode)
		case a.Observation.Barrier != BarrierNamed && (a.ServedAfter != "") != (b.ServedAfter != ""):
			return fmt.Errorf("one build's run served at start %d and the other's did not", i+1)
		case a.Observation.Barrier != b.Observation.Barrier || a.Observation.Plan != b.Observation.Plan:
			return fmt.Errorf("start %d was observed otherwise: %+v after %s, and %+v after %s", i+1, a.Observation.Plan, a.Observation.Barrier, b.Observation.Plan, b.Observation.Barrier)
		case (a.ServedAfter != "") != (b.ServedAfter != ""):
			return fmt.Errorf("start %d was observed serving in one build alone, so its serving phase has no corresponding evidence in the other", i+1)
		case a.ReadinessRead != b.ReadinessRead:
			return fmt.Errorf("one build's run read the readiness probe at start %d and the other's did not", i+1)
		}
	}
	only := func(a, b []StoreOperation) []StoreOperation {
		return slices.DeleteFunc(slices.Clone(a), func(operation StoreOperation) bool { return slices.Contains(b, operation) })
	}
	if first, second := only(first.Operations, second.Operations), only(second.Operations, first.Operations); len(first)+len(second) > 0 {
		return fmt.Errorf("the store requests differ: the untagged build alone sent %v, and the storeaudit build alone %v", first, second)
	}
	return nil
}
