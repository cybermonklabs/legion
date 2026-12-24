package sqltest

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

type CutRuleProblem struct {
	Rule int
	Text string
}

const cutFixtureFault = 0

type CutWalkSide struct {
	Rows            []string
	eligible        map[string]int
	Representatives map[string]string
}

func (s CutWalkSide) Clone() CutWalkSide {
	return CutWalkSide{Rows: slices.Clone(s.Rows), eligible: s.eligible, Representatives: maps.Clone(s.Representatives)}
}

func (s CutWalkSide) RepresentativeRows() []string {
	rows := make([]string, 0, len(s.Representatives))
	for _, owner := range slices.Sorted(maps.Keys(s.Representatives)) {
		rows = append(rows, s.Representatives[owner])
	}
	return rows
}

type CutWalkRun struct {
	Members []string
	Owners  map[string]int
	Crosses bool
}

func CutWalkRules(kind string, limit int, head, main CutWalkSide) []CutRuleProblem {
	headRuns, mainRuns := CutWalkRuns(head, limit), CutWalkRuns(main, limit)
	distances := slices.Collect(maps.Keys(headRuns))
	for distance := range mainRuns {
		if _, held := headRuns[distance]; !held {
			distances = append(distances, distance)
		}
	}
	slices.Sort(distances)
	var problems []CutRuleProblem
	found := func(rule int, format string, args ...any) {
		problems = append(problems, CutRuleProblem{Rule: rule, Text: fmt.Sprintf(format, args...)})
	}
	for _, distance := range distances {
		headRun, mainRun := headRuns[distance], mainRuns[distance]
		headMembers, mainMembers := cutWalkCounts(headRun.Members), cutWalkCounts(mainRun.Members)
		onlyHead, onlyMain := cutWalkMissing(headMembers, mainMembers), cutWalkMissing(mainMembers, headMembers)
		differ := len(onlyHead) > 0 || len(onlyMain) > 0
		if len(headRun.Members) != len(mainRun.Members) {
			found(1, "rule 1: the %s arm keeps %d windows at distance %s on the head's side and %d on main's; only the head's side keeps %q, only main's %q",
				kind, len(headRun.Members), distance, len(mainRun.Members), onlyHead, onlyMain)
		}
		if mainRun.Crosses && len(mainRun.Owners) > 1 {
			found(cutFixtureFault, "fixture fault: main's %s arm keeps a run of %d windows of %d owners at distance %s that crosses the limit of %d, which rule 4 would judge by an accident of main's sort; its owners: %v",
				kind, len(mainRun.Members), len(mainRun.Owners), distance, limit, mainRun.Owners)
		}
		if !headRun.Crosses && !mainRun.Crosses {
			if differ {
				found(2, "rule 2: the %s arm's run at distance %s does not cross the limit of %d and holds other windows on each side; only the head's side keeps %q, only main's %q",
					kind, distance, limit, onlyHead, onlyMain)
			}
			continue
		}
		if len(headRun.Members) != len(mainRun.Members) {
			found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d and keeps %d windows on the head's side and %d on main's",
				kind, distance, limit, len(headRun.Members), len(mainRun.Members))
		}
		if !differ {
			continue
		}
		owners := make(map[string]int)
		for _, run := range []CutWalkRun{headRun, mainRun} {
			for owner, count := range run.Owners {
				owners[owner] += count
			}
		}
		if len(owners) > 1 {
			found(4, "rule 4: the %s arm's run at distance %s crosses the limit of %d, has %d owners and holds other windows on each side; only the head's side keeps %q, only main's %q",
				kind, distance, limit, len(owners), onlyHead, onlyMain)
			continue
		}
		for owner := range owners {
			if head.Representatives[owner] != main.Representatives[owner] {
				found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d with the one owner %s and holds other windows on each side (only the head's side keeps %q, only main's %q), and that owner's representative window differs: the head's %s, main's %s",
					kind, distance, limit, owner, onlyHead, onlyMain, head.Representatives[owner], main.Representatives[owner])
			}
		}
	}
	return problems
}

func CutWalkRuns(side CutWalkSide, limit int) map[string]CutWalkRun {
	runs := make(map[string]CutWalkRun)
	for _, row := range side.Rows {
		identity, distance := CutWalkWindow(row)
		run := runs[distance]
		if run.Owners == nil {
			run.Owners = make(map[string]int)
		}
		run.Members = append(run.Members, identity)
		run.Owners[CutWalkOwner(identity)]++
		runs[distance] = run
	}
	full := len(side.Rows) == limit
	for distance, run := range runs {
		run.Crosses = full && len(run.Members) < side.eligible[distance]
		runs[distance] = run
	}
	return runs
}

func CutWalkWindow(row string) (identity, distance string) {
	at := strings.LastIndexByte(row, ':')
	if at < 0 {
		return row, ""
	}
	return row[:at], row[at+1:]
}

func CutWalkOwner(identity string) string {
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

func cutWalkDistances(rows []string) map[string]int {
	counts := make(map[string]int)
	for _, row := range rows {
		_, distance := CutWalkWindow(row)
		counts[distance]++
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
		_, text := CutWalkWindow(row)
		distance, _ := strconv.ParseFloat(text, 64)
		if distance < previous {
			breaks = append(breaks, fmt.Sprintf("row %d at %s after %s", at, text, previousText))
		}
		previous, previousText = distance, text
	}
	return breaks
}

type CutWalkArm struct {
	Kind       string
	Limit      int
	Head, Main CutWalkSide
	Unlimited  []string
}
