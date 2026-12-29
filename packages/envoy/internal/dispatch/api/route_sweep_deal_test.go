package api

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The read drive and the sight walk deal their rows by measured seconds, so no part waits on a
// pile of heavy rows while another idles: each row weighs its seconds on a hosted runner, read
// from a file the case keeps beside its tests (readRowSeconds), and dealBySeconds deals the
// heaviest row first, each to the lane that holds the fewest seconds so far. A row heavier than a
// lane's even share of the rest stays alone in its lane. A row the file does not list weighs the
// median of the rows it lists, so a new row is dealt without a fresh measurement. dealProblems
// holds a deal to its list of rows: each row in exactly one lane, and no lane empty or holding a
// row of no list. A row the file lists that is no row of the list, such as a deleted route,
// weighs nothing and is only logged (logUnusedSeconds): the weights balance the parts, and the
// deal checks what each part covers. TestTheRouteSweepDealsNameWhatTheyMissOrRepeat plants each
// of these faults.
//
// With DISPATCH_ROUTE_SWEEP_SECONDS set, each part logs each row's seconds (logRowSeconds), so
// this writes both seconds files again, run from this directory (only the ratios between rows
// deal them, so a local run serves; the files hold the median of several hosted runs). It drops
// GOFLAGS and the drive's row filter, so every part drives every row dealt to it; it builds with
// the testhooks tag, which the sight walk's parts need (sight_walk_hooks_test.go); it writes the
// new files to a directory of its own and moves them over the old ones only after all 16 parts
// passed, so no part reads a file while it is written and no partial run replaces one:
//
//	log=$(mktemp) && out=$(mktemp -d) && env -u GOFLAGS -u DISPATCH_READ_DRIVE_ROWS DISPATCH_ROUTE_SWEEP_SECONDS=1 go test -tags testhooks . -count=1 -v -run '^(TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter|TestTheMountedServerHoldsAHiddenViewerOnEveryRow)Part[0-9]+$' > "$log" && test "$(grep -c -E '^--- PASS: Test(EveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter|TheMountedServerHoldsAHiddenViewerOnEveryRow)Part[0-9]+ ' "$log")" = 16 && awk -F'\t' -v out="$out" '/route sweep seconds\t/ { f = out "/" substr($2, index($2, "/") + 1); if (!seen[f]++) print "row\tseconds" > f; print $3 "\t" $4 > f }' "$log" && mv "$out/read_drive_seconds.tsv" "$out/sight_walk_seconds.tsv" testdata/

// routeSweepSecondsVariable turns on logRowSeconds.
const routeSweepSecondsVariable = "DISPATCH_ROUTE_SWEEP_SECONDS"

// logRowSeconds logs, where DISPATCH_ROUTE_SWEEP_SECONDS is set, the seconds a row took, in the
// line the regeneration command above reads: its seconds file, the row and its seconds.
func logRowSeconds(t *testing.T, path, row string, took time.Duration) {
	t.Helper()
	if os.Getenv(routeSweepSecondsVariable) != "" {
		t.Logf("route sweep seconds\t%s\t%s\t%.3f", path, row, max(took.Seconds(), 0.001))
	}
}

// logUnusedSeconds logs each row the seconds file at path lists that is none of rows: its seconds
// weigh no row, so the file is stale there and the deal is no less whole.
func logUnusedSeconds(t *testing.T, path string, seconds rowSeconds, rows []string) {
	t.Helper()
	for _, row := range unusedSeconds(seconds, rows) {
		t.Logf("%s lists %s, which is no row of the list, so its seconds weigh no row; write the file again (route_sweep_deal_test.go says how)", path, row)
	}
}

// unusedSeconds is the rows seconds lists that are none of rows, in order.
func unusedSeconds(seconds rowSeconds, rows []string) []string {
	listed := map[string]bool{}
	for _, row := range rows {
		listed[row] = true
	}
	var unused []string
	for _, row := range slices.Sorted(maps.Keys(seconds)) {
		if !listed[row] {
			unused = append(unused, row)
		}
	}
	return unused
}

// rowSeconds is each row's measured seconds, by its "METHOD pattern".
type rowSeconds map[string]float64

// rowForm is the form of a row: a method, a space and a path.
var rowForm = regexp.MustCompile(`^[A-Z]+ /\S*$`)

// parseRowSeconds reads a seconds file: the header "row\tseconds", then one line for each row, its
// "METHOD pattern" and its seconds, a positive number. A line of another shape, a second line for a
// row or another header is an error.
func parseRowSeconds(raw string) (rowSeconds, error) {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if lines[0] != "row\tseconds" {
		return nil, fmt.Errorf("opens %q, want the header row, seconds", lines[0])
	}
	seconds := rowSeconds{}
	for at, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != 2 || !rowForm.MatchString(fields[0]) {
			return nil, fmt.Errorf("line %d is %q, want a row (a method, a space and a path) and its seconds", at+2, line)
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
			return nil, fmt.Errorf("line %d gives %q seconds, want a positive number", at+2, fields[1])
		}
		if _, twice := seconds[fields[0]]; twice {
			return nil, fmt.Errorf("line %d lists %s a second time", at+2, fields[0])
		}
		seconds[fields[0]] = value
	}
	return seconds, nil
}

func readRowSeconds(t *testing.T, path string) rowSeconds {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the measured seconds of the rows: %v", err)
	}
	seconds, err := parseRowSeconds(string(raw))
	if err != nil {
		t.Fatalf("%s %v", path, err)
	}
	return seconds
}

// weigh is the seconds each row of rows weighs: its measured seconds, or, for a row seconds does
// not list, the median of the rows of rows it lists (one second where it lists none).
func (seconds rowSeconds) weigh(rows []string) func(string) float64 {
	var known []float64
	for _, row := range rows {
		if value, ok := seconds[row]; ok {
			known = append(known, value)
		}
	}
	unknown := 1.0
	if len(known) > 0 {
		slices.Sort(known)
		unknown = known[len(known)/2]
	}
	return func(row string) float64 {
		if value, ok := seconds[row]; ok {
			return value
		}
		return unknown
	}
}

// dealBySeconds deals rows to lanes: heaviest first (rows of equal weight in rows' order), each to
// the lane that holds the fewest seconds so far, the first such lane on a tie. Each lane keeps its
// rows in rows' order.
func dealBySeconds(rows []string, lanes int, weigh func(string) float64) [][]string {
	order := make([]int, len(rows))
	for at := range order {
		order[at] = at
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(weigh(rows[b]), weigh(rows[a])) })
	load := make([]float64, lanes)
	held := make([][]int, lanes)
	for _, at := range order {
		lightest := 0
		for lane := 1; lane < lanes; lane++ {
			if load[lane] < load[lightest] {
				lightest = lane
			}
		}
		load[lightest] += weigh(rows[at])
		held[lightest] = append(held[lightest], at)
	}
	dealt := make([][]string, lanes)
	for lane, ats := range held {
		slices.Sort(ats)
		for _, at := range ats {
			dealt[lane] = append(dealt[lane], rows[at])
		}
	}
	return dealt
}

// dealProblems is what is wrong with a deal of rows to lanes (dealt), each lane named by name: a
// deal of other than lanes lanes, a lane dealt no row, a row dealt to no lane or to more than one,
// and a lane dealt a row that is none of rows.
func dealProblems(rows []string, dealt [][]string, lanes int, name func(lane int) string) []string {
	listed := map[string]bool{}
	for _, row := range rows {
		listed[row] = true
	}
	var problems []string
	if len(dealt) != lanes {
		problems = append(problems, fmt.Sprintf("the deal has %d lanes, want %d", len(dealt), lanes))
	}
	lanesOf := map[string][]string{}
	for lane, held := range dealt {
		if len(held) == 0 {
			problems = append(problems, fmt.Sprintf("%s is dealt no row", name(lane)))
		}
		for _, row := range held {
			if !listed[row] {
				problems = append(problems, fmt.Sprintf("%s is dealt %s, which is no row of the list", name(lane), row))
			}
			lanesOf[row] = append(lanesOf[row], name(lane))
		}
	}
	for _, row := range rows {
		switch lanes := lanesOf[row]; len(lanes) {
		case 1:
		case 0:
			problems = append(problems, fmt.Sprintf("%s is dealt to no lane", row))
		default:
			problems = append(problems, fmt.Sprintf("%s is dealt to %s, want one", row, strings.Join(lanes, " and ")))
		}
	}
	return problems
}

// crowdedHeavyRows names each row of dealt heavier than a lane's even share of the rest that
// shares its lane with another row, and counts the rows that heavy.
func crowdedHeavyRows(dealt [][]string, weigh func(string) float64, name func(lane int) string) (heavy int, crowded []string) {
	total := 0.0
	for _, held := range dealt {
		for _, row := range held {
			total += weigh(row)
		}
	}
	for lane, held := range dealt {
		for _, row := range held {
			if share := (total - weigh(row)) / float64(len(dealt)-1); weigh(row) > share {
				heavy++
				if len(held) != 1 {
					crowded = append(crowded, fmt.Sprintf("%s weighs %.2f s, more than the %.2f s each other lane holds on average, and %s holds %d rows, want it alone",
						row, weigh(row), share, name(lane), len(held)))
				}
			}
		}
	}
	return heavy, crowded
}

// TestTheRouteSweepDealsNameWhatTheyMissOrRepeat plants each fault dealProblems and
// parseRowSeconds name, on the read drive's own rows, seconds and deal, shows a stale weight is
// only logged and a missing one weighs the median, and holds the deal to leaving a row heavier
// than a lane's even share of the rest alone in its lane.
func TestTheRouteSweepDealsNameWhatTheyMissOrRepeat(t *testing.T) {
	t.Parallel()
	rows, _ := drivenRows(t, readWritesNothing)
	seconds := readRowSeconds(t, driveSecondsPath)
	logUnusedSeconds(t, driveSecondsPath, seconds, rows)
	dealt := driveDeal(rows, seconds)
	lanes := driveParts * driveWorlds
	if problems := dealProblems(rows, dealt, lanes, driveLaneName); len(problems) != 0 {
		t.Fatalf("the read drive's deal: %v", problems)
	}
	expect := func(t *testing.T, dealt [][]string, opens string) {
		t.Helper()
		problems := dealProblems(rows, dealt, lanes, driveLaneName)
		if len(problems) != 1 || !strings.HasPrefix(problems[0], opens) {
			t.Errorf("the check of the deal says %q, want one problem that opens %q", problems, opens)
		}
	}
	spoil := func(change func(dealt [][]string) [][]string) [][]string {
		spoiled := make([][]string, len(dealt))
		for lane, held := range dealt {
			spoiled[lane] = slices.Clone(held)
		}
		return change(spoiled)
	}
	many := slices.IndexFunc(dealt, func(held []string) bool { return len(held) > 1 })
	if many < 0 || many == len(dealt)-1 {
		t.Fatalf("the read drive's deal holds no lane of two rows before its last lane: %v", dealt)
	}
	moved := dealt[many][0]
	t.Run("a row dealt to no lane", func(t *testing.T) {
		expect(t, spoil(func(d [][]string) [][]string { d[many] = d[many][1:]; return d }), moved+" is dealt to no lane")
	})
	t.Run("a row dealt to two lanes", func(t *testing.T) {
		expect(t, spoil(func(d [][]string) [][]string { d[many+1] = append(d[many+1], moved); return d }),
			moved+" is dealt to "+driveLaneName(many)+" and "+driveLaneName(many+1)+", want one")
	})
	t.Run("a lane dealt a row of no list", func(t *testing.T) {
		expect(t, spoil(func(d [][]string) [][]string { d[2] = append(d[2], "GET /api/v1/nowhere"); return d }),
			driveLaneName(2)+" is dealt GET /api/v1/nowhere, which is no row of the list")
	})
	t.Run("a lane dealt no row", func(t *testing.T) {
		expect(t, spoil(func(d [][]string) [][]string {
			d[len(d)-2] = append(d[len(d)-2], d[len(d)-1]...)
			d[len(d)-1] = nil
			return d
		}), driveLaneName(len(dealt)-1)+" is dealt no row")
	})
	t.Run("a deal of one lane more than the parts drive", func(t *testing.T) {
		expect(t, spoil(func(d [][]string) [][]string {
			extra := []string{d[many][0]}
			d[many] = d[many][1:]
			return append(d, extra)
		}), fmt.Sprintf("the deal has %d lanes, want %d", lanes+1, lanes))
	})
	t.Run("a measured row that is no row of the list", func(t *testing.T) {
		stale := maps.Clone(seconds)
		stale["GET /api/v1/nowhere"] = 100
		want := append(unusedSeconds(seconds, rows), "GET /api/v1/nowhere")
		slices.Sort(want)
		if unused := unusedSeconds(stale, rows); !slices.Equal(unused, want) {
			t.Errorf("the stale seconds name %q as weighing no row, want %q", unused, want)
		}
		if problems := dealProblems(rows, driveDeal(rows, stale), lanes, driveLaneName); len(problems) != 0 {
			t.Errorf("the deal by the stale seconds: %v, want every row dealt once", problems)
		}
	})
	t.Run("a measured row the table no longer lists", func(t *testing.T) {
		measured := maps.Clone(seconds)
		measured[moved] = 1
		fewer := slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return row == moved })
		want := append(unusedSeconds(measured, rows), moved)
		slices.Sort(want)
		if unused := unusedSeconds(measured, fewer); !slices.Equal(unused, want) {
			t.Errorf("with %s dropped from the table, the seconds name %q as weighing no row, want %q", moved, unused, want)
		}
		if problems := dealProblems(fewer, driveDeal(fewer, measured), lanes, driveLaneName); len(problems) != 0 {
			t.Errorf("the deal of the table without %s: %v, want every row dealt once", moved, problems)
		}
	})
	t.Run("a row the seconds file does not list", func(t *testing.T) {
		unmeasured := maps.Clone(seconds)
		delete(unmeasured, moved)
		var known []float64
		for _, row := range rows {
			if value, listed := seconds[row]; listed && row != moved {
				known = append(known, value)
			}
		}
		slices.Sort(known)
		want := 1.0
		if len(known) > 0 {
			want = known[len(known)/2]
		}
		if got := unmeasured.weigh(rows)(moved); got != want {
			t.Errorf("%s, which the seconds file does not list, weighs %v s, want the median of the rows it lists (one second where it lists none), %v s", moved, got, want)
		}
		if problems := dealProblems(rows, driveDeal(rows, unmeasured), lanes, driveLaneName); len(problems) != 0 {
			t.Errorf("the deal with %s not measured: %v, want every row dealt once", moved, problems)
		}
	})
	t.Run("a seconds file that lists no row", func(t *testing.T) {
		if got := (rowSeconds{}).weigh(rows)(moved); got != 1 {
			t.Errorf("%s, with no row measured, weighs %v s, want one second", moved, got)
		}
		if problems := dealProblems(rows, driveDeal(rows, rowSeconds{}), lanes, driveLaneName); len(problems) != 0 {
			t.Errorf("the deal with no row measured: %v, want every row dealt once", problems)
		}
	})
	for _, row := range []struct{ name, raw, says string }{
		{"another header", "route\tseconds\nGET /a\t1\n", "opens \"route\\tseconds\""},
		{"a line of three fields", "row\tseconds\nGET /a\t1\t2\n", "line 2 is"},
		{"a line with no row", "row\tseconds\n\t1\n", "line 2 is"},
		{"a row that is no method and path", "row\tseconds\ngarbage\t1\n", "line 2 is"},
		{"a row with a lowercase method", "row\tseconds\nget /a\t1\n", "line 2 is"},
		{"a row of a path with a space", "row\tseconds\nGET /a b\t1\n", "line 2 is"},
		{"no seconds", "row\tseconds\nGET /a\tx\n", "line 2 gives \"x\" seconds"},
		{"zero seconds", "row\tseconds\nGET /a\t0\n", "line 2 gives \"0\" seconds"},
		{"negative seconds", "row\tseconds\nGET /a\t-1\n", "line 2 gives \"-1\" seconds"},
		{"seconds that are no number", "row\tseconds\nGET /a\tNaN\n", "line 2 gives \"NaN\" seconds"},
		{"endless seconds", "row\tseconds\nGET /a\tInf\n", "line 2 gives \"Inf\" seconds"},
		{"a row listed twice", "row\tseconds\nGET /a\t1\nGET /a\t2\n", "line 3 lists GET /a a second time"},
	} {
		t.Run("a seconds file with "+row.name, func(t *testing.T) {
			if _, err := parseRowSeconds(row.raw); err == nil || !strings.HasPrefix(err.Error(), row.says) {
				t.Errorf("parseRowSeconds(%q) = %v, want an error that opens %q", row.raw, err, row.says)
			}
		})
	}
	t.Run("a heavy row beside a light one", func(t *testing.T) {
		weights := rowSeconds{"GET /heavy": 10, "GET /light": 1, "GET /other": 1}
		lane := func(lane int) string { return fmt.Sprintf("lane %d", lane+1) }
		if heavy, crowded := crowdedHeavyRows([][]string{{"GET /heavy"}, {"GET /light", "GET /other"}}, weights.weigh(nil), lane); heavy != 1 || len(crowded) != 0 {
			t.Errorf("a heavy row alone: %d heavy, crowded %q; want 1 heavy, none crowded", heavy, crowded)
		}
		heavy, crowded := crowdedHeavyRows([][]string{{"GET /heavy", "GET /light"}, {"GET /other"}}, weights.weigh(nil), lane)
		if heavy != 1 || len(crowded) != 1 || !strings.HasPrefix(crowded[0], "GET /heavy weighs 10.00 s") {
			t.Errorf("a heavy row beside a light one: %d heavy, crowded %q; want GET /heavy named", heavy, crowded)
		}
	})
	heavy, crowded := crowdedHeavyRows(dealt, seconds.weigh(rows), driveLaneName)
	for _, problem := range crowded {
		t.Error(problem)
	}
	t.Logf("%d read rows dealt to %d lanes by %s; %d rows heavier than a lane's share of the rest, each alone", len(rows), len(dealt), driveSecondsPath, heavy)
}
