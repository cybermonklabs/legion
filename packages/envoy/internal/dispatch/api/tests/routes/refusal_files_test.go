//go:build testhooks

package routes_test

import (
	"maps"
	"net/url"
	"slices"
	"testing"
)

const (
	v2OldAtFinalFile = "../../testdata/v2-old-at-final-addresses.txt"
	onlyAnOldRoute   = " has a file in internal/dispatch/routes/v2/refusalfaults/, which only an old route may have. The change that gives a route its final form, " +
		"also one that replaces an old form at the same address, gives its refusals the codes of the cases and deletes the file, with the line \"shared layers\" in it: delete "
)

func refusalFileFaults(files, going, ended, atFinal []string) []string {
	var faults []string
	for _, route := range files {
		if !slices.Contains(going, route) && !slices.Contains(ended, route) && !slices.Contains(atFinal, route) {
			faults = append(faults, route+onlyAnOldRoute+url.PathEscape(route))
		}
	}
	for _, route := range atFinal {
		switch {
		case slices.Contains(going, route):
			faults = append(faults, "testdata/v2-old-at-final-addresses.txt names "+route+", which routes/v2/going/ has: delete that line")
		case !slices.Contains(files, route):
			faults = append(faults, "testdata/v2-old-at-final-addresses.txt names "+route+", which has no file in routes/v2/refusalfaults/: delete that line")
		}
	}
	slices.Sort(faults)
	return faults
}

// TestOnlyAnOldRouteHasAFileOfRefusals holds the files of routes/v2/refusalfaults/ to the routes that
// were served before the cases had one code each: the ones whose address goes (routes/v2/going/, and
// noEndedFile for one whose file there is still to come), the ones whose address ended
// (routes/v2/ended/), since such a route can still answer as a case of a final address, and the ones at
// a final address that testdata/v2-old-at-final-addresses.txt names. So a new route, or a new case,
// cannot list its way out of TestEachRefusalOfAV2RouteFollowsTheCases.
func TestOnlyAnOldRouteHasAFileOfRefusals(t *testing.T) {
	t.Parallel()
	going := slices.AppendSeq(listedRoutes(t, v2Going), maps.Keys(noEndedFile))
	for _, fault := range refusalFileFaults(slices.Sorted(maps.Keys(listedRefusalFaults(t))), going, listedRoutes(t, v2Ended), refusalLines(t, v2OldAtFinalFile)) {
		t.Error(fault)
	}

	const route = "GET /api/v2/scratch"
	for _, control := range []struct {
		name                         string
		files, going, ended, atFinal []string
		want                         []string
	}{
		{name: "a route whose address goes may have a file", files: []string{route}, going: []string{route}},
		{name: "a route whose address ended may have a file, for the case that it still answers", files: []string{route}, ended: []string{route}},
		{name: "an old route at a final address may have a file", files: []string{route}, atFinal: []string{route}},
		{
			name: "a route of no list fails", files: []string{route}, going: []string{"GET /api/v2/old"}, ended: []string{"GET /api/v2/older"},
			want: []string{route + onlyAnOldRoute + "GET%20%2Fapi%2Fv2%2Fscratch"},
		},
		{
			name: "a line for a route without a file fails", atFinal: []string{route},
			want: []string{"testdata/v2-old-at-final-addresses.txt names " + route + ", which has no file in routes/v2/refusalfaults/: delete that line"},
		},
		{
			name: "a line for a route whose address goes fails", files: []string{route}, going: []string{route}, atFinal: []string{route},
			want: []string{"testdata/v2-old-at-final-addresses.txt names " + route + ", which routes/v2/going/ has: delete that line"},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			if faults := refusalFileFaults(control.files, control.going, control.ended, control.atFinal); !slices.Equal(faults, control.want) {
				t.Errorf("faults %q, want %q", faults, control.want)
			}
		})
	}
}
