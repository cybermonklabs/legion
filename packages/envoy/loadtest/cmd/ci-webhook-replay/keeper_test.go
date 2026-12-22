package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// A keeper leaves out the CI copies only where it has a filter and none of its filters matches a
// subject the observer's CI pattern (ciCopyFilter) matches: a wildcard in the first token, a
// repository's whole lane and an explicit CI filter all reach the copies, and a keeper with no
// filter reaches every subject.
func TestAKeeperLeavesOutTheCICopiesOnlyWhereNoFilterReachesThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		filters  []string
		reaching []string
		ok       bool
	}{
		{"another kind of GitHub's lane", []string{"notifications.github.*.*.pr.>", "notifications.dispatch.>"}, nil, true},
		{"an explicit CI filter", []string{"notifications.github.*.*.ci.>"}, []string{"notifications.github.*.*.ci.>"}, false},
		{"a wildcard first token", []string{"notifications.dispatch.>", "*.github.>"}, []string{"*.github.>"}, false},
		{"a repository's whole lane", []string{"notifications.github.acme.widgets.>"}, []string{"notifications.github.acme.widgets.>"}, false},
		{"every subject", []string{">"}, []string{">"}, false},
		{"one CI event of one repository", []string{"notifications.github.acme.widgets.ci.check_run.>"}, []string{"notifications.github.acme.widgets.ci.check_run.>"}, false},
		{"no filter", nil, nil, false},
	} {
		reaching, ok := keeperLeavesOutCI(row.filters)
		if ok != row.ok || !slices.Equal(reaching, row.reaching) {
			t.Errorf("%s: keeperLeavesOutCI(%q) = %q, %t; want %q, %t", row.name, row.filters, reaching, ok, row.reaching, row.ok)
		}
	}
}

// keeperFilters reads both of a consumer's filter fields and leaves out the empty one.
func TestAKeepersFiltersAreReadFromBothFields(t *testing.T) {
	t.Parallel()
	filters, err := keeperFilters([]byte(`{"config":{"filter_subject":"","filter_subjects":["notifications.dispatch.>","*.github.>"]}}`))
	if err != nil || !slices.Equal(filters, []string{"notifications.dispatch.>", "*.github.>"}) {
		t.Fatalf("keeperFilters = %q, %v; want both filter_subjects and no empty filter", filters, err)
	}
}

// The keeper the listener makes (bus.RetentionDurableConfig) leaves out the CI copies.
func TestTheListenersKeeperLeavesOutTheCICopies(t *testing.T) {
	t.Parallel()
	filters := bus.RetentionDurableConfig().FilterSubjects
	if reaching, ok := keeperLeavesOutCI(filters); !ok {
		t.Fatalf("keeperLeavesOutCI(the listener's keeper filters %q) = %q, false; want true", filters, reaching)
	}
}

// keeper exits 0 for a keeper that leaves out the CI copies, 1 for one a filter of which reaches
// them, and 2 (UNKNOWN) where it cannot judge: no info file, info that does not decode, or a keeper
// with no filter.
func TestTheKeeperCommandTellsAReachFromAKeeperItCannotJudge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var printed strings.Builder
	for _, row := range []struct {
		name, path string
		code       int
	}{
		{"a keeper of non-CI filters", file("clean.json", `{"config":{"filter_subjects":["notifications.github.*.*.pr.>","notifications.dispatch.>"]}}`), 0},
		{"a keeper with *.github.>", file("wild.json", `{"config":{"filter_subjects":["notifications.dispatch.>","*.github.>"]}}`), 1},
		{"a keeper with >", file("all.json", `{"config":{"filter_subject":">"}}`), 1},
		{"a keeper with an explicit CI filter", file("ci.json", `{"config":{"filter_subjects":["notifications.github.*.*.ci.>"]}}`), 1},
		{"a keeper with no filter", file("none.json", `{"config":{"filter_subject":""}}`), 2},
		{"info that does not decode", file("bad.json", `not json`), 2},
		{"no info file", filepath.Join(dir, "missing.json"), 2},
	} {
		err := keeper([]string{"-consumer", row.path}, &printed)
		if got := exitCode(err); got != row.code {
			t.Errorf("%s: keeper exits %d (%v), want %d", row.name, got, err, row.code)
		}
		if unknown := errors.Is(err, errKeeperUnknown); unknown != (row.code == 2) {
			t.Errorf("%s: errors.Is(err, errKeeperUnknown) = %t (%v), want %t", row.name, unknown, err, row.code == 2)
		}
		if line := printed.String(); (line != "") != (row.code == 0) {
			t.Errorf("%s: the keeper printed %q, want a line only where it passes", row.name, line)
		}
		printed.Reset()
	}
}
