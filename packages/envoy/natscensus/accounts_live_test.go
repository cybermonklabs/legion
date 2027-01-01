package natscensus_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
)

func withMetadata(config, file string) string {
	return config + fmt.Sprintf("server_metadata: {\"file\": %q}\n", file)
}

func readAccounts(t *testing.T, c *censusCluster, servers []string, s natscensus.Seam) (map[string]natscensus.ServerAccounts, error) {
	t.Helper()
	o := natscensus.WithSeam(c.options(), s)
	o.Servers = servers
	read, err := natscensus.ReadAccounts(testwait.Context(t), c.census, o)
	byName := map[string]natscensus.ServerAccounts{}
	listed := make([]string, 0, len(read))
	for _, server := range read {
		listed = append(listed, server.Name)
		byName[server.Name] = server
	}
	if err == nil {
		require.Equal(t, servers, listed)
	}
	return byName, err
}

func (c *cluster) ids() map[string]string {
	ids := map[string]string{}
	for _, m := range c.members {
		ids[m.name] = m.srv.ID()
	}
	return ids
}

func requireHeard(t *testing.T, ids map[string]string, read map[string]natscensus.ServerAccounts, heard ...string) {
	t.Helper()
	require.ElementsMatch(t, heard, slices.Collect(maps.Keys(read)))
	for name, server := range read {
		require.Equal(t, ids[name], server.Before.ID, name)
		require.Equal(t, server.Before, server.After, name)
		require.Nil(t, server.Accounts, name)
	}
}

func requireAccountsOf(t *testing.T, m *member, read natscensus.ServerAccounts) {
	t.Helper()
	list, err := m.srv.Accountz(nil)
	require.NoError(t, err)
	require.ElementsMatch(t, list.Accounts, slices.Collect(maps.Keys(read.Accounts)), "the accounts of %s", m.name)
	for name, raw := range read.Accounts {
		var got server.AccountInfo
		require.NoError(t, json.Unmarshal(raw, &got))
		own, err := m.srv.Accountz(&server.AccountzOptions{Account: name})
		require.NoError(t, err)
		sent, err := json.Marshal(own.Account)
		require.NoError(t, err)
		var want server.AccountInfo
		require.NoError(t, json.Unmarshal(sent, &want))
		require.Equal(t, want.AccountName, got.AccountName)
		require.Equal(t, want.JetStream, got.JetStream)
		require.Equal(t, want.IsSystem, got.IsSystem)
		require.Equal(t, want.Mappings, got.Mappings, "the mappings of %s on %s", name, m.name)
		require.ElementsMatch(t, want.Exports, got.Exports, "the exports of %s on %s", name, m.name)
		require.ElementsMatch(t, want.Imports, got.Imports, "the imports of %s on %s", name, m.name)
	}
}

func (c *cluster) identity(name, file string) natscensus.ServerIdentity {
	return natscensus.ServerIdentity{ID: c.member(name).srv.ID(), Version: server.VERSION, Metadata: map[string]string{"file": file}}
}

// A read of accounts holds each declared server's accounts as the server reports them, one that nobody
// declared among them, and what the server said of itself before the first of these answers and after
// the last. A server that starts anew, takes another file, or takes one and goes back between two
// answers is read with an After that is not its Before, and no other server is. After is what the server
// said last wherever that is not its Before.
func TestLiveAccountsAreReadWithWhatEachServerNamedAroundThem(t *testing.T) {
	t.Parallel()
	config := func(name, file string) string {
		extra := ""
		if name == "n-2" {
			extra = userAccount(gamma)
		}
		return withMetadata(censusConfig(fmt.Sprintf("\n    mappings = { %q: [ { destination: %q, weight: 40 } ] }", "orders", "orders.east"), extra), file)
	}
	c := startCensusCluster(t, func(name string) string { return config(name, "first") })
	first := func(name string) natscensus.ServerIdentity { return c.identity(name, "first") }

	read, err := readAccounts(t, c, names, natscensus.Seam{})
	require.NoError(t, err)
	for _, m := range c.members {
		requireAccountsOf(t, m, read[m.name])
		require.Equal(t, first(m.name), read[m.name].Before)
		require.Equal(t, first(m.name), read[m.name].After)
	}
	require.Contains(t, read["n-2"].Accounts, gamma)
	require.NotContains(t, read["n-1"].Accounts, gamma)

	second := c.member("n-2")
	take := func(file string) func() { return func() { c.reload(t, second, config(second.name, file)) } }
	for _, row := range []struct {
		name                       string
		beforeAccounts, beforeLast func()
		after                      func() natscensus.ServerIdentity
	}{
		{"another file before the accounts", take("second"), nil, func() natscensus.ServerIdentity { return c.identity(second.name, "second") }},
		{"another file after the accounts", nil, take("second"), func() natscensus.ServerIdentity { return c.identity(second.name, "second") }},
		{"another file and back", take("second"), take("first"), func() natscensus.ServerIdentity { return c.identity(second.name, "second") }},
		{"a new start", func() { c.restart(t, second, "") }, nil, func() natscensus.ServerIdentity { return first(second.name) }},
		{"a new start and then another file", func() { c.restart(t, second, "") }, take("second"), func() natscensus.ServerIdentity { return c.identity(second.name, "second") }},
	} {
		before := first(second.name)
		act := func(f func()) func() {
			return func() {
				if f != nil {
					f()
				}
			}
		}
		read, err := readAccounts(t, c, names, natscensus.Seam{BeforeEveryAccount: act(row.beforeAccounts), BeforeLastList: act(row.beforeLast)})
		require.NoError(t, err, row.name)
		require.Equal(t, before, read[second.name].Before, row.name)
		require.Equal(t, row.after(), read[second.name].After, row.name)
		require.NotEqual(t, before, read[second.name].After, row.name)
		for _, other := range []string{"n-1", "n-10"} {
			require.Equal(t, first(other), read[other].Before, row.name)
			require.Equal(t, first(other), read[other].After, row.name)
		}
		c.reload(t, second, config(second.name, "first"))
	}
}

// A read of accounts returns no accounts where a server that nobody declared answers, and none where a
// declared one does not: from the start, once the first list was read, or from the last list on. It
// names each server that did not answer, and gives what every declared one said of itself before.
func TestLiveAccountsOfAPartOfTheClusterAreRefused(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	ids := c.ids()
	read, err := readAccounts(t, c, []string{"n-1", "n-2"}, natscensus.Seam{})
	requirePartial(t, err, "n-10")
	requireHeard(t, ids, read, "n-1", "n-2")

	silenced := []*member{c.member("n-2"), c.member("n-10")}
	read, err = readAccounts(t, c, names, natscensus.Seam{BeforeEveryAccount: func() {
		for _, m := range silenced {
			c.stop(t, m)
		}
	}})
	requireSilent(t, err, "n-2", "n-10")
	requireHeard(t, ids, read, names...)
	for _, m := range silenced {
		c.start(t, m)
	}
	c.awaitMesh(t)

	ids = c.ids()
	read, err = readAccounts(t, c, names, natscensus.Seam{BeforeLastList: func() { c.stop(t, c.member("n-10")) }})
	requireSilent(t, err, "n-10")
	requireHeard(t, ids, read, names...)
	read, err = readAccounts(t, c, names, natscensus.Seam{})
	requireSilent(t, err, "n-10")
	requireHeard(t, ids, read, "n-1", "n-2")

	read, err = readAccounts(t, c, nil, natscensus.Seam{})
	require.ErrorIs(t, err, natscensus.ErrNoServer)
	require.Empty(t, read)
}
