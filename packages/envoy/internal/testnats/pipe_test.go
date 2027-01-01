package testnats_test

import (
	"bufio"
	"io"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A write to an in-memory pipe, an empty one too, waits for the other end to read. A server that waited
// for that before it took the next line would hang with a client that writes before it reads.
// If this test fails because it is brittle, delete it.
func TestAPipeServerReadsOnWhileItsClientReadsNothing(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		conn, err := testnats.NewPipeServer(func(string) (string, bool) { return "unasked", true }).InProcessConn()
		if err != nil {
			t.Fatalf("connect to the server: %v", err)
		}
		defer conn.Close()
		answers := bufio.NewReader(conn)
		if _, err := answers.ReadString('\n'); err != nil {
			t.Fatalf("read the server's INFO: %v", err)
		}
		var sendErr error
		testwait.Returns(t, "the server to take a subscription, a publish that asks for no reply and two pings, while its client reads nothing", func() {
			for _, line := range []string{"SUB answers 1\r\n", "PUB subject 0\r\n\r\n", "PING\r\n", "PING\r\n"} {
				if _, sendErr = io.WriteString(conn, line); sendErr != nil {
					return
				}
			}
		})
		if sendErr != nil {
			t.Fatalf("send the four lines: %v", sendErr)
		}
		for range 2 {
			if line, err := answers.ReadString('\n'); err != nil || line != "PONG\r\n" {
				t.Fatalf("the server's next answer is %q, %v; want a PONG, since only the pings ask for one", line, err)
			}
		}
	})
}
