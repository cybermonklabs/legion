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

// The servers outside CI's job services that Dispatch tests meet, each started with its own -c
// options: a target's services (//bazel/postgres:server, dispatch_test's among them) and the daemon
// Go job's. The test holds each script's own settings alone: pg_server.sh passes a target's args
// after them, and a later -c wins, so a server a target configures with args of its own is not
// held (//bazel/postgres:server_pg_stat sets max_connections=200 on purpose).
var localServerScripts = []string{
	"../../../../../bazel/postgres/pg_server.sh",
	"../../../../../scripts/e2e/lib/daemon-go-job-run.sh",
}

var (
	commentLine    = regexp.MustCompile(`^\s*#`)
	commandSetting = regexp.MustCompile(`-c (max_connections|superuser_reserved_connections)=([^\s"\\]+)`)
)

// commandSettings reads a script's -c max_connections and -c superuser_reserved_connections options
// outside its comments, and refuses one it sets twice.
func commandSettings(script string) (map[string]string, error) {
	text, err := os.ReadFile(script)
	if err != nil {
		return nil, err
	}
	settings := map[string]string{}
	for _, line := range strings.Split(string(text), "\n") {
		if commentLine.MatchString(line) {
			continue
		}
		for _, match := range commandSetting.FindAllStringSubmatch(line, -1) {
			if _, twice := settings[match[1]]; twice {
				return nil, fmt.Errorf("sets %s twice", match[1])
			}
			settings[match[1]] = match[2]
		}
	}
	return settings, nil
}

// A Dispatch test that meets one of these servers, as its script starts it, needs as many
// connections as one that meets a CI job service; TestEveryCIPostgresServiceAllowsAFullSizeServer
// holds only the services.
func TestEveryLocalDispatchPostgresAllowsAFullSizeServer(t *testing.T) {
	for _, script := range localServerScripts {
		t.Run(script, func(t *testing.T) {
			settings, err := commandSettings(script)
			if err != nil {
				t.Fatalf("%s: %v", script, err)
			}
			shortfall, maxConnections, reserved, err := serverShortfall(settings)
			if err != nil {
				t.Fatalf("%s: %v", script, err)
			}
			if shortfall > 0 {
				t.Errorf("%s starts its server with max_connections=%d, which with the superuser reserve of %d "+
					"allows %d fewer than FullSizeServerConnections (%d). Raise its max_connections to at least %d.",
					script, maxConnections, reserved, shortfall, FullSizeServerConnections, FullSizeServerConnections+reserved)
			}
		})
	}
}

func TestTheLocalServerReadSkipsCommentsAndRefusesASettingSetTwice(t *testing.T) {
	write := func(t *testing.T, text string) string {
		script := t.TempDir() + "/server.sh"
		if err := os.WriteFile(script, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return script
	}
	enough := strconv.Itoa(FullSizeServerConnections + 3)
	settings, err := commandSettings(write(t, "# a later -c max_connections=200 wins\n"+
		"exec postgres -c max_connections="+enough+" -c superuser_reserved_connections=3 \\\n"))
	if err != nil {
		t.Fatal(err)
	}
	if settings["max_connections"] != enough || settings["superuser_reserved_connections"] != "3" {
		t.Errorf("read %v, want max_connections=%s and superuser_reserved_connections=3", settings, enough)
	}
	if _, err := commandSettings(write(t, "postgres -c max_connections=1 -c max_connections=2\n")); err == nil {
		t.Error("a script that sets max_connections twice was read")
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
