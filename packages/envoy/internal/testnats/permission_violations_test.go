package testnats

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Run with -capture to replace the fixture with the denied publishes this server logs.
var capturePermissionViolations = flag.Bool("capture", false, "write the live permission violation log fixture")

func TestCaptureThePermissionViolationLines(t *testing.T) {
	t.Parallel()
	if !*capturePermissionViolations {
		t.Skip("run with -capture to write the live server's permission violation lines")
	}
	require.Equal(t, "2.15.1", natsserver.VERSION, "capture the version the fixture names with GOWORK=off")
	server := publishPermissionDenials(t)
	lines := make([]string, 0, 3)
	for _, line := range strings.Split(server.Log(), "\n") {
		if _, ok := parsePermissionViolation(line); ok {
			lines = append(lines, line)
		}
	}
	require.Len(t, lines, 3)
	require.NoError(t, os.WriteFile(filepath.Join("testdata", "permission-violation-v2.15.1.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644))
}

func TestPermissionViolationsClassesEachDenial(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "permission-violation-v2.15.1.txt"))
	require.NoError(t, err)
	var captured []PermissionViolation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		violation, ok := parsePermissionViolation(line)
		require.True(t, ok, "parse captured line %q", line)
		captured = append(captured, violation)
	}
	want := []PermissionViolation{
		{Subject: "$JS.API.CONSUMER.MSG.NEXT.DENIED.reader", Class: PullViolation},
		{Subject: "$JS.API.STREAM.INFO.DENIED", Class: APIViolation},
		{Subject: "denied.events", Class: StreamPublishViolation},
	}
	require.Equal(t, want, captured)
	require.Equal(t, want, publishPermissionDenials(t).PermissionViolations())
	for _, line := range []string{"", `[ERR] Subscribe Violation - Subject "denied.events"`, `[ERR] Publish Violation - Subject "unterminated`} {
		_, ok := parsePermissionViolation(line)
		require.False(t, ok, "reject %q", line)
	}
}

func publishPermissionDenials(t *testing.T) *Server {
	t.Helper()
	seed, public := User(t)
	server := StartGranted(t, GrantedUser{Public: public, Grant: Grant{
		Publish:   GrantRules{Allow: []string{"allowed.>"}},
		Subscribe: GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	conn, err := ConnectSeed(t, server.URL(), seed, nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	for _, subject := range []string{"$JS.API.CONSUMER.MSG.NEXT.DENIED.reader", "$JS.API.STREAM.INFO.DENIED", "denied.events"} {
		require.NoError(t, conn.Publish(subject, nil))
	}
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	testwait.Eventually(t, "the server to log all three publish denials", func() bool {
		return len(server.PermissionViolations()) == 3
	})
	return server.Server
}
