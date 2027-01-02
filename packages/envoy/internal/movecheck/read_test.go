package movecheck_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsgrant"
)

const password = "movecheck-password-not-a-secret"

// start runs a server with a system account whose user may ask for connections alone, and an account of the programs. There the
// user mover may ask for each store but KV_forbidden.
func start(t *testing.T, name string, hasStores bool) *server.Server {
	t.Helper()
	jetStream, account := "", ""
	if hasStores {
		jetStream, account = fmt.Sprintf("jetstream { store_dir: %q }", t.TempDir()), "jetstream: enabled"
	}
	config := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(config, fmt.Appendf(nil, `
server_name: %q
listen: "%s:-1"
%s
accounts {
  SYS { users = [ { user: system, password: %[4]q, permissions: { publish: [%[5]q], subscribe: ["_INBOX.>"] } } ] }
  APP {
    %[6]s
    users = [
      { user: program, password: %[4]q }
      { user: mover, password: %[4]q, permissions: {
        publish: { allow: ["$JS.API.STREAM.INFO.*"], deny: ["$JS.API.STREAM.INFO.KV_forbidden"] }, subscribe: ["_INBOX.>"] } }
    ]
  }
}
system_account: SYS
`, name, testport.LoopbackIP(), jetStream, password, natsgrant.HoldCensusConnz, account), 0o600))
	options, err := server.ProcessConfigFile(config)
	require.NoError(t, err)
	options.NoSigs = true
	running, _ := testnats.StartOptions(t, options)
	return running
}

func connect(t *testing.T, to *server.Server, user, name string) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(to.ClientURL(), nats.UserInfo(user, password), nats.Name(name), nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

func addressOf(s *server.Server) string { return s.Addr().String() }

func makeStore(t *testing.T, nc *nats.Conn, bucket string) {
	t.Helper()
	js, err := nc.JetStream()
	require.NoError(t, err)
	_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
}

func TestTheServersAreAskedForEverythingThatCounts(t *testing.T) {
	t.Parallel()
	logServer, own := start(t, "log-1", true), start(t, "own-1", false)
	program := connect(t, logServer, "program", "envoy-listener old role-rules=1 role-keys=yes")
	makeStore(t, program, "envoy_known_sessions")
	makeStore(t, program, "envoy_private_projects")
	makeStore(t, program, "envoy_role_leases")
	stack := movecheck.Stack{
		Log:    []movecheck.Server{{Name: "log-1", Address: addressOf(logServer)}},
		Own:    []movecheck.Server{{Name: "own-1", Address: addressOf(own)}},
		Stores: connect(t, logServer, "mover", "mover"), System: connect(t, logServer, "system", "system"),
	}

	found := movecheck.Read(testwait.Context(t), stack)
	require.NoError(t, found.ConnectionsErr)
	require.Equal(t, movecheck.Store{Name: movecheck.SessionStore, State: movecheck.StoreReady}, found.Sessions)
	require.Equal(t, movecheck.Store{Name: movecheck.PrivateStore, State: movecheck.StoreReady}, found.Private)
	require.Equal(t, []movecheck.Store{
		{Name: "KV_envoy_role_leases", State: movecheck.StoreReady},
		{Name: "KV_envoy_role_succession", State: movecheck.StoreAbsent},
		{Name: "KV_envoy_role_outcomes", State: movecheck.StoreAbsent},
		{Name: "ENVOY_ROLE_MAILBOXES_0", State: movecheck.StoreAbsent},
		{Name: "ENVOY_ROLE_MAILBOXES_1", State: movecheck.StoreAbsent},
		{Name: "ENVOY_ROLE_MAILBOXES_2", State: movecheck.StoreAbsent},
		{Name: "ENVOY_ROLE_MAILBOXES_3", State: movecheck.StoreAbsent},
	}, found.Strays)
	require.Len(t, found.Builds, 2)
	for i, name := range []string{"log-1", "own-1"} {
		require.NoError(t, found.Builds[i].Err)
		require.Equal(t, name, found.Builds[i].Said)
		require.Equal(t, server.VERSION, found.Builds[i].Build.Version)
	}
	found.Rule.Minimum = server.VERSION
	require.Len(t, movecheck.Obstacles(found), 2, "the old listener, and the store that stands on the wrong servers")

	stack.Own = nil
	found = movecheck.Read(testwait.Context(t), stack)
	require.Empty(t, found.Strays, "with one set of servers the stores of the role service stand where they belong")
}

func TestAServerThatDoesNotAnswerIsNamed(t *testing.T) {
	t.Parallel()
	logServer := start(t, "log-1", true)
	program := connect(t, logServer, "program", "envoy-listener one role-rules=2 role-keys=yes")
	makeStore(t, program, "envoy_known_sessions")
	makeStore(t, program, "envoy_private_projects")
	gone, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	require.NoError(t, err)
	require.NoError(t, gone.Close())

	found := movecheck.Read(testwait.Context(t), movecheck.Stack{
		Log:    []movecheck.Server{{Name: "log-1", Address: addressOf(logServer)}, {Name: "log-2", Address: gone.Addr().String()}},
		Stores: connect(t, logServer, "mover", "mover"), System: connect(t, logServer, "system", "system"),
	})
	require.ErrorIs(t, found.ConnectionsErr, natscensus.ErrServerSilent)
	require.NoError(t, found.Builds[0].Err)
	require.Error(t, found.Builds[1].Err)
	found.Rule.Minimum = server.VERSION
	why := movecheck.Obstacles(found)
	require.Len(t, why, 2)
	for _, sentence := range why {
		require.Contains(t, sentence, "log-2")
	}
}

func TestAQuestionThatCannotBeSentMakesNoStoreAbsent(t *testing.T) {
	t.Parallel()
	running := start(t, "log-1", false)
	for name, end := range map[string]func(*nats.Conn, context.CancelFunc){
		"the connection closes": func(nc *nats.Conn, _ context.CancelFunc) { nc.Close() },
		"the time is over":      func(_ *nats.Conn, cancel context.CancelFunc) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mover := connect(t, running, "mover", "mover")
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			end(mover, cancel)
			for _, store := range movecheck.AskStores(ctx, mover, []string{"KV_one", "KV_two"}) {
				require.Equal(t, movecheck.StoreUnknown, store.State, store.Name)
				require.NotEmpty(t, store.Cause, store.Name)
			}
		})
	}
}

// Nothing but the servers' own word that a store does not exist counts as its absence.
func TestOnlyTheServersWordMakesAStoreAbsent(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO."
	running := start(t, "log-1", false)
	program := connect(t, running, "program", "program")
	answers := map[string]string{
		"KV_empty":      ``,
		"KV_garbled":    `{"type":`,
		"KV_bare":       `{}`,
		"KV_other":      `{"config":{"name":"KV_ready"},"cluster":{"leader":"log-1"}}`,
		"KV_error":      `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`,
		"KV_absent":     `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`,
		"KV_leaderless": `{"config":{"name":"KV_leaderless"},"cluster":{"name":"log"}}`,
		"KV_ready":      `{"config":{"name":"KV_ready"},"cluster":{"leader":"log-1"}}`,
		"KV_alone":      `{"config":{"name":"KV_alone"}}`,
	}
	for name, answer := range answers {
		_, err := program.Subscribe(subject+name, func(msg *nats.Msg) { _ = msg.Respond([]byte(answer)) })
		require.NoError(t, err)
	}
	for _, silent := range []string{"KV_silent", "KV_forbidden"} {
		_, err := program.Subscribe(subject+silent, func(*nats.Msg) {})
		require.NoError(t, err)
	}
	require.NoError(t, program.Flush())

	want := map[string]movecheck.StoreState{
		"KV_empty": movecheck.StoreUnknown, "KV_garbled": movecheck.StoreUnknown, "KV_bare": movecheck.StoreUnknown, "KV_other": movecheck.StoreUnknown,
		"KV_error": movecheck.StoreUnknown, "KV_silent": movecheck.StoreUnknown, "KV_nobody": movecheck.StoreUnknown,
		"KV_forbidden": movecheck.StoreForbidden, "KV_absent": movecheck.StoreAbsent, "KV_leaderless": movecheck.StoreLeaderless,
		"KV_ready": movecheck.StoreReady, "KV_alone": movecheck.StoreReady,
	}
	names := []string{"KV_silent"}
	for name := range want {
		if name != names[0] {
			names = append(names, name)
		}
	}
	mover := connect(t, running, "mover", "mover")
	for range 2 {
		got := map[string]movecheck.StoreState{}
		for _, store := range movecheck.AskStores(testwait.Context(t), mover, names) {
			got[store.Name] = store.State
			require.Equal(t, store.State == movecheck.StoreUnknown || store.State == movecheck.StoreForbidden, store.Cause != "", "%+v", store)
		}
		require.Equal(t, want, got)
	}
}
