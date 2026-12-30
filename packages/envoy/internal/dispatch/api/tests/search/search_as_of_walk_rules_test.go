//go:build testhooks

// search_as_of_walk_rules_test.go holds the rules of the walk's acceptance by which a search at a
// past time is held to main's (cutWalkRules, cutStageProblems), over what each side gives a meaning
// arm, and the controls that plant each rule's fault on a copy of the head's side and require the
// rule's checker to find it (cutControl). The tests of search_as_of_oracle_test.go run them over
// each case.
package search_test

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type cutRuleProblem struct {
	rule int
	text string
}

type cutWalkSide struct {
	rows            []string
	representatives map[string]string
}

func (s cutWalkSide) clone() cutWalkSide {
	return cutWalkSide{rows: slices.Clone(s.rows), representatives: s.representatives}
}

func (s cutWalkSide) representativeRows() []string {
	rows := make([]string, 0, len(s.representatives))
	for _, owner := range slices.Sorted(maps.Keys(s.representatives)) {
		rows = append(rows, s.representatives[owner])
	}
	return rows
}

func cutWalkRules(kind string, head, main cutWalkSide) []cutRuleProblem {
	headRuns, mainRuns := cutWalkRuns(head), cutWalkRuns(main)
	distances := slices.Collect(maps.Keys(headRuns))
	for distance := range mainRuns {
		if _, held := headRuns[distance]; !held {
			distances = append(distances, distance)
		}
	}
	slices.Sort(distances)
	var problems []cutRuleProblem
	found := func(rule int, format string, args ...any) {
		problems = append(problems, cutRuleProblem{rule: rule, text: fmt.Sprintf(format, args...)})
	}
	for _, distance := range distances {
		headRun, mainRun := headRuns[distance], mainRuns[distance]
		headMembers, mainMembers := cutWalkCounts(headRun), cutWalkCounts(mainRun)
		onlyHead, onlyMain := cutWalkMissing(headMembers, mainMembers), cutWalkMissing(mainMembers, headMembers)
		if len(headRun) != len(mainRun) {
			found(1, "rule 1: the %s arm keeps %d windows at distance %s on the head's side and %d on main's; only the head's side keeps %q, only main's %q",
				kind, len(headRun), distance, len(mainRun), onlyHead, onlyMain)
		}
		if len(onlyHead) > 0 || len(onlyMain) > 0 {
			found(2, "rule 2: the %s arm's run at distance %s holds other windows on each side; only the head's side keeps %q, only main's %q",
				kind, distance, onlyHead, onlyMain)
		}
	}
	return problems
}

func cutWalkRuns(side cutWalkSide) map[string][]string {
	runs := make(map[string][]string)
	for _, row := range side.rows {
		identity, distance := cutWalkWindow(row)
		runs[distance] = append(runs[distance], identity)
	}
	return runs
}

func cutStageProblems(stage string, head, main []string) []cutRuleProblem {
	differ, first := 0, -1
	for at := range max(len(head), len(main)) {
		if cutRowAt(head, at) != cutRowAt(main, at) {
			differ++
			if first < 0 {
				first = at
			}
		}
	}
	if differ == 0 {
		return nil
	}
	return []cutRuleProblem{{rule: 3, text: fmt.Sprintf("rule 3: %s differs at %d rows, of %d on the head's side and %d on main's, the first at row %d: the head's %s, main's %s",
		stage, differ, len(head), len(main), first, cutRowAt(head, first), cutRowAt(main, first))}}
}

func cutRowAt(rows []string, at int) string {
	if at < len(rows) {
		return rows[at]
	}
	return "(end)"
}

func cutWalkWindow(row string) (identity, distance string) {
	at := strings.LastIndexByte(row, ':')
	if at < 0 {
		return row, ""
	}
	return row[:at], row[at+1:]
}

func cutWalkOwner(identity string) string {
	window, _, _ := strings.Cut(identity, ":")
	owner, _, _ := strings.Cut(window, "#")
	return owner
}

func cutWalkCounts(members []string) map[string]int {
	counts := make(map[string]int, len(members))
	for _, member := range members {
		counts[member]++
	}
	return counts
}

func cutWalkMissing(want, got map[string]int) []string {
	var missing []string
	for _, member := range slices.Sorted(maps.Keys(want)) {
		switch short := want[member] - got[member]; {
		case short == 1:
			missing = append(missing, member)
		case short > 1:
			missing = append(missing, fmt.Sprintf("%s (%d times)", member, short))
		}
	}
	return missing
}

func cutWalkOrderBreaks(rows []string) []string {
	var breaks []string
	previous, previousText := math.Inf(-1), ""
	for at, row := range rows {
		_, text := cutWalkWindow(row)
		distance, _ := strconv.ParseFloat(text, 64)
		if distance < previous {
			breaks = append(breaks, fmt.Sprintf("row %d at %s after %s", at, text, previousText))
		}
		previous, previousText = distance, text
	}
	return breaks
}

type cutWalkArm struct {
	kind       string
	head, main cutWalkSide
}

func cutStageHolds(t *testing.T, stage string, head, main []string) {
	t.Helper()
	problems := cutStageProblems(stage, head, main)
	for _, problem := range problems {
		t.Errorf("%s", problem.text)
	}
	if len(problems) > 0 {
		t.Logf("%s on the head's side: %s", stage, apitest.AsJSON(t, head))
		t.Logf("%s on main's side: %s", stage, apitest.AsJSON(t, main))
	}
}

func cutControl(t *testing.T, rule int, plant string, problems []cutRuleProblem) {
	t.Helper()
	found := make([]string, len(problems))
	for at, problem := range problems {
		if problem.rule == rule {
			t.Logf("the control of rule %d planted %s, and the checker found it: %s", rule, plant, problem.text)
			return
		}
		found[at] = problem.text
	}
	t.Errorf("the control of rule %d planted %s, and the checker found no problem of rule %d; it found %q", rule, plant, rule, found)
}

func cutControlTies(t *testing.T, arm cutWalkArm) {
	t.Helper()
	least, tie := math.Inf(1), ""
	for _, row := range arm.head.rows {
		_, text := cutWalkWindow(row)
		if distance, _ := strconv.ParseFloat(text, 64); distance < least {
			least, tie = distance, text
		}
	}
	if len(cutWalkRuns(arm.head)[tie]) < 2 {
		t.Errorf("the %s arm's list on the head's side holds no tie group at its least distance %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	member, beyond := -1, -1
	for at, row := range arm.head.rows {
		switch _, distance := cutWalkWindow(row); {
		case distance == tie && member < 0:
			member = at
		case distance != tie && beyond < 0:
			beyond = at
		}
	}
	if beyond < 0 {
		t.Errorf("the %s arm's list on the head's side holds no window beyond its tie group at %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	memberIdentity, _ := cutWalkWindow(arm.head.rows[member])
	beyondIdentity, beyondDistance := cutWalkWindow(arm.head.rows[beyond])

	moved := arm.head.clone()
	moved.rows[member] = memberIdentity + ":" + beyondDistance
	cutControl(t, 1, fmt.Sprintf("the %s arm's window %s moved from distance %s to %s on the head's side", arm.kind, memberIdentity, tie, beyondDistance),
		cutWalkRules(arm.kind, moved, arm.main))

	swapped := arm.head.clone()
	swapped.rows[member], swapped.rows[beyond] = beyondIdentity+":"+tie, memberIdentity+":"+beyondDistance
	cutControl(t, 2, fmt.Sprintf("the %s arm's window %s of the tie group at distance %s swapped with %s at %s on the head's side", arm.kind, memberIdentity, tie, beyondIdentity, beyondDistance),
		cutWalkRules(arm.kind, swapped, arm.main))
}

func cutControlPage(t *testing.T, page cutRoutedPage) {
	t.Helper()
	if len(page.head.Results) == 0 {
		t.Errorf("the %s holds no result on the head's side: the control of rule 3 has nothing to plant on", page.stage)
		return
	}
	planted := page.head
	planted.Results = slices.Clone(page.head.Results)
	planted.Results[0].Rank = math.Nextafter(planted.Results[0].Rank, math.Inf(1))
	cutControl(t, 3, fmt.Sprintf("the rank of the first result of the %s one float64 step higher on the head's side", page.stage),
		cutStageProblems(page.stage, cutResponseRows(t, planted), cutResponseRows(t, page.main)))
}
