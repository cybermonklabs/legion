package pmdoc

import (
	"fmt"
	"math"
)

// countedMargin leaves room for changes in work without losing the floor that proves the
// counters saw the input or the ceiling that catches expensive work at both sizes.
const countedMargin = 4

// countedWrap is where a count-mode coverage counter, 32 bits, wraps: past it a block's reading is a
// remainder, which can read as any growth.
const countedWrap = 1 << 32

// countedStatementRun holds a child's statement total before any baseline is subtracted.
type countedStatementRun struct {
	units      int
	statements uint64
}

// countedStatementDifferences subtracts both baselines after checking that neither subtraction
// can wrap. A nil none means the leaf only measures the operation. Otherwise withPreparation
// includes the statements spent building the input, even if the difference is zero.
func countedStatementDifferences(name string, size int, none *countedStatementRun, prepared, whole countedStatementRun) (operation, withPreparation uint64, err error) {
	if none != nil {
		if none.statements == 0 {
			return 0, 0, fmt.Errorf("%s at size %d: the none baseline counted no statements", name, size)
		}
		if whole.statements < none.statements {
			return 0, 0, fmt.Errorf("%s at size %d: the whole run counted %d statements, fewer than the none baseline's %d", name, size, whole.statements, none.statements)
		}
	}
	if prepared.units != whole.units {
		return 0, 0, fmt.Errorf("%s at size %d: the prepare-only run holds %d units and the whole run holds %d", name, size, prepared.units, whole.units)
	}
	if whole.statements < prepared.statements {
		return 0, 0, fmt.Errorf("%s at size %d: the whole run counted %d statements, fewer than the prepare-only run's %d", name, size, whole.statements, prepared.statements)
	}
	if none != nil {
		withPreparation = whole.statements - none.statements
	}
	return whole.statements - prepared.statements, withPreparation, nil
}

// countedReading records a floor from past and ceilings on statements and bytes per
// added builder unit. The other ceilings use the larger count per unit across the
// two sizes, except that nested directives use the full body's count per character
// for statements. A zero stage reading records no work in that stage.
//
// Each target carries the floor from the counted row this leaf replaces: the smallest coefficient c
// of added work c·n² that fails that row at that row's sizes. A leaf whose replaced row was timed,
// or that replaces no row, uses u/2, where u is the number of body characters in one unit. This
// models rereading or copying the rest of the input at each unit, at one statement or one byte per
// character. Never raise a target.
//
// With n₁ and n₂ the two sizes in builder units, set:
//
//	pastMost = past · (1 + rs), where rs = min(0.9 · targetC · (n₁ + n₂) / past, 3)
//	bytesPastMost = b · (1 + rb), where rb = min(0.8 · bytesTargetC · (n₁ + n₂) / b, 3)
//
// past measures operation-only statements per added unit. b is the median counted-build bytes
// per added unit across clean runs. Only where the growth bound alone fails its target
// can the ceiling leave less room than the formula gives. In that case, leave at least 10%
// room for statements and five times the largest difference in bytes per added unit across
// clean runs for bytes.
type countedReading struct {
	past, most              float64
	searchedMost, scanMost  float64
	pastMost, bytesPastMost float64
	targetC, bytesTargetC   float64
}

// recordLine formats a reading so a run can supply the exact values to record for its leaf.
// The ceilings per added unit are not measured readings, so it leaves them out.
func (r countedReading) recordLine() string {
	return fmt.Sprintf("reading to record: {past: %g, most: %g, searchedMost: %g, scanMost: %g}",
		r.past, r.most, r.searchedMost, r.scanMost)
}

// countedLeaf names the builder unit and the bounds the leaf applies. A heavy body also measures
// statements with preparation and allocation in the invoking build.
type countedLeaf struct {
	name, unit         string
	reading            countedReading
	heavyBody          bool
	fixedSize          bool
	ceilingAtFullBody  bool
	perCharacterGrowth bool
}

// countedSample keeps the builder's size apart from the body's length and the two builds' counts
// apart. Searched bytes sum ParseWork and RenderWork; scan bytes count ScanWork alone. Only the
// counted build counts standard-library search bytes and builtin work on the measured goroutine:
// internal/bytealg's searches and comparisons, SHA-256's blocks, copy, append, equality, clear,
// and map groups, slots, calls and hashed key bytes. Standard-library statements are process-wide
// growth of countedStdPackages during the whole child's operation window. busiest is the raw
// block count that ran most in either child's exit profile, preparation included.
type countedSample struct {
	units, characters           int
	operation, withPreparation  uint64
	countedBytes, invokingBytes uint64
	searchedBytes, scanBytes    uint64
	stdBytes, stdStatements     uint64
	moved, compared, cleared    uint64
	mapSteps, mapHashed         uint64
	spawned                     uint64
	busiest                     uint64
	busiestBlock                string
	operationByModule           map[string]uint64
	updateItems                 uint64
	walks                       *countedSample
}

// countedVerdict returns one diagnostic per broken bound and the readings. A fixed budget
// measures only the cap. Growth leaves judge the three search stages and the standard library's
// statements separately; the standard library's and the builtins' stages by their growth alone,
// since no leaf records a ceiling for them.
func countedVerdict(leaf countedLeaf, samples [2]countedSample) (failures []string, readings string) {
	small, large := samples[0], samples[1]
	measured := samples[:]
	if leaf.fixedSize {
		measured = measured[:1]
	}
	for _, sample := range measured {
		readings += fmt.Sprintf("%d %ss (%d body characters): %d operation-only statements, %d bytes allocated in the counted build, "+
			"%d searched bytes, %d scan bytes, %d standard-library search bytes, %d standard-library statements, "+
			"%d bytes moved, %d bytes compared, %d bytes cleared, %d map steps, %d map hashed bytes, busiest block %q ran %d times; ",
			sample.units, leaf.unit, sample.characters, sample.operation, sample.countedBytes, sample.searchedBytes, sample.scanBytes,
			sample.stdBytes, sample.stdStatements, sample.moved, sample.compared, sample.cleared, sample.mapSteps, sample.mapHashed,
			sample.busiestBlock, sample.busiest)
		if len(sample.operationByModule) != 0 {
			readings += fmt.Sprintf("operation-only statements by module: %v; ", sample.operationByModule)
		}
		if leaf.heavyBody {
			readings += fmt.Sprintf("%d statements with preparation, %d bytes allocated in the invoking build; ",
				sample.withPreparation, sample.invokingBytes)
		}
	}
	readings = leaf.name + ": " + readings
	for _, sample := range measured {
		if sample.spawned != 0 {
			failures = append(failures, fmt.Sprintf("%s: the operation at %d %ss started %d goroutines, whose work the counted build credits to no measured goroutine",
				leaf.name, sample.units, leaf.unit, sample.spawned))
		}
	}
	if len(failures) != 0 {
		return failures, readings
	}
	if leaf.fixedSize {
		return countedFixedBudget(leaf, small, readings)
	}
	if small.units <= 0 || large.units <= small.units {
		return []string{fmt.Sprintf("%s: the builder sizes must be positive and increasing, got %d and %d", leaf.name, small.units, large.units)}, readings
	}
	if leaf.heavyBody || leaf.perCharacterGrowth || leaf.ceilingAtFullBody {
		if small.characters <= 0 || large.characters <= small.characters {
			return []string{fmt.Sprintf("%s: the body lengths must be positive and increasing, got %d and %d", leaf.name, small.characters, large.characters)}, readings
		}
	}
	units := [2]int{small.units, large.units}
	unit, slack := leaf.unit, float64(linearSlack)
	if leaf.perCharacterGrowth {
		units = [2]int{small.characters, large.characters}
		unit, slack = "body character", growthPerCharacter
	}
	growth := float64(units[1]) / float64(units[0])
	limit := slack * growth
	checkGrowth := func(what string, before, after uint64, allowNone bool) {
		if allowNone && before == 0 && after == 0 {
			return
		}
		if before == 0 {
			failures = append(failures, fmt.Sprintf("%s: counted no %s at %d %ss and %d at %d %ss: it is not linear in its %ss",
				leaf.name, what, units[0], unit, after, units[1], unit, unit))
		} else if ratio := float64(after) / float64(before); ratio > limit {
			failures = append(failures, fmt.Sprintf("%s: %s grow from %d to %d, %.2f times over %.2f times the %ss, more than %.2f: it is not linear in its %ss",
				leaf.name, what, before, after, ratio, growth, unit, limit, unit))
		}
	}
	checkNondecreasing := func(what string, before, after uint64) {
		if after < before {
			failures = append(failures, fmt.Sprintf("%s: %s fall from %d to %d: work that shrinks as the input grows is a coverage counter that wrapped",
				leaf.name, what, before, after))
		}
	}
	checkNondecreasing("operation-only statements", small.operation, large.operation)
	checkGrowth("operation-only statements", small.operation, large.operation, false)
	checkGrowth("counted build bytes allocated", small.countedBytes, large.countedBytes, false)
	if leaf.heavyBody {
		checkNondecreasing("statements with preparation", small.withPreparation, large.withPreparation)
		checkGrowth("statements with preparation", small.withPreparation, large.withPreparation, false)
		checkGrowth("invoking build bytes allocated", small.invokingBytes, large.invokingBytes, false)
	}

	// The floor and added-unit ceilings use builder units even when the other bounds use body characters.
	addedUnits := float64(large.units - small.units)
	costPerAddedUnit := func(before, after uint64) float64 {
		if after < before {
			return -float64(before-after) / addedUnits
		}
		return float64(after-before) / addedUnits
	}
	past := costPerAddedUnit(small.operation, large.operation)
	ceilingUnits, ceilingUnit := units, unit
	if leaf.ceilingAtFullBody {
		ceilingUnits, ceilingUnit = [2]int{small.characters, large.characters}, "body character"
	}
	perUnit := func(count uint64, i int) float64 { return float64(count) / float64(ceilingUnits[i]) }
	reading := countedReading{
		past:         past,
		most:         max(perUnit(small.operation, 0), perUnit(large.operation, 1)),
		searchedMost: max(perUnit(small.searchedBytes, 0), perUnit(large.searchedBytes, 1)),
		scanMost:     max(perUnit(small.scanBytes, 0), perUnit(large.scanBytes, 1)),
	}
	if leaf.ceilingAtFullBody {
		reading.most = perUnit(large.operation, 1)
	}
	bytesPast := costPerAddedUnit(small.countedBytes, large.countedBytes)
	record := reading.recordLine()
	readings += fmt.Sprintf("%.2f times the %ss (growth at most %.2f); each added %s costs %g counted build bytes allocated; %s",
		growth, unit, limit, leaf.unit, bytesPast, record)
	if leaf.reading.past <= 0 || leaf.reading.most <= 0 {
		failures = append(failures, fmt.Sprintf("%s: no reading is recorded; %s", leaf.name, record))
	}
	if floor := leaf.reading.past / countedMargin; past < floor {
		failures = append(failures, fmt.Sprintf("%s: each %s past %d costs %.2f operation-only statements, fewer than %.2f: the counters did not see the operation read every %s",
			leaf.name, leaf.unit, small.units, past, floor, leaf.unit))
	}
	if leaf.reading.pastMost <= 0 || leaf.reading.bytesPastMost <= 0 {
		failures = append(failures, fmt.Sprintf("%s: no ceiling is recorded; measured past: %g operation-only statements and bytesPast: %g counted build bytes allocated per added %s",
			leaf.name, past, bytesPast, leaf.unit))
	}
	if leaf.reading.targetC <= 0 || leaf.reading.bytesTargetC <= 0 {
		failures = append(failures, fmt.Sprintf("%s: no target is recorded; measured past: %g operation-only statements and bytesPast: %g counted build bytes allocated per added %s",
			leaf.name, past, bytesPast, leaf.unit))
	}
	checkAddedCeiling := func(what string, measured, ceiling float64) {
		if ceiling > 0 && measured > ceiling {
			failures = append(failures, fmt.Sprintf("%s: each %s past %d costs %.2f %s, more than the ceiling of %.2f: the work of each added %s grew, as work that grows faster than its input does",
				leaf.name, leaf.unit, small.units, measured, what, ceiling, leaf.unit))
		}
	}
	checkAddedCeiling("operation-only statements", past, leaf.reading.pastMost)
	checkAddedCeiling("counted build bytes allocated", bytesPast, leaf.reading.bytesPastMost)
	statements, bytes := countedQuadraticSensitivity(leaf, samples, limit, ceilingUnits)
	checkTarget := func(what string, c, target float64) {
		if target > 0 && c > target {
			sizeSum := float64(small.units) + float64(large.units)
			pastMost := past * (1 + min(0.9*leaf.reading.targetC*sizeSum/past, 3))
			bytesPastMost := bytesPast * (1 + min(0.8*leaf.reading.bytesTargetC*sizeSum/bytesPast, 3))
			failures = append(failures, fmt.Sprintf("%s: adding c·%s² %s fails from c = %g, above the target %g. "+
				"Reset pastMost and bytesPastMost from the measured past and bytes per added unit using the rule on countedReading. "+
				"For this run the formula gives pastMost = %g and bytesPastMost = %g.",
				leaf.name, leaf.unit, what, c, target, pastMost, bytesPastMost))
		}
	}
	checkTarget("operation-only statements", statements, leaf.reading.targetC)
	checkTarget("counted build bytes allocated", bytes, leaf.reading.bytesTargetC)
	formatC := func(c float64) string {
		if math.IsInf(c, 1) {
			return "none"
		}
		return fmt.Sprintf("%.4g", c)
	}
	readings += fmt.Sprintf("; an added c·%s² operation-only statements fails it from c = %s; an added c·%s² counted build bytes allocated fails it from c = %s",
		leaf.unit, formatC(statements), leaf.unit, formatC(bytes))
	checkCeiling := func(what string, count uint64, i int, recorded float64) {
		if ceiling := countedMargin * recorded; recorded > 0 && perUnit(count, i) > ceiling {
			failures = append(failures, fmt.Sprintf("%s: %d %ss count %.2f %s a %s, more than %.2f",
				leaf.name, ceilingUnits[i], ceilingUnit, perUnit(count, i), what, ceilingUnit, ceiling))
		}
	}
	checkWrap := func(what string, small countedSample) {
		size := small.units
		if leaf.perCharacterGrowth {
			size = small.characters
		}
		failure, projection := countedWrapFailure(leaf.name, small, size, unit, growth, what)
		readings += "; " + projection
		if failure != "" {
			failures = append(failures, failure)
		}
	}
	checkWrap("", small)
	for i, sample := range samples {
		checkCeiling("operation-only statements", sample.operation, i, leaf.reading.most)
		if leaf.heavyBody {
			failures = append(failures, countedHeavyBodyFailures(leaf, sample)...)
		}
	}
	for _, stage := range []struct {
		name          string
		before, after uint64
		recorded      float64
	}{
		{"searched bytes", small.searchedBytes, large.searchedBytes, leaf.reading.searchedMost},
		{"scan bytes", small.scanBytes, large.scanBytes, leaf.reading.scanMost},
	} {
		checkGrowth(stage.name, stage.before, stage.after, true)
		if stage.recorded == 0 && (stage.before != 0 || stage.after != 0) {
			failures = append(failures, fmt.Sprintf("%s: no reading is recorded for %s; %s", leaf.name, stage.name, record))
		}
		checkCeiling(stage.name, stage.before, 0, stage.recorded)
		checkCeiling(stage.name, stage.after, 1, stage.recorded)
	}
	checkGrowth("standard-library search bytes", small.stdBytes, large.stdBytes, true)
	checkGrowth("standard-library statements", small.stdStatements, large.stdStatements, true)
	checkGrowth("bytes moved", small.moved, large.moved, true)
	checkGrowth("bytes compared", small.compared, large.compared, true)
	checkGrowth("bytes cleared", small.cleared, large.cleared, true)
	checkGrowth("map steps", small.mapSteps, large.mapSteps, true)
	checkGrowth("map hashed bytes", small.mapHashed, large.mapHashed, true)
	if small.walks != nil || large.walks != nil {
		if small.walks == nil || large.walks == nil {
			failures = append(failures, leaf.name+": missing a ygo comparison")
		} else {
			checkNondecreasing("ygo Delete and Insert statements", small.walks.operation, large.walks.operation)
			checkWrap(" in ygo's Delete and Insert comparison", *small.walks)
			for _, sample := range samples {
				broken, details := countedAlternatingBounds(leaf.name, sample)
				failures = append(failures, broken...)
				readings += "; " + details
			}
		}
	}
	return failures, readings
}

// countedQuadraticSensitivity gives the coefficients above which added work c·n² breaks
// a bound on statements or bytes, with n in builder units. A leaf held beside ygo's own Delete
// and Insert (countedSample.walks) is also broken where the added work passes
// alternatingStatementRatio times ygo's statements at either size.
func countedQuadraticSensitivity(leaf countedLeaf, samples [2]countedSample, growthLimit float64, ceilingUnits [2]int) (statements, bytes float64) {
	small, large := samples[0], samples[1]
	n1, n2 := float64(small.units), float64(large.units)
	squares := [2]float64{n1 * n1, n2 * n2}
	cutoff := func(room, slope float64) float64 {
		if slope <= 0 {
			return math.Inf(1)
		}
		return max(0, room/slope)
	}
	growthCutoff := func(before, after uint64) float64 {
		return cutoff(growthLimit*float64(before)-float64(after), squares[1]-growthLimit*squares[0])
	}
	addedUnitCutoff := func(before, after uint64, ceiling float64) float64 {
		if ceiling <= 0 {
			return math.Inf(1)
		}
		return cutoff(ceiling*(n2-n1)+float64(before)-float64(after), squares[1]-squares[0])
	}
	statementC := min(addedUnitCutoff(small.operation, large.operation, leaf.reading.pastMost),
		growthCutoff(small.operation, large.operation))
	byteC := min(growthCutoff(small.countedBytes, large.countedBytes),
		addedUnitCutoff(small.countedBytes, large.countedBytes, leaf.reading.bytesPastMost))
	if leaf.heavyBody {
		statementC = min(statementC, growthCutoff(small.withPreparation, large.withPreparation))
		byteC = min(byteC, growthCutoff(small.invokingBytes, large.invokingBytes))
	}
	for i, sample := range samples {
		if leaf.reading.most > 0 {
			room := countedMargin*leaf.reading.most*float64(ceilingUnits[i]) - float64(sample.operation)
			statementC = min(statementC, cutoff(room, squares[i]))
		}
		if sample.walks != nil {
			room := alternatingStatementRatio*float64(sample.walks.operation) - float64(sample.operation)
			statementC = min(statementC, cutoff(room, squares[i]))
		}
		if leaf.heavyBody {
			for _, budget := range countedHeavyBodyBudgets(leaf, sample) {
				c := cutoff(float64(budget.perUnit)*float64(budget.units)-float64(budget.count), squares[i])
				if budget.bytes {
					byteC = min(byteC, c)
				} else {
					statementC = min(statementC, c)
				}
			}
		}
	}
	return statementC, byteC
}

// countedFixedBudget applies the shared heavy-body limits once, at the cap rather than at
// two sizes. The recorded reading has no floor because the leaf does not measure growth. With no
// smaller size to project its busiest block from (countedWrapFailure), it refuses a block that ran
// half the counts at which its counter wraps: a doubling of the work at the cap would wrap it, and
// its reading would then be a remainder.
func countedFixedBudget(leaf countedLeaf, sample countedSample, readings string) ([]string, string) {
	if sample.units <= 0 || sample.characters <= 0 {
		return []string{fmt.Sprintf("%s: want positive builder size and body length, got %d and %d",
			leaf.name, sample.units, sample.characters)}, readings
	}
	failures := countedHeavyBodyFailures(leaf, sample)
	if sample.busiest >= countedWrap/2 {
		failures = append(failures, fmt.Sprintf("%s: the block %s ran %d times at %d %ss, at or past 2^31, half of the 2^32 at which its counter wraps",
			leaf.name, sample.busiestBlock, sample.busiest, sample.units, leaf.unit))
	}
	units := float64(sample.units)
	record := countedReading{
		most:         float64(sample.operation) / units,
		searchedMost: float64(sample.searchedBytes) / units,
		scanMost:     float64(sample.scanBytes) / units,
	}.recordLine()
	if leaf.reading.most <= 0 {
		failures = append(failures, fmt.Sprintf("%s: no reading is recorded; %s", leaf.name, record))
	}
	return failures, readings + record
}

// countedWrapFailure refuses a comparison whose smaller sample's busiest block, grown as work for
// each pair of units grows from the smaller size to the larger (growth²), reaches countedWrap: its
// counter can then wrap at the larger size, so the larger reading can be a remainder. size and
// unit are those growth is the ratio of. It also returns the projection, for the readings.
func countedWrapFailure(name string, small countedSample, size int, unit string, growth float64, what string) (failure, projection string) {
	projected := float64(small.busiest) * growth * growth
	projection = fmt.Sprintf("busiest block%s at %d %ss ran %d times, %.2f² times that is %.0f, %.4f of 2^32",
		what, size, unit, small.busiest, growth, projected, projected/countedWrap)
	if projected < countedWrap {
		return "", projection
	}
	return fmt.Sprintf("%s: the block %s ran %d times at %d %ss, and %.2f² times that, %.0f, the growth of work for each pair of %ss, reaches 2^32, at which its counter wraps, so the count at the larger size can be a remainder%s",
		name, small.busiestBlock, small.busiest, size, unit, growth, projected, unit, what), projection
}

// countedAlternatingBounds holds the write of every other block to the items alternatingAllowance
// allows a block, and its statements to alternatingStatementRatio times those of ygo's own Delete
// and Insert at each replaced index, which write the same paragraphs, so what the ratio leaves is
// Update's own work.
func countedAlternatingBounds(name string, sample countedSample) (failures []string, reading string) {
	allowed := alternatingAllowance * uint64(sample.units)
	perAllowed := float64(sample.operation) / float64(allowed)
	comparison := sample.walks
	at := fmt.Sprintf("%s at %d blocks", name, sample.units)
	reading = fmt.Sprintf("%d blocks: Update reached %d items (allowed %d); %.6f statements per item allowed; "+
		"ygo comparison counted %d statements, Update %.4f times them, busiest block %q ran %d times",
		sample.units, sample.updateItems, allowed, perAllowed, comparison.operation,
		float64(sample.operation)/float64(comparison.operation), comparison.busiestBlock, comparison.busiest)
	if sample.updateItems > allowed {
		failures = append(failures, fmt.Sprintf("%s: Update reached %d items, more than %d (%d a block)",
			at, sample.updateItems, allowed, alternatingAllowance))
	}
	if sample.updateItems < uint64(sample.units) {
		failures = append(failures, fmt.Sprintf("%s: Update reached %d items, fewer than its %d blocks: the counter did not see the write list the fragment's children",
			at, sample.updateItems, sample.units))
	}
	if perAllowed < alternatingFloor || perAllowed > alternatingCeiling {
		failures = append(failures, fmt.Sprintf("%s: Update counted %.6f statements per item allowed, outside %.6f to %.6f",
			at, perAllowed, alternatingFloor, alternatingCeiling))
	}
	if comparison.operation == 0 {
		failures = append(failures, at+": ygo's Delete and Insert comparison counted no statements")
	} else if float64(sample.operation) > alternatingStatementRatio*float64(comparison.operation) {
		failures = append(failures, fmt.Sprintf("%s: Update counted %d statements, more than %g times ygo's %d",
			at, sample.operation, alternatingStatementRatio, comparison.operation))
	}
	return failures, reading
}

type countedHeavyBodyBudget struct {
	name, unit string
	count      uint64
	units      int
	perUnit    uint64
	bytes      bool
}

// countedHeavyBodyBudgets uses builder units for the counted operation and body characters
// for the counts that include preparation.
func countedHeavyBodyBudgets(leaf countedLeaf, sample countedSample) [4]countedHeavyBodyBudget {
	return [4]countedHeavyBodyBudget{
		{"operation-only statements", leaf.unit, sample.operation, sample.units, statementsPerCharacter, false},
		{"counted build bytes allocated", leaf.unit, sample.countedBytes, sample.units, bytesPerCharacter, true},
		{"statements with preparation", "body character", sample.withPreparation, sample.characters, statementsPerCharacter, false},
		{"invoking build bytes allocated", "body character", sample.invokingBytes, sample.characters, bytesPerCharacter, true},
	}
}

func countedHeavyBodyFailures(leaf countedLeaf, sample countedSample) (failures []string) {
	for _, budget := range countedHeavyBodyBudgets(leaf, sample) {
		// Divide the count rather than multiplying the limit, which could overflow.
		if budget.count > 0 && (budget.count-1)/uint64(budget.units) >= budget.perUnit {
			failures = append(failures, fmt.Sprintf("%s: %d %s at %d %ss exceed the fixed limit of %d a %s",
				leaf.name, budget.count, budget.name, budget.units, budget.unit, budget.perUnit, budget.unit))
		}
	}
	return failures
}
