package main

import (
	"slices"
	"testing"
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
