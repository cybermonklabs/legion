package v2

import (
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAnEndedRoutesFileIsReadUnderItsEscapedNameAlone(t *testing.T) {
	t.Parallel()
	notes := &fstest.MapFile{Data: []byte("# The routes\n")}
	for _, tc := range []struct {
		what, file string
		ended      map[string]string
		refused    string
	}{
		{"the escaped name of a route", "GET%20%2Fapi%2Fv2%2Fpaints%2F%7Bid%7D", map[string]string{"GET /api/v2/paints/{id}": "GET /api/v2/paints"}, ""},
		{"a name whose placeholder is not escaped", "GET%20%2Fapi%2Fv2%2Fpaints%2F{id}", nil, "ended/GET%20%2Fapi%2Fv2%2Fpaints%2F{id} is not the escaped name of a route"},
		{"a name that does not unescape", "GET%2", nil, "ended/GET%2 is not the escaped name of a route"},
		{"a name that is not escaped, which makes directories", "GET /api/v2/paints", nil, "ended/GET  is not the escaped name of a route"},
		{"a file in a directory", "paints/colour", nil, "ended/paints"},
	} {
		ended, err := load(fstest.MapFS{
			"ended/" + readme:  notes,
			"ended/" + tc.file: {Data: []byte("GET /api/v2/paints\n")},
		}, "ended")
		if !maps.Equal(ended, tc.ended) || (err == nil) != (tc.refused == "") || err != nil && !strings.Contains(err.Error(), tc.refused) {
			t.Errorf("%s: read %q with the error %v, want %q and an error that says %q", tc.what, ended, err, tc.ended, tc.refused)
		}
	}
}
