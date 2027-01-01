package natsgrant_test

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/acprelay"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestOnlyASessionAndDispatchReachTheACPRelay(t *testing.T) {
	seen := map[string]int{}
	for name, grant := range grantTable(t) {
		kind, _, _ := strings.Cut(name, "(")
		seen[kind]++
		var publish, subscribe []string
		switch kind {
		case "Dispatch":
			publish, subscribe = []string{"envoy.acp.*.open", "envoy.acp.*.down.*"}, []string{"envoy.acp.*.up.*"}
		case "Session", "NativeSession":
			publish, subscribe = []string{"envoy.acp.ses_a.up.*"}, []string{"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*"}
		}
		require.Equal(t, publish, reachingEntries(grant.Publish, "envoy.acp.>"), "%s publishes", name)
		require.Equal(t, subscribe, reachingEntries(grant.Subscribe, "envoy.acp.>"), "%s subscribes", name)
	}
	require.NotZero(t, seen["Dispatch"])
	require.NotZero(t, seen["Session"])
	require.NotZero(t, seen["NativeSession"])
	require.Greater(t, len(seen), 3, "no other grant was read")
}

func TestAViewerReachesAnAgentWithTheLoginsOfDispatchAndTheSession(t *testing.T) {
	t.Parallel()
	seeds, users := map[string]string{}, []testnats.GrantedUser{}
	admit := func(name string, grant natsgrant.Permissions, err error) {
		require.NoError(t, err)
		seed, public := testnats.User(t)
		seeds[name], users = seed, append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	own, err := natsgrant.Session("ses_a")
	admit("session", own, err)
	other, err := natsgrant.Session("ses_b")
	admit("other session", other, err)
	admit("dispatch", natsgrant.Dispatch("example-dispatch", storeWords), nil)
	server := testnats.StartGranted(t, users...)
	session, sessionRefusals := streamNamesConnection(t, server.URL(), seeds["session"], "session")
	dispatch, dispatchRefusals := streamNamesConnection(t, server.URL(), seeds["dispatch"], "dispatch")
	stranger, strangerRefusals := streamNamesConnection(t, server.URL(), seeds["other session"], "other session")

	agents, ended := make(chan net.Conn, 1), make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	go func() {
		ended <- acprelay.Serve(ctx, session, "ses_a", func(context.Context) (io.ReadWriteCloser, error) {
			ours, theirs := net.Pipe()
			agents <- theirs
			return ours, nil
		}, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, testwait.Receive(t, "the end of the session's side", ended), context.Canceled)
	})
	testwait.Eventually(t, "the session's side to listen", func() bool { return session.NumSubscriptions() > 0 })
	require.NoError(t, session.Flush())

	viewer, err := acprelay.Dial(testnats.Context(t), dispatch, "ses_a")
	require.NoError(t, err)
	t.Cleanup(func() { _ = viewer.Close() })
	agent := testwait.Receive(t, "the viewer at the agent", agents)
	for _, way := range []struct{ from, to io.ReadWriter }{{viewer, agent}, {agent, viewer}} {
		sent := make(chan error, 1)
		go func() { _, err := io.WriteString(way.from, "{}\n"); sent <- err }()
		line, err := bufio.NewReader(way.to).ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "{}\n", line)
		require.NoError(t, testwait.Receive(t, "the write", sent))
	}
	require.Empty(t, dispatchRefusals)
	require.Empty(t, sessionRefusals)

	refused := func(what string) {
		t.Helper()
		require.NoError(t, stranger.Flush())
		require.ErrorContains(t, testwait.Receive(t, "the refusal of "+what, strangerRefusals), "Permissions Violation")
	}
	for _, subject := range []string{"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.1", "envoy.acp.ses_a.up.1", "envoy.acp.ses_b.open"} {
		require.NoError(t, stranger.Publish(subject, nil))
		refused("a publish to " + subject)
	}
	for _, subject := range []string{"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*", "envoy.acp.*.up.*", "envoy.acp.ses_b.up.*"} {
		_, err := stranger.SubscribeSync(subject)
		require.NoError(t, err)
		refused("a subscription to " + subject)
	}
}
