package movecheck_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
)

var (
	repaired = natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	rule     = natsversion.HubRule{Patched: []natsversion.HubBuild{repaired}}
)

func connected(server, name string) natscensus.Connection {
	return natscensus.Connection{Server: server, ClientName: name}
}

// ready is a stack on which a group may move to the role service.
func ready() movecheck.Found {
	found := movecheck.Found{
		Rule: rule,
		Connections: []natscensus.Connection{
			connected("log-1", "envoy-listener one role-rules=2 role-keys=yes"),
			connected("log-2", "envoy-listener two role-rules=10 role-keys=yes"),
			connected("log-2", "envoy-relay-sockets"), connected("log-1", ""), connected("log-1", "another program"),
		},
		Sessions: movecheck.Store{Name: movecheck.SessionStore, State: movecheck.StoreReady},
		Private:  movecheck.Store{Name: movecheck.PrivateStore, State: movecheck.StoreReady},
	}
	for _, name := range []string{"log-1", "log-2", "own-1"} {
		found.Builds = append(found.Builds, movecheck.Build{Server: movecheck.Server{Name: name, Address: name + ".example:4222"}, Said: name, Build: repaired})
	}
	for _, name := range []string{"KV_one", "KV_two", "MAIL_0"} {
		found.Strays = append(found.Strays, movecheck.Store{Name: name, State: movecheck.StoreAbsent})
	}
	return found
}

func TestAStackWithNothingInTheWayLetsAGroupMove(t *testing.T) {
	t.Parallel()
	require.Empty(t, movecheck.Obstacles(ready()))
	oneSet := ready()
	oneSet.Strays = nil
	require.Empty(t, movecheck.Obstacles(oneSet))
}

// Each fault is the only one of its stack. It gives one sentence that names the thing, also on a way back where it counts there.
func TestEachThingInTheWayIsNamed(t *testing.T) {
	t.Parallel()
	listener := func(name string) func(*movecheck.Found) {
		return func(f *movecheck.Found) { f.Connections = append(f.Connections, connected("log-2", name)) }
	}
	build := func(i int, change func(*movecheck.Build)) func(*movecheck.Found) {
		return func(f *movecheck.Found) { change(&f.Builds[i]) }
	}
	store := func(i int, state movecheck.StoreState) func(*movecheck.Found) {
		return func(f *movecheck.Found) { f.Strays[i].State, f.Strays[i].Cause = state, "timeout" }
	}
	known := func(state movecheck.StoreState) func(*movecheck.Found) {
		return func(f *movecheck.Found) { f.Sessions.State, f.Sessions.Cause = state, "timeout" }
	}
	private := func(state movecheck.StoreState) func(*movecheck.Found) {
		return func(f *movecheck.Found) { f.Private.State, f.Private.Cause = state, "timeout" }
	}
	for name, test := range map[string]struct {
		change  func(*movecheck.Found)
		names   []string
		isDoubt bool
	}{
		"a listener from before the rules":           {listener("envoy-listener old"), []string{"old", "log-2"}, true},
		"a listener without an instance":             {listener("envoy-listener"), []string{"log-2"}, true},
		"a listener with older rules":                {listener("envoy-listener old role-rules=1 role-keys=yes"), []string{"old", "log-2", "role-rules=1"}, true},
		"a listener with no number of rules":         {listener("envoy-listener old role-rules=x role-keys=yes"), []string{"old", "log-2", "role-rules=x"}, true},
		"a listener with an empty number of rules":   {listener("envoy-listener old role-rules= role-keys=yes"), []string{"old", "log-2"}, true},
		"a listener without a credential":            {listener("envoy-listener old role-rules=2 role-keys=no"), []string{"old", "log-2", "role-keys=no"}, true},
		"a listener that does not speak of its keys": {listener("envoy-listener old role-rules=2"), []string{"old", "log-2"}, true},
		"no listener at all": {func(f *movecheck.Found) {
			f.Connections = []natscensus.Connection{connected("log-1", "another program")}
		},
			[]string{"listener"}, true},
		"a list of connections that is not whole": {func(f *movecheck.Found) {
			f.ConnectionsErr = fmt.Errorf("%w: log-2 did not answer", natscensus.ErrPartial)
		}, []string{"log-2"}, true},
		"a server that cannot be reached": {build(1, func(b *movecheck.Build) { b.Said, b.Err = "", errors.New("connection refused") }),
			[]string{"log-2", "log-2.example:4222", "connection refused"}, true},
		"an address of another server": {build(2, func(b *movecheck.Build) { b.Said = "log-1" }), []string{"own-1", "own-1.example:4222", "log-1"}, true},
		"the same version without the repair": {build(0, func(b *movecheck.Build) { b.Build.GitCommit = "7777777" }),
			[]string{"log-1", "2.15.4", "7777777"}, true},
		"a build without a commit":                       {build(0, func(b *movecheck.Build) { b.Build.GitCommit = "" }), []string{"log-1", "2.15.4"}, true},
		"an older build on the other set":                {build(2, func(b *movecheck.Build) { b.Build = natsversion.HubBuild{Version: "2.15.3", GitCommit: "abc1234"} }), []string{"own-1", "2.15.3"}, true},
		"a store of the role service on the log":         {store(1, movecheck.StoreReady), []string{"KV_two"}, false},
		"such a store without a leader":                  {store(0, movecheck.StoreLeaderless), []string{"KV_one"}, false},
		"such a store that nobody may ask for":           {store(2, movecheck.StoreForbidden), []string{"MAIL_0", "$JS.API.STREAM.INFO.MAIL_0"}, false},
		"such a store without an answer":                 {store(2, movecheck.StoreUnknown), []string{"MAIL_0", "timeout"}, false},
		"no store of the known sessions":                 {known(movecheck.StoreAbsent), []string{movecheck.SessionStore}, false},
		"a store of the known sessions without a leader": {known(movecheck.StoreLeaderless), []string{movecheck.SessionStore}, false},
		"known sessions that nobody may ask for":         {known(movecheck.StoreForbidden), []string{"$JS.API.STREAM.INFO." + movecheck.SessionStore}, false},
		"known sessions without an answer":               {known(movecheck.StoreUnknown), []string{movecheck.SessionStore, "timeout"}, false},
		"no list of the private projects":                {private(movecheck.StoreAbsent), []string{movecheck.PrivateStore}, true},
		"a list of them without a leader":                {private(movecheck.StoreLeaderless), []string{movecheck.PrivateStore}, true},
		"a list of them that nobody may ask for":         {private(movecheck.StoreForbidden), []string{"$JS.API.STREAM.INFO." + movecheck.PrivateStore}, true},
		"a list of them without an answer":               {private(movecheck.StoreUnknown), []string{movecheck.PrivateStore, "timeout"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found := ready()
			test.change(&found)
			why := movecheck.Obstacles(found)
			require.Len(t, why, 1)
			for _, name := range test.names {
				require.Contains(t, why[0], name)
			}
			if test.isDoubt {
				require.Equal(t, why, movecheck.Doubts(found))
				return
			}
			require.Empty(t, movecheck.Doubts(found))
		})
	}
}

// A missing answer, a missing right and a missing store ask for different things of a person.
func TestNoAnswerAndARefusalHaveWordsOfTheirOwn(t *testing.T) {
	t.Parallel()
	said := map[string]bool{}
	states := []movecheck.StoreState{movecheck.StoreUnknown, movecheck.StoreForbidden, movecheck.StoreAbsent, movecheck.StoreLeaderless}
	for _, state := range states {
		found := ready()
		found.Sessions.State = state
		said[strings.Join(movecheck.Obstacles(found), "\n")] = true
		found = ready()
		found.Private.State = state
		said[strings.Join(movecheck.Obstacles(found), "\n")] = true
	}
	require.Len(t, said, 2*len(states))
}

func TestOnlyAMissingAnswerIsSilence(t *testing.T) {
	t.Parallel()
	silent := map[string]func(*movecheck.Found){
		"a server that says no build": func(f *movecheck.Found) { f.Builds[1].Err = errors.New("connection refused") },
		"a list of connections without one server's answer": func(f *movecheck.Found) {
			f.Connections, f.ConnectionsErr = nil, fmt.Errorf("log-2: %w", natscensus.ErrServerSilent)
		},
		"a store of the role service without an answer":      func(f *movecheck.Found) { f.Strays[1].State = movecheck.StoreUnknown },
		"the store of the sessions without an answer":        func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreUnknown },
		"the store of the sessions without a leader":         func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreLeaderless },
		"the list of the private projects without an answer": func(f *movecheck.Found) { f.Private.State = movecheck.StoreUnknown },
		"the list of the private projects without a leader":  func(f *movecheck.Found) { f.Private.State = movecheck.StoreLeaderless },
	}
	real := map[string]func(*movecheck.Found){
		"a build that nobody knows": func(f *movecheck.Found) { f.Builds[0].Build.GitCommit = "" },
		"a server of another name":  func(f *movecheck.Found) { f.Builds[0].Said = "log-9" },
		"an old listener": func(f *movecheck.Found) {
			f.Connections = append(f.Connections, connected("log-1", "envoy-listener old"))
		},
		"no listener":                              func(f *movecheck.Found) { f.Connections = nil },
		"a server that no setting names":           func(f *movecheck.Found) { f.ConnectionsErr = errors.New("log-9 is not declared") },
		"a store that is on the wrong servers":     func(f *movecheck.Found) { f.Strays[0].State = movecheck.StoreReady },
		"one of those without a leader":            func(f *movecheck.Found) { f.Strays[0].State = movecheck.StoreLeaderless },
		"a store that nobody may ask for":          func(f *movecheck.Found) { f.Strays[0].State = movecheck.StoreForbidden },
		"no store of the sessions":                 func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreAbsent },
		"a store of the sessions behind a refusal": func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreForbidden },
		"no list of the private projects":          func(f *movecheck.Found) { f.Private.State = movecheck.StoreAbsent },
		"a list of them behind a refusal":          func(f *movecheck.Found) { f.Private.State = movecheck.StoreForbidden },
	}
	for name, change := range silent {
		found := ready()
		change(&found)
		require.NotEmpty(t, movecheck.Obstacles(found), name)
		require.True(t, movecheck.OnlySilence(found), name)
	}
	for name, change := range real {
		found := ready()
		change(&found)
		require.NotEmpty(t, movecheck.Obstacles(found), name)
		require.False(t, movecheck.OnlySilence(found), name)
		silent["a server that says no build"](&found)
		require.False(t, movecheck.OnlySilence(found), "%s, beside a missing answer", name)
	}
}

func TestEverythingInTheWayIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	found := ready()
	found.Builds[0].Build.GitCommit, found.Builds[2].Err = "", errors.New("connection refused")
	found.Connections = append(found.Connections, connected("log-1", "envoy-listener old"), connected("log-2", "envoy-listener older"))
	found.Strays[0].State, found.Strays[2].State = movecheck.StoreReady, movecheck.StoreUnknown
	found.Sessions.State, found.Private.State = movecheck.StoreAbsent, movecheck.StoreAbsent
	require.Len(t, movecheck.Obstacles(found), 8)
	require.Len(t, movecheck.Doubts(found), 5)
}

func TestTwoConnectionsOfOneListenerAreNamedOnce(t *testing.T) {
	t.Parallel()
	found := ready()
	old := connected("log-1", "envoy-listener old")
	found.Connections = slices.Concat(found.Connections, []natscensus.Connection{old, old})
	require.Len(t, movecheck.Obstacles(found), 1)
}
