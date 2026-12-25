package testlimits

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const legionTestPG = "../../../../daemon/docker/legion-testpg"

const postgresSuperuserReserve = 3

// TestLegionTestPGAllowsFullSizeServerConnections holds the pod's test server to
// FullSizeServerConnections plus Postgres's default superuser reserve, which the
// script leaves unset, so PoolBudget keeps production pool sizes there.
func TestLegionTestPGAllowsFullSizeServerConnections(t *testing.T) {
	script, err := os.ReadFile(legionTestPG)
	if err != nil {
		t.Fatalf("read legion-testpg: %v", err)
	}
	text := string(script)
	want := FullSizeServerConnections + postgresSuperuserReserve
	matches := regexp.MustCompile(`(?m)^max_connections=(\S*)$`).FindAllStringSubmatch(text, -1)
	if len(matches) != 1 {
		t.Fatalf("%s assigns max_connections %d times; want one line max_connections=%d "+
			"(testlimits.FullSizeServerConnections=%d + Postgres's default superuser reserve of %d)",
			legionTestPG, len(matches), want, FullSizeServerConnections, postgresSuperuserReserve)
	}
	if got, err := strconv.Atoi(matches[0][1]); err != nil || got != want {
		t.Errorf("%s sets max_connections=%s; write max_connections=%d "+
			"(testlimits.FullSizeServerConnections=%d + Postgres's default superuser reserve of %d)",
			legionTestPG, matches[0][1], want, FullSizeServerConnections, postgresSuperuserReserve)
	}
	if !strings.Contains(text, "-c max_connections=$max_connections ") {
		t.Errorf("%s does not start its server with -c max_connections=$max_connections, "+
			"so the variable this test checks is not what the server allows", legionTestPG)
	}
	if regexp.MustCompile(`(?i)superuser_reserved_connections`).MatchString(text) {
		t.Errorf("%s sets superuser_reserved_connections, and its max_connections is sized for "+
			"Postgres's default of %d", legionTestPG, postgresSuperuserReserve)
	}
}
