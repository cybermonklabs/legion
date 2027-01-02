// Package serviceendtest holds what the tests of an ended service's cut share.
package serviceendtest

import (
	"net"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// NeedsUnsentCount ends the test where the kernel does not say how many bytes of a connection are unsent, since the
// cut of an answer that its handler has finished rests on that count. Linux says it, and gVisor does not.
func NeedsUnsentCount(t testing.TB) {
	t.Helper()
	socket, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", socket.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var refused error
	if err := raw.Control(func(fd uintptr) { _, refused = unix.IoctlGetInt(int(fd), unix.TIOCOUTQ) }); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" || refused != nil {
		testdb.SkipOutsideCI(t, "this kernel (%s) does not say how many bytes of a connection are unsent: %v", runtime.GOOS, refused)
	}
}
