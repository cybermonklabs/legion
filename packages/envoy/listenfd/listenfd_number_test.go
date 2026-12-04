//go:build linux || darwin

package listenfd

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// InspectFD and CheckAgainstNumber, the entries a caller that read its descriptor and port as
// numbers already calls, answer as Inspect and CheckAgainst answer for the same descriptor and
// the same port: the same socket, or the same refusal word for word.
func TestTheNumberEntriesInspectAndCompareAsTheTextOnesDo(t *testing.T) {
	listener := listen(t, "tcp4", "127.0.0.1:0")
	socketFD := rawFD(t, listener.(*net.TCPListener))
	owned(t, socketFD)
	file, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })

	for _, tc := range []struct {
		name string
		fd   int
		// reason is what the refusal says; empty, the descriptor is accepted.
		reason string
	}{
		{"a listening TCP socket", socketFD, ""},
		{"standard input", 0, "names standard input, output or error"},
		{"standard error", 2, "names standard input, output or error"},
		{"a regular file", int(file.Fd()), "is not a socket"},
		{"a pipe", int(reader.Fd()), "is not a socket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, textErr := Inspect(variable, strconv.Itoa(tc.fd))
			number, numberErr := InspectFD(variable, tc.fd)
			if tc.reason == "" {
				if textErr != nil || numberErr != nil {
					t.Fatalf("descriptor %d: Inspect = %v, InspectFD = %v; want both to accept it", tc.fd, textErr, numberErr)
				}
				if number.String() != text.String() || number.inet6 != text.inet6 || number.Addr().String() != listener.Addr().String() {
					t.Fatalf("descriptor %d: InspectFD = %s (IPv6 %t), Inspect = %s (IPv6 %t); want both the socket on %s", tc.fd, number, number.inet6, text, text.inet6, listener.Addr())
				}
				return
			}
			if textErr == nil || numberErr == nil {
				t.Fatalf("descriptor %d: Inspect = %v, InspectFD = %v; want both to refuse it: %s", tc.fd, textErr, numberErr, tc.reason)
			}
			if numberErr.Error() != textErr.Error() || !strings.Contains(numberErr.Error(), tc.reason) {
				t.Fatalf("descriptor %d: InspectFD refused %q, Inspect %q; want the same refusal, saying %q", tc.fd, numberErr, textErr, tc.reason)
			}
		})
	}
	// A number no descriptor can have is refused as the text entry refuses a value it cannot read
	// as one.
	if _, err := InspectFD(variable, -1); err == nil || !strings.HasPrefix(err.Error(), variable+"=-1 is not a descriptor number") {
		t.Errorf("InspectFD(-1) = %v; want it refused as no descriptor number", err)
	}

	socket, err := InspectFD(variable, socketFD)
	if err != nil {
		t.Fatal(err)
	}
	port := socket.Addr().Port
	host := Setting{Name: "TEST_HOST", Value: "127.0.0.1", Set: true}
	otherHost := Setting{Name: "TEST_HOST", Value: "127.0.0.2", Set: true}
	noHost := Setting{Name: "TEST_HOST", Value: "10.9.9.9"}
	for _, tc := range []struct {
		name string
		host Setting
		port int
		set  bool
		// refused lists what the refusal names; none means the check passes.
		refused []string
	}{
		{"the socket's port", host, port, true, nil},
		{"the socket's port, no host", noHost, port, true, nil},
		{"another port", host, port%65535 + 1, true, []string{"TEST_PORT=" + strconv.Itoa(port%65535+1) + " does not match"}},
		{"port 0", host, 0, true, []string{"TEST_PORT=0 asks for a port the kernel chooses"}},
		{"another host and another port", otherHost, port%65535 + 1, true, []string{"TEST_HOST=127.0.0.2 does not match", "TEST_PORT=" + strconv.Itoa(port%65535+1) + " does not match"}},
		{"another host, no port", otherHost, 1, false, []string{"TEST_HOST=127.0.0.2 does not match"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			textErr := socket.CheckAgainst(tc.host, Setting{Name: "TEST_PORT", Value: strconv.Itoa(tc.port), Set: tc.set})
			numberErr := socket.CheckAgainstNumber(tc.host, PortNumber{Name: "TEST_PORT", Number: tc.port, Set: tc.set})
			if len(tc.refused) == 0 {
				if textErr != nil || numberErr != nil {
					t.Fatalf("CheckAgainst = %v, CheckAgainstNumber = %v; want both to accept", textErr, numberErr)
				}
				return
			}
			if textErr == nil || numberErr == nil || numberErr.Error() != textErr.Error() {
				t.Fatalf("CheckAgainstNumber = %v, CheckAgainst = %v; want the same refusal", numberErr, textErr)
			}
			for _, want := range tc.refused {
				if !strings.Contains(numberErr.Error(), want) {
					t.Errorf("refusal %q does not name %q", numberErr, want)
				}
			}
		})
	}
	// A number no port can have is refused, naming the setting and the socket.
	if err := socket.CheckAgainstNumber(noHost, PortNumber{Name: "TEST_PORT", Number: 65536, Set: true}); err == nil || !strings.Contains(err.Error(), "TEST_PORT=65536 is not a port number") || !strings.Contains(err.Error(), socket.String()) {
		t.Errorf("CheckAgainstNumber(65536) = %v; want it refused as no port number, naming the socket", err)
	}
}
