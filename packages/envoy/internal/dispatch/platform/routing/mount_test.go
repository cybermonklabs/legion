//go:build testhooks

package routing

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestAMountDeclaredAfterTheFirstReadPanicsNamingThePath(t *testing.T) {
	var mounts table
	mounts.all()
	assertMountPanic(t, "GET /late", func() {
		mounts.mount(0, "example", RouterMux, http.MethodGet, "/late", "Serves the late path.")
	})
}

func TestAMountDeclaredTwiceOnOneMuxPanics(t *testing.T) {
	var mounts table
	mounts.mount(0, "example", RouterMux, http.MethodGet, "/duplicate", "Serves the first path.")
	assertMountPanic(t, "GET /duplicate", func() {
		mounts.mount(0, "example", RouterMux, http.MethodGet, "/duplicate", "Serves the second path.")
	})
}

func TestOnePatternMayStandOnTwoMuxes(t *testing.T) {
	var mounts table
	mounts.mount(0, "example", RouterMux, "", "/", "Serves the router.")
	mounts.mount(0, "example", ProcessMux, "", "/", "Serves the process.")
	rows := mounts.all()
	if len(rows) != 2 || rows[0].Mux != ProcessMux || rows[1].Mux != RouterMux || rows[0].Pattern != "/" || rows[1].Pattern != "/" {
		t.Fatalf("rows = %+v, want / on the process mux followed by / on the router mux", rows)
	}
}

func TestAMountRecordsItsModuleAndItsCallersPackage(t *testing.T) {
	const pkg = "internal/dispatch/platform/routing"
	var mounts table
	withMethod := mounts.mount(0, "example", RouterMux, http.MethodGet, "/example", "Serves an example.")
	withoutMethod := mounts.mount(0, "other", RouterMux, "", "/other", "Serves another example.")
	wantRows := []Row{
		{Module: "example", Package: pkg, Mux: RouterMux, Method: http.MethodGet, Pattern: "/example", Serves: "Serves an example."},
		{Module: "other", Package: pkg, Mux: RouterMux, Pattern: "/other", Serves: "Serves another example."},
	}
	if rows := mounts.all(); !slices.Equal(rows, wantRows) {
		t.Fatalf("declared rows = %+v, want %+v", rows, wantRows)
	}

	mux := &RecordingMux{}
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	withMethod.Handle(mux, handler)
	withoutMethod.HandleFunc(mux, handler)
	wantMounts := []RecordedMount{
		{Pattern: "GET /example", Row: wantRows[0], MounterPackage: pkg},
		{Pattern: "/other", Row: wantRows[1], MounterPackage: pkg},
	}
	if !slices.Equal(mux.Mounts, wantMounts) {
		t.Fatalf("recorded mounts = %+v, want %+v", mux.Mounts, wantMounts)
	}
}

func TestARowMountedByAnotherPackageIsNamed(t *testing.T) {
	row := exampleRow()
	mount := exampleMount(row)
	mount.MounterPackage = "internal/dispatch/api"
	assertMountFault(t, CompareMounts([]RecordedMount{mount}, []Row{row}, RouterMux), mount.Pattern, row.Package, mount.MounterPackage)
}

func TestADeclaredRowLeftUnmountedIsNamed(t *testing.T) {
	row := exampleRow()
	assertMountFault(t, CompareMounts(nil, []Row{row}, RouterMux), "GET /example", "not mounted", row.Package)
}

func TestARowMountedTwiceIsNamed(t *testing.T) {
	row := exampleRow()
	mount := exampleMount(row)
	assertMountFault(t, CompareMounts([]RecordedMount{mount, mount}, []Row{row}, RouterMux), mount.Pattern, "more than once")
}

func exampleRow() Row {
	return Row{Package: "internal/dispatch/routes", Mux: RouterMux, Method: http.MethodGet, Pattern: "/example"}
}

func exampleMount(row Row) RecordedMount {
	return RecordedMount{Pattern: "GET /example", Row: row, MounterPackage: row.Package}
}

func assertMountPanic(t *testing.T, pattern string, declare func()) {
	t.Helper()
	defer func() {
		if got := fmt.Sprint(recover()); !strings.Contains(got, pattern) || !strings.Contains(got, RouterMux) {
			t.Errorf("mount declaration panic = %q, want it to name %s on the %s mux", got, pattern, RouterMux)
		}
	}()
	declare()
}

func assertMountFault(t *testing.T, faults []string, want ...string) {
	t.Helper()
	if len(faults) != 1 {
		t.Fatalf("mount faults = %q, want exactly one containing %q", faults, want)
	}
	for _, part := range want {
		if !strings.Contains(faults[0], part) {
			t.Errorf("mount fault = %q, want it to contain %q", faults[0], part)
		}
	}
}
