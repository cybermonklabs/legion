package fetch_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/bazelci/fetch"
)

// inventoryPath is bazel/fetch/targets.json from this package's directory: the source tree under
// go test, and the runfiles tree, which holds it at the same path, under Bazel.
var inventoryPath = filepath.Join("..", "..", "..", "bazel", "fetch", "targets.json")

// checkGoWorkSum is the target the fourth run of c-fetch-outage leaves unforced beside the eight.
const checkGoWorkSum = "//.github/scripts:check_go_work_sum"

func loadInventory(t *testing.T) fetch.Inventory {
	t.Helper()
	inventory, err := fetch.LoadInventory(inventoryPath)
	if err != nil {
		t.Fatal(err)
	}
	return inventory
}

// forcedRun is the third run of c-fetch-outage over inventory: each target outside the exceptions
// holds its own marker, and each marker's digest changed but those of the labels omitted.
func forcedRun(inventory fetch.Inventory, omitted ...string) (fetch.Holders, map[string]bool) {
	holders := fetch.Holders{}
	changed := map[string]bool{}
	for _, target := range inventory.Targets {
		if target.Exception {
			continue
		}
		marker := fetch.MarkerName(target.Label)
		holders[target.Label] = []string{marker}
		if !slices.Contains(omitted, target.Label) {
			changed[marker] = true
		}
	}
	return holders, changed
}

// The inventory's exceptions are R13's eight labels, and a run that forces every other target of
// the inventory leaves exactly those eight unforced.
func TestFetchExceptionSetIsExactlyApprovedEight(t *testing.T) {
	inventory := loadInventory(t)
	var excepted []string
	for _, target := range inventory.Targets {
		if target.Exception {
			excepted = append(excepted, target.Label)
		}
	}
	slices.Sort(excepted)
	if !slices.Equal(excepted, fetch.ApprovedExceptions) {
		t.Fatalf("the inventory excepts %q, and R13 approves exactly %q", excepted, fetch.ApprovedExceptions)
	}
	if len(inventory.Targets) <= len(fetch.ApprovedExceptions) {
		t.Fatalf("the inventory lists %d targets: no runtime fetcher beside the eight exceptions", len(inventory.Targets))
	}

	holders, changed := forcedRun(inventory)
	comparison := fetch.Compare(fetch.Unforced(inventory, holders, changed))
	if err := comparison.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(comparison.Unforced, fetch.ApprovedExceptions) {
		t.Fatalf("unforced %q, want the eight %q", comparison.Unforced, fetch.ApprovedExceptions)
	}
}

// The fourth run leaves //.github/scripts:check_go_work_sum's marker at 0 beside the eight, and the
// comparison fails naming it as excepted outside R13.
func TestFetchExceptionComparisonRejectsNinth(t *testing.T) {
	inventory := loadInventory(t)
	holders, changed := forcedRun(inventory, checkGoWorkSum)
	comparison := fetch.Compare(fetch.Unforced(inventory, holders, changed))
	err := comparison.Err()
	if err == nil {
		t.Fatalf("the comparison passed with %s unforced beside the eight", checkGoWorkSum)
	}
	if !slices.Equal(comparison.Extra, []string{checkGoWorkSum}) || len(comparison.Missing) != 0 {
		t.Fatalf("extra %q and missing %q, want extra [%s] and no missing", comparison.Extra, comparison.Missing, checkGoWorkSum)
	}
	if !strings.Contains(err.Error(), checkGoWorkSum) || !strings.Contains(err.Error(), "excepted outside R13") {
		t.Fatalf("the comparison's error does not name %s as excepted outside R13: %v", checkGoWorkSum, err)
	}
}

// testdata/rdeps.graph is an excerpt of `bazel query 'rdeps(//..., @cache_fetch_drill//:*, 1)'
// --output=graph --nograph:factored` at this tree: the marker names the repository rule wrote,
// an edge between two targets, and a go_test_part that holds its go_test's marker beside its own.
func readGraph(t *testing.T) fetch.Holders {
	t.Helper()
	graph, err := os.Open(filepath.Join("testdata", "rdeps.graph"))
	if err != nil {
		t.Fatal(err)
	}
	defer graph.Close()
	holders, err := fetch.ParseQueryGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	return holders
}

// Each marker bazel/fetch/repositories.bzl named is MarkerName of its holder's label, the edge
// between two targets holds no marker, and each name reads back as its label.
func TestQueryGraphNamesEachHoldersMarkerAsMarkerNameDoes(t *testing.T) {
	holders := readGraph(t)
	if _, found := holders["//packages/pi-legion:bun_test"]; found {
		t.Fatalf("the edge from one target to another made a holder: %q", holders["//packages/pi-legion:bun_test"])
	}
	if len(holders) != 4 {
		t.Fatalf("holders %q, want the four targets that hold a marker", holders)
	}
	for holder, markers := range holders {
		if !slices.Contains(markers, fetch.MarkerName(holder)) {
			t.Errorf("%s holds %q and not %q, MarkerName of its label", holder, markers, fetch.MarkerName(holder))
		}
		for _, marker := range markers {
			owner, err := fetch.MarkerTarget(marker)
			if err != nil || fetch.MarkerName(owner) != marker {
				t.Errorf("the marker %q reads back as %q (%v), which MarkerName does not name it", marker, owner, err)
			}
		}
	}
	if got := holders["//packages/envoy/internal/dispatch/api:api_alone_test"]; len(got) != 2 {
		t.Errorf("api_alone_test holds %q, want its own marker and api_test's", got)
	}
}

// A target is forced by its own marker alone: the part that holds its go_test's changed marker,
// and its own at 0, was not forced.
func TestUnforcedCountsATargetsOwnMarkerAlone(t *testing.T) {
	holders := readGraph(t)
	inventory := fetch.Inventory{Targets: []fetch.Target{
		{Label: "//packages/envoy/internal/dispatch/api:api_alone_test"},
		{Label: "//packages/envoy/internal/dispatch/api:api_test"},
	}}
	changed := map[string]bool{fetch.MarkerName("//packages/envoy/internal/dispatch/api:api_test"): true}
	if got := fetch.Unforced(inventory, holders, changed); !slices.Equal(got, []string{"//packages/envoy/internal/dispatch/api:api_alone_test"}) {
		t.Fatalf("unforced %q, want api_alone_test alone", got)
	}
}

// MarkerOf reads a marker's name from each spelling of its label and from its file's path under
// an execution root, and from nothing else.
func TestMarkerOfReadsEachSpelling(t *testing.T) {
	name := fetch.MarkerName(checkGoWorkSum)
	for _, s := range []string{
		"@cache_fetch_drill//:" + name,
		"@@+_repo_rules4+cache_fetch_drill//:" + name,
		"external/+_repo_rules4+cache_fetch_drill/" + name,
		"bazel-out/../external/+_repo_rules4+cache_fetch_drill/" + name,
	} {
		if got, ok := fetch.MarkerOf(s); !ok || got != name {
			t.Errorf("MarkerOf(%q) = %q, %v; want %q", s, got, ok, name)
		}
	}
	for _, s := range []string{
		"//.github/scripts:check_go_work_sum",
		"@other_repo//:" + name,
		"external/other_repo/" + name,
		"external/+_repo_rules4+cache_fetch_drill/sub/" + name,
	} {
		if got, ok := fetch.MarkerOf(s); ok {
			t.Errorf("MarkerOf(%q) = %q, a marker", s, got)
		}
	}
}
