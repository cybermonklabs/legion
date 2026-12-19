package listenfd

import (
	"fmt"
	"math"
	"net"
	"strings"
	"testing"
)

// InspectFD refuses a number no descriptor can have, which Inspect's parse never hands it, before
// it looks at any descriptor, naming the variable and the number.
func TestInspectFDRefusesANumberNoDescriptorHas(t *testing.T) {
	// Past what 31 bits hold where an int has 64; where it has 32, the conversion wraps below
	// zero, which is refused too.
	var past int64 = math.MaxInt32 + 1
	for _, fd := range []int{-1, math.MinInt32, int(past)} {
		_, err := InspectFD("TEST_LISTEN_FD", fd)
		if want := fmt.Sprintf("TEST_LISTEN_FD=%d is not a descriptor number", fd); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("InspectFD(%d) = %v; want a refusal starting %q", fd, err, want)
		}
	}
}

// CheckAgainstNumber compares only the settings that are set, the host as CheckAgainst compares
// it and the port as the number its caller read, and refuses a number no port can have. Each
// refusal names the setting, the socket's variable and the socket's address.
func TestCheckAgainstNumber(t *testing.T) {
	socket := Socket{name: "TEST_LISTEN_FD", fd: 3, addr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1").To4(), Port: 40123}}
	host := Setting{Name: "TEST_HOST", Value: "127.0.0.1", Set: true}
	otherHost := Setting{Name: "TEST_HOST", Value: "127.0.0.2", Set: true}
	port := func(n int) PortNumber { return PortNumber{Name: "TEST_PORT", Number: n, Set: true} }
	// Unset settings carry values that would be refused if compared.
	noHost := Setting{Name: "TEST_HOST", Value: "10.9.9.9"}
	noPort := PortNumber{Name: "TEST_PORT", Number: 70000}
	for _, tc := range []struct {
		name string
		host Setting
		port PortNumber
		// refused lists what the refusal names; none means the check passes.
		refused []string
	}{
		{"unset", noHost, noPort, nil},
		{"the socket's port", noHost, port(40123), nil},
		{"the socket's host and port", host, port(40123), nil},
		{"another port", noHost, port(40124), []string{"TEST_PORT=40124 does not match"}},
		{"port 0", noHost, port(0), []string{"TEST_PORT=0 asks for a port the kernel chooses"}},
		{"above every port", noHost, port(65536), []string{"TEST_PORT=65536 is not a port number"}},
		{"below every port", noHost, port(-1), []string{"TEST_PORT=-1 is not a port number"}},
		{"another host, no port", otherHost, noPort, []string{"TEST_HOST=127.0.0.2 does not match"}},
		{"another host and another port", otherHost, port(40124), []string{"TEST_HOST=127.0.0.2 does not match", "TEST_PORT=40124 does not match"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := socket.CheckAgainstNumber(tc.host, tc.port)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Fatalf("CheckAgainstNumber(%+v, %+v) on %s: %v; want accepted", tc.host, tc.port, socket, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckAgainstNumber(%+v, %+v) on %s accepted; want refused naming %q", tc.host, tc.port, socket, tc.refused)
			}
			for _, want := range append(tc.refused, "TEST_LISTEN_FD=3", socket.addr.String()) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}
