package evals

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/seriescut"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/logtest"
)

// stepHistoryDays writes into r's database a Legion history of project whose implemented children
// each stand at a step of `checker`, a role the deployment defines, for their last two hours
// (legionseed.Spec.DeploymentStep), with its facts and filings stored as the facts consumer stores
// them, and answers each of its days that holds a Legion row, as the refresher builds it
// (LegionDay.Rows).
func stepHistoryDays(t *testing.T, r rig, project string, now time.Time) []ProjectDay {
	t.Helper()
	ctx, pool := t.Context(), r.database.Pool
	history := legiontest.Seed(t, pool, legionseed.Spec{Project: project, Trees: 2, Now: now, DeploymentStep: true})
	rows, filings, err := legionfacts.ComputeProject(ctx, pool, project, now)
	if err != nil {
		t.Fatalf("compute the facts of %s: %v", project, err)
	}
	if _, err := legionfacts.WriteProject(ctx, pool, legionfacts.ProjectWrite{Project: project, Rows: rows, Whole: true}); err != nil {
		t.Fatalf("write the facts of %s: %v", project, err)
	}
	if err := legionfacts.WriteFilings(ctx, pool, legionfacts.FilingsWrite{Project: project, Filings: filings, Whole: true}); err != nil {
		t.Fatalf("write the filings of %s: %v", project, err)
	}
	since, err := r.registry.ReadLegionSince(ctx, project)
	if err != nil {
		t.Fatalf("read the first observations of %s: %v", project, err)
	}
	var days []ProjectDay
	for day := measures.Midnight(history.From); day.Before(now); day = day.AddDate(0, 0, 1) {
		read, err := r.registry.ReadLegionDay(ctx, project, day)
		if err != nil {
			t.Fatalf("read the Legion day %s of %s: %v", day.Format(time.DateOnly), project, err)
		}
		if built := read.Rows(since); len(built.Rows) > 0 {
			days = append(days, built)
		}
	}
	return days
}

// TestIsStepBarTellsARoleTheDeploymentDefinesFromTheSevenBars: a series of legion-phase-time is
// the bar of a role the deployment defines, in any of its cuts, where its name before the cut is a
// role of an issue (legionclaim.IsRole) and none of the seven bars'; the seven are not, nor is the
// bar a step no read named the role of stands on (metrics.barsOf's role ""), whose series has no
// name in the all cut.
func TestIsStepBarTellsARoleTheDeploymentDefinesFromTheSevenBars(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"checker": true, "checker:roots": true, "checker:children": true, "design-review": true,
		"implementer": false, "reviewer:children": false, "no_role": false, "no_role:roots": false,
		"": false, ":children": false, "controller": false, "Checker": false,
	} {
		if got := isStepBar(name); got != want {
			t.Errorf("isStepBar(%q) = %t, want %t", name, got, want)
		}
	}
}

// TestTheSeedKeepsTheBarsOfARoleTheDeploymentDefinesListed: a seed of legion-phase-time leaves the
// bar of a role the deployment defines that its day write registered (stepBar) as it stands, in
// each cut, though the catalogue states no such series (catalogueEntry.keeps), where it unlists a
// listed series the catalogue does not state that is no such bar; and a seed of another eval
// unlists a listed series of that name, which only legion-phase-time's builder writes.
func TestTheSeedKeepsTheBarsOfARoleTheDeploymentDefinesListed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		slug     string
		unlisted []string
	}{
		{SlugLegionPhaseTime, []string{"stray_series"}},
		{SlugLegionIdleTime, []string{"checker", "checker:children", "checker:roots", "stray_series"}},
	} {
		entry := entryOf(t, test.slug)
		id := EvalID("EVAL", test.slug)
		current, seeded := map[string]Series{}, map[string]Series{}
		for _, series := range entry.series {
			series.EvalID, series.Version = id, 1
			current[series.Series], seeded[series.Series] = series, series
		}
		for _, cut := range seriescut.Cuts {
			bar := stepBar(id, seriescut.CutSeries("checker", cut))
			current[bar.Series] = bar
		}
		stray := stepBar(id, "stray_series")
		current[stray.Series] = stray
		var unlisted []string
		for _, write := range seriesToWrite(id, entry, current, seeded) {
			if write.Listed || write.Version != 2 {
				t.Errorf("%s: the seed writes version %d of %s listed %t, want only the next version of a series it unlists", test.slug, write.Version, write.Series, write.Listed)
			}
			unlisted = append(unlisted, write.Series)
		}
		slices.Sort(unlisted)
		if !slices.Equal(unlisted, test.unlisted) {
			t.Errorf("%s: the seed unlists %v, want %v", test.slug, unlisted, test.unlisted)
		}
	}
}

// TestARoleBarPastTheSeriesBoundIsRefusedLoggedAndItsRowsWritten (dispatch://INFRA-2918): a Legion
// day write whose rows name the bar of a role the deployment defines registers the role's series
// in each cut only where legion-phase-time then holds at most MaxEvalSeries series. With room for
// two, the write registers none, logs StepBarsRefusedLine with the code and the reason naming the
// bound, answers no error and writes the rows; with room for three, the same write registers the
// three, each as the seven bars' series are, and logs nothing.
//
// Serial: it reads what the refresher logs on the process's default logger (logtest.SetDefault).
func TestARoleBarPastTheSeriesBoundIsRefusedLoggedAndItsRowsWritten(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	id := EvalID(r.project, SlugLegionPhaseTime)
	seeded := r.count(t, `select count(*) from eval_series_current where eval_id = $1`, id)
	if _, err := r.database.Pool.Exec(ctx, `
		insert into eval_series (eval_id, series, version, role, agg, listed)
		select $1, 'filler-' || n, 1, 'control', 'last', false from generate_series(1, $2::int) n
	`, id, MaxEvalSeries-2-seeded); err != nil {
		t.Fatalf("fill %s to %d series: %v", id, MaxEvalSeries-2, err)
	}
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	day := at(3, 0, 0)
	write := func() {
		t.Helper()
		rows := []DayRow{
			{ProjectKey: r.project, EvalID: id, Listed: true, DayPart: measures.SamplesPart(day, "checker", []float64{2, 0}, nil)},
			{ProjectKey: r.project, EvalID: id, Listed: true, DayPart: measures.SamplesPart(day, "checker:children", []float64{2}, nil)},
		}
		if err := r.registry.writeProjectDays(ctx, legionFamily, []ProjectDay{{Project: r.project, Day: day, Rows: rows}}, testBuild, false); err != nil {
			t.Fatalf("write the checker's rows of %s: %v", day.Format(time.DateOnly), err)
		}
	}
	registered := func() int {
		return r.count(t, `select count(*) from eval_series where eval_id = $1 and starts_with(series, 'checker')`, id)
	}
	refusals := func() []map[string]any {
		var lines []map[string]any
		for _, line := range logtest.JSONLines(t, logs.String()) {
			if line["msg"] == StepBarsRefusedLine && line["eval"] == id {
				lines = append(lines, line)
			}
		}
		return lines
	}

	write()
	if held := registered(); held != 0 {
		t.Errorf("a write past the bound registered %d of the checker's series, want none", held)
	}
	if rows := r.count(t, `select count(*) from eval_days where eval_id = $1 and starts_with(series, 'checker')`, id); rows != 2 {
		t.Errorf("a write past the bound wrote %d of the checker's 2 rows, want both", rows)
	}
	logged := refusals()
	if len(logged) != 1 || logged[0]["level"] != "WARN" || logged[0]["code"] != CodeSeriesLimit ||
		!strings.Contains(fmt.Sprint(logged[0]["reason"]), fmt.Sprintf("at most %d series", MaxEvalSeries)) {
		t.Fatalf("a write past the bound logged %v, want one WARN line of %s with its code and its reason naming the bound", logged, StepBarsRefusedLine)
	}
	t.Logf("the refusal logged: %v", logged[0])

	if _, err := r.database.Pool.Exec(ctx, `delete from eval_series where eval_id = $1 and series = 'filler-1'`, id); err != nil {
		t.Fatalf("make room for a third series of %s: %v", id, err)
	}
	write()
	for _, cut := range seriescut.Cuts {
		name := seriescut.CutSeries("checker", cut)
		got, err := scanSeries(r.database.Pool.QueryRow(ctx, `select `+seriesColumns+` from eval_series_current where eval_id = $1 and series = $2`, id, name))
		if err != nil {
			t.Errorf("with room for three, %s holds no series %s: %v", id, name, err)
			continue
		}
		if want := stepBar(id, name); got.Version != 1 || !got.SeriesComputation.same(want.SeriesComputation) {
			t.Errorf("with room for three, %s holds %s at version %d as %+v, want version 1 as %+v", id, name, got.Version, got.SeriesComputation, want.SeriesComputation)
		}
	}
	if again := refusals(); len(again) != 1 {
		t.Errorf("a write with room for the checker's three series logged %d refusals in all, want the first write's alone", len(again))
	}
}
