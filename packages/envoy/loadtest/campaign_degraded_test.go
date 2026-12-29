package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCampaignDryRunPostsEachSearchRoutesDegradedShareByCause(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.start = testDryRunStart(tc.start)
	const related = "GET /api/v1/issues/{key}/related"
	cold := searchDegradedMeaningPartial + ".graph_cold"
	tc.tools.searchLines = map[string][]measure{
		"prod-32": slices.Concat(testSearchRouteLines(testDegradedRoute, 1000, map[string]float64{searchClassBusy: 30, searchClassEmbedderUnavailable: 12, cold: 3}),
			testSearchRouteLines(related, 500, map[string]float64{searchClassEmbedderUnavailable: 1})),
		"alone-32": testSearchRouteLines(testDegradedRoute, 2000, map[string]float64{searchClassBusy: 4, searchClassEmbedderUnavailable: 6, cold: 20}),
	}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	type want struct {
		count, answers  int64
		shape           string
		outside, spends bool
	}
	wants := map[string]map[string]want{
		testDegradedRoute: {searchClassBusy: {30, 1000, "prod-32", false, true}, searchClassEmbedderUnavailable: {12, 1000, "prod-32", true, true},
			cold: {20, 2000, "alone-32", true, true}},
		related: {searchClassEmbedderUnavailable: {1, 500, "prod-32", true, false}},
	}
	posted, _, err := readStepFile[campaignDegraded](filepath.Join(tc.state, campaignDegradedFile), "degraded causes", "a degraded-causes.json", false)
	if err != nil || len(posted.Routes) != len(wants) {
		t.Fatalf("the dry run posted %+v (%v), want each of the routes %v", posted, err, slices.Sorted(maps.Keys(wants)))
	}
	for _, r := range posted.Routes {
		if len(r.Causes) != len(wants[r.Route]) {
			t.Errorf("the dry run posted %s's causes %+v, want %v", r.Route, r.Causes, wants[r.Route])
		}
		for _, e := range r.Causes {
			w, ok := wants[r.Route][e.Cause]
			if j := jobOfState(st, w.shape, shapeKindFirst); !ok || e.Count != w.count || e.Answers != w.answers || j == nil || e.Run != j.Name ||
				e.Share != float64(w.count)/float64(w.answers) || (e.Outside != "") != w.outside || e.SpendsP99 != w.spends {
				t.Errorf("the dry run posted %s's %s as %+v, want %d of %d answers from %s's first run, outside the shape %t, spending the p99 budget %t",
					r.Route, e.Cause, e, w.count, w.answers, w.shape, w.outside, w.spends)
			}
		}
	}
	if !strings.Contains(tc.out.String(), "-degraded-ruling") {
		t.Errorf("the dry run did not post that a campaign waits for the database owner's ruling on the causes outside the shape; it printed:\n%s", &tc.out)
	}
}

func TestCampaignStartsNoRunUntilTheOwnerRulesOnACauseOutsideTheShape(t *testing.T) {
	t.Parallel()
	const ruling = "dispatch://example/comment/degraded-ruling"
	for _, tc := range []struct {
		name   string
		counts map[string]int64
		waits  bool
	}{
		{"the stub embedder's timing", map[string]int64{searchClassEmbedderUnavailable: 12, searchClassBusy: 3}, true},
		{"the harness", map[string]int64{searchDegradedMeaningPartial + ".graph_cold": 10}, true},
		{"the shape's own causes", map[string]int64{searchClassBusy: 50, searchClassMeaningTimeout: 20, searchClassEmbedderUnavailable: 9,
			searchDegradedMeaningPartial + ".graph_missing": 9}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			testDegradedCauses(t, filepath.Dir(argAfter(c.start, "-degraded-causes")), tc.counts)
			err := c.run(c.start...)
			if !tc.waits {
				if err != nil || len(c.cluster.creates) == 0 {
					t.Fatalf("the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, c.cluster.creates, &c.out)
				}
				if err := c.run("-state", c.state, "-resume", "-degraded-ruling", ruling); err == nil || !strings.Contains(err.Error(), "-degraded-ruling") {
					t.Errorf("-degraded-ruling with no cause waiting for it ended with %v, want its refusal", err)
				}
				return
			}
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), testDegradedRoute) || len(c.cluster.creates) != 0 {
				t.Fatalf("the campaign ended with %v and made %v, want it to wait, naming %s, before any create; it printed:\n%s", err, c.cluster.creates, testDegradedRoute, &c.out)
			}
			if err := c.run("-state", c.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || len(c.cluster.creates) != 0 {
				t.Fatalf("taken up with no ruling, the campaign ended with %v and made %v, want it to wait still", err, c.cluster.creates)
			}
			if err := c.run("-state", c.state, "-resume", "-degraded-ruling", " "); err == nil || !strings.Contains(err.Error(), "-degraded-ruling") {
				t.Errorf("an empty -degraded-ruling ended with %v, want its refusal", err)
			}
			if err := c.run("-state", c.state, "-resume", "-degraded-ruling", ruling); err != nil || len(c.cluster.creates) == 0 {
				t.Fatalf("with the database owner's ruling the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, c.cluster.creates, &c.out)
			}
			if st := c.stateNow(); st.DegradedRuling != ruling {
				t.Errorf("the state keeps the ruling %q, want %q", st.DegradedRuling, ruling)
			}
			if b, err := os.ReadFile(filepath.Join(c.state, campaignResultFile)); err != nil || !strings.Contains(string(b), ruling) {
				t.Errorf("the result does not post the database owner's ruling %s: %v\n%s", ruling, err, b)
			}
		})
	}
}

func TestBusySearchesSpendTheOutsideShapeBudget(t *testing.T) {
	tc := newTestCampaign(t, nil)
	testDegradedCauses(t, filepath.Dir(argAfter(tc.start, "-degraded-causes")), map[string]int64{searchClassBusy: 22})
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "busy") || len(tc.cluster.creates) != 0 {
		t.Fatalf("2.2%% busy: %v, creates %v, want the outside-shape wait before every create", err, tc.cluster.creates)
	}
}
