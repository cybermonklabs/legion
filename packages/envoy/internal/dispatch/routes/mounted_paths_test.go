package routes

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestEachPackageMountsOnTheRouterExactlyItsRows(t *testing.T) {
	t.Parallel()
	const devPattern = "/auth/_dev/signin"
	compare := func(t *testing.T, mux *recordingMux, devSignIn bool) []string {
		t.Helper()
		table := servedRoutePatterns(t, mux)
		var recorded []routing.RecordedMount
		for _, mount := range mux.mounts {
			if mount.Row.Package != "" || !table[mount.Pattern] {
				recorded = append(recorded, mount)
			}
		}
		var declared []routing.Row
		for _, row := range routing.All() {
			if !devSignIn && row.Package == "internal/dispatch/routes" && row.Method == http.MethodGet && row.Pattern == devPattern {
				continue
			}
			declared = append(declared, row)
		}
		return routing.CompareMounts(recorded, declared, routing.RouterMux)
	}

	t.Run("default", func(t *testing.T) {
		if faults := compare(t, mounted(t, false), false); len(faults) != 0 {
			t.Fatalf("router mount faults: %q", faults)
		}
	})
	t.Run("with dev sign-in", func(t *testing.T) {
		mux := mounted(t, true)
		if faults := compare(t, mux, true); len(faults) != 0 {
			t.Fatalf("router mount faults with dev sign-in: %q", faults)
		}
		for _, mount := range mux.mounts {
			if mount.Pattern == "GET "+devPattern {
				return
			}
		}
		t.Fatalf("router did not mount GET %s with dev sign-in enabled", devPattern)
	})

	t.Run("control", func(t *testing.T) {
		mux := mounted(t, false)
		const planted = "GET /planted-beside-the-rows"
		mux.HandleFunc(planted, func(http.ResponseWriter, *http.Request) {})
		if faults := compare(t, mux, false); len(faults) != 1 || !strings.Contains(faults[0], planted) {
			t.Fatalf("router mount faults = %q, want only the undeclared %s", faults, planted)
		}
	})
}
