package testlimits

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The settings every CI Postgres service starts with, on its command line; each job's read-back
// step (postgres-service-settings.sh) fails where the running server's differ.
const ciSettingsScript = "../../../../../.github/scripts/postgres-service-settings.sh"

// postgresDefaultSuperuserReserve is Postgres's superuser_reserved_connections where nothing sets it.
const postgresDefaultSuperuserReserve = 3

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

// ciServerShortfall is how many connections a server started with the script's settings allows
// fewer than FullSizeServerConnections beyond its superuser reserve; zero where it allows enough.
func ciServerShortfall(t *testing.T, script string) (shortfall, maxConnections, reserved int) {
	t.Helper()
	settings := ciSettings(t, script)
	maxConnections, err := strconv.Atoi(settings["max_connections"])
	if err != nil {
		t.Fatalf("%s sets no whole max_connections (%q)", script, settings["max_connections"])
	}
	reserved = postgresDefaultSuperuserReserve
	if value, ok := settings["superuser_reserved_connections"]; ok {
		if reserved, err = strconv.Atoi(value); err != nil {
			t.Fatalf("%s sets superuser_reserved_connections to %q, no whole number", script, value)
		}
	}
	return max(FullSizeServerConnections+reserved-maxConnections, 0), maxConnections, reserved
}

// Every CI Postgres service gives a Dispatch test lane FullSizeServerConnections beyond its
// superuser reserve, so the rows that need production's pool sizes get them. On a smaller server
// those rows refuse by name (requireProductionPools, packages/envoy/cmd/dispatch), but the other
// processes would fail later, as a 53300 refusal inside a room, a lease or a socket.
func TestEveryCIPostgresServiceAllowsAFullSizeServer(t *testing.T) {
	shortfall, maxConnections, reserved := ciServerShortfall(t, ciSettingsScript)
	if shortfall > 0 {
		t.Errorf("CI Postgres services start with max_connections=%d, which with the superuser reserve of %d "+
			"allows %d fewer than FullSizeServerConnections (%d). Raise max_connections in %s to at least %d, "+
			"and every Postgres service's command: line with it (check-workflow-files.sh names each one).",
			maxConnections, reserved, shortfall, FullSizeServerConnections, ciSettingsScript,
			FullSizeServerConnections+reserved)
	}
}

func TestTheCISettingsCheckFailsAServerOneConnectionShort(t *testing.T) {
	short := FullSizeServerConnections + postgresDefaultSuperuserReserve - 1
	for _, tc := range []struct {
		name, settings string
		want           int
	}{
		{"one short", "settings=(fsync=off max_connections=" + strconv.Itoa(short) + ")", 1},
		{"exactly enough", "settings=(max_connections=" + strconv.Itoa(short+1) + ")", 0},
		{"a raised reserve", "settings=(max_connections=" + strconv.Itoa(short+1) + " superuser_reserved_connections=5)", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := t.TempDir() + "/settings.sh"
			if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"+tc.settings+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := ciServerShortfall(t, script); got != tc.want {
				t.Errorf("shortfall %d, want %d", got, tc.want)
			}
		})
	}
}
