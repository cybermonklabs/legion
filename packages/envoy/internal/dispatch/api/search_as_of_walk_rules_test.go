// search_as_of_walk_rules_test.go holds the rules of the walk's acceptance by which a search at a
// past time is held to main's (cutWalkRules, cutStageProblems), over what each side gives a meaning
// arm, and the controls that plant each rule's fault on a copy of the head's side and require the
// rule's checker to find it (cutControl). The tests of search_as_of_oracle_test.go run them over
// each case.
package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
)



func cutWalkCrossing(side sqltest.CutWalkSide, limit int) (string, sqltest.CutWalkRun, bool) {
	runs := sqltest.CutWalkRuns(side, limit)
	for _, distance := range slices.Sorted(maps.Keys(runs)) {
		if run := runs[distance]; run.Crosses && len(run.Owners) == 1 {
			return distance, run, true
		}
	}
	return "", sqltest.CutWalkRun{}, false
}

func cutStageProblems(stage string, head, main []string) []sqltest.CutRuleProblem {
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
	return []sqltest.CutRuleProblem{{Rule: 5, Text: fmt.Sprintf("rule 5: %s differs at %d rows, of %d on the head's side and %d on main's, the first at row %d: the head's %s, main's %s",
		stage, differ, len(head), len(main), first, cutRowAt(head, first), cutRowAt(main, first))}}
}

func cutRowAt(rows []string, at int) string {
	if at < len(rows) {
		return rows[at]
	}
	return "(end)"
}

func cutStageHolds(t *testing.T, stage string, head, main []string) {
	t.Helper()
	problems := cutStageProblems(stage, head, main)
	for _, problem := range problems {
		t.Errorf("%s", problem.Text)
	}
	if len(problems) > 0 {
		t.Logf("%s on the head's side: %s", stage, asJSON(t, head))
		t.Logf("%s on main's side: %s", stage, asJSON(t, main))
	}
}

func cutControl(t *testing.T, rule int, plant string, problems []sqltest.CutRuleProblem) {
	t.Helper()
	found := make([]string, len(problems))
	for at, problem := range problems {
		if problem.Rule == rule {
			t.Logf("the control of rule %d planted %s, and the checker found it: %s", rule, plant, problem.Text)
			return
		}
		found[at] = problem.Text
	}
	t.Errorf("the control of rule %d planted %s, and the checker found no problem of rule %d; it found %q", rule, plant, rule, found)
}

func cutControlTies(t *testing.T, arm sqltest.CutWalkArm) {
	t.Helper()
	least, tie := math.Inf(1), ""
	for _, row := range arm.Head.Rows {
		_, text := sqltest.CutWalkWindow(row)
		if distance, _ := strconv.ParseFloat(text, 64); distance < least {
			least, tie = distance, text
		}
	}
	if len(sqltest.CutWalkRuns(arm.Head, arm.Limit)[tie].Members) < 2 {
		t.Errorf("the %s arm's list on the head's side holds no tie group at its least distance %s: the controls of rules 1 and 2 have nothing to plant on", arm.Kind, tie)
		return
	}
	member, beyond := -1, -1
	for at, row := range arm.Head.Rows {
		switch _, distance := sqltest.CutWalkWindow(row); {
		case distance == tie && member < 0:
			member = at
		case distance != tie && beyond < 0:
			beyond = at
		}
	}
	if beyond < 0 {
		t.Errorf("the %s arm's list on the head's side holds no window beyond its tie group at %s: the controls of rules 1 and 2 have nothing to plant on", arm.Kind, tie)
		return
	}
	memberIdentity, _ := sqltest.CutWalkWindow(arm.Head.Rows[member])
	beyondIdentity, beyondDistance := sqltest.CutWalkWindow(arm.Head.Rows[beyond])

	moved := arm.Head.Clone()
	moved.Rows[member] = memberIdentity + ":" + beyondDistance
	cutControl(t, 1, fmt.Sprintf("the %s arm's window %s moved from distance %s to %s on the head's side", arm.Kind, memberIdentity, tie, beyondDistance),
		sqltest.CutWalkRules(arm.Kind, arm.Limit, moved, arm.Main))

	swapped := arm.Head.Clone()
	swapped.Rows[member], swapped.Rows[beyond] = beyondIdentity+":"+tie, memberIdentity+":"+beyondDistance
	cutControl(t, 2, fmt.Sprintf("the %s arm's window %s of the tie group at distance %s swapped with %s at %s on the head's side", arm.Kind, memberIdentity, tie, beyondIdentity, beyondDistance),
		sqltest.CutWalkRules(arm.Kind, arm.Limit, swapped, arm.Main))
}

func cutControlCrossing(t *testing.T, arm sqltest.CutWalkArm) {
	t.Helper()
	distance, run, crossing := cutWalkCrossing(arm.Head, arm.Limit)
	if !crossing {
		t.Errorf("the %s arm's list on the head's side holds no run of one owner that crosses the limit of %d: the controls of rules 3 and 4 have nothing to plant on", arm.Kind, arm.Limit)
		return
	}
	owner := sqltest.CutWalkOwner(run.Members[0])
	kept := make(map[string]bool, len(arm.Head.Rows)+len(arm.Main.Rows))
	for _, row := range slices.Concat(arm.Head.Rows, arm.Main.Rows) {
		identity, _ := sqltest.CutWalkWindow(row)
		kept[identity] = true
	}
	var substitute, stranger string
	for _, row := range arm.Unlimited {
		identity, at := sqltest.CutWalkWindow(row)
		if kept[identity] {
			continue
		}
		if substitute == "" && at == distance {
			substitute = identity
		}
		if stranger == "" && sqltest.CutWalkOwner(identity) != owner {
			stranger = identity
		}
	}
	if substitute == "" || stranger == "" {
		t.Errorf("main's %s arm without its limit holds no window that neither side keeps at distance %s (%q) or of an owner other than %s (%q): the controls of rules 3 and 4 have nothing to plant",
			arm.Kind, distance, substitute, owner, stranger)
		return
	}
	first := slices.IndexFunc(arm.Head.Rows, func(row string) bool {
		_, at := sqltest.CutWalkWindow(row)
		return at == distance
	})
	replaced, _ := sqltest.CutWalkWindow(arm.Head.Rows[first])

	moved := arm.Head.Clone()
	moved.Rows[first] = substitute + ":" + distance
	representative := moved.Representatives[owner]
	var shown struct {
		WindowID string `json:"window_id"`
	}
	if err := json.Unmarshal([]byte(representative), &shown); err != nil {
		t.Fatalf("read the representative window of %s, %q: %v", owner, representative, err)
	}
	window, _, _ := strings.Cut(substitute, ":")
	moved.Representatives[owner] = strings.Replace(representative, `"`+shown.WindowID+`"`, `"`+window+`"`, 1)
	if moved.Representatives[owner] == representative {
		t.Errorf("the representative window of %s, %s, does not move to %s: the control of rule 3 plants nothing", owner, representative, window)
		return
	}
	cutControl(t, 3, fmt.Sprintf("the %s arm's window %s, which neither side keeps, in place of %s at distance %s, and %s's representative window moved to it, on the head's side",
		arm.Kind, substitute, replaced, distance, owner), sqltest.CutWalkRules(arm.Kind, arm.Limit, moved, arm.Main))

	mixed := arm.Head.Clone()
	mixed.Rows[first] = stranger + ":" + distance
	cutControl(t, 4, fmt.Sprintf("the %s arm's window %s, of another owner, in place of %s at distance %s on the head's side", arm.Kind, stranger, replaced, distance),
		sqltest.CutWalkRules(arm.Kind, arm.Limit, mixed, arm.Main))
}

func cutControlPage(t *testing.T, page cutRoutedPage) {
	t.Helper()
	if len(page.head.Results) == 0 {
		t.Errorf("the %s holds no result on the head's side: the control of rule 5 has nothing to plant on", page.stage)
		return
	}
	planted := page.head
	planted.Results = slices.Clone(page.head.Results)
	planted.Results[0].Rank = math.Nextafter(planted.Results[0].Rank, math.Inf(1))
	cutControl(t, 5, fmt.Sprintf("the rank of the first result of the %s one float64 step higher on the head's side", page.stage),
		cutStageProblems(page.stage, cutResponseRows(t, planted), cutResponseRows(t, page.main)))
}
