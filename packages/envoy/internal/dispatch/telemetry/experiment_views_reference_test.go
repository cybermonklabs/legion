package telemetry_test

import (
	"cmp"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const experimentViewsSection = "## The store's experiment views"

const experimentViewsArguments = "(issues = ['XA-1'], since = '2026-12-14 00:00:00.000', until = '2026-12-21 00:00:00.000', first_id = '', end_id = '', host_filter = '')"

type experimentViewItem struct{ name, kind string }

var (
	experimentViewName      = regexp.MustCompile(`^\w+$`)
	experimentViewParameter = regexp.MustCompile(`\{(\w+):([^}]+)\}`)
	tupleElementName        = regexp.MustCompile(`^\w+ +`)
	tabSeparatedUnescape    = strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\t`, "\t", `\n`, "\n")
)

// TestTheExperimentStandInsAnswerTheColumnsTheReferencePageLists holds REFERENCE.md's section "The
// store's experiment views" to the stand-ins of the two views that experimenttest.Create makes,
// which Dispatch's reader is tested against. Each stand-in's CREATE statement must declare the
// columns the page lists, with the same names, types and order, tuple element names included, and
// take the six parameters the page lists, of the same types. legion_dispatch, the login Dispatch
// reads with, must read from each stand-in (SELECT * ... LIMIT 0) the same column names in the same
// order, of the page's types once each tuple's element names are removed from both: ClickHouse
// answers a view's tuple columns as its body builds them, and the store's bodies, as the stand-ins'
// do, build them unnamed. So an element name the page changes (from_ms to start_ms) fails the
// declaration's comparison alone, which the read's cannot catch. The test reports every difference,
// and fails when the section, its parameter block or a view's column block is missing, or a block
// lists nothing.
//
// It does not read the store's real views, which the store's own repository (example/store)
// defines in store-infra/session_hours.sql and Legion does not hold.
// A change of the store's definition shows here only once the stand-ins and the page are updated
// from it. Its controls: the comparison over a view's columns with two of them swapped and one
// retyped reports each change, and the page without the section yields problems, not an empty list.
// Recreating the stand-ins with five parameters must report the missing host_filter on both views.
func TestTheExperimentStandInsAnswerTheColumnsTheReferencePageLists(t *testing.T) {
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	views := []string{experimenttest.TiesView, experimenttest.HoursView}
	parameters, columns, problems := experimentViewsReference(string(page), views)
	if len(problems) > 0 {
		t.Fatalf("REFERENCE.md's experiment views do not parse:\n%s", strings.Join(problems, "\n"))
	}
	experimentViewsControls(t, string(page), views, columns[experimenttest.HoursView])

	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	migratePreparedStore(t, store)
	store.GrantReaders(t)
	experimenttest.Create(t, store)
	byName := func(a, b experimentViewItem) int { return cmp.Compare(a.name, b.name) }
	definitionOf := func(t *testing.T, view string) string {
		t.Helper()
		return tabSeparatedUnescape.Replace(store.Query(t, telemetrytest.Admin, "SELECT create_table_query FROM system.tables WHERE database = 'events' AND name = '"+strings.TrimPrefix(view, "events.")+"'"))
	}
	parameterProblems := func(view, definition string) []string {
		taken, problems := experimentViewParameters(view, definition)
		listed := slices.SortedFunc(slices.Values(parameters[view]), byName)
		return append(problems, experimentViewDifferences(view+" parameter", "the stand-in's declaration", listed, slices.SortedFunc(slices.Values(taken), byName))...)
	}
	report := func(problems []string) {
		t.Helper()
		for _, problem := range problems {
			t.Error(problem)
		}
	}
	for _, view := range views {
		definition := definitionOf(t, view)
		declared, problems := declaredColumns(view, definition)
		report(problems)
		report(experimentViewDifferences(view+" column", "the stand-in's declaration", columns[view], declared))
		report(parameterProblems(view, definition))

		answer, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT * FROM "+view+experimentViewsArguments+" LIMIT 0 FORMAT TSVWithNamesAndTypes")
		if err != nil {
			t.Errorf("legion_dispatch reading the columns of %s: %v", view, err)
			continue
		}
		answered, err := namesAndTypes(answer)
		if err != nil {
			t.Errorf("legion_dispatch reading the columns of %s: %v", view, err)
			continue
		}
		report(experimentViewDifferences(view+" column", "legion_dispatch's read (tuple element names removed from both)", withoutElementNames(columns[view]), withoutElementNames(answered)))
	}
	t.Run("the legacy declarations lack host_filter", func(t *testing.T) {
		experimenttest.UseLegacyViews(t, store)
		for _, view := range views {
			want := "REFERENCE.md lists " + view + " parameter host_filter (String), which the stand-in's declaration lacks"
			if got := parameterProblems(view, definitionOf(t, view)); !slices.Equal(got, []string{want}) {
				t.Errorf("legacy declaration of %s gives %q, want only %q", view, got, want)
			}
		}
	})
}

// migratePreparedStore applies the migrations the store lacks. Where the target's service restored a
// migrated store (TELEMETRY_CLICKHOUSE_STATE=migrated), the store lacks none: only the first test of a
// process takes that store, and a later one gets an empty store and migrates all of it, which under load
// takes most of the target's 60-second limit. Such a test fails here at once rather than at its
// deadline, so each test of this file keeps a target of its own.
func migratePreparedStore(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	applied := store.MigrateSchema(t)
	if os.Getenv("TELEMETRY_CLICKHOUSE_STATE") == "migrated" && len(applied) > 0 {
		t.Fatalf("the target's service restored a migrated store, but this test applied %d migrations to it: it got an empty store, "+
			"as each test after the first of its process does; give it a target of its own", len(applied))
	}
}

func TestExperimentStoreAttribution(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	migratePreparedStore(t, store)
	store.GrantReaders(t)
	experimenttest.Public(t, store, experimentsProject)
	experimenttest.Create(t, store)

	const host = "fixture-box"
	issues := []string{"XA-1"}
	start := experimentTime(17, 5, 0)
	end := experimentTime(17, 9, 0)
	var tieRows []experimenttest.Tie
	for _, id := range []string{"clean", "full", "mixed"} {
		tieRows = append(tieRows, experimenttest.Tie{
			IssueKey: "XA-1", Host: host, SessionID: id, WorkerRole: "worker", FoundBy: "claim",
			Version: 7, StartedAt: start, EndedAt: &end,
			Periods: []experimenttest.Period{{FromMS: start.UnixMilli(), ToMS: end.UnixMilli()}},
		})
	}
	experimenttest.WriteTies(t, store, tieRows...)
	firstPublication := experimentTime(17, 6, 10).Add(123456 * time.Microsecond)
	secondPublication := experimentTime(17, 6, 50).Add(234567 * time.Microsecond)
	experimenttest.WriteHours(t, store,
		experimenttest.Hour{Host: host, SessionID: "clean", HourUTC: start, PublishedAt: firstPublication,
			OpenMS: 500, PricedUSD: new(0.125), ModelCalls: 1, SetVersion: 27,
			States: []experimenttest.StateTime{{State: "model", MS: 500}}},
		experimenttest.Hour{Host: host, SessionID: "mixed", HourUTC: start, PublishedAt: firstPublication,
			OpenMS: 1300, PricedUSD: new(0.5), ModelCalls: 2, SetVersion: 92,
			States: []experimenttest.StateTime{{State: "model", MS: 900}},
			Tools:  []experimenttest.ToolTime{{Class: "bash", MS: 240, Starts: 2}}},
		experimenttest.Hour{Host: host, SessionID: "mixed", HourUTC: experimentTime(17, 6, 0), PublishedAt: secondPublication,
			OpenMS: 600, PricedUSD: new(0.25), ModelCalls: 3, Unpriced: 2, SetVersion: 11,
			Tools: []experimenttest.ToolTime{{Class: "read", MS: 120, Starts: 1}}},
		experimenttest.Hour{Host: host, SessionID: "mixed", HourUTC: experimentTime(17, 7, 0),
			PublishedAt: experimentTime(17, 7, 0), SetVersion: 43},
		experimenttest.Hour{Host: host, SessionID: "mixed", HourUTC: experimentTime(17, 8, 0),
			PublishedAt: experimentTime(17, 8, 20), OpenMS: 9000, PricedUSD: new(8.0), ModelCalls: 7, Unpriced: 1, SetVersion: 88,
			States: []experimenttest.StateTime{{State: "model", MS: 7000}},
			Tools:  []experimenttest.ToolTime{{Class: "bash", MS: 1000, Starts: 4}}},
	)
	credits := &experimenttest.CreditedHourFixture{
		Unattributed: experimentTime(17, 8, 0),
		Imprecise:    experimentTime(17, 6, 0),
	}
	held := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	exact := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader, ExactExperimentHours: true})
	readers := []struct {
		name, oldScopeBinding string
		reader                *telemetry.Reader
	}{
		{"held", "", held},
		{"exact", "XA-1:fixture-box:mixed", exact},
	}

	t.Run("rollout guard", func(t *testing.T) {
		page := experimentPage("mixed", "n")
		to := experimentTime(17, 6, 0)
		for _, upgraded := range []bool{false, true} {
			var projection *experimenttest.CreditedHourFixture
			if upgraded {
				projection = credits
			}
			experimenttest.UseExactViews(t, store, "", "", projection)
			for _, mode := range readers {
				ties, err := mode.reader.ExperimentSessionTies(t.Context(), experimentsScope, issues, start, to, page, host)
				if err != nil || len(ties) != 1 || ties[0].SessionID != "mixed" || ties[0].ScopeBinding != mode.oldScopeBinding ||
					ties[0].UnattributedOverlap != nil || ties[0].FullyUnattributed != nil {
					t.Fatalf("%s old ties with upgraded hours=%t = %+v, %v", mode.name, upgraded, ties, err)
				}
				for _, offset := range []time.Duration{0, time.Nanosecond} {
					sums, err := mode.reader.ExperimentSessionSums(t.Context(), experimentsScope, issues, start.Add(offset), to, page, host)
					if upgraded {
						const want = "read events.experiment_session_hours_public: credited measurements need credited session ties"
						if len(sums) != 0 || err == nil || err.Error() != want {
							t.Errorf("upgraded held hours (%s mode, offset %s) = %+v, %v, want no rows and %q", mode.name, offset, sums, err, want)
						}
					} else if err != nil || len(sums) != 1 || sums[0].SessionID != "mixed" || sums[0].Hours != 1 ||
						sums[0].OpenMS != 1300 || !picoIs(sums[0].PricedPUSD, 500_000_000_000) || sums[0].ModelCalls != 2 {
						t.Errorf("readable old held hours (%s mode, offset %s) = %+v, %v, want one hour with 1300 ms, $0.50 and two calls", mode.name, offset, sums, err)
					}
				}
			}
			hours, err := exact.ExperimentExactHours(t.Context(), experimentsScope, issues, start, to, page, host)
			if upgraded {
				const want = "read events.experiment_session_hours_exact_public: credited measurements need credited session ties"
				if len(hours) != 0 || err == nil || err.Error() != want {
					t.Errorf("upgraded exact hours = %+v, %v, want no rows and %q", hours, err, want)
				}
			} else if err != nil || len(hours) != 1 || hours[0].SessionID != "mixed" || hours[0].Hours != 1 || hours[0].ObservedHours != 1 ||
				!hours[0].PublishedAt.Equal(firstPublication) {
				t.Errorf("readable old exact hours = %+v, %v, want one published and observed hour for mixed", hours, err)
			}
		}
	})

	t.Run("coverage cases", func(t *testing.T) {
		experimenttest.UseExactViews(t, store, "", "", nil)
		from, to := start.Add(2*time.Nanosecond), end.Add(-3*time.Nanosecond)
		const layout = "2006-01-02 15:04:05.999999999"
		standIn := store.Query(t, telemetrytest.Admin, "SELECT toHour(hour_utc), coverage FROM events.experiment_session_hours_exact_public("+
			"issues = ['XA-1'], since = '"+from.Format(layout)+"', until = '"+to.Format(layout)+"', first_id = 'mixed', end_id = 'n', "+
			"host_filter = '"+host+"') WHERE session_id = 'mixed' ORDER BY hour_utc")
		if want := "5\tfull\n6\tpartial\n7\tnone\n8\tpartial"; standIn != want {
			t.Fatalf("control: the exact hours of mixed give (hour, coverage) %q, want %q: full coverage at 5:00, partial at 6:00 and 8:00, none at 7:00", standIn, want)
		}
		hours, err := exact.ExperimentExactHours(t.Context(), experimentsScope, issues, from, to, experimentPage("clean", "n"), host)
		if err != nil || len(hours) != 2 {
			t.Fatalf("exact hours = %+v, %v, want the hours of clean and mixed", hours, err)
		}
		slices.SortFunc(hours, func(a, b telemetry.ExperimentPublishedHours) int { return cmp.Compare(a.SessionID, b.SessionID) })
		if clean := hours[0]; clean.SessionID != "clean" || clean.Hours != 1 || clean.ObservedHours != 1 {
			t.Errorf("exact hours of clean session = %+v, want its one hour with full coverage published and observed", clean)
		}
		if mixed := hours[1]; mixed.SessionID != "mixed" || mixed.Hours != 4 || mixed.ObservedHours != 3 {
			t.Errorf("exact hours of mixed session = %+v, want four published hours, of which the hour with full coverage "+
				"and the two with partial coverage are observed and the hour with no coverage is not", mixed)
		}
	})

	t.Run("credited rows", func(t *testing.T) {
		experimenttest.UseExactViews(t, store, "mixed", "full", credits)
		page := experimentPage("clean", "n")
		from, to := start.Add(2*time.Nanosecond), end.Add(-3*time.Nanosecond)
		checkTies := func(read string, ties []telemetry.ExperimentSessionTie, err error) {
			t.Helper()
			want := []struct {
				id, scope     string
				overlap, full uint8
			}{
				{"clean", "XA-1:fixture-box:clean", 0, 0},
				{"full", "XA-1:fixture-box:full", 1, 1},
				{"mixed", "XA-1:fixture-box:mixed", 1, 0},
			}
			if err != nil || len(ties) != len(want) {
				t.Fatalf("%s ties = %+v, %v", read, ties, err)
			}
			slices.SortFunc(ties, func(a, b telemetry.ExperimentSessionTie) int { return cmp.Compare(a.SessionID, b.SessionID) })
			for i, tie := range ties {
				expected := want[i]
				if tie.SessionID != expected.id || tie.IssueKey != "XA-1" || tie.Host != host || tie.Version != 7 ||
					tie.ScopeBinding != expected.scope || tie.UnattributedOverlap == nil || *tie.UnattributedOverlap != expected.overlap ||
					tie.FullyUnattributed == nil || *tie.FullyUnattributed != expected.full {
					t.Errorf("%s tie = %+v, want %+v", read, tie, expected)
				}
			}
		}
		for _, mode := range readers {
			ties, err := mode.reader.ExperimentSessionTies(t.Context(), experimentsScope, issues, from, to, page, host)
			checkTies(mode.name, ties, err)
		}
		ties, err := exact.ExperimentExactTieBindings(t.Context(), experimentsScope, issues, from, to, page, host)
		checkTies("exact binding recheck", ties, err)

		wantBindings := []string{"mixed/11", "mixed/43", "mixed/92"}
		hours, err := exact.ExperimentCreditedHours(t.Context(), experimentsScope, issues, from, to, page, host)
		if err != nil || len(hours) != 2 {
			t.Fatalf("credited exact hours = %+v, %v", hours, err)
		}
		slices.SortFunc(hours, func(a, b telemetry.ExperimentPublishedHours) int { return cmp.Compare(a.SessionID, b.SessionID) })
		if clean := hours[0]; clean.SessionID != "clean" || clean.Hours != 1 || clean.ObservedHours != 1 {
			t.Errorf("exact hours of clean session = %+v, want one published and observed hour", clean)
		}
		if mixed := hours[1]; mixed.SessionID != "mixed" || mixed.ScopeBinding != "XA-1:fixture-box:mixed" ||
			mixed.Hours != 3 || mixed.ObservedHours != 2 || !mixed.PublishedAt.Equal(experimentTime(17, 7, 0)) ||
			!slices.Equal(mixed.MeasurementBindings, wantBindings) {
			t.Errorf("exact hours of mixed session = %+v, want three published hours with two observed and bindings %v", mixed, wantBindings)
		}

		sums, err := held.ExperimentCreditedSums(t.Context(), experimentsScope, issues, from, to, page, host)
		if err != nil || len(sums) != 2 {
			t.Fatalf("credited held sums = %+v, %v", sums, err)
		}
		if clean := sums[0]; clean.SessionID != "clean" || clean.DurationPrecise != 1 || clean.OpenMS != 500 || clean.Hours != 1 || clean.EdgeHours != 0 {
			t.Errorf("held sums of clean session = %+v, want one observed hour with a precise duration of 500 ms", clean)
		}
		mixed := sums[1]
		if mixed.SessionID != "mixed" || mixed.ScopeBinding != "XA-1:fixture-box:mixed" || mixed.TieVersion != 7 ||
			mixed.Hours != 3 || mixed.EdgeHours != 1 || mixed.Unmeasured != 1 || mixed.DurationPrecise != 0 ||
			!mixed.FirstHour.Equal(experimentTime(17, 5, 0)) || !mixed.LastHour.Equal(experimentTime(17, 7, 0)) ||
			!mixed.PublishedAt.Equal(experimentTime(17, 7, 0)) ||
			!mixed.MeasuredPublishedAt.Equal(experimentTime(17, 6, 50).Add(234567*time.Microsecond)) ||
			!slices.Equal(mixed.MeasurementBindings, wantBindings) {
			t.Errorf("held hour identities, coverage, or precision of mixed session = %+v", mixed)
		}
		wantStates := []telemetry.ExperimentStateTime{{State: "model", MS: 900}}
		wantTools := []telemetry.ExperimentToolTime{{Class: "bash", MS: 240, Starts: 2}, {Class: "read", MS: 120, Starts: 1}}
		if mixed.OpenMS != 1900 || !slices.Equal(mixed.States, wantStates) || !slices.Equal(mixed.Tools, wantTools) ||
			!picoIs(mixed.PricedPUSD, 750_000_000_000) || mixed.ModelCalls != 5 || mixed.Unpriced != 2 {
			t.Errorf("held measurements of mixed session = %+v, want 1900 ms, states %v, tools %v, $0.75, five calls and two unpriced", mixed, wantStates, wantTools)
		}
	})
}

func experimentViewsControls(t *testing.T, page string, views []string, listed []experimentViewItem) {
	t.Helper()
	if len(listed) < 2 {
		t.Fatalf("control: the page lists %d columns of the view, want two or more to swap", len(listed))
	}
	changed := slices.Clone(listed)
	changed[0], changed[1] = changed[1], changed[0]
	changed[len(changed)-1].kind = "String"
	last := listed[len(listed)-1]
	problems := experimentViewDifferences("control", "the control", withoutElementNames(listed), withoutElementNames(changed))
	for _, want := range []string{"control place 1: REFERENCE.md lists " + listed[0].name, "control place 2: REFERENCE.md lists " + listed[1].name, "control " + last.name + " the type " + unnamedTuples(last.kind)} {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
			t.Errorf("control: the comparison over a swap and a retyped column found only %q, which lacks %q", problems, want)
		}
	}
	if parameters, columns, problems := experimentViewsReference(strings.Replace(page, experimentViewsSection, "## Another section", 1), views); len(problems) == 0 {
		t.Errorf("control: the page without its section parses without problem to %d parameters and %d views", len(parameters), len(columns))
	}
}

func experimentViewsReference(page string, views []string) (map[string][]experimentViewItem, map[string][]experimentViewItem, []string) {
	lines := strings.Split(page, "\n")
	start := slices.Index(lines, experimentViewsSection)
	if start < 0 {
		return nil, nil, []string{"REFERENCE.md has no line " + experimentViewsSection}
	}
	section := lines[start+1:]
	if end := slices.IndexFunc(section, func(line string) bool { return strings.HasPrefix(line, "## ") }); end >= 0 {
		section = section[:end]
	}
	type fenced struct {
		heading string
		lines   []string
	}
	var found []fenced
	heading, open := "", false
	for _, line := range section {
		switch {
		case strings.HasPrefix(line, "```"):
			if !open {
				found = append(found, fenced{heading: heading})
			}
			open = !open
		case open:
			found[len(found)-1].lines = append(found[len(found)-1].lines, line)
		case strings.HasPrefix(line, "### "):
			heading = strings.TrimPrefix(line, "### ")
		}
	}
	var problems []string
	if open {
		problems = append(problems, "REFERENCE.md's section "+experimentViewsSection+" leaves its last fenced block open")
	}
	blocks := map[string][]string{}
	for _, block := range found {
		if _, ok := blocks[block.heading]; !ok {
			blocks[block.heading] = block.lines
		}
	}
	read := func(block, what string) []experimentViewItem {
		lines, ok := blocks[block]
		if !ok {
			problems = append(problems, "REFERENCE.md's section "+experimentViewsSection+" has no fenced block of "+what)
			return nil
		}
		var items []experimentViewItem
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			item, ok := experimentViewLine(line)
			if !ok {
				problems = append(problems, fmt.Sprintf("REFERENCE.md's block of %s holds %q, which is not a name, a type and a meaning", what, line))
				continue
			}
			items = append(items, item)
		}
		if len(items) == 0 {
			problems = append(problems, "REFERENCE.md's block of "+what+" lists nothing")
		}
		return items
	}
	shared := read("", "the shared view parameters")
	parameters := map[string][]experimentViewItem{}
	columns := map[string][]experimentViewItem{}
	for _, view := range views {
		parameters[view] = append(slices.Clone(shared), read(view+" timestamps", "the timestamps of "+view)...)
		columns[view] = read(view, view+"'s columns")
	}
	return parameters, columns, problems
}

func experimentViewLine(line string) (experimentViewItem, bool) {
	name, rest, _ := strings.Cut(line, " ")
	rest = strings.TrimLeft(rest, " ")
	depth := 0
	for i, r := range rest {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 {
				return experimentViewItem{}, false
			}
		case r == ' ' && depth == 0:
			kind, meaning := rest[:i], strings.TrimSpace(rest[i:])
			return experimentViewItem{name, kind}, experimentViewName.MatchString(name) && kind != "" && meaning != ""
		}
	}
	return experimentViewItem{}, false
}

func namesAndTypes(answer string) ([]experimentViewItem, error) {
	lines := strings.Split(strings.TrimSuffix(answer, "\n"), "\n")
	if len(lines) != 2 {
		return nil, fmt.Errorf("the answer is %d lines, want a line of names and a line of types: %q", len(lines), answer)
	}
	names, kinds := strings.Split(lines[0], "\t"), strings.Split(lines[1], "\t")
	if len(names) != len(kinds) || lines[0] == "" {
		return nil, fmt.Errorf("the answer gives %d names and %d types: %q", len(names), len(kinds), answer)
	}
	items := make([]experimentViewItem, len(names))
	for i := range names {
		items[i] = experimentViewItem{tabSeparatedUnescape.Replace(names[i]), tabSeparatedUnescape.Replace(kinds[i])}
	}
	return items, nil
}

func experimentViewParameters(view, definition string) ([]experimentViewItem, []string) {
	kinds := map[string]string{}
	var problems []string
	for _, match := range experimentViewParameter.FindAllStringSubmatch(definition, -1) {
		if kind, ok := kinds[match[1]]; ok && kind != match[2] {
			problems = append(problems, fmt.Sprintf("%s takes the parameter %s as %s and as %s", view, match[1], kind, match[2]))
		}
		kinds[match[1]] = match[2]
	}
	if len(kinds) == 0 {
		problems = append(problems, fmt.Sprintf("the stand-in %s takes no parameter: %q", view, definition))
	}
	items := make([]experimentViewItem, 0, len(kinds))
	for name, kind := range kinds {
		items = append(items, experimentViewItem{name, kind})
	}
	return items, problems
}

func declaredColumns(view, definition string) ([]experimentViewItem, []string) {
	at := strings.Index(definition, view)
	if at < 0 {
		return nil, []string{fmt.Sprintf("the stand-in's CREATE statement does not name %s: %q", view, definition)}
	}
	list, ok := strings.CutPrefix(strings.TrimLeft(definition[at+len(view):], " \n"), "(")
	if !ok {
		return nil, []string{fmt.Sprintf("the stand-in's CREATE statement declares no column list after %s: %q", view, definition)}
	}
	var items []experimentViewItem
	add := func(item string) {
		name, kind, _ := strings.Cut(strings.TrimSpace(item), " ")
		items = append(items, experimentViewItem{strings.Trim(name, "`"), strings.TrimSpace(kind)})
	}
	depth, start := 0, 0
	for i, r := range list {
		switch {
		case r == '(':
			depth++
		case r == ')' && depth == 0:
			add(list[start:i])
			return items, nil
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			add(list[start:i])
			start = i + 1
		}
	}
	return nil, []string{fmt.Sprintf("the stand-in's CREATE statement leaves the column list of %s open: %q", view, definition)}
}

func withoutElementNames(items []experimentViewItem) []experimentViewItem {
	unnamed := make([]experimentViewItem, len(items))
	for i, item := range items {
		unnamed[i] = experimentViewItem{item.name, unnamedTuples(item.kind)}
	}
	return unnamed
}

func unnamedTuples(kind string) string {
	var out strings.Builder
	var tuples []bool
	element := false
	for i := 0; i < len(kind); i++ {
		if element {
			element = false
			if name := tupleElementName.FindString(kind[i:]); name != "" {
				i += len(name) - 1
				continue
			}
		}
		out.WriteByte(kind[i])
		switch inTuple := len(tuples) > 0 && tuples[len(tuples)-1]; {
		case kind[i] == '(':
			tuples = append(tuples, strings.HasSuffix(kind[:i], "Tuple"))
			element = tuples[len(tuples)-1]
		case kind[i] == ')' && len(tuples) > 0:
			tuples = tuples[:len(tuples)-1]
		case kind[i] == ',' && inTuple:
			for i+1 < len(kind) && kind[i+1] == ' ' {
				i++
				out.WriteByte(' ')
			}
			element = true
		}
	}
	return out.String()
}

func experimentViewDifferences(object, other string, listed, held []experimentViewItem) []string {
	var problems []string
	kinds := func(items []experimentViewItem, who string) map[string]string {
		byName := map[string]string{}
		for _, item := range items {
			if _, ok := byName[item.name]; ok {
				problems = append(problems, fmt.Sprintf("%s holds %s %s twice", who, object, item.name))
			}
			byName[item.name] = item.kind
		}
		return byName
	}
	listedKinds, heldKinds := kinds(listed, "REFERENCE.md"), kinds(held, other)
	for _, item := range listed {
		switch kind, ok := heldKinds[item.name]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("REFERENCE.md lists %s %s (%s), which %s lacks", object, item.name, item.kind, other))
		case kind != item.kind:
			problems = append(problems, fmt.Sprintf("REFERENCE.md gives %s %s the type %s; %s has %s", object, item.name, item.kind, other, kind))
		}
	}
	for _, item := range held {
		if _, ok := listedKinds[item.name]; !ok {
			problems = append(problems, fmt.Sprintf("%s has %s %s (%s), which REFERENCE.md does not list", other, object, item.name, item.kind))
		}
	}
	shared := func(items []experimentViewItem, others map[string]string) []string {
		var names []string
		for _, item := range items {
			if _, ok := others[item.name]; ok {
				names = append(names, item.name)
			}
		}
		return names
	}
	listedOrder, heldOrder := shared(listed, heldKinds), shared(held, listedKinds)
	for i := range min(len(listedOrder), len(heldOrder)) {
		if listedOrder[i] != heldOrder[i] {
			problems = append(problems, fmt.Sprintf("%s place %d: REFERENCE.md lists %s where %s has %s", object, i+1, listedOrder[i], other, heldOrder[i]))
		}
	}
	return problems
}
