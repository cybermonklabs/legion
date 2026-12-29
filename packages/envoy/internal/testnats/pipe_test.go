package testnats_test

import (
	"bufio"
	"io"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An empty write to an in-memory pipe still waits for the other end to read. A server that made one
// for each line without an answer would take no further line until its client read.
// If this test fails because it is brittle, delete it.
func TestAPipeServerReadsOnPastALineThatGetsNoAnswer(t *testing.T) {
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
		testwait.Returns(t, "the server to take a subscription, a publish that asks for no reply and a ping, while its client reads nothing", func() {
			for _, line := range []string{"SUB answers 1\r\n", "PUB subject 0\r\n\r\n", "PING\r\n"} {
				if _, sendErr = io.WriteString(conn, line); sendErr != nil {
					return
				}
			}
		})
		if sendErr != nil {
			t.Fatalf("send the three lines: %v", sendErr)
		}
		if line, err := answers.ReadString('\n'); err != nil || line != "PONG\r\n" {
			t.Fatalf("the server's first answer is %q, %v; want the PONG alone, since only the ping asks for one", line, err)
		}
	})
}
