package app_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var updateAbsentFields = flag.Bool("update", false, "rewrite ../asof/testdata/absent-fields.json from the absent fields the composed routes declare")

// absentFieldsFixture is where TestTheAbsentFieldsFixtureIsTheDeclarations commits the pointers of
// the absent fields each route declares, from this package's directory. The dispatch command's
// test of the words of its `Left out at` line (packages/envoy-client/src/__tests__/dispatch-as-of.test.ts)
// and asof's TestEachShadowReadsEveryPayloadShapeProductionHolds read it, as data and not as Go
// source: the first holds those words to every pointer a route names.
const absentFieldsFixture = "../asof/testdata/absent-fields.json"

// TestTheAbsentFieldsFixtureIsTheDeclarations holds ../asof/testdata/absent-fields.json to the
// absent fields that the composed routes declare (api.Policy.AbsentFields): an object that names,
// by route, each pointer the route's past-time answer can name in Dispatch-As-Of-Absent, sorted.
// The file is the bytes this test writes. A change to a route's list, or a hand edit of the file,
// is red here until the file is written again:
// `go -C packages/envoy test -count=1 -run '^TestTheAbsentFieldsFixtureIsTheDeclarations$' ./internal/dispatch/app -update`.
func TestTheAbsentFieldsFixtureIsTheDeclarations(t *testing.T) {
	t.Parallel()
	const rewrite = "go -C packages/envoy test -count=1 -run '^TestTheAbsentFieldsFixtureIsTheDeclarations$' ./internal/dispatch/app -update"
	server := apptest.New(t, apptest.WithoutTestHooks())
	pointers := map[string][]string{}
	named := map[api.RouteRef]bool{}
	for _, route := range server.Composed {
		fields := route.Policy().AbsentFields
		// A declaration served at both versions states one list, and the composition gives its
		// /api/v1 mount first: the file names the route by that key, since no /api/v2 route
		// answers at a cut.
		if fields == nil || named[route.Ref()] {
			continue
		}
		named[route.Ref()] = true
		declared := make([]string, 0, len(fields))
		for _, field := range fields {
			declared = append(declared, field.Pointer)
		}
		slices.Sort(declared)
		pointers[route.Key()] = declared
	}
	encoded, err := json.MarshalIndent(pointers, "", "  ")
	if err != nil {
		t.Fatalf("encode the pointers of the declared absent fields: %v", err)
	}
	got := append(encoded, '\n')
	if *updateAbsentFields {
		if err := os.WriteFile(absentFieldsFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", absentFieldsFixture)
		return
	}
	want, err := os.ReadFile(absentFieldsFixture)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", absentFieldsFixture, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is not the pointers of the absent fields the routes declare; when the change is meant, rewrite it with %s, "+
			"and run the dispatch command's test that reads it (packages/envoy-client/src/__tests__/dispatch-as-of.test.ts). "+
			"The pointers are:\n%s", absentFieldsFixture, rewrite, got)
	}
}
