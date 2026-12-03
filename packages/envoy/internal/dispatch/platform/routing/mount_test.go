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
		mounts.mount(0, RouterMux, http.MethodGet, "/late", "Serves the late path.")
	})
}

func TestAMountDeclaredTwiceOnOneMuxPanics(t *testing.T) {
	var mounts table
	mounts.mount(0, RouterMux, http.MethodGet, "/duplicate", "Serves the first path.")
	assertMountPanic(t, "GET /duplicate", func() {
		mounts.mount(0, RouterMux, http.MethodGet, "/duplicate", "Serves the second path.")
	})
}

func TestOnePatternMayStandOnTwoMuxes(t *testing.T) {
	var mounts table
	mounts.mount(0, RouterMux, "", "/", "Serves the router.")
	mounts.mount(0, ProcessMux, "", "/", "Serves the process.")
	rows := mounts.all()
	if len(rows) != 2 || rows[0].Mux != ProcessMux || rows[1].Mux != RouterMux || rows[0].Pattern != "/" || rows[1].Pattern != "/" {
		t.Fatalf("rows = %+v, want / on the process mux followed by / on the router mux", rows)
	}
}

func TestAMountRecordsItsCallersPackage(t *testing.T) {
	const pkg = "internal/dispatch/platform/routing"
	var mounts table
	withMethod := mounts.mount(0, RouterMux, http.MethodGet, "/example", "Serves an example.")
	withoutMethod := mounts.mount(0, RouterMux, "", "/other", "Serves another example.")
	wantRows := []Row{
		{Package: pkg, Mux: RouterMux, Method: http.MethodGet, Pattern: "/example", Serves: "Serves an example."},
		{Package: pkg, Mux: RouterMux, Pattern: "/other", Serves: "Serves another example."},
	}
	if rows := mounts.all(); !slices.Equal(rows, wantRows) {
		t.Fatalf("declared rows = %+v, want %+v", rows, wantRows)
	}

	mux := &recordingMux{}
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	withMethod.Handle(mux, handler)
	withoutMethod.HandleFunc(mux, handler)
	wantMounts := []RecordedMount{
		{Pattern: "GET /example", Row: wantRows[0], MounterPackage: pkg},
		{Pattern: "/other", Row: wantRows[1], MounterPackage: pkg},
	}
	if !slices.Equal(mux.mounts, wantMounts) {
		t.Fatalf("recorded mounts = %+v, want %+v", mux.mounts, wantMounts)
	}
}

func TestAPatternMountedThroughNoRowIsNamed(t *testing.T) {
	row := exampleRow()
	recorded := []RecordedMount{
		exampleMount(row),
		{Pattern: "GET /no-row"},
	}
	assertMountFault(t, CompareMounts(recorded, []Row{row}, RouterMux), "GET /no-row", "without a row")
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

func TestEveryMountMatchesItsDeclaredRow(t *testing.T) {
	routeRow := exampleRow()
	apiRow := Row{Package: "internal/dispatch/api", Mux: RouterMux, Pattern: "/other"}
	processRow := Row{Package: "cmd/dispatch", Mux: ProcessMux, Method: http.MethodGet, Pattern: "/example"}
	recorded := []RecordedMount{{Pattern: "/other", Row: apiRow, MounterPackage: apiRow.Package}, exampleMount(routeRow)}
	if faults := CompareMounts(recorded, []Row{routeRow, apiRow, processRow}, RouterMux); len(faults) != 0 {
		t.Fatalf("mount faults = %q, want none", faults)
	}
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

type recordingMux struct {
	mounts []RecordedMount
}

func (m *recordingMux) Handle(pattern string, _ http.Handler) {
	m.mounts = append(m.mounts, RecordedMount{Pattern: pattern})
}

func (m *recordingMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

func (m *recordingMux) RecordMount(row Row, mounterPackage string) {
	last := &m.mounts[len(m.mounts)-1]
	last.Row, last.MounterPackage = row, mounterPackage
}
