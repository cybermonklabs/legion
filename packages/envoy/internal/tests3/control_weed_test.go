//go:build control_weed

package tests3

import (
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/controlonly/lifecycle"
)

// The repair's TestTwoServersStartedAtOnceTakeDifferentPorts on the head's runfiles start
// (startWeedServer, the repair's startServer), whose Docker startServer the head keeps for its
// existing callers. Two servers started at once each hold the eight ports they are told, each
// port takes a connection, and no port of one is the other's.
func TestTwoServersStartedAtOnceTakeDifferentPorts(t *testing.T) {
	var ports [2][]int
	t.Run("at once", func(t *testing.T) {
		for i := range ports {
			t.Run(fmt.Sprintf("server %d", i+1), func(t *testing.T) {
				t.Parallel()
				process := lifecycle.Observe(t, "seaweedfs")
				s := startWeedServer(t)
				process.Ready(s.endpoint, s.log, "-s3.port="+strconv.Itoa(s.ports[6]))
				for j, port := range s.ports {
					conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
					if err != nil {
						t.Errorf("the server's %s %d takes no connection: %v", portFlags[j], port, err)
						continue
					}
					_ = conn.Close()
				}
				process.Used("dialled its eight ports")
				ports[i] = s.ports
			})
		}
	})
	if t.Failed() {
		return
	}
	held := map[int]string{}
	for i, list := range ports {
		if len(list) != len(portFlags) {
			t.Fatalf("server %d holds %d ports, want one for each of %v", i+1, len(list), portFlags)
		}
		for j, port := range list {
			name := fmt.Sprintf("server %d's %s", i+1, portFlags[j])
			if other, taken := held[port]; taken {
				t.Errorf("%s and %s are both port %d", other, name, port)
			}
			held[port] = name
		}
	}
	t.Logf("the two servers listen on %v and %v", ports[0], ports[1])
}
