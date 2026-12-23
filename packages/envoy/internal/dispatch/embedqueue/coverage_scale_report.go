package embedqueue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type groupTime struct {
	group string
	took  time.Duration
}

type countsRun struct {
	whole  time.Duration
	groups []groupTime
}

func (r countsRun) String() string {
	parts := make([]string, len(r.groups))
	for i, group := range r.groups {
		parts[i] = group.group + " " + inMilliseconds(group.took)
	}
	return inMilliseconds(r.whole) + " (" + strings.Join(parts, ", ") + ")"
}

// statementTimer records the SQL and duration of the statements the traced pool sends.
type statementTimer struct {
	mu    sync.Mutex
	times []timedStatement
}

type timedStatement struct {
	sql  string
	took time.Duration
}

type statementStart struct {
	sql string
	at  time.Time
}

type statementStartKey struct{}

func (s *statementTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementStartKey{}, statementStart{sql: data.SQL, at: time.Now()})
}

func (s *statementTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	start, ok := ctx.Value(statementStartKey{}).(statementStart)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times = append(s.times, timedStatement{sql: start.sql, took: time.Since(start.at)})
}

func (s *statementTimer) take() []timedStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.times
	s.times = nil
	return taken
}

func timeCountsRun(timer *statementTimer, what string, run func() error) (countsRun, error) {
	timer.take()
	started := time.Now()
	if err := run(); err != nil {
		return countsRun{}, fmt.Errorf("%s: %w", what, err)
	}
	measured := countsRun{whole: time.Since(started), groups: make([]groupTime, 1, len(countsGroups)+1)}
	measured.groups[0].group = "refresh"
	names := map[string]string{staleIssueKeys: "refresh", goneIssueKeys: "refresh", refreshIssues: "refresh"}
	for _, group := range countsGroups {
		name := group.kinds[0]
		if group.planned {
			name = "windows"
		}
		names[group.statement] = name
	}
	for _, statement := range timer.take() {
		switch name, ok := names[statement.sql]; {
		case !ok:
		case name == "refresh":
			measured.groups[0].took += statement.took
		default:
			measured.groups = append(measured.groups, groupTime{group: name, took: statement.took})
		}
	}
	if len(measured.groups)-1 != len(countsGroups) {
		return countsRun{}, fmt.Errorf("%s: the tracer timed %d group statements, want one for each of the %d groups: %v", what, len(measured.groups)-1, len(countsGroups), measured.groups[1:])
	}
	return measured, nil
}

func inMilliseconds(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64) + " ms"
}

// judgeCoverageScale requires four times the largest corpus's fill and longest recount to fit
// their production timeouts. It estimates the failure point by linear and power-law fits through
// the two smallest scales. A state whose recount does not grow has no fit.
func judgeCoverageScale(scales []coverageScale, points []coverageScalePoint, failures error, fillBound, recountBound time.Duration) error {
	if len(points) < 2 {
		fmt.Printf("coverage-scale: FAIL: %d of the %d scales were measured; the fit needs two\n", len(points), len(scales))
		return errors.Join(failures, fmt.Errorf("%d of the %d scales were measured; the fit needs two", len(points), len(scales)))
	}
	slices.SortFunc(points, func(a, b coverageScalePoint) int { return cmp.Compare(a.scale.value, b.scale.value) })
	first, second, largest := points[0], points[1], points[len(points)-1]
	s1, s2 := float64(first.items), float64(second.items)
	line := float64(recountBound)

	oneX := s1 / first.scale.value
	oneXFrom := fmt.Sprintf("scale %s's %d items divided by %s", first.scale.text, first.items, first.scale.text)
	for _, point := range points {
		if point.scale.value == 1 {
			oneX, oneXFrom = float64(point.items), "scale 1"
		}
	}

	fill := largest.fill.whole
	if 4*fill > fillBound {
		failures = errors.Join(failures, fmt.Errorf("four times the fill at scale %s, %s, passes coverageFillTimeout, %v", largest.scale.text, inMilliseconds(4*fill), fillBound))
	}
	longest, longestState := time.Duration(0), ""
	for i, state := range scaleStates {
		if recount := largest.states[i].recount.whole; recount > longest {
			longest, longestState = recount, state.name
		}
	}
	if 4*longest > recountBound {
		failures = errors.Join(failures, fmt.Errorf("four times the longest whole recount at scale %s, %s in state %s, passes coverageRecountTimeout, %v",
			largest.scale.text, inMilliseconds(4*longest), longestState, recountBound))
	}

	builds := make([]string, 0, len(coverageWindowIndexes))
	for i, window := range coverageWindowIndexes {
		atScales := make([]string, len(points))
		for j, point := range points {
			atScales[j] = fmt.Sprintf("%s at scale %s (%s)", inMilliseconds(point.builds[i].took), point.scale.text, point.builds[i].sizeText)
		}
		builds = append(builds, window.index+" built in "+strings.Join(atScales, ", "))
	}
	var states, unfitStates []string
	slowest, slowestMultiple := "", math.Inf(1)
	for i, state := range scaleStates {
		a, b := first.states[i], second.states[i]
		fmt.Printf("state %s: scale %s (%d items, %d of %d pages all-visible) recount %s; scale %s (%d items, %d of %d pages all-visible) recount %s\n",
			state.name, first.scale.text, first.items, a.visible, a.pages, a.recount, second.scale.text, second.items, b.visible, b.pages, b.recount)
		summary := state.name + ": "
		if state.changeEmbedder {
			summary += fmt.Sprintf("%d and %d vectors dropped for %s, ", a.dropped, b.dropped, state.identity)
		}
		summary += fmt.Sprintf("statistics recording %.3f and %.3f of the pages all-visible, whole recount %s and %s",
			a.share, b.share, inMilliseconds(a.recount.whole), inMilliseconds(b.recount.whole))
		t1, t2 := float64(a.recount.whole), float64(b.recount.whole)
		if !(s2 > s1) || !(t2 > t1) {
			states = append(states, summary+", no fit: the whole recount does not grow")
			unfitStates = append(unfitStates, state.name)
			fmt.Printf("state %s: the whole recount does not grow from scale %s to scale %s (%s to %s over %d to %d items), so neither fit is defined\n",
				state.name, first.scale.text, second.scale.text, inMilliseconds(a.recount.whole), inMilliseconds(b.recount.whole), first.items, second.items)
			continue
		}
		linear := s1 + (line-t1)*(s2-s1)/(t2-t1)
		k := math.Log(t2/t1) / math.Log(s2/s1)
		power := s1 * math.Pow(line/t1, 1/k)
		smaller := math.Min(linear, power)
		multiple := smaller / oneX
		fmt.Printf("state %s: the whole recount reaches %v at %.0f items by the linear fit and at %.0f items by the power law (k = %.3f); "+
			"the smaller, %.0f items, is %.2f × the 1 × corpus's %.0f items (%s)\n", state.name, recountBound, linear, power, k, smaller, multiple, oneX, oneXFrom)
		states = append(states, fmt.Sprintf("%s, the whole recount reaches %v at %.0f items (linear) and %.0f items (power law, k = %.3f), %.2f x",
			summary, recountBound, linear, power, k, multiple))
		if multiple < slowestMultiple {
			slowest, slowestMultiple = state.name, multiple
		}
	}
	var fitted string
	switch {
	case slowest == "":
		fitted = "no fit is defined in any state"
	case len(unfitStates) > 0:
		fitted = fmt.Sprintf("no fit is defined in %s; of the others, %s is the slowest, its whole recount reaching %v at %.0f items, %.2f x the 1 x corpus's %.0f items",
			strings.Join(unfitStates, " and "), slowest, recountBound, slowestMultiple*oneX, slowestMultiple, oneX)
	default:
		fitted = fmt.Sprintf("the slowest state, %s, its whole recount reaching %v at %.0f items, %.2f x the 1 x corpus's %.0f items",
			slowest, recountBound, slowestMultiple*oneX, slowestMultiple, oneX)
	}
	verdict := "pass"
	if failures != nil {
		verdict = "FAIL"
	}
	texts := make([]string, len(points))
	for i, point := range points {
		texts[i] = point.scale.text
	}
	fmt.Printf("coverage-scale: %s: scales %s, S %s with %d items; fill at S %s, 4 x %s against coverageFillTimeout %v; "+
		"longest whole recount at S %s in state %s, 4 x %s against coverageRecountTimeout %v; %s; %s; %s\n",
		verdict, strings.Join(texts, " and "), largest.scale.text, largest.items, inMilliseconds(fill), inMilliseconds(4*fill), fillBound,
		inMilliseconds(longest), longestState, inMilliseconds(4*longest), recountBound, strings.Join(builds, "; "), strings.Join(states, "; "), fitted)
	return failures
}
