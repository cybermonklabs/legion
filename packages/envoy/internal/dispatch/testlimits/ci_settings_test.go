package testlimits

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The settings every CI Postgres service starts with, on its command line; each job's read-back
// step (postgres-service-settings.sh) fails where the running server's differ.
const ciSettingsScript = "../../../../../.github/scripts/postgres-service-settings.sh"

var settingsLine = regexp.MustCompile(`(?m)^settings=\(([^)]*)\)$`)

func ciSettings(t *testing.T, script string) map[string]string {
	t.Helper()
	text, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("reading the CI Postgres settings: %v", err)
	}
	lines := settingsLine.FindAllSubmatch(text, -1)
	if len(lines) != 1 {
		t.Fatalf("%s holds %d settings=(...) lines, want 1", script, len(lines))
	}
	settings := map[string]string{}
	for _, pair := range strings.Fields(string(lines[0][1])) {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			t.Fatalf("%s: the setting %q is no name=value", script, pair)
		}
		settings[name] = value
	}
	return settings
}

// serverShortfall is how many connections a server started with these settings allows fewer than
// FullSizeServerConnections beyond its superuser reserve; zero where it allows enough. It refuses
// settings that do not declare both numbers: a reserve the image's defaults set would be one the
// services start with and this test cannot see.
func serverShortfall(settings map[string]string) (shortfall, maxConnections, reserved int, err error) {
	maxConnections, err = strconv.Atoi(settings["max_connections"])
	if err != nil {
		return 0, 0, 0, fmt.Errorf("no whole max_connections (%q)", settings["max_connections"])
	}
	value, ok := settings["superuser_reserved_connections"]
	if !ok {
		return 0, 0, 0, fmt.Errorf("no superuser_reserved_connections, the reserve max_connections must cover")
	}
	if reserved, err = strconv.Atoi(value); err != nil {
		return 0, 0, 0, fmt.Errorf("superuser_reserved_connections %q, no whole number", value)
	}
	return max(FullSizeServerConnections+reserved-maxConnections, 0), maxConnections, reserved, nil
}

// Every CI Postgres service gives a Dispatch test lane FullSizeServerConnections beyond its
// superuser reserve, so the rows that need production's pool sizes get them. On a smaller server
// those rows refuse by name (requireProductionPools, packages/envoy/cmd/dispatch), but the other
// processes would fail later, as a 53300 refusal inside a room, a lease or a socket.
func TestEveryCIPostgresServiceAllowsAFullSizeServer(t *testing.T) {
	shortfall, maxConnections, reserved, err := serverShortfall(ciSettings(t, ciSettingsScript))
	if err != nil {
		t.Fatalf("%s: %v", ciSettingsScript, err)
	}
	if shortfall > 0 {
		t.Errorf("CI Postgres services start with max_connections=%d, which with the superuser reserve of %d "+
			"allows %d fewer than FullSizeServerConnections (%d). Raise max_connections in %s to at least %d, "+
			"and every Postgres service's command: line with it (check-workflow-files.sh names each one).",
			maxConnections, reserved, shortfall, FullSizeServerConnections, ciSettingsScript,
			FullSizeServerConnections+reserved)
	}
}

func TestTheCISettingsCheckFailsAServerOneConnectionShortOrOneWithNoReserve(t *testing.T) {
	const reserve = 3
	enough := strconv.Itoa(FullSizeServerConnections + reserve)
	short := strconv.Itoa(FullSizeServerConnections + reserve - 1)
	for _, tc := range []struct {
		name     string
		settings map[string]string
		want     int
		refused  bool
	}{
		{"one short", map[string]string{"max_connections": short, "superuser_reserved_connections": "3"}, 1, false},
		{"exactly enough", map[string]string{"max_connections": enough, "superuser_reserved_connections": "3"}, 0, false},
		{"a raised reserve", map[string]string{"max_connections": enough, "superuser_reserved_connections": "5"}, 2, false},
		{"no reserve declared", map[string]string{"max_connections": enough}, 0, true},
		{"no max_connections", map[string]string{"superuser_reserved_connections": "3"}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, _, err := serverShortfall(tc.settings)
			if (err != nil) != tc.refused {
				t.Fatalf("error %v, want refused=%v", err, tc.refused)
			}
			if got != tc.want {
				t.Errorf("shortfall %d, want %d", got, tc.want)
			}
		})
	}
}
