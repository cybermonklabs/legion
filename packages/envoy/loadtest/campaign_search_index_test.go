package main

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCampaignMakesNoCloneOfACopyWhoseSearchIndexBuildBreaksTheRule(t *testing.T) {
	t.Parallel()
	const fix = "dispatch://example/comment/search-index-fix"
	for _, c := range []struct{ copy, shape, outcome, breaks string }{
		{tableCopyPrepared, "prod-32", "search-build-failed", "dispatch-fill's search index build failed: " + testSearchFailedLine},
		{tableCopyPrepared, "prod-32", "search-index-main", "search_items_search is " + testMainSearchIndex + ", not one ending with the head's USING gin (project_key, kind, search) WITH (fastupdate=off)"},
		{tableCopyPrepared, "prod-32", "search-index-next", "search_items_search_next is left"},
		{tableCopyPrepared, "prod-32", "search-index-old", "search_items_search_old is left"},
		{tableCopyAPrime, "n4-48-inrow", "search-index-next", "search_items_search_next is left"},
	} {
		t.Run(c.copy+"/"+c.outcome, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{c.copy: {c.outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			kept := map[string]string{tableCopyPrepared: tableCopyAPrime, tableCopyAPrime: tableCopyPrepared}[c.copy]
			held, other := copyOfState(st, 1, c.copy), copyOfState(st, 1, kept)
			key := held.Instance + "@" + stampUTC(testCampaignSnapshot)
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-search-index-fix "+key+"=REFERENCE") ||
				len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("the campaign ended with %v and cloned the copy in %v, want no clone of it and a wait for -search-index-fix %s=REFERENCE; it printed:\n%s",
					err, testClonesOf(tc, held.Instance), key, &tc.out)
			}
			if j := jobOfState(st, c.shape, shapeKindFirst); j == nil || j.State != jobQueued {
				t.Errorf("%s's first run is %+v, want it queued, held for INFRA-7302's fix", c.shape, j)
			}
			if h := held.SearchIndex; h == nil || h.Breaks != c.breaks || h.Fix != "" || other.SearchIndex != nil {
				t.Errorf("the state keeps the copy's hold %+v and the other copy's %+v, want the copy breaking the rule as %q, with no fix, and the other held to nothing",
					h, other.SearchIndex, c.breaks)
			}
			out := tc.out.String()
			if !strings.Contains(out, "FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT: dump 1's copy "+c.copy+" on "+held.Instance+" makes no clone: "+c.breaks+".") ||
				!strings.Contains(out, "Its read before the freeze: search_items_search ") {
				t.Errorf("the campaign did not post the copy, its read and why it makes no clone for INFRA-7302's and INFRA-7170's architects; it printed:\n%s", out)
			}
			if result := testCampaignResult(t, tc); !strings.Contains(result, "for INFRA-7302's architect and INFRA-7170's architect") || !strings.Contains(result, c.breaks) ||
				!strings.Contains(result, "-search-index-fix "+key+"=REFERENCE") {
				t.Errorf("the result does not post the copy, why it makes no clone and the wait for INFRA-7302's fix:\n%s", result)
			}
			own := testClonesOf(tc, other.Instance)
			if !slices.ContainsFunc(own, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) {
				t.Errorf("the copy %s, which keeps the rule, was cloned in %v, want its runs made", kept, own)
			}
			for _, name := range own {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != filepath.Join(tc.state, "dumps", "1", "copies", kept, "prepare.json") || slices.Contains(a, "--search-index-fix") {
					t.Errorf("the clone %s of the copy %s takes --prepare-record %q and --search-index-fix %q, want its own prepare.json alone", name, kept, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"))
				}
			}
			if err := tc.run(append(slices.Clone(tc.start), "-search-index-fix", key+"="+fix)...); err == nil || !strings.Contains(err.Error(), "comes with -resume") {
				t.Errorf("-search-index-fix without -resume ended with %v, want its refusal", err)
			}
			for _, refused := range []string{"example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=" + fix, other.Instance + "@" + stampUTC(testCampaignSnapshot) + "=" + fix, key + "= "} {
				if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", refused); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
					t.Errorf("-search-index-fix %s ended with %v, want its refusal", refused, err)
				}
			}
			if len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("a refused -search-index-fix cloned the copy: %v", testClonesOf(tc, held.Instance))
			}
			_ = tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix)
			if h := copyOfState(tc.stateNow(), 1, c.copy).SearchIndex; h == nil || h.Fix != fix || h.FixedAt == nil {
				t.Errorf("the state keeps the copy's hold %+v, want INFRA-7302's fix %s with its time", h, fix)
			}
			clones, record := testClonesOf(tc, held.Instance), filepath.Join(tc.state, "dumps", "1", "copies", c.copy, "prepare.json")
			if !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) ||
				(c.copy == tableCopyPrepared && !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleDerive })) {
				t.Fatalf("with INFRA-7302's fix the campaign cloned the copy in %v, want its runs, and the prepared copy's derive; it printed:\n%s", clones, &tc.out)
			}
			for _, name := range clones {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != record || argAfter(a, "--search-index-fix") != fix {
					t.Errorf("the clone %s takes --prepare-record %q and --search-index-fix %q, want %s and %s", name, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"), record, fix)
				}
			}
			if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
				t.Errorf("a second -search-index-fix of the fixed copy ended with %v, want its refusal", err)
			}
		})
	}
}
