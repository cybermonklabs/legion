package evals

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDayWindowAnswersTheWindowsDaysAndTheCompareRangesDays: one read answers the day rows of
// the window and of the compare range, each row tagged with its range and holding the days of
// its range alone; with no repository named it answers the project's rows, and with one named
// that repository's rows; and a row sends its sample list only where its series' fold reads one:
// none while the series is folded by its last value (the fold a reading's eval registers it
// with), every value of its day once a register write folds it as a quantile.
func TestDayWindowAnswersTheWindowsDaysAndTheCompareRangesDays(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var rows []json.RawMessage
	for day := 1; day <= 6; day++ {
		attributes := map[string]any{}
		if day%2 == 0 {
			attributes["repo"] = "acme/web"
		}
		rows = append(rows, row(t, map[string]any{
			"series": "visits", "row_kind": "day", "row_key": fmt.Sprintf("2026-11-%02d", day), "value": float64(day * 10),
			"measured_at": at(day, 12, 0), "attributes": attributes,
		}))
	}
	written := r.write(t, "visits", alice, rows...)
	evalID := written.Definition.EvalID
	window := Range{From: at(4, 0, 0), To: at(7, 0, 0)}
	compare := Range{From: at(1, 0, 0), To: at(4, 0, 0)}

	days, err := DayWindowIn(t.Context(), r.database.Pool, []string{r.project}, r.entries(t, evalID), "", nil, window, &compare)
	if err != nil {
		t.Fatalf("read the window and the compare range: %v", err)
	}
	got := dayLabels(days)
	t.Logf("project rows: %v", got)
	want := []string{"compare 2026-11-01 10 no samples", "compare 2026-11-02 20 no samples", "compare 2026-11-03 30 no samples",
		"window 2026-11-04 40 no samples", "window 2026-11-05 50 no samples", "window 2026-11-06 60 no samples"}
	if !slices.Equal(got, want) {
		t.Errorf("the read answers %v, want %v", got, want)
	}

	repoDays, err := DayWindowIn(t.Context(), r.database.Pool, []string{r.project}, r.entries(t, evalID), "", []string{"acme/web"}, window, &compare)
	if err != nil {
		t.Fatalf("read acme/web's window and compare range: %v", err)
	}
	got = dayLabels(repoDays)
	t.Logf("acme/web rows: %v", got)
	if want := []string{"compare 2026-11-02 20 no samples", "window 2026-11-04 40 no samples", "window 2026-11-06 60 no samples"}; !slices.Equal(got, want) {
		t.Errorf("the repository's read answers %v, want %v", got, want)
	}

	windowOnly, err := DayWindowIn(t.Context(), r.database.Pool, []string{r.project}, []Entry{{Definition: Definition{EvalID: "EVAL/no-such-eval"}}}, "", nil, window, nil)
	if err != nil {
		t.Fatalf("read another eval's window: %v", err)
	}
	if len(windowOnly) != 0 {
		t.Errorf("a read of an eval with no day rows answers %v, want none", dayLabels(windowOnly))
	}

	if _, err := r.registry.Register(t.Context(), Registration{
		Project: r.project, Slug: "visits", Caller: alice, Series: []SeriesChange{{Series: "visits", Agg: Set(AggQuantile)}},
	}); err != nil {
		t.Fatalf("fold visits as a quantile: %v", err)
	}
	quantiles, err := DayWindowIn(t.Context(), r.database.Pool, []string{r.project}, r.entries(t, evalID), "", []string{"acme/web"}, window, &compare)
	if err != nil {
		t.Fatalf("read acme/web's rows of a quantile: %v", err)
	}
	got = dayLabels(quantiles)
	t.Logf("acme/web rows of a quantile: %v", got)
	if want := []string{"compare 2026-11-02 20 [20]", "window 2026-11-04 40 [40]", "window 2026-11-06 60 [60]"}; !slices.Equal(got, want) {
		t.Errorf("the rows of a series folded as a quantile answer %v, want %v", got, want)
	}
}

// TestItemsAnswersTheStandingReadingsOfOneRowKindNewestFirst: the items read answers a logged
// eval's readings of one row kind in the window, newest first, pages them by limit and offset
// with the total, and leaves a replaced reading out.
func TestItemsAnswersTheStandingReadingsOfOneRowKindNewestFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	written := r.write(t, "pr-size", alice,
		row(t, map[string]any{"series": "lines", "row_kind": "pull_request", "row_key": "acme/web#1", "value": 100, "measured_at": at(8, 9, 0)}),
		row(t, map[string]any{"series": "lines", "row_kind": "pull_request", "row_key": "acme/web#2", "value": 200, "measured_at": at(8, 10, 0)}),
		row(t, map[string]any{"series": "lines", "row_kind": "pull_request", "row_key": "acme/web#3", "value": 300, "measured_at": at(8, 11, 0)}),
		row(t, map[string]any{"series": "lines", "row_kind": "day", "row_key": "2026-11-08", "value": 600, "measured_at": at(8, 23, 0)}),
	)
	evalID := written.Definition.EvalID
	r.write(t, "pr-size", alice, row(t, map[string]any{
		"series": "lines", "row_kind": "pull_request", "row_key": "acme/web#2", "value": 250, "measured_at": at(8, 10, 0), "replaces": written.Readings[1].ID,
	}))
	window := Range{From: at(8, 0, 0), To: at(9, 0, 0)}
	first, err := ItemsIn(t.Context(), r.database.Pool, evalID, "lines", "pull_request", "", nil, window, 2, 0)
	if err != nil {
		t.Fatalf("read the first page: %v", err)
	}
	second, err := ItemsIn(t.Context(), r.database.Pool, evalID, "lines", "pull_request", "", nil, window, 2, 2)
	if err != nil {
		t.Fatalf("read the second page: %v", err)
	}
	values := func(page Page[Reading]) []float64 {
		var all []float64
		for _, reading := range page.Items {
			all = append(all, *reading.Value)
		}
		return all
	}
	t.Logf("total %d; page 1 %v; page 2 %v", first.Total, values(first), values(second))
	if first.Total != 3 || !slices.Equal(values(first), []float64{300, 250}) || !slices.Equal(values(second), []float64{100}) {
		t.Errorf("the items read answers %d in all, %v then %v, want 3, [300 250] then [100]", first.Total, values(first), values(second))
	}
}

// TestEachEvalReadsTheDayRowsOfItsOwnWriter: a logged eval's readings write and the computation
// each hold a row of one eval, series and day side by side (eval_days.writer, R3), and every read
// of an eval's rows reads its definition's writer's alone: the window read, the first day and the
// items' day rows. Logged, the eval reads the reading's row and the zero rows its write left
// after it (writeLoggedZeros), and the reading's day as its first; read as computed, the
// computation's two rows, the earlier of them its first day.
func TestEachEvalReadsTheDayRowsOfItsOwnWriter(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	evalID := r.write(t, "load", alice, row(t, map[string]any{
		"series": "load", "row_kind": "run", "row_key": "r", "value": 7, "measured_at": at(4, 9, 0),
	})).Definition.EvalID
	if _, err := r.database.Pool.Exec(t.Context(), `
		insert into eval_days (project_key, eval_id, writer, series, repo, day, listed, n, sum, built_by)
		values ($1, $2, 'computation', 'load', '', '2026-11-03', true, 3, 3, 'test'),
		       ($1, $2, 'computation', 'load', '', '2026-11-04', true, 3, 3, 'test')
	`, r.project, evalID); err != nil {
		t.Fatalf("write the computation's rows of %s: %v", evalID, err)
	}
	logged := r.entries(t, evalID)[0]
	computed := logged
	computed.Definition.Source = SourceFoldDeployFrequency
	window := Range{From: at(1, 0, 0), To: at(7, 0, 0)}
	for _, test := range []struct {
		as    string
		entry Entry
		rows  []string
		first string
	}{
		{"logged", logged, []string{"window 2026-11-04 7 no samples", "window 2026-11-05 0 no samples", "window 2026-11-06 0 no samples"}, "2026-11-04"},
		{"computed", computed, []string{"window 2026-11-03 3 no samples", "window 2026-11-04 3 no samples"}, "2026-11-03"},
	} {
		days, err := DayWindowIn(t.Context(), r.database.Pool, []string{r.project}, []Entry{test.entry}, "", nil, window, nil)
		if err != nil {
			t.Fatalf("%s: read the window: %v", test.as, err)
		}
		firsts, err := FirstDaysIn(t.Context(), r.database.Pool, []Entry{test.entry}, "")
		if err != nil {
			t.Fatalf("%s: read the first days: %v", test.as, err)
		}
		items, err := EvalDaysIn(t.Context(), r.database.Pool, test.entry.Definition, "", "", nil, window)
		if err != nil {
			t.Fatalf("%s: read the items' day rows: %v", test.as, err)
		}
		var itemDays []string
		for _, day := range items {
			itemDays = append(itemDays, fmt.Sprintf("window %s %v no samples", day.Day.Format(time.DateOnly), *day.Sum))
		}
		slices.Sort(itemDays)
		first := firsts[evalID]["load"].Format(time.DateOnly)
		t.Logf("%s: the window reads %v, the items %v, the first day %s", test.as, dayLabels(days), itemDays, first)
		if !slices.Equal(dayLabels(days), test.rows) || !slices.Equal(itemDays, test.rows) || first != test.first {
			t.Errorf("%s: the window reads %v, the items %v and the first day is %s; want %v and %s", test.as, dayLabels(days), itemDays, first, test.rows, test.first)
		}
	}
}

func TestTheItemsDayOfTheDefaultRepositoryCombinesItsParts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, pool := t.Context(), r.database.Pool
	const repo = "acme/web"
	day := at(4, 0, 0)
	definition := Definition{ProjectKey: r.project, EvalID: EvalID(r.project, SlugLegionWorkTime), Source: SourceFoldWorkTime}
	if _, err := pool.Exec(ctx, `insert into eval_days_defaults (project_key, repo) values ($1, $2)`, r.project, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into eval_days (project_key, eval_id, series, repo, day, listed, n, sum, built_by)
		values ($1, $2, 'hours', $3, $5, true, 1, 4, 'test'),
		       ($1, $2, 'hours', $4, $5, true, 2, 7, 'test'),
		       ($1, $2, 'hours', 'acme/api', $5, true, 1, 20, 'test')
	`, r.project, definition.EvalID, repo, legionfacts.DefaultRepo, day); err != nil {
		t.Fatal(err)
	}
	days, err := EvalDaysIn(ctx, pool, definition, "", "", []string{repo, "acme/api"}, Range{From: day, To: day.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range days {
		got = append(got, fmt.Sprintf("%s: n=%d sum=%s", row.Repo, row.N, showValue(row.Sum)))
	}
	if want := []string{"acme/api: n=1 sum=20", "acme/web: n=3 sum=11"}; !slices.Equal(got, want) {
		t.Errorf("items day rows = %v, want %v", got, want)
	}
}

func TestItemsDayRowsSendSamplesOnlyForPRCIJobs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, pool := t.Context(), r.database.Pool
	const repo = "acme/web"
	day := at(4, 0, 0)
	definition := Definition{ProjectKey: r.project, EvalID: EvalID(r.project, SlugPRCI), Slug: SlugPRCI, Source: SourceFoldTiming}
	const job = measures.JobSeriesPrefix + "lint"
	if _, err := pool.Exec(ctx, `
		insert into eval_days (project_key, eval_id, deploy_repo, series, repo, day, listed, n, samples, built_by)
		values ($1, $2, $3, 'minutes', '', $4, true, 1, '{9}', 'test'),
		       ($1, $2, $3, $5, '', $4, false, 2, '{2,6}', 'test')
	`, r.project, definition.EvalID, repo, day, job); err != nil {
		t.Fatal(err)
	}
	days, err := EvalDaysIn(ctx, pool, definition, repo, "", nil, Range{From: day, To: day.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 {
		t.Fatalf("items read %d day rows, want both headline and job", len(days))
	}
	for _, row := range days {
		if row.Series == job {
			row.DayPart.Series = measures.SeriesMinutes
			cell := measures.FoldTiming([]measures.DayPart{row.DayPart})
			if cell.MedianMinutes == nil || *cell.MedianMinutes != 4 {
				t.Errorf("job median = %s, want 4", showValue(cell.MedianMinutes))
			}
		} else if row.Samples != nil {
			t.Errorf("%s day sent its samples %v, want none", row.Series, row.Samples)
		}
	}
}

func TestALargeRegistryReadBoundsItsSeriesStatements(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	definitions := make([]Definition, 600)
	for i := range definitions {
		slug := fmt.Sprintf("eval-%03d-", i) + strings.Repeat("x", 500)
		definitions[i] = Definition{EvalID: EvalID(r.project, slug), Slug: slug}
	}
	for _, i := range []int{0, len(definitions) - 1} {
		r.write(t, definitions[i].Slug, alice, row(t, map[string]any{
			"series": "minutes", "row_kind": "run", "row_key": "one", "value": 1, "measured_at": at(3, 9, 0),
		}))
	}
	trace := &sentStatements{}
	pool := storetest.TracedStore(t, r.database, trace).Pool
	entries, err := entriesOf(t.Context(), pool, definitions, r.project)
	if err != nil {
		t.Fatal(err)
	}
	for i, definition := range definitions {
		if entries[i].Definition.EvalID != definition.EvalID {
			t.Errorf("entry %d = %q, want %q", i, entries[i].Definition.EvalID, definition.EvalID)
		}
	}
	for _, i := range []int{0, len(definitions) - 1} {
		if series := entries[i].Series; len(series) != 1 || series[0].Series != "minutes" {
			t.Errorf("entry %d has series %v, want minutes", i, series)
		}
	}
	sent := r.measured(t, trace.take())
	largest, _ := largestStatement(sent)
	if len(sent) < 2 || largest > 256<<10 {
		t.Errorf("series read sent %d statements, the largest's parameters %d bytes; want several, each's parameters within 256 KiB", len(sent), largest)
	}
}

func TestStoredReposProbesOneIndexEntryPerRepository(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, pool := t.Context(), r.database.Pool
	const repositories, days = 80, 128
	if _, err := pool.Exec(ctx, `
		insert into eval_days (project_key, eval_id, series, repo, day, listed, n, sum, built_by)
		select $1, $2, 'minutes', 'Acme/Repo-' || r, $3::date + d, true, 1, 1, 'test'
		from generate_series(1, $4::int) r cross join generate_series(0, $5::int - 1) d
	`, r.project, EvalID(r.project, SlugPROpenToMerge), at(4, 0, 0), repositories, days); err != nil {
		t.Fatal(err)
	}
	// Index-only probes need the visibility map, not a heap fetch to confirm each next key.
	testwait.UntilPolling(t, 100*time.Millisecond, "all fixture day pages visible", func() (int, bool) {
		if _, err := pool.Exec(ctx, `vacuum (freeze, analyze) eval_days`); err != nil {
			t.Fatal(err)
		}
		var pages, visible int
		if err := pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'eval_days'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatal(err)
		}
		return pages - visible, pages > 0 && pages == visible
	})
	trace := &sentStatements{}
	traced := storetest.TracedStore(t, r.database, trace).Pool
	projects := []string{r.project}
	if got, err := StoredRepos(ctx, traced, projects, nil); got != nil || err != nil || len(trace.take()) != 0 {
		t.Fatalf("resolve an unfiltered read: %v, %v; want no names and no statement", got, err)
	}
	got, err := StoredRepos(ctx, traced, projects, []string{"acme/repo-3"})
	if err != nil || !slices.Equal(got, []string{"Acme/Repo-3"}) {
		t.Fatalf("resolve acme/repo-3: %v, %v; want Acme/Repo-3", got, err)
	}
	sent := trace.take()
	if len(sent) != 1 {
		t.Fatalf("resolving one name among %d sent %d statements, want one", repositories, len(sent))
	}
	plan, _ := explaintest.AnalyzedPlan(t, ctx, pool, sent[0].SQL, sent[0].Args...)
	probes, visited, heap := 0.0, 0.0, 0.0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "eval_days" {
			continue
		}
		if node.Type != "Index Only Scan" || node.Index != "eval_days_window" {
			t.Errorf("resolver reads days outside the window index:\n%s", explaintest.Outline(t, plan))
		}
		probes += node.Loops
		visited += (node.Rows + node.RowsRemovedByFilter) * node.Loops
		heap += node.HeapFetches
	}
	if probes == 0 || probes > repositories+1 || visited > repositories+1 || heap != 0 {
		t.Errorf("resolver used %.0f probes, saw %.0f index entries and fetched %.0f heap rows; want at most one entry per repository and no heap rows\n%s",
			probes, visited, heap, explaintest.Outline(t, plan))
	}
	t.Logf("one statement: %.0f probes, %.0f index entries, %.0f heap fetches for %d repositories and %d day rows", probes, visited, heap, repositories, repositories*days)
}

// dayLabels names each day row by its range, day, sum and sample list, sorted.
func dayLabels(days []WindowRow) []string {
	labels := make([]string, len(days))
	for index, day := range days {
		samples := "no samples"
		if day.Part.Samples != nil {
			samples = fmt.Sprint(day.Part.Samples)
		}
		labels[index] = fmt.Sprintf("%s %s %v %s", day.Range, day.Part.Day.Format(time.DateOnly), *day.Part.Sum, samples)
	}
	sort.Strings(labels)
	return labels
}
