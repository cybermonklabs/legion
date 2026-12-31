//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// The sight walk's rows are dealt to its parts by the route list alone. No measurement decides a
// row's part and no file beside the tests holds a row's cost, so the same list of rows always
// gives the same parts, whatever a runner's load was when somebody last timed them, and a row
// that grows or shrinks keeps the part it had. sightWalkDeal deals the rows, dealProblems holds a
// deal to its list of rows (each row in exactly one part, no part empty, no part a row of no
// list), and sightDealShape holds the deal's shape to what the route list says, found from that
// list and not from sightWalkDeal. TestTheSightWalkDealNamesWhatPartsMissOrRepeat plants each
// fault the two of them name, and holdSightWalkPart runs both on the rows the running server
// mounts, in every part, so a change to the route list that the deal cannot cover fails the walk
// rather than leaving a row unwalked.

// sightWalkParts is how many parts the sight walk deals its rows to: the tests
// TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1 to Part8.
const sightWalkParts = 8

var sightTurns = []int{3, 4, 5, 6, 0, 2, 3, 4, 5, 6, 3, 4, 5, 6, 2, 0, 3, 4, 5, 6, 1}

func sightPartName(part int) string {
	return fmt.Sprintf("part %d of %d", part+1, sightWalkParts)
}

func sightWalkDeal(names []string, routes []core.ApiRouteForTest) [][]string {
	dealt := make([][]string, sightWalkParts)
	partOf := map[string]int{}
	for at, route := range routes {
		if sightLastPart(route) {
			dealt[sightWalkParts-1] = append(dealt[sightWalkParts-1], names[at])
			continue
		}
		form := sightVersionless(names[at])
		if _, held := partOf[form]; !held {
			partOf[form] = sightTurns[len(partOf)%len(sightTurns)]
		}
		dealt[partOf[form]] = append(dealt[partOf[form]], names[at])
	}
	return dealt
}

func sightVersionless(name string) string {
	return strings.Replace(name, " /api/v2/", " /api/v1/", 1)
}

var sightOwnRows = regexp.MustCompile(`search|related|/me(/|$)|/going-|/unsubscribe-requests`)

func sightLastPart(route core.ApiRouteForTest) bool { return sightOwnRows.MatchString(route.Pattern) }

func sightDealShape(dealt [][]string, names []string, routes []core.ApiRouteForTest) []string {
	if len(dealt) != sightWalkParts {
		return []string{fmt.Sprintf("the deal has %d parts, want %d", len(dealt), sightWalkParts)}
	}
	var searches, rest []string
	for at, route := range routes {
		if sightLastPart(route) {
			searches = append(searches, names[at])
		} else {
			rest = append(rest, names[at])
		}
	}
	var problems []string
	if last := dealt[sightWalkParts-1]; !slices.Equal(last, searches) {
		problems = append(problems, fmt.Sprintf("%s holds %d rows, first %q, want the %d search, related and own rows in the server's order, first %q",
			sightPartName(sightWalkParts-1), len(last), last[:min(len(last), 3)], len(searches), searches[:min(len(searches), 3)]))
	}
	partOf, forms := map[string]int{}, make([]int, sightWalkParts-1)
	for part, held := range dealt[:sightWalkParts-1] {
		for _, row := range held {
			form := sightVersionless(row)
			if other, found := partOf[form]; !found {
				partOf[form] = part
				forms[part]++
			} else if other != part {
				problems = append(problems, fmt.Sprintf("%s holds %s and %s holds its other version, want both in one part: a server can answer the one from what it kept for the other",
					sightPartName(part), row, sightPartName(other)))
			}
		}
		if !inOrderOf(held, rest) {
			problems = append(problems, fmt.Sprintf("%s holds %d rows that are not rows of the rest in the server's order, first %q",
				sightPartName(part), len(held), held[:min(len(held), 3)]))
		}
	}
	rounds := len(partOf)/len(sightTurns) + 1
	pile, over := 0, 0
	for part, held := range forms {
		share := 0
		for _, turn := range sightTurns {
			if turn == part {
				share++
			}
		}
		if held-rounds*share > over {
			pile, over = part, held-rounds*share
		}
	}
	if over > 0 {
		problems = append(problems, fmt.Sprintf("%s holds %d versionless rows, %d more than its turns give it", sightPartName(pile), forms[pile], over))
	}
	return problems
}

// inOrderOf reports whether held is the rows of all, in all's order: each row of held is a row of
// all, and no row of held comes before the row held names before it.
func inOrderOf(held, all []string) bool {
	at := 0
	for _, row := range held {
		for at < len(all) && all[at] != row {
			at++
		}
		if at == len(all) {
			return false
		}
		at++
	}
	return true
}

// dealProblems is what is wrong with a deal of rows to parts (dealt), each part named by name: a
// deal of other than parts parts, a part dealt no row, a row dealt to no part or to more than one,
// and a part dealt a row that is none of rows.
func dealProblems(rows []string, dealt [][]string, parts int, name func(part int) string) []string {
	listed := map[string]bool{}
	for _, row := range rows {
		listed[row] = true
	}
	var problems []string
	if len(dealt) != parts {
		problems = append(problems, fmt.Sprintf("the deal has %d parts, want %d", len(dealt), parts))
	}
	partsOf := map[string][]string{}
	for part, held := range dealt {
		if len(held) == 0 {
			problems = append(problems, fmt.Sprintf("%s is dealt no row", name(part)))
		}
		for _, row := range held {
			if !listed[row] {
				problems = append(problems, fmt.Sprintf("%s is dealt %s, which is no row of the list", name(part), row))
			}
			partsOf[row] = append(partsOf[row], name(part))
		}
	}
	for _, row := range rows {
		switch parts := partsOf[row]; len(parts) {
		case 1:
		case 0:
			problems = append(problems, fmt.Sprintf("%s is dealt to no part", row))
		default:
			problems = append(problems, fmt.Sprintf("%s is dealt to %s, want one", row, strings.Join(parts, " and ")))
		}
	}
	return problems
}

// testPartOf is the place, from 0, of the running test t among tests, the top-level tests that
// run a case's parts in order. It fails t unless there are parts tests, each named for its place
// (<case>Part1, <case>Part2, ...) after one case, and t is one of them: so every part runs as a
// test, and a test runs the part its name says.
func testPartOf(t *testing.T, parts int, tests []func(*testing.T)) int {
	t.Helper()
	if len(tests) != parts {
		t.Fatalf("%d tests run the %d parts of %s's case", len(tests), parts, t.Name())
	}
	part, base := -1, ""
	for at, test := range tests {
		name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
		name = name[strings.LastIndex(name, ".")+1:]
		suffix := fmt.Sprintf("Part%d", at+1)
		if !strings.HasSuffix(name, suffix) || at > 0 && strings.TrimSuffix(name, suffix) != base {
			t.Fatalf("the test in place %d of %s's parts is %s, want %sPart%d", at+1, t.Name(), name, base, at+1)
		}
		base = strings.TrimSuffix(name, suffix)
		if name == t.Name() {
			part = at
		}
	}
	if part < 0 {
		t.Fatalf("%s is none of the %d parts of %s", t.Name(), parts, base)
	}
	return part
}

// sightDealRows is a route list of the shape the sight walk's deal meets: rows of both versions
// next to each other, search and related rows among them, and more rows than the parts, so a deal
// of it fills every part. The planted faults below are dealt on it, not on a running server's
// list, so each plant names the fault the checks must see and no database decides what they see.
func sightDealRows() ([]string, []core.ApiRouteForTest) {
	var routes []core.ApiRouteForTest
	add := func(pattern string) {
		routes = append(routes, core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: pattern}})
	}
	for at := range 30 {
		add(fmt.Sprintf("/api/v1/row-%02d", at))
		add(fmt.Sprintf("/api/v2/row-%02d", at))
	}
	add("/api/v1/search")
	add("/api/v2/search-results")
	add("/api/v1/projects/{key}/related")
	names := make([]string, len(routes))
	for at, route := range routes {
		names[at] = route.Method + " " + route.Pattern
	}
	return names, routes
}

// TestTheSightWalkDealNamesWhatPartsMissOrRepeat plants each fault dealProblems and sightDealShape
// name, on a route list of the sight walk's shape: a row no part walks, a row two parts walk, a
// part dealt a row the server does not list, an empty part, a deal of the wrong number of parts, a
// search row away from the last part, a part dealt a pile of another's rows, a row's two versions
// in two parts, and a part whose rows are out of the server's order.
func TestTheSightWalkDealNamesWhatPartsMissOrRepeat(t *testing.T) {
	t.Parallel()
	names, routes := sightDealRows()
	dealt := sightWalkDeal(names, routes)
	if problems := dealProblems(names, dealt, sightWalkParts, sightPartName); len(problems) != 0 {
		t.Fatalf("the deal of %d rows to %d parts: %v", len(names), sightWalkParts, problems)
	}
	if problems := sightDealShape(dealt, names, routes); len(problems) != 0 {
		t.Fatalf("the shape of the deal of %d rows to %d parts: %v", len(names), sightWalkParts, problems)
	}
	walked := 0
	for _, held := range dealt {
		walked += len(held)
	}
	if walked != len(names) {
		t.Fatalf("the parts walk %d rows, want the %d the list holds", walked, len(names))
	}
	expect := func(t *testing.T, problems []string, opens string) {
		t.Helper()
		if len(problems) != 1 || !strings.HasPrefix(problems[0], opens) {
			t.Errorf("the check says %q, want one problem that opens %q", problems, opens)
		}
	}
	spoil := func(change func(dealt [][]string) [][]string) [][]string {
		spoiled := make([][]string, len(dealt))
		for part, held := range dealt {
			spoiled[part] = slices.Clone(held)
		}
		return change(spoiled)
	}
	moved := dealt[0][0]
	t.Run("a row dealt to no part", func(t *testing.T) {
		expect(t, dealProblems(names, spoil(func(d [][]string) [][]string { d[0] = d[0][1:]; return d }), sightWalkParts, sightPartName),
			moved+" is dealt to no part")
	})
	t.Run("a row dealt to two parts", func(t *testing.T) {
		expect(t, dealProblems(names, spoil(func(d [][]string) [][]string { d[1] = append(d[1], moved); return d }), sightWalkParts, sightPartName),
			moved+" is dealt to "+sightPartName(0)+" and "+sightPartName(1)+", want one")
	})
	t.Run("a part dealt a row of no list", func(t *testing.T) {
		expect(t, dealProblems(names, spoil(func(d [][]string) [][]string { d[2] = append(d[2], "GET /api/v1/nowhere"); return d }), sightWalkParts, sightPartName),
			sightPartName(2)+" is dealt GET /api/v1/nowhere, which is no row of the list")
	})
	t.Run("a part dealt no row", func(t *testing.T) {
		expect(t, dealProblems(names, spoil(func(d [][]string) [][]string {
			d[1] = append(d[1], d[0]...)
			d[0] = nil
			return d
		}), sightWalkParts, sightPartName), sightPartName(0)+" is dealt no row")
	})
	t.Run("a deal of one part more than the walk has", func(t *testing.T) {
		expect(t, dealProblems(names, spoil(func(d [][]string) [][]string {
			extra := []string{d[0][0]}
			d[0] = d[0][1:]
			return append(d, extra)
		}), sightWalkParts, sightPartName), fmt.Sprintf("the deal has %d parts, want %d", sightWalkParts+1, sightWalkParts))
	})
	t.Run("a search row away from the last part", func(t *testing.T) {
		search, other := dealt[sightWalkParts-1][0], dealt[sightWalkParts-2][0]
		problems := sightDealShape(spoil(func(d [][]string) [][]string {
			d[sightWalkParts-1] = append([]string{other}, d[sightWalkParts-1][1:]...)
			d[sightWalkParts-2] = append([]string{search}, d[sightWalkParts-2][1:]...)
			return d
		}), names, routes)
		if len(problems) != 2 || !strings.HasPrefix(problems[0], sightPartName(sightWalkParts-1)+" holds") ||
			!strings.Contains(problems[1], "not rows of the rest in the server's order") {
			t.Errorf("the shape of a deal that walks %s outside the last part says %q, want the last part and %s named", search, problems, sightPartName(sightWalkParts-2))
		}
	})
	t.Run("a part dealt a pile of another's rows", func(t *testing.T) {
		var rest []string
		for at, route := range routes {
			if !sightLastPart(route) {
				rest = append(rest, names[at])
			}
		}
		tail := len(rest) - 2*(sightWalkParts-2)
		piled := make([][]string, sightWalkParts)
		piled[0] = slices.Clone(rest[:tail])
		for part := 1; part < sightWalkParts-1; part++ {
			piled[part] = slices.Clone(rest[tail+2*(part-1) : tail+2*part])
		}
		piled[sightWalkParts-1] = slices.Clone(dealt[sightWalkParts-1])
		if problems := dealProblems(names, piled, sightWalkParts, sightPartName); len(problems) != 0 {
			t.Errorf("a piled deal that still walks every row once says %q, want nothing: the pile is the shape's to name", problems)
		}
		expect(t, sightDealShape(piled, names, routes), sightPartName(0)+" holds")
	})
	t.Run("a row's two versions dealt to two parts", func(t *testing.T) {
		const split = "GET /api/v2/row-29"
		holder := slices.IndexFunc(dealt, func(held []string) bool { return slices.Contains(held, split) })
		expect(t, sightDealShape(spoil(func(d [][]string) [][]string {
			d[holder] = slices.DeleteFunc(d[holder], func(row string) bool { return row == split })
			d[sightWalkParts-2] = append(d[sightWalkParts-2], split)
			return d
		}), names, routes), sightPartName(sightWalkParts-2)+" holds "+split)
	})
	t.Run("a part whose rows are out of the server's order", func(t *testing.T) {
		expect(t, sightDealShape(spoil(func(d [][]string) [][]string {
			d[0] = slices.Clone(d[0])
			slices.Reverse(d[0])
			return d
		}), names, routes), sightPartName(0)+" holds")
	})
	t.Logf("%d rows dealt to %d parts by the route list alone; the last part walks the %d search, related and own rows",
		len(names), sightWalkParts, len(dealt[sightWalkParts-1]))
}
