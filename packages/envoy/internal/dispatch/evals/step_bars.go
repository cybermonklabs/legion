package evals

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/seriescut"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// The bars of the roles a deployment defines (dispatch://INFRA-2918). Beside its seven bars,
// legion-phase-time folds a bar for each role the deployment defines whose step a finished issue
// worked (metrics.barsOf), and its day builder writes that role's rows on each day an issue of
// the cut that worked the step finished (metrics.PhaseTimeDay). The role is the deployment's word,
// so no catalogue names its series: the Legion day write registers them, the role's series in each
// cut, in the transaction that writes the first row naming the role (registerStepBars), each as
// the seven bars' series are (stepBar). So every stored day row names a series of its eval, every
// read states the role's bar beside the seven, and the seed keeps it (catalogueEntry.keeps).
//
// The registration is held to the series an eval holds (MaxEvalSeries), as a readings write's is:
// one that would pass it is refused and logged with its reason (StepBarsRefusedLine), and the rows
// are written still, so a read folds the role's hours into the eval's idle share and states no
// bar of them, and the log says why.

// isStepBar reports whether name, a series of legion-phase-time, is the bar of a role the
// deployment defines in one of its cuts (seriescut.SplitCutSeries): a role of an issue
// (legionclaim.IsRole) that names none of the seven bars (phaseTimeBars). The bar a step no read
// named the role of stands on (metrics.barsOf's role "") is none, since a series has a name.
func isStepBar(name string) bool {
	role, _ := seriescut.SplitCutSeries(name)
	return legionclaim.IsRole(role) && !slices.Contains(phaseTimeBars, role)
}

// stepBar is the first version of series name of evalID, the bar of a role the deployment defines
// in one cut: a listed headline series of hours folded as a quantile, as each of the seven bars'
// series is (perRole).
func stepBar(evalID, name string) Series {
	series := perRole(name)[0]
	series.EvalID, series.Version = evalID, 1
	return series
}

// StepBarsRefusedLine is the log line, at WARN, of a registration of the bars of roles the
// deployment defines (registerStepBars) that would leave legion-phase-time holding more than
// MaxEvalSeries series: the write registers none of them, logs the eval, the series it would have
// registered, the code (CodeSeriesLimit) and the reason, and writes its day rows still.
const StepBarsRefusedLine = "dispatch: legion-phase-time holds as many series as an eval holds, so the bars of the roles the deployment defines that its day rows name are not registered, and no read states them"

// registerStepBars registers, in tx, before tx writes the rows of days, each series of the bar of
// a role the deployment defines that a row of legion-phase-time among them names and its eval does
// not hold: for each such role, its series in each cut (seriescut.Cuts), each version 1 of stepBar,
// so a role whose step only children worked has its roots cut too, as every Legion series has its
// three. It sends no statement where no row names such a bar, which is every day of a deployment
// that defines no role. It reads which of those series the evals hold first, with no lock, and
// takes the locks of the evals that lack one (lockEvals) only then, and reads each eval's series
// again under its lock, as the readings write registers a series it lacks (registerMissing). An eval
// whose registration would leave it holding more than MaxEvalSeries series, counted under that
// lock, registers none of them: the refusal is logged (StepBarsRefusedLine), and the caller writes
// its rows still.
func registerStepBars(ctx context.Context, tx pgx.Tx, days []ProjectDay) error {
	roles := map[string][]string{}
	for _, day := range days {
		for _, row := range day.Rows {
			if slugOf(row.ProjectKey, row.EvalID) != SlugLegionPhaseTime || !isStepBar(row.Series) {
				continue
			}
			if role, _ := seriescut.SplitCutSeries(row.Series); !slices.Contains(roles[row.EvalID], role) {
				roles[row.EvalID] = append(roles[row.EvalID], role)
			}
		}
	}
	if len(roles) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(roles))
	wanted := make(map[string][]string, len(roles))
	var names []string
	for _, evalID := range ids {
		slices.Sort(roles[evalID])
		for _, role := range roles[evalID] {
			for _, cut := range seriescut.Cuts {
				name := seriescut.CutSeries(role, cut)
				wanted[evalID] = append(wanted[evalID], name)
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
	}
	rows, err := tx.Query(ctx, `select distinct eval_id, series from eval_series where eval_id = any($1) and series = any($2)`, ids, names)
	if err != nil {
		return fmt.Errorf("read the bars of roles the deployment defines that %v hold: %w", ids, err)
	}
	held := map[string]map[string]bool{}
	var heldEval, heldSeries string
	if _, err := pgx.ForEachRow(rows, []any{&heldEval, &heldSeries}, func() error {
		if held[heldEval] == nil {
			held[heldEval] = map[string]bool{}
		}
		held[heldEval][heldSeries] = true
		return nil
	}); err != nil {
		return fmt.Errorf("read the bars of roles the deployment defines that %v hold: %w", ids, err)
	}
	lacking := slices.DeleteFunc(ids, func(evalID string) bool {
		return !slices.ContainsFunc(wanted[evalID], func(name string) bool { return !held[evalID][name] })
	})
	if len(lacking) == 0 {
		return nil
	}
	if err := lockEvals(ctx, tx, lacking); err != nil {
		return err
	}
	for _, evalID := range lacking {
		current, err := currentSeries(ctx, tx, evalID)
		if err != nil {
			return err
		}
		var missing []Series
		var missingNames []string
		for _, name := range wanted[evalID] {
			if _, has := current[name]; !has {
				missing = append(missing, stepBar(evalID, name))
				missingNames = append(missingNames, name)
			}
		}
		if index, count, total := seriesPastLimit(current, len(missing), func(at int) string { return missingNames[at] }); index >= 0 {
			slog.Warn(StepBarsRefusedLine, "eval", evalID, "series", missingNames, "code", CodeSeriesLimit,
				"reason", seriesLimitReason(evalID, missingNames[index], count, total))
			continue
		}
		for _, one := range missing {
			_, inserted, err := insertSeries(ctx, tx, one)
			if err != nil {
				return err
			}
			if !inserted {
				return fmt.Errorf("series %s of %s was registered by a write that holds no lock of the eval", one.Series, evalID)
			}
		}
	}
	return nil
}

// stepBarFirstDays sets, in firsts (FirstDaysIn's answer, by eval id and then by series), the
// first day of each bar of a role the deployment defines that a legion-phase-time of entries
// holds a day row of to its cut's no-role bar's, where that is earlier: the eval's first input day
// in the cut, since every finished issue's day builds the no-role bar (metrics.PhaseTimeDay). A
// day builds no part of a role's bar where no issue of the cut worked its step, and the fold pads
// the bar's samples with a zero for each finished issue of the cut it holds none of
// (metrics.FoldPhaseTime), so a range that starts before the bar's first row still folds it over
// every finished issue, as main's metrics do. Read from that row on, a range that started before
// it would read the bar "no data", and the bars the range states would leave the role's hours out.
func stepBarFirstDays(entries []Entry, firsts map[string]map[string]time.Time) {
	for _, entry := range entries {
		if entry.Definition.Slug != SlugLegionPhaseTime || !entry.Definition.Computed() {
			continue
		}
		held := firsts[entry.Definition.EvalID]
		for series, first := range held {
			if !isStepBar(series) {
				continue
			}
			_, cut := seriescut.SplitCutSeries(series)
			if noRole, found := held[seriescut.CutSeries(phaseTimeNoRole, cut)]; found && noRole.Before(first) {
				held[series] = noRole
			}
		}
	}
}
