//go:build !race

// The route pass's ledger: testdata/route_pass.tsv, one row per GET route the router mounts in
// routes() (the two sockets register mounts outside it are not in it), and the test that holds the
// pass's reading of each route to it. The pass itself - the program loaded from source and built to
// SSA, and the walk of one handler over it - is route_pass_graph_test.go, and what a function value
// or a package-level variable may hold is route_pass_values_test.go. The three files run in
// api_route_pass_test alone, in the plain build: the race build would slow the type checker several
// times over and the load holds the module's syntax, so each carries `//go:build !race` and no race
// target compiles them.

package api

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// routePassLedger is the ledger the pass is held to: one row per GET route the router mounts, by
// its pattern, with the rows it reads as the route survey classed them (reads), whether the pass
// finds the route checked (checked), and the part of a checked route's answer a reviewed reading
// found leaking, with its evidence (leak).
const routePassLedger = "testdata/route_pass.tsv"

// routePassHeader is the ledger's first line.
const routePassHeader = "pattern\treads\tchecked\tleak"

// routePassReads are the classes a ledger row's reads may name: a project's rows (P), a session's
// or a person's own rows (S), a repository's (G), the rows of other routes a read of several
// records runs (M), and no project data (D). A route the pass calls checked only because it reads
// no table of a class other than N (or only tables that have their live policy) is held by no
// statement of its own, so its row names D or the leak its answer carries, and the test fails any
// other pair: the two columns cannot drift apart.
var routePassReads = []string{"P", "S", "G", "M", "D"}

// TestTheRoutePassPairIsTheLedgers computes, for each GET route, whether it is checked: its
// handler reaches a viewer sink (routePassViewerSinks), the route passes withinSeenDocument, it is
// classed sightPath, or every table of a class other than N its handler reads has its live policy
// (store.RowSecurityTable.Live), which a route that reads no such table meets. The walk does not
// enter the caller's resolution ((*server).optionalActor): it reads a credential's row
// (agent_tokens, class W), which authenticates the caller and is no project's row, and every
// authenticated route reaches it. A route that serves other routes through a mux
// (routePassDispatches) reads what they read and is checked only where each of them is. The test
// fails where a route's checked differs from the ledger's, where the count of routes that read
// project rows with no check rises past the ledger's, where a route and a ledger row do not pair
// up, where a route is checked because it reads no table (or only live ones) while its walk leaves
// a call it cannot resolve, and where a checked route that composes a leaking route names no leak;
// and it logs the pair: that count, and the checked routes whose ledger row names a leak over
// every checked route.
func TestTheRoutePassPairIsTheLedgers(t *testing.T) {
	t.Parallel()
	pass := loadRoutePass(t)
	ledger := readRoutePassLedger(t)

	var computed []routePassRow
	byName := map[string]*routePassRow{}
	var faults []string
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet {
			continue
		}
		row, err := pass.row(route)
		if err != nil {
			faults = append(faults, err.Error())
			continue
		}
		computed = append(computed, row)
	}
	for index := range computed {
		byName[http.MethodGet+" "+computed[index].pattern] = &computed[index]
	}
	// A route that serves other routes through a mux (routePassDispatches) answers each of them as
	// its single read answers it: it reads what they read, and it is checked only where each of them
	// is and its own handler is.
	for index := range computed {
		row := &computed[index]
		for _, name := range row.composes {
			child, mounted := byName[name]
			if !mounted {
				faults = append(faults, fmt.Sprintf("GET %s: it composes %s, which is no GET route the table mounts", row.pattern, name))
				continue
			}
			if len(child.composes) > 0 {
				faults = append(faults, fmt.Sprintf("GET %s: it composes %s, which composes routes in turn", row.pattern, name))
				continue
			}
			for table := range child.tables {
				if _, held := row.tables[table]; !held {
					row.tables[table] = name
				}
			}
			for sink := range child.sinks {
				if _, held := row.sinks[sink]; !held {
					row.sinks[sink] = name
				}
			}
			if !child.checked && row.checked {
				row.checked, row.why = false, "composes "+name+", which "+child.why
			}
		}
	}
	if len(faults) > 0 {
		t.Fatalf("the route pass cannot walk %d GET routes:\n%s", len(faults), strings.Join(faults, "\n"))
	}
	writeRoutePassComputed(t, computed)

	unchecked, checked, leaking := 0, 0, 0
	seen := map[string]bool{}
	for _, row := range computed {
		seen[row.pattern] = true
		held, ok := ledger[row.pattern]
		if row.checked {
			checked++
			if held.leak != "" {
				leaking++
			}
		} else {
			unchecked++
		}
		switch {
		case !ok:
			t.Errorf("GET %s is mounted and the ledger holds no row for it; the pass reads it checked=%s (%s)", row.pattern, yesNo(row.checked), row.why)
		case held.checked != row.checked:
			t.Errorf("GET %s: the ledger says checked=%s and the pass reads checked=%s (%s); tables %s; sinks %s",
				row.pattern, yesNo(held.checked), yesNo(row.checked), row.why, row.tableList(), row.sinkList())
		}
		if row.checked && row.vacuous && len(row.unresolved) > 0 {
			t.Errorf("GET %s %s, and its walk leaves %d call(s) it cannot resolve, any of which may read a project's rows: %s",
				row.pattern, row.why, len(row.unresolved), strings.Join(row.unresolved, "; "))
		}
		if row.checked && row.vacuous && held.reads != "D" && held.leak == "" {
			t.Errorf("GET %s %s, so its answer is held by no statement of its own, and the ledger says it reads %s rows and names no leak: give it reads D with its reason, or the leak its answer carries",
				row.pattern, row.why, held.reads)
		}
		if row.checked && held.leak == "" {
			for _, name := range row.composes {
				if child := ledger[strings.TrimPrefix(name, http.MethodGet+" ")]; child.leak != "" {
					t.Errorf("GET %s composes %s, whose ledger row names a leak, and its own row names none", row.pattern, name)
				}
			}
		}
	}
	ledgerUnchecked := 0
	for pattern, held := range ledger {
		if !held.checked {
			ledgerUnchecked++
		}
		if !seen[pattern] {
			t.Errorf("the ledger holds a row for GET %s, which the router does not mount", pattern)
		}
	}
	t.Logf("route pass pair: GET routes reading project rows with no check: %d; checked routes leaking part of their answer: %d of %d",
		unchecked, leaking, checked)
	if unchecked > ledgerUnchecked {
		t.Errorf("GET routes reading project rows with no check rose from the ledger's %d to %d", ledgerUnchecked, unchecked)
	}
}

// routePassRow is one GET route as the pass reads it, or as the ledger holds it: its pattern,
// whether it is checked and why, the classed tables its handler reads, each with the function whose
// constant names it, and the viewer sinks it reaches, each with the function that reaches it.
type routePassRow struct {
	pattern string
	reads   string
	checked bool
	leak    string
	why     string
	handler string
	tables  map[string]string
	sinks   map[string]string
	// vacuous says the route is checked because it reads no table of a class other than N, or only
	// tables that have their live policy: a reading only a complete walk proves.
	vacuous bool
	// unresolved is each call the walk could not follow, with the function that makes it: a call
	// of a function value it cannot trace, or a dispatch through http.ServeMux or an http.Handler.
	unresolved []string
	// composes is each route, "GET <pattern>", the route serves through a mux (routePassDispatches).
	composes []string
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// tableList is the row's tables, each with its class and the function whose constant names it.
func (row routePassRow) tableList() string {
	names := slices.Sorted(maps.Keys(row.tables))
	listed := make([]string, len(names))
	for index, name := range names {
		listed[index] = fmt.Sprintf("%s:%s<-%s", name, store.RowSecurityClasses[name].Class, row.tables[name])
	}
	return "[" + strings.Join(listed, " ") + "]"
}

// sinkList is the row's viewer sinks, each with the function that reaches it.
func (row routePassRow) sinkList() string {
	names := slices.Sorted(maps.Keys(row.sinks))
	listed := make([]string, len(names))
	for index, name := range names {
		listed[index] = name + "<-" + row.sinks[name]
	}
	return "[" + strings.Join(listed, " ") + "]"
}

// readRoutePassLedger reads the ledger, by pattern, failing on a malformed or repeated row.
func readRoutePassLedger(t *testing.T) map[string]routePassRow {
	t.Helper()
	text, err := os.ReadFile(routePassLedger)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
	if len(lines) == 0 || lines[0] != routePassHeader {
		t.Fatalf("%s: its first line is not %q", routePassLedger, routePassHeader)
	}
	ledger := map[string]routePassRow{}
	for number, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("%s:%d: %d fields, not 4", routePassLedger, number+2, len(fields))
		}
		row := routePassRow{pattern: fields[0], reads: fields[1], leak: fields[3]}
		switch fields[2] {
		case "yes":
			row.checked = true
		case "no":
		default:
			t.Fatalf("%s:%d: checked is %q, not yes or no", routePassLedger, number+2, fields[2])
		}
		if !slices.Contains(routePassReads, row.reads) {
			t.Fatalf("%s:%d: reads is %q, not one of %v", routePassLedger, number+2, row.reads, routePassReads)
		}
		if !row.checked && row.leak != "" {
			t.Fatalf("%s:%d: GET %s is unchecked and names a leak; a leak is a part of a checked route's answer", routePassLedger, number+2, row.pattern)
		}
		if _, repeated := ledger[row.pattern]; repeated {
			t.Fatalf("%s:%d: GET %s has a row already", routePassLedger, number+2, row.pattern)
		}
		ledger[row.pattern] = row
	}
	return ledger
}

// writeRoutePassComputed writes the rows the pass computed, with each row's handler, reason,
// tables and sinks, into the test's undeclared outputs, where a run's artifact keeps them for the
// change that moves a route to read.
func writeRoutePassComputed(t *testing.T, rows []routePassRow) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return
	}
	var text strings.Builder
	text.WriteString("pattern\tchecked\twhy\thandler\ttables\tsinks\tcomposes\tunresolved\n")
	for _, row := range rows {
		fmt.Fprintf(&text, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", row.pattern, yesNo(row.checked), row.why, row.handler, row.tableList(), row.sinkList(),
			strings.Join(row.composes, " "), strings.Join(row.unresolved, "; "))
	}
	if err := os.WriteFile(filepath.Join(dir, "route_pass_computed.tsv"), []byte(text.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
