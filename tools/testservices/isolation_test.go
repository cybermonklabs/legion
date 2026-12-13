package testservices

import (
	"net"
	"os"
	"testing"
	"time"
)

// outsideHost is a host the control venue reaches when the target's network is not blocked.
const outsideHost = "api.github.com:443"

// The target's own server answers on the port svcinit assigned it, and the outside host is
// refused under block-network and reached in the copy of the target without it (CONTROL_NETWORK,
// which each copy's BUILD declaration sets). A missing variable fails the test: it never skips.
func TestPostgresNetworkIsolation(t *testing.T) {
	TestTheURLNamesTheAssignedPort(t)
	conn := connect(t, "LEGION_TEST_PG_DSN")
	var one int
	if err := conn.QueryRow(t.Context(), "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("select 1 on the target's own server answered %d, %v", one, err)
	}
	outside, err := net.DialTimeout("tcp", outsideHost, 10*time.Second)
	if err == nil {
		_ = outside.Close()
	}
	switch network := os.Getenv("CONTROL_NETWORK"); network {
	case "blocked":
		if err == nil {
			t.Fatalf("the target under block-network reached %s", outsideHost)
		}
	case "unblocked":
		if err != nil {
			t.Fatalf("the copy without block-network did not reach %s: %v", outsideHost, err)
		}
	default:
		t.Fatalf("CONTROL_NETWORK is %q, want blocked or unblocked", network)
	}
	t.Logf("CONTROL_NETWORK=%s: the own server answered on its assigned port; the dial of %s ended with %v", os.Getenv("CONTROL_NETWORK"), outsideHost, err)
}
