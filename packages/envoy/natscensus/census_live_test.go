package natscensus_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// names are the server names of every test cluster here. n-1 and n-10 so that a CONNZ asked of n-1
// by name with no exact_match is also answered by n-10, whose name holds n-1's.
var names = []string{"n-1", "n-2", "n-10"}

// clusterName is the name of every test cluster's cluster block, which a cluster-scoped mapping
// destination names.
const clusterName = "census"

// The accounts of a census cluster besides $SYS and $G: alpha and beta, which every census declares,
// and gamma, which a test adds to a server's configuration or to the declaration.
const (
	alpha = "ALPHA"
	beta  = "BETA"
	gamma = "GAMMA"
)

// wait is Options.Wait in every census here but TestTheCensusKeepsAConnectionStillAuthenticating's.
// Each request waits all of it, so it is sized for a loaded race-detector runner, not for speed.
const wait = 250 * time.Millisecond

// The static users of these tests' configurations, each under password: the census reader in a
// census cluster, and in every cluster an observer in $SYS under no grant, which a test reads the
// servers' own answers and the wire through.
const (
	censusUser      = "census"
	observerUser    = "observer"
	fixturePassword = "census-password-not-a-secret"
)

// member is one server of a test cluster. Its client and route listeners keep their ports across
// its restarts, so its peers' routes and its clients' URL still reach it.
type member struct {
	name            string
	host            string
	port, routePort int
	// config is its configuration after its listeners and its cluster block: its accounts and users.
	config string
	// srv is the running server, nil while it is stopped.
	srv *server.Server
}

func (m *member) url() string { return "nats://" + net.JoinHostPort(m.host, strconv.Itoa(m.port)) }

// cluster is three nats-servers in this test process, routed to each other, and the observer,
// connected to the first.
type cluster struct {
	dir      string
	members  []*member
	observer *nats.Conn
}

// startCluster starts a member under each of names with the configuration config gives it, each on
// a loopback address of its own and routed to those started before it, and returns once a PING the
// observer sends is answered by every member.
func startCluster(t *testing.T, config func(name string) string) *cluster {
	t.Helper()
	c := &cluster{dir: t.TempDir()}
	for _, name := range names {
		m := &member{name: name, host: testport.LoopbackIP().String(), config: config(name)}
		c.members = append(c.members, m)
		c.start(t, m)
	}
	c.observer = connect(t, c.members[0], nats.UserInfo(observerUser, fixturePassword), nats.Name(observerUser))
	c.awaitMesh(t)
	return c
}

// start runs m from its configuration, on the ports it held when it last ran, routed to every other
// running member.
func (c *cluster) start(t *testing.T, m *member) {
	t.Helper()
	var routes []string
	for _, other := range c.members {
		if other != m && other.srv != nil {
			routes = append(routes, strconv.Quote("nats-route://"+net.JoinHostPort(other.host, strconv.Itoa(other.routePort))))
		}
	}
	text := fmt.Sprintf("server_name: %q\nlisten: %q\ncluster {\n  name: %q\n  listen: %q\n  no_advertise: true\n  routes: [ %s ]\n}\n%s",
		m.name, listenAt(m.host, m.port), clusterName, listenAt(m.host, m.routePort), strings.Join(routes, ", "), m.config)
	path := filepath.Join(c.dir, m.name+".conf")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	opts, err := server.ProcessConfigFile(path)
	require.NoError(t, err)
	opts.NoSigs = true
	srv, err := server.NewServer(opts)
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(untilGiveUp(t)), "%s did not start", m.name)
	m.srv = srv
	m.port = srv.Addr().(*net.TCPAddr).Port
	m.routePort = srv.ClusterAddr().Port
}

// listenAt is the listen address of port on host, a port the kernel picks while port is 0.
func listenAt(host string, port int) string {
	if port == 0 {
		port = server.RANDOM_PORT
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// untilGiveUp is what is left until the shared wait gives up (testwait.GiveUpAt), for a call that
// takes a span.
func untilGiveUp(t *testing.T) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return time.Duration(1 << 62)
	}
	return time.Until(end)
}

// stop shuts m down and returns once every other member answers the observer without it.
func (c *cluster) stop(t *testing.T, m *member) {
	t.Helper()
	m.srv.Shutdown()
	m.srv.WaitForShutdown()
	m.srv = nil
	c.awaitMesh(t)
}

// restart shuts m down and starts it again, under config when it is not "", as a new server with a
// new server_id, and returns once it answers the observer.
func (c *cluster) restart(t *testing.T, m *member, config string) {
	t.Helper()
	m.srv.Shutdown()
	m.srv.WaitForShutdown()
	if config != "" {
		m.config = config
	}
	c.start(t, m)
	c.awaitMesh(t)
}

// reload writes config in place of m's accounts and users and reloads m from it, which keeps its
// listeners, its routes, its server_id and each connection the new configuration still admits, and
// returns once every running member answers the observer.
func (c *cluster) reload(t *testing.T, m *member, config string) {
	t.Helper()
	path := filepath.Join(c.dir, m.name+".conf")
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	head, ok := strings.CutSuffix(string(text), m.config)
	require.True(t, ok, "%s's configuration does not end with its accounts", m.name)
	require.NoError(t, os.WriteFile(path, []byte(head+config), 0o600))
	m.config = config
	require.NoError(t, m.srv.Reload(), "reload %s", m.name)
	c.awaitMesh(t)
}

// awaitMesh waits until a PING the observer sends to every server is answered by each running
// member: each is then routed to the first, and the first and it hold the interest of each other's
// system account subscriptions, which every census request and its answers cross.
func (c *cluster) awaitMesh(t *testing.T) {
	t.Helper()
	var want []string
	for _, m := range c.members {
		if m.srv != nil {
			want = append(want, m.name)
		}
	}
	slices.Sort(want)
	testwait.Until(t, "a PING answered by each of "+strings.Join(want, ", "), func() ([]string, bool) {
		got := c.pinged(t)
		return got, slices.Equal(got, want)
	})
}

// pinged is the sorted names of the servers that answer one STATSZ PING within 100 ms.
func (c *cluster) pinged(t *testing.T) []string {
	t.Helper()
	inbox := c.observer.NewInbox()
	sub, err := c.observer.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, c.observer.PublishRequest("$SYS.REQ.SERVER.PING", inbox, nil))
	var got []string
	for {
		msg, err := sub.NextMsg(100 * time.Millisecond)
		if err != nil {
			break
		}
		var answer struct {
			Server struct {
				Name string `json:"name"`
			} `json:"server"`
		}
		if json.Unmarshal(msg.Data, &answer) == nil {
			got = append(got, answer.Server.Name)
		}
	}
	slices.Sort(got)
	return got
}

func (c *cluster) member(name string) *member {
	for _, m := range c.members {
		if m.name == name {
			return m
		}
	}
	panic("no member " + name)
}

// connect is a client of m that dials once and never reconnects, so a restart of m ends it rather
// than moving it to another member, closed when the test ends.
func connect(t *testing.T, m *member, options ...nats.Option) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(m.url(), append([]nats.Option{nats.NoReconnect(), nats.Timeout(10 * time.Second)}, options...)...)
	require.NoError(t, err, "a client of %s", m.name)
	t.Cleanup(nc.Close)
	return nc
}

// own is the connections each running member's own Connz lists, in a census's order: by member,
// then by rising connection id, each in the account the server holds it in, $G where it names none.
func (c *cluster) own(t *testing.T) []natscensus.Connection {
	t.Helper()
	var all []natscensus.Connection
	for _, m := range c.members {
		if m.srv != nil {
			all = append(all, ownOf(t, m)...)
		}
	}
	return all
}

func ownOf(t *testing.T, m *member) []natscensus.Connection {
	t.Helper()
	connz, err := m.srv.Connz(&server.ConnzOptions{Username: true, Limit: 1 << 16})
	require.NoError(t, err)
	connections := make([]natscensus.Connection, 0, len(connz.Conns))
	for _, info := range connz.Conns {
		account := info.Account
		if account == "" {
			account = "$G"
		}
		connections = append(connections, natscensus.Connection{Server: m.name, CID: info.Cid, Account: account,
			AuthorizedUser: info.AuthorizedUser, ClientName: info.Name})
	}
	return connections
}

// awaitGone waits until m's own Connz lists none of closed.
func awaitGone(t *testing.T, m *member, closed []natscensus.Connection) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to drop the closed connections %v", m.name, closed), func() ([]natscensus.Connection, bool) {
		listed := ownOf(t, m)
		for _, conn := range closed {
			if slices.ContainsFunc(listed, func(other natscensus.Connection) bool { return other.CID == conn.CID }) {
				return listed, false
			}
		}
		return listed, true
	})
}

// listedOn is the CONNECT names of the census's connections of server, in its order.
func listedOn(census natscensus.Census, server string) []string {
	var listed []string
	for _, conn := range census.Connections {
		if conn.Server == server {
			listed = append(listed, conn.ClientName)
		}
	}
	return listed
}

// one is the census's one connection of server whose CONNECT name is client.
func one(t *testing.T, census natscensus.Census, server, client string) natscensus.Connection {
	t.Helper()
	var found []natscensus.Connection
	for _, conn := range census.Connections {
		if conn.Server == server && conn.ClientName == client {
			found = append(found, conn)
		}
	}
	require.Len(t, found, 1, "the census's connections of %s named %s: %+v", server, client, census.Connections)
	return found[0]
}

func cidOf(t *testing.T, nc *nats.Conn) uint64 {
	t.Helper()
	cid, err := nc.GetClientID()
	require.NoError(t, err)
	return cid
}

// requirePartial requires err to be ErrPartial and no silent server's refusal (ErrServerSilent),
// naming each of named, quoted as the census quotes a server or an account.
func requirePartial(t *testing.T, err error, named ...string) {
	t.Helper()
	require.ErrorIs(t, err, natscensus.ErrPartial)
	require.NotErrorIs(t, err, natscensus.ErrServerSilent)
	requireNamed(t, err, named...)
}

// requireSilent requires err to be a silent server's refusal, ErrServerSilent beside ErrPartial,
// naming each of named.
func requireSilent(t *testing.T, err error, named ...string) {
	t.Helper()
	require.ErrorIs(t, err, natscensus.ErrPartial)
	require.ErrorIs(t, err, natscensus.ErrServerSilent)
	requireNamed(t, err, named...)
}

// requireNamed requires err to name each of named, quoted as the census quotes a server or an
// account.
func requireNamed(t *testing.T, err error, named ...string) {
	t.Helper()
	for _, name := range named {
		require.Contains(t, err.Error(), strconv.Quote(name))
	}
}

// censusConfig is a census cluster member's accounts: $SYS with the census reader under exactly
// natsgrant.HoldCensus and the observer under no grant, ALPHA importing a stream and a service from
// BETA, and BETA. alphaExtra is added to ALPHA's block, and extraAccounts after BETA's.
func censusConfig(alphaExtra, extraAccounts string) string {
	return fmt.Sprintf(`accounts {
  "$SYS" {
    users = [
      { user: %q, password: %q, permissions: %s }
      { user: %q, password: %q }
    ]
  }
  %s {
    users = [ { user: %q, password: %q } ]
    imports = [
      { stream: { account: %s, subject: "events.beta.>" } }
      { service: { account: %s, subject: "svc.beta.>" } }
    ]%s
  }
  %s {
    users = [ { user: %q, password: %q } ]
    exports = [
      { stream: "events.beta.>" }
      { service: "svc.beta.>" }
    ]
  }%s
}
`, censusUser, fixturePassword, permissionsOf(natsgrant.HoldCensus()), observerUser, fixturePassword,
		alpha, strings.ToLower(alpha), fixturePassword, beta, beta, alphaExtra,
		beta, strings.ToLower(beta), fixturePassword, extraAccounts)
}

// userAccount is account as censusConfig's extraAccounts takes it, holding one user, its name
// lowered, under the fixture password, as censusCluster.client connects.
func userAccount(account string) string {
	return fmt.Sprintf("\n  %s { users = [ { user: %q, password: %q } ] }", account, strings.ToLower(account), fixturePassword)
}

// permissionsOf is p as a user's permissions block.
func permissionsOf(p natsgrant.Permissions) string {
	direction := func(allow, deny []string) string {
		block := "{ allow: " + subjectList(allow)
		if len(deny) > 0 {
			block += ", deny: " + subjectList(deny)
		}
		return block + " }"
	}
	return fmt.Sprintf("{ publish: %s, subscribe: %s }", direction(p.Publish, p.PublishDeny), direction(p.Subscribe, p.SubscribeDeny))
}

func subjectList(subjects []string) string {
	quoted := make([]string, len(subjects))
	for i, subject := range subjects {
		quoted[i] = strconv.Quote(subject)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// censusCluster is a cluster of censusConfig members, the census reader connected to n-1 as the
// static census user, and ten clients, by CONNECT name: client i of ALPHA for even i and of BETA for
// odd, connected to member i%3.
type censusCluster struct {
	*cluster
	census  *nats.Conn
	clients map[string]*nats.Conn
}

// startCensusCluster starts a census cluster whose members take the configuration config gives
// them, censusConfig("", "") where config is nil.
func startCensusCluster(t *testing.T, config func(name string) string) *censusCluster {
	t.Helper()
	if config == nil {
		config = func(string) string { return censusConfig("", "") }
	}
	c := &censusCluster{cluster: startCluster(t, config), clients: map[string]*nats.Conn{}}
	c.census = connect(t, c.members[0], nats.UserInfo(censusUser, fixturePassword), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox), nats.Name(censusUser))
	for i := range 10 {
		account := alpha
		if i%2 == 1 {
			account = beta
		}
		c.client(t, c.members[i%3], account, fmt.Sprintf("%s-%d", strings.ToLower(account), i))
	}
	return c
}

// client connects a client of account to m under the CONNECT name name.
func (c *censusCluster) client(t *testing.T, m *member, account, name string) *nats.Conn {
	t.Helper()
	nc := connect(t, m, nats.UserInfo(strings.ToLower(account), fixturePassword), nats.Name(name))
	c.clients[name] = nc
	return nc
}

// options are a census of the cluster's three members and its two declared accounts.
func (c *censusCluster) options() natscensus.Options {
	return natscensus.Options{Servers: slices.Clone(names), Accounts: []string{alpha, beta}, Wait: wait}
}

// paged is o with pages of 3 that each repeat the last entry of the page before.
func paged(o natscensus.Options) natscensus.Options {
	o.PageSize, o.Overlap = 3, 1
	return o
}

// patient is o with a wait in which every running server of the test process answers even on a
// loaded machine, for a test whose census must hear every server that runs: one that missed the
// wait would leave a silent server's refusal where the test requires another.
func patient(o natscensus.Options) natscensus.Options {
	o.Wait = time.Second
	return o
}

// Every connection of every declared server is listed, as its server holds it, and no other: the
// census asks each server's CONNZ of it by name with exact_match, so n-1's is not also answered by
// n-10, whose name holds n-1's.
func TestTheCensusListsEveryConnectionOfEveryDeclaredServer(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	census, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	require.Equal(t, c.own(t), census.Connections)
	for i := range 10 {
		account := alpha
		if i%2 == 1 {
			account = beta
		}
		conn := one(t, census, names[i%3], fmt.Sprintf("%s-%d", strings.ToLower(account), i))
		require.Equal(t, account, conn.Account)
		require.Equal(t, strings.ToLower(account), conn.AuthorizedUser)
	}
	require.Equal(t, "$SYS", one(t, census, "n-1", censusUser).Account)
}

// n-1 holds six connections, so with pages of 3 its CONNZ takes three pages, and the census lists
// the connections past the first.
func TestTheCensusPagesPastOnePage(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	require.Greater(t, len(ownOf(t, c.members[0])), 3, "n-1 holds no second page of 3")
	pages := map[string]int{}
	o := natscensus.WithSeam(paged(c.options()), natscensus.Seam{BeforePage: func(server string, page int, _ []natscensus.Connection) {
		pages[server] = max(pages[server], page+1)
	}})
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.Equal(t, c.own(t), census.Connections)
	require.Equal(t, 3, pages["n-1"], "the pages of n-1's CONNZ")
}

// With pages of 3 that each repeat the previous page's last entry, connections close on n-2 before
// its second page is read. Each row closes a connection or two the first page listed, which shifts
// the server's list, so the second page does not hold the first page's last connection, and n-2's
// pass starts again once. The writer that would head the second page had nothing closed is listed.
// Where two close, the overlap alone would skip that writer: the second page would begin past it.
func TestAPageWithoutThePreviousLastConnectionRestartsThePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		closes func(previous []natscensus.Connection) []natscensus.Connection
	}{
		{"the-previous-last-closes", func(previous []natscensus.Connection) []natscensus.Connection {
			return previous[len(previous)-1:]
		}},
		{"one-listed-earlier-closes", func(previous []natscensus.Connection) []natscensus.Connection { return previous[:1] }},
		{"two-listed-on-the-previous-page-close", func(previous []natscensus.Connection) []natscensus.Connection { return previous[:2] }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startCensusCluster(t, nil)
			shifted := c.member("n-2")
			for i := range 4 {
				c.client(t, shifted, alpha, fmt.Sprintf("writer-%d", i))
			}
			restarts := map[string]int{}
			acted := false
			var writer natscensus.Connection
			o := natscensus.WithSeam(paged(c.options()), natscensus.Seam{
				BeforePage: func(server string, page int, previous []natscensus.Connection) {
					if server != shifted.name || page != 1 || acted {
						return
					}
					acted = true
					listed := ownOf(t, shifted)
					last := slices.IndexFunc(listed, func(conn natscensus.Connection) bool { return conn.CID == previous[len(previous)-1].CID })
					require.True(t, last >= 0 && last+1 < len(listed), "n-2 lists %+v after the page %+v", listed, previous)
					writer = listed[last+1]
					closed := row.closes(previous)
					for _, conn := range closed {
						c.clients[conn.ClientName].Close()
					}
					awaitGone(t, shifted, closed)
				},
				Restarted: func(server string) { restarts[server]++ },
			})
			census, err := natscensus.Read(testwait.Context(t), c.census, o)
			require.NoError(t, err)
			require.True(t, acted, "n-2's second page was never asked")
			require.Equal(t, map[string]int{shifted.name: 1}, restarts)
			require.Contains(t, census.Connections, writer, "the writer heading the second page")
			require.Equal(t, c.own(t), census.Connections)
		})
	}
}

// n-2 restarts between its first and second CONNZ page, as a new server with a new server_id whose
// connection ids begin again: its pass starts again, from its ACCOUNTZ, and the census lists the
// connection the new server holds and none of the old one's.
func TestAServerThatRestartsMidCensusStartsItsPassAgain(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	restarted := c.member("n-2")
	c.client(t, restarted, alpha, "before-restart")
	restarts := map[string]int{}
	acted := false
	o := natscensus.WithSeam(paged(c.options()), natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server != restarted.name || page != 1 || acted {
				return
			}
			acted = true
			c.restart(t, restarted, "")
			c.client(t, restarted, beta, "after-restart")
		},
		Restarted: func(server string) { restarts[server]++ },
	})
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.True(t, acted, "n-2's second page was never asked")
	require.Equal(t, map[string]int{restarted.name: 1}, restarts)
	require.Equal(t, []string{"after-restart"}, listedOn(census, restarted.name))
	require.Equal(t, c.own(t), census.Connections)
}

// restartAtSecondPage is a seam that restarts n-2 before the second CONNZ page of each of its
// first times passes, and connects four new clients to it each time, so that its next pass has a
// second page too; restarts counts each server's passes that start again.
func restartAtSecondPage(t *testing.T, c *censusCluster, times int, restarts map[string]int) natscensus.Seam {
	restarted := c.member("n-2")
	done := 0
	return natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server != restarted.name || page != 1 || done == times {
				return
			}
			done++
			c.restart(t, restarted, "")
			for i := range 4 {
				c.client(t, restarted, alpha, fmt.Sprintf("restart-%d-client-%d", done, i))
			}
		},
		Restarted: func(server string) { restarts[server]++ },
	}
}

// n-2 restarts in its first pass and again in its second: two restarts of one pass are allowed, and
// the census completes on the third, listing the clients of n-2's last start.
func TestTwoRestartsOfOnePassStillComplete(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	c.client(t, c.member("n-2"), alpha, "before-restart")
	restarts := map[string]int{}
	census, err := natscensus.Read(testwait.Context(t), c.census, natscensus.WithSeam(paged(c.options()), restartAtSecondPage(t, c, 2, restarts)))
	require.NoError(t, err)
	require.Equal(t, map[string]int{"n-2": 2}, restarts)
	require.Equal(t, []string{"restart-2-client-0", "restart-2-client-1", "restart-2-client-2", "restart-2-client-3"}, listedOn(census, "n-2"))
	require.Equal(t, c.own(t), census.Connections)
}

// n-2 restarts in each of its first three passes: the third restart refuses the census, naming
// n-2, though its fourth pass would have completed.
func TestAThirdRestartOfOnePassRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	c.client(t, c.member("n-2"), alpha, "before-restart")
	restarts := map[string]int{}
	_, err := natscensus.Read(testwait.Context(t), c.census, natscensus.WithSeam(paged(c.options()), restartAtSecondPage(t, c, 3, restarts)))
	requirePartial(t, err, "n-2")
	require.Equal(t, map[string]int{"n-2": 3}, restarts)
}

// n-2 restarts after the first ACCOUNTZ and before its first CONNZ page: the page's server_id is not
// the one the pass began with, so the pass starts again, and the census lists the new server's
// connection.
func TestANewServerIDRestartsThePass(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	restarted := c.member("n-2")
	restarts := map[string]int{}
	acted := false
	o := natscensus.WithSeam(c.options(), natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server != restarted.name || page != 0 || acted {
				return
			}
			acted = true
			c.restart(t, restarted, "")
			c.client(t, restarted, beta, "after-restart")
		},
		Restarted: func(server string) { restarts[server]++ },
	})
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.Equal(t, map[string]int{restarted.name: 1}, restarts)
	require.Equal(t, []string{"after-restart"}, listedOn(census, restarted.name))
	require.Equal(t, c.own(t), census.Connections)
}

// n-2 restarts once its CONNZ pass has ended and before its accounts are read: the account reads'
// server_id is not the pass's, so the pass starts again, and the connections the census lists for
// n-2 are the new server's, not the closed ones the first pass read.
func TestAServerThatRestartsBeforeItsAccountReadsStartsItsPassAgain(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	restarted := c.member("n-2")
	restarts := map[string]int{}
	acted := false
	o := natscensus.WithSeam(c.options(), natscensus.Seam{
		BeforeAccounts: func(server string) {
			if server != restarted.name || acted {
				return
			}
			acted = true
			c.restart(t, restarted, "")
			c.client(t, restarted, beta, "after-restart")
		},
		Restarted: func(server string) { restarts[server]++ },
	})
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.True(t, acted, "n-2's accounts were never read")
	require.Equal(t, map[string]int{restarted.name: 1}, restarts)
	require.Equal(t, []string{"after-restart"}, listedOn(census, restarted.name))
	require.Equal(t, c.own(t), census.Connections)
}

// n-2 restarts with an account the declaration does not name: the restarted pass asks n-2's
// ACCOUNTZ again, and its new account refuses the census, named.
func TestARestartedServerWithANewAccountRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	restarted := c.member("n-2")
	acted := false
	o := natscensus.WithSeam(c.options(), natscensus.Seam{BeforePage: func(server string, page int, _ []natscensus.Connection) {
		if server != restarted.name || page != 0 || acted {
			return
		}
		acted = true
		c.restart(t, restarted, censusConfig("", "\n  "+gamma+" {}"))
	}})
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.True(t, acted)
	requirePartial(t, err, "n-2", gamma)
}

// n-2 restarts with GAMMA, which the declaration does not name, and is stopped before the first
// CONNZ page of its restarted pass: the census refuses GAMMA from the account list that pass starts
// from, before n-2 could fall silent in it.
func TestARestartedServerWithANewAccountRefusesBeforeItFallsSilent(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	restarted := c.member("n-2")
	firstPages := 0
	o := natscensus.WithSeam(patient(c.options()), natscensus.Seam{BeforePage: func(server string, page int, _ []natscensus.Connection) {
		if server != restarted.name || page != 0 {
			return
		}
		firstPages++
		switch firstPages {
		case 1:
			c.restart(t, restarted, censusConfig("", "\n  "+gamma+" {}"))
		case 2:
			c.stop(t, restarted)
		}
	}})
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.Equal(t, 1, firstPages, "the passes of n-2 that reached a first page")
	requirePartial(t, err, "n-2", gamma)
}

// n-2 reloads before its first CONNZ page with GAMMA, an account the census declares, and a client
// of GAMMA connects to it. A reload keeps n-2's server_id, so the one sign of it is the client's
// account, which the account list n-2's pass began with does not name: the pass starts again, from
// n-2's account list, which names GAMMA, and the census holds the client and GAMMA's graph on n-2.
func TestAConnectionInAnUnlistedAccountRestartsThePass(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	reloaded := c.member("n-2")
	restarts := map[string]int{}
	acted := false
	o := c.options()
	o.Accounts = append(o.Accounts, gamma)
	o = natscensus.WithSeam(o, natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server != reloaded.name || page != 0 || acted {
				return
			}
			acted = true
			c.reload(t, reloaded, censusConfig("", userAccount(gamma)))
			c.client(t, reloaded, gamma, "gamma-client")
		},
		Restarted: func(server string) { restarts[server]++ },
	})
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.True(t, acted, "n-2's first page was never asked")
	require.Equal(t, map[string]int{reloaded.name: 1}, restarts)
	require.Equal(t, gamma, one(t, census, reloaded.name, "gamma-client").Account)
	var read []string
	for _, graph := range census.Accounts {
		if graph.Server == reloaded.name {
			read = append(read, graph.Account)
		}
	}
	require.ElementsMatch(t, []string{"$G", "$SYS", alpha, beta, gamma}, read, "the accounts read on n-2")
	require.Equal(t, c.own(t), census.Connections)
}

// Before the first CONNZ page of each of its first three passes, n-2 reloads with one more account
// the census declares, and a client of it connects: every pass meets a connection in an account the
// account list it began with does not name, so the mismatch never clears, and the third restart
// refuses the census.
func TestAnUnlistedAccountThatStaysRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	reloaded := c.member("n-2")
	restarts := map[string]int{}
	o := c.options()
	for i := range 3 {
		o.Accounts = append(o.Accounts, fmt.Sprintf("GAMMA%d", i))
	}
	added, accounts := 0, ""
	o = natscensus.WithSeam(o, natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server != reloaded.name || page != 0 || added == 3 {
				return
			}
			account := fmt.Sprintf("GAMMA%d", added)
			added++
			accounts += userAccount(account)
			c.reload(t, reloaded, censusConfig("", accounts))
			c.client(t, reloaded, account, strings.ToLower(account)+"-client")
		},
		Restarted: func(server string) { restarts[server]++ },
	})
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	requirePartial(t, err)
	require.Equal(t, 3, added, "n-2's passes that met a new account")
	require.Equal(t, map[string]int{reloaded.name: 3}, restarts)
}

// n-10 is stopped: the census of the three declared servers refuses, naming the servers that
// answered its first ACCOUNTZ and the one that did not, as a silent declared server.
func TestAMissingDeclaredServerRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	c.stop(t, c.member("n-10"))
	_, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	requireSilent(t, err, "n-1", "n-2", "n-10")
}

// n-10 is stopped once every server answered the account list, before its CONNZ is asked: the
// census refuses as a silent declared server, naming n-10, after the stop, so from n-10's pass.
func TestAServerStoppedDuringItsPassRefusesAsSilent(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	stopped := c.member("n-10")
	reached := false
	o := natscensus.WithSeam(c.options(), natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server == stopped.name && page == 0 {
				c.stop(t, stopped)
				reached = true
			}
		},
	})
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.True(t, reached, "the census refused before n-10's pass: %v", err)
	requireSilent(t, err, stopped.name)
}

// A system-account client answers the census's account list with n-1's own beside n-1's: n-1
// answers twice, which refuses the census, and no silent server's refusal.
func TestADoubleAnswerRefusesAsNoSilentServer(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	doubled := c.member("n-1")
	forge(t, c, natsgrant.HoldCensusAccountz, "", doubled, `{}`)
	_, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	requirePartial(t, err, doubled.name)
}

// forge connects a client in the system account that subscribes to a census request subject, a
// $SYS.REQ.SERVER.PING.<endpoint> subject, and answers each request there that names the server
// asked (asked "" takes the account list, which names none), beside the servers' own answers. Its
// answer is the one from gives when the client sends body to that endpoint of from alone.
func forge(t *testing.T, c *censusCluster, subject, asked string, from *member, body string) {
	t.Helper()
	const serverRequests = "$SYS.REQ.SERVER."
	ctx := testwait.Context(t)
	endpoint, ok := strings.CutPrefix(subject, serverRequests+"PING.")
	require.True(t, ok && endpoint != "" && !strings.Contains(endpoint, "."), "%s is no server PING subject", subject)
	forger := connect(t, c.members[0], nats.UserInfo(observerUser, fixturePassword), nats.Name("forger"))
	_, err := forger.Subscribe(subject, func(msg *nats.Msg) {
		var request struct {
			Name string `json:"server_name"`
		}
		if json.Unmarshal(msg.Data, &request) != nil || request.Name != asked {
			return
		}
		answer, err := forger.RequestWithContext(ctx, serverRequests+from.srv.ID()+"."+endpoint, []byte(body))
		if err == nil {
			_ = msg.Respond(answer.Data)
		}
	})
	require.NoError(t, err)
	require.NoError(t, forger.Flush())
}

// A census that declares no server owes no answer, so one that heard none would read as complete:
// Read refuses Options that name no server, before it sends anything. The reader here is a client
// of a lone server's global account, from which no server answers a census request, and a watcher
// subscribed to every subject of that account sees each request the reader sends.
func TestNoDeclaredServerRefuses(t *testing.T) {
	t.Parallel()
	lone := &member{name: "lone", host: testport.LoopbackIP().String()}
	srv, err := server.NewServer(&server.Options{Host: lone.host, Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(untilGiveUp(t)), "%s did not start", lone.name)
	lone.srv, lone.port = srv, srv.Addr().(*net.TCPAddr).Port
	reader := connect(t, lone, nats.Name("reader"))
	watcher := connect(t, lone, nats.Name("watcher"))
	seen := make(chan *nats.Msg, 16)
	_, err = watcher.ChanSubscribe(">", seen)
	require.NoError(t, err)
	require.NoError(t, watcher.Flush())
	census, err := natscensus.Read(testwait.Context(t), reader, natscensus.Options{Accounts: []string{alpha, beta}, Wait: wait})
	require.ErrorIs(t, err, natscensus.ErrNoServer)
	require.NotErrorIs(t, err, natscensus.ErrPartial)
	require.Equal(t, natscensus.Census{}, census)
	require.NoError(t, reader.Flush())
	require.NoError(t, watcher.Flush())
	require.Empty(t, seen, "the requests the reader sent")
}

// The census declares n-1, n-2 and n-4, and n-1, n-2 and n-10 answer: three answers for three
// declared servers, but n-10's answer does not stand in for n-4's, and the refusal names both.
func TestAnExtraServersAnswerDoesNotStandInForAMissingOne(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	o := c.options()
	o.Servers = []string{"n-1", "n-2", "n-4"}
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	requirePartial(t, err, "n-10", "n-4")
}

// The census declares n-1 and n-2 while n-10 also answers: it refuses, naming n-10.
func TestAnUndeclaredServerRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	o := c.options()
	o.Servers = []string{"n-1", "n-2"}
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	requirePartial(t, err, "n-10")
}

// A system-account client answers n-2's CONNZ with n-10's own CONNZ answer beside n-2's: an answer
// from a server other than the one asked refuses the census, naming it.
func TestAnAnswerFromAnotherServerRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	asked, other := c.member("n-2"), c.member("n-10")
	forge(t, c, natsgrant.HoldCensusConnz, asked.name, other, `{"auth":true}`)
	_, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	requirePartial(t, err, other.name)
}

// A system-account client answers n-2's CONNZ with n-2's own CONNZ answer beside n-2's: a server that
// answers a request asked of it twice refuses the census, naming it, and no silent server's
// refusal.
func TestARepeatedAnswerToOneServersRequestRefusesAsNoSilentServer(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	asked := c.member("n-2")
	forge(t, c, natsgrant.HoldCensusConnz, asked.name, asked, `{"auth":true}`)
	_, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	requirePartial(t, err, asked.name)
}

// The census declares ALPHA alone, and every server lists BETA too: it refuses, naming BETA.
func TestAnUndeclaredAccountRefuses(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	o := c.options()
	o.Accounts = []string{alpha}
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	requirePartial(t, err, beta)
}

// n-10 alone runs GAMMA, an account the declaration does not name, which imports BETA's stream: the
// census of ALPHA and BETA refuses, naming n-10 and GAMMA. Declaring GAMMA too, the same cluster's
// census completes and holds GAMMA's graph, with that import, on n-10 alone.
func TestAnExtraAccountOnOneServerRefuses(t *testing.T) {
	t.Parallel()
	const live = "n-10"
	c := startCensusCluster(t, gammaOn(live))
	_, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	requirePartial(t, err, live, gamma)

	o := c.options()
	o.Accounts = append(o.Accounts, gamma)
	census, err := natscensus.Read(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	var graphs []natscensus.AccountGraph
	for _, graph := range census.Accounts {
		if graph.Account == gamma {
			graphs = append(graphs, graph)
		}
	}
	require.Len(t, graphs, 1, "GAMMA's graphs")
	require.Equal(t, live, graphs[0].Server)
	var fromBeta []string
	for _, raw := range graphs[0].Imports {
		var imported struct{ Account, Subject, Type string }
		require.NoError(t, json.Unmarshal(raw, &imported))
		if imported.Account == beta {
			fromBeta = append(fromBeta, imported.Type+" "+imported.Subject)
		}
	}
	require.Equal(t, []string{"stream events.beta.>"}, fromBeta, "GAMMA's imports from BETA on %s", live)
}

// gammaOn is the configuration of a census cluster in which server alone runs GAMMA, an account the
// census's options do not declare, importing BETA's stream.
func gammaOn(server string) func(name string) string {
	return func(name string) string {
		if name != server {
			return censusConfig("", "")
		}
		return censusConfig("", fmt.Sprintf(`
  %s {
    imports = [ { stream: { account: %s, subject: "events.beta.>" } } ]
  }`, gamma, beta))
	}
}

// n-1 runs GAMMA, which the census does not declare, and n-10 is stopped: the account list misses
// n-10, and the census refuses n-1's undeclared account, which is no silent server's refusal.
func TestAnUndeclaredAccountRefusesBesideASilentServer(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, gammaOn("n-1"))
	c.stop(t, c.member("n-10"))
	_, err := natscensus.Read(testwait.Context(t), c.census, patient(c.options()))
	requirePartial(t, err, "n-1", gamma)
}

// n-10 runs GAMMA, and n-2 is stopped before its CONNZ is asked: the census refuses n-10's
// undeclared account from the account lists it received, before n-2's pass could leave it a silent
// server's refusal.
func TestAnUndeclaredAccountRefusesBeforeAServerFallsSilentInItsPass(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, gammaOn("n-10"))
	stopped := c.member("n-2")
	o := natscensus.WithSeam(patient(c.options()), natscensus.Seam{
		BeforePage: func(server string, page int, _ []natscensus.Connection) {
			if server == stopped.name && page == 0 {
				c.stop(t, stopped)
			}
		},
	})
	_, err := natscensus.Read(testwait.Context(t), c.census, o)
	requirePartial(t, err, "n-10", gamma)
}

// The census reads the graph of each declared account, and of $SYS and $G, on every server.
func TestTheCensusOmitsNoDeclaredAccount(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	census, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	read := map[string][]string{}
	for _, graph := range census.Accounts {
		read[graph.Server] = append(read[graph.Server], graph.Account)
	}
	for _, name := range names {
		require.ElementsMatch(t, []string{"$G", "$SYS", alpha, beta}, read[name], "the accounts read on %s", name)
	}
}

// Each account's imports are its server's own, each as the server wrote it: ALPHA's two from BETA,
// and the four every account takes from the system account.
func TestTheCensusReadsEachAccountsImports(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	census, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	require.Len(t, census.Accounts, 12)
	for _, graph := range census.Accounts {
		accountz, err := c.member(graph.Server).srv.Accountz(&server.AccountzOptions{Account: graph.Account})
		require.NoError(t, err)
		want := make([]string, len(accountz.Account.Imports))
		for i := range accountz.Account.Imports {
			// A pointer, as the server's own answer marshals it: jwt's import type marshals its name
			// only through a pointer receiver.
			raw, err := json.Marshal(&accountz.Account.Imports[i])
			require.NoError(t, err)
			want[i] = canonical(t, raw)
		}
		got := make([]string, len(graph.Imports))
		for i, raw := range graph.Imports {
			got[i] = canonical(t, raw)
		}
		require.ElementsMatch(t, want, got, "the imports of %s on %s", graph.Account, graph.Server)
		if graph.Account != alpha && graph.Account != beta {
			continue
		}
		from := map[string][]string{}
		for _, raw := range graph.Imports {
			var imported struct{ Account, Subject, Type string }
			require.NoError(t, json.Unmarshal(raw, &imported))
			from[imported.Account] = append(from[imported.Account], imported.Type+" "+imported.Subject)
		}
		require.Len(t, from["$SYS"], 4, "the system account's imports into %s on %s", graph.Account, graph.Server)
		if graph.Account == alpha {
			require.ElementsMatch(t, []string{"stream events.beta.>", "service svc.beta.>"}, from[beta], "ALPHA's imports from BETA on %s", graph.Server)
		}
	}
}

// canonical is raw re-encoded with its object keys sorted.
func canonical(t *testing.T, raw []byte) string {
	t.Helper()
	var value any
	require.NoError(t, json.Unmarshal(raw, &value))
	out, err := json.Marshal(value)
	require.NoError(t, err)
	return string(out)
}

// The declaration is unchanged, and n-10 alone runs ALPHA with an extra service export and an extra
// mapping, 60% to one destination and 40% to another scoped to the cluster: the census reports both
// on n-10 alone, the mapping as n-10 holds it, in four destinations of cumulative weights, the
// source subject taking what no configured destination takes, two scoped to the cluster.
func TestTheCensusReturnsLiveExportsAndMappings(t *testing.T) {
	t.Parallel()
	const live = "n-10"
	c := startCensusCluster(t, func(name string) string {
		if name != live {
			return censusConfig("", "")
		}
		return censusConfig(fmt.Sprintf(`
    exports = [ { service: "extra.alpha.>" } ]
    mappings = {
      "orders.*": [
        { destination: "orders.east.$1", weight: 60%% }
        { destination: "orders.west.$1", weight: 40%%, cluster: %q }
      ]
    }`, clusterName), "")
	})
	census, err := natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	seen := 0
	for _, graph := range census.Accounts {
		if graph.Account != alpha {
			continue
		}
		seen++
		var exported []string
		for _, raw := range graph.Exports {
			var export struct{ Subject string }
			require.NoError(t, json.Unmarshal(raw, &export))
			exported = append(exported, export.Subject)
		}
		if graph.Server != live {
			require.NotContains(t, exported, "extra.alpha.>", "ALPHA's exports on %s", graph.Server)
			require.Empty(t, graph.Mappings, "ALPHA's mappings on %s", graph.Server)
			continue
		}
		require.Contains(t, exported, "extra.alpha.>", "ALPHA's exports on %s", live)
		require.Equal(t, []natscensus.Mapping{{Source: "orders.*", Destinations: []natscensus.Destination{
			{Subject: "orders.$1", Weight: 40},
			{Subject: "orders.east.$1", Weight: 100},
			{Subject: "orders.west.$1", Weight: 40, Cluster: clusterName},
			{Subject: "orders.$1", Weight: 100, Cluster: clusterName},
		}}}, graph.Mappings, "ALPHA's mappings on %s", live)
	}
	require.Equal(t, 3, seen, "ALPHA's graphs")
}

// The census reader holds exactly natsgrant.HoldCensus, and that is enough: Read completes. Every
// connection open before it is open after it, and of everything published in $SYS meanwhile, which
// a test-owned observer subscribed to every subject sees, no KICK, and the census reader's own
// requests are CONNZ and ACCOUNTZ alone.
func TestTheCensusGrantIsEnoughAndTheReaderSendsOnlyItsTwoReads(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	seen := make(chan *nats.Msg, 1<<16)
	sub, err := c.observer.ChanSubscribe(">", seen)
	require.NoError(t, err)
	require.NoError(t, c.observer.Flush())
	before := c.own(t)
	_, err = natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	require.NoError(t, c.census.Flush())
	require.NoError(t, c.observer.Flush())
	require.Subset(t, c.own(t), before, "a connection open before the census is closed after it")
	require.NoError(t, sub.Unsubscribe())
	sent := map[string]int{}
	for done := false; !done; {
		select {
		case msg := <-seen:
			require.False(t, strings.HasPrefix(msg.Subject, "$SYS.REQ.SERVER.") && strings.HasSuffix(msg.Subject, ".KICK"), "a KICK during the census: %s %s", msg.Subject, msg.Data)
			if strings.HasPrefix(msg.Reply, natsgrant.HoldCensusInbox+".") {
				sent[msg.Subject]++
			}
		default:
			done = true
		}
	}
	require.ElementsMatch(t, []string{natsgrant.HoldCensusConnz, natsgrant.HoldCensusAccountz}, slices.Collect(maps.Keys(sent)),
		"the subjects the census reader sent: %v", sent)
}

// The census's first request is ACCOUNTZ asked of every server, naming none and no account; each
// later one names one server, by exact match.
func TestTheCensusReadsTheAccountListFirst(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	requests := make(chan *nats.Msg, 1<<10)
	sub, err := c.observer.ChanSubscribe("$SYS.REQ.SERVER.PING.*", requests)
	require.NoError(t, err)
	require.NoError(t, c.observer.Flush())
	_, err = natscensus.Read(testwait.Context(t), c.census, c.options())
	require.NoError(t, err)
	require.NoError(t, c.census.Flush())
	require.NoError(t, c.observer.Flush())
	require.NoError(t, sub.Unsubscribe())
	var sent []*nats.Msg
	for done := false; !done; {
		select {
		case msg := <-requests:
			if strings.HasPrefix(msg.Reply, natsgrant.HoldCensusInbox+".") {
				sent = append(sent, msg)
			}
		default:
			done = true
		}
	}
	require.NotEmpty(t, sent)
	for i, msg := range sent {
		var body map[string]any
		require.NoError(t, json.Unmarshal(msg.Data, &body), "request %d: %s", i, msg.Data)
		if i == 0 {
			require.Equal(t, natsgrant.HoldCensusAccountz, msg.Subject)
			require.NotContains(t, body, "server_name", "the first request: %s", msg.Data)
			require.NotContains(t, body, "account", "the first request: %s", msg.Data)
			continue
		}
		require.Contains(t, names, body["server_name"], "request %d: %s", i, msg.Data)
		require.Equal(t, true, body["exact_match"], "request %d: %s", i, msg.Data)
	}
}

// The auth service's entries (BROKER_NATS_SERVICES) and the platform tokens its stub verifies: the
// operator, whose entry the hold census user and each store account's operator user ask for, and a
// listener, whose signed name is its entry's name.
const (
	operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	listenerAccount = "system:serviceaccount:example-ns:example-listener"
	listenerName    = "listener/example-listener"
	operatorToken   = "operator-token"
	listenerToken   = "listener-token"
)

func listedServices(t *testing.T) []config.NATSService {
	t.Helper()
	listed, err := config.ParseNATSServices("operator/-/*="+operatorAccount+" listener/example-listener/*="+listenerAccount, boot.Settings{})
	require.NoError(t, err)
	return listed
}

// serviceTokens is a ServiceToken stub that answers the operator's and the listener's tokens as
// their accounts' callers, issued now and live for 50 minutes, within the hour the service takes, as
// the broker answers a platform token it verified, and refuses any other.
func serviceTokens(t *testing.T) func(context.Context, string) (identity.Caller, error) {
	t.Helper()
	callers := map[string]identity.Account{}
	for token, account := range map[string]string{operatorToken: operatorAccount, listenerToken: listenerAccount} {
		parsed, err := config.ParseAccount("the test's platform token", account, account)
		require.NoError(t, err)
		callers[token] = parsed
	}
	return func(_ context.Context, raw string) (identity.Caller, error) {
		account, ok := callers[raw]
		if !ok {
			return identity.Caller{}, errors.New("no platform token of this test")
		}
		now := time.Now()
		return identity.Caller{Account: account, IssuedAt: now, Expiry: now.Add(50 * time.Minute)}, nil
	}
}

// heldView is a hold view whose read answers a row in the held phase that the test signs with a key
// of its own, whose public half the view verifies it against.
func heldView(t *testing.T) *natscallout.HoldView {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	// Cut to the microsecond, as the hold row's column keeps it.
	signedAt := time.Now().UTC().Truncate(time.Microsecond)
	held := string(natsgrant.OperatorPhaseHeld)
	sig, err := signedrecord.Sign(private, signedrecord.HoldRow(1, held, "hold-1", signedAt))
	require.NoError(t, err)
	row := natshold.Reading{Gen: 1, Phase: held, HoldID: "hold-1", SignedAt: signedAt, Sig: sig}
	return natscallout.NewHoldView(func(context.Context) (natshold.Reading, bool, error) { return row, true, nil }, []ed25519.PublicKey{public}, nil, nil)
}

// session is a session the broker holds live: its id, its access token, the key the token is bound
// to and that key's thumbprint, which the broker's introspection names.
type session struct {
	id, token, thumbprint string
	key                   *ecdsa.PrivateKey
}

func newSession(t *testing.T, id string) *session {
	t.Helper()
	key, err := proof.NewKey()
	require.NoError(t, err)
	sum, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	return &session{id: id, token: "access-token-of-" + id, thumbprint: base64.RawURLEncoding.EncodeToString(sum), key: key}
}

// introspect is an Introspect stub's answer: s's token live for 15 minutes, a person's session
// bound to s's key, and any other token not live.
func (s *session) introspect(token string) oauthwire.Introspection {
	if token != s.token {
		return oauthwire.Introspection{}
	}
	return oauthwire.Introspection{
		Active: true, Session: s.id, Person: "person@example.com", ClientID: ciphertoken.ExchangeClientID,
		ProjectScope: ciphertoken.ProjectScopePerson, Thumbprint: s.thumbprint, ExpiresAt: time.Now().Add(15 * time.Minute).Unix(), ValidFor: new(int64(8)),
	}
}

// option is a session's CONNECT, as natscred.Session sends it: its token in the token field, the
// proof of its key over the server's nonce in the signature field, and no user. nats.go signs the
// nonce only for a connection that presents a user JWT, so it presents a placeholder, which a server
// with no operator discards.
func (s *session) option() nats.Option {
	return func(o *nats.Options) error {
		if err := nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			signed, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
			return []byte(signed), err
		})(o); err != nil {
			return err
		}
		return nats.TokenHandler(func() string { return s.token })(o)
	}
}

// serviceUser is the auth service's own static user, which subscribes the authorization requests
// and publishes their answers.
func serviceUser(keys testnats.CalloutKeys) string {
	return fmt.Sprintf(`{ nkey: %q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } }`, keys.ServicePublic)
}

// calloutBlock is the authorization block that sends every client but the service's, the static
// user's and the observer to the auth service, which places each in account unless it names another.
func calloutBlock(keys testnats.CalloutKeys, static, account, users string) string {
	return fmt.Sprintf(`authorization {
  timeout: %d%s
  auth_callout {
    issuer: %q
    account: %q
    auth_users: [ %q, %q, %q ]
    xkey: %q
  }
}
`, testnats.CalloutAuthTimeout, users, keys.IssuerPublic, account, keys.ServicePublic, static, observerUser, keys.XKeyPublic)
}

// observerAccount is $SYS holding the observer alone.
func observerAccount() string {
	return fmt.Sprintf("  \"$SYS\" { users = [ { user: %q, password: %q } ] }\n", observerUser, fixturePassword)
}

// defaultRender is a member's configuration as the default render lays a hub out: no step tag, and
// every user in the global account, where the callout places each client it admits: the auth
// service's and a static nkey user's. The observer in $SYS is this test's own static user.
func defaultRender(keys testnats.CalloutKeys, static string) string {
	return "accounts {\n" + observerAccount() + "}\n" + calloutBlock(keys, static, "$G",
		fmt.Sprintf("\n  users = [\n    %s\n    { nkey: %q }\n  ]", serviceUser(keys), static))
}

// containmentRender is a member's configuration at the containment step: its step tag, CLIENTS,
// the callout account, holding the auth service's and a static nkey user, and the store accounts
// stores. The observer in $SYS is this test's own static user.
func containmentRender(stores []string) func(keys testnats.CalloutKeys, static string) string {
	return func(keys testnats.CalloutKeys, static string) string {
		accounts := observerAccount() + fmt.Sprintf("  CLIENTS { users = [\n    %s\n    { nkey: %q }\n  ] }\n", serviceUser(keys), static)
		for _, store := range stores {
			accounts += fmt.Sprintf("  %s {}\n", store)
		}
		return fmt.Sprintf("server_tags: [%q]\naccounts {\n%s}\n", natslayout.StepTag(natslayout.StepContainment), accounts) +
			calloutBlock(keys, static, "CLIENTS", "")
	}
}

// calloutCluster is a cluster whose clients Cipher's real decisions admit: natscallout's service,
// in this process, connected to n-1 with the seeds the test writes, deciding with natscallout.Decide.
// staticSeed is the static nkey user's, whose public key is staticKey.
type calloutCluster struct {
	*cluster
	staticSeed, staticKey string
}

// startCalloutCluster starts the members with the configuration render writes, and the service in
// front of them over deps, and returns once every member sends its authorization requests to the
// service, which subscribes them in calloutAccount.
func startCalloutCluster(t *testing.T, render func(keys testnats.CalloutKeys, static string) string, calloutAccount string, deps natscallout.Deps) *calloutCluster {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	staticSeed, staticKey := testnats.User(t)
	c := &calloutCluster{cluster: startCluster(t, func(string) string { return render(keys, staticKey) }), staticSeed: staticSeed, staticKey: staticKey}
	dir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(dir))
	service, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs:     []string{c.members[0].url()},
		SeedFile: filepath.Join(dir, "service.seed"), IssuerSeedFile: filepath.Join(dir, "issuer.seed"), XKeySeedFile: filepath.Join(dir, "xkey.seed"),
		Services: listedServices(t),
	}, deps, natscallout.Decide)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)))
	testwait.Eventually(t, "every member to send its authorization requests to the service", func() bool {
		for _, m := range c.members {
			account, err := m.srv.LookupAccount(calloutAccount)
			if err != nil || !account.SubscriptionInterest("$SYS.REQ.USER.AUTH") {
				return false
			}
		}
		return true
	})
	return c
}

// connectCensus connects the census reader to n-1 as the hold census user, which the callout
// admits into $SYS with natsgrant.HoldCensus while the hold row reads held.
func (c *calloutCluster) connectCensus(t *testing.T) *nats.Conn {
	t.Helper()
	return connect(t, c.members[0], nats.UserInfo(natscred.HoldCensusUser, operatorToken), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox), nats.Name(censusUser))
}

// staticName is the static nkey client's CONNECT name: a name of the form the render gives a user.
const staticName = "dispatch/example-dispatch"

// defaultHub is a hub of the default render behind Cipher's real decisions over a held hold row,
// with a static nkey client on n-2 whose CONNECT name is staticName and a listener the callout
// admits on n-10, both in $G, and the census reader in $SYS.
type defaultHub struct {
	*calloutCluster
	census *nats.Conn
}

func startDefaultHub(t *testing.T) *defaultHub {
	t.Helper()
	h := &defaultHub{calloutCluster: startCalloutCluster(t, defaultRender, "$G",
		natscallout.Deps{ServiceToken: serviceTokens(t), Hold: heldView(t)})}
	h.census = h.connectCensus(t)
	connect(t, h.member("n-2"), testnats.SeedOption(t, h.staticSeed), nats.Name(staticName))
	connect(t, h.member("n-10"), nats.UserInfo(natscred.ServiceUser, listenerToken), nats.Name("listener-client"))
	return h
}

// Under the default render, the static client and the listener sit in $G, which CONNZ names no
// account for: the census writes $G for each, and $SYS for the census reader.
func TestTheCensusWritesGlobalForAnOmittedAccount(t *testing.T) {
	t.Parallel()
	h := startDefaultHub(t)
	census, err := natscensus.Read(testwait.Context(t), h.census, natscensus.Options{Servers: slices.Clone(names), Wait: wait})
	require.NoError(t, err)
	require.Equal(t, "$G", one(t, census, "n-2", staticName).Account)
	require.Equal(t, "$G", one(t, census, "n-10", "listener-client").Account)
	require.Equal(t, "$SYS", one(t, census, "n-1", censusUser).Account)
}

// The static client's authorized user is its nkey public key, as the server reports it, never the
// rendered-style name its CONNECT carries; the listener's is its entry's name, which Cipher signed.
func TestTheCensusReturnsAStaticUsersNKeyUnmapped(t *testing.T) {
	t.Parallel()
	h := startDefaultHub(t)
	census, err := natscensus.Read(testwait.Context(t), h.census, natscensus.Options{Servers: slices.Clone(names), Wait: wait})
	require.NoError(t, err)
	static := one(t, census, "n-2", staticName)
	require.Equal(t, h.staticKey, static.AuthorizedUser)
	require.Equal(t, staticName, static.ClientName)
	require.Equal(t, listenerName, one(t, census, "n-10", "listener-client").AuthorizedUser)
}

// The stubs hold two decisions open, a listener's and a session's, the session sending its token
// and the proof over its nonce and no user. While both are held, the census returns both
// connections in $G, each with the authorized user the server's own CONNZ, asked by the observer,
// reports for its connection id. Once the stubs answer, a second census returns the same connection
// ids with their signed names, in $G, where the default render places them.
func TestTheCensusKeepsAConnectionStillAuthenticating(t *testing.T) {
	// Not parallel: natscallout answers a decision within its fixed 1.5 s decideBudget and refuses
	// it past that, so both held decisions are released by 1.4 s, and the census reads between,
	// each with Options.Wait 40 ms, run while no other test loads the machine. A server that misses
	// one such wait on a loaded machine makes a read partial, which says nothing of the held
	// connections, so a partial read is tried again while both are still held.
	held := newSession(t, "ses_held")
	inFlight := make(chan string, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	hold := func(ctx context.Context, which string) {
		inFlight <- which
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	tokens := serviceTokens(t)
	c := startCalloutCluster(t, defaultRender, "$G", natscallout.Deps{
		ServiceToken: func(ctx context.Context, raw string) (identity.Caller, error) {
			if raw == listenerToken {
				hold(ctx, "listener")
			}
			return tokens(ctx, raw)
		},
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			if token == held.token {
				hold(ctx, "session")
			}
			return held.introspect(token), nil
		},
		Hold: heldView(t),
	})
	census := c.connectCensus(t)
	type connected struct {
		nc  *nats.Conn
		err error
	}
	results := make(chan connected, 2)
	dial := func(m *member, options ...nats.Option) {
		go func() {
			nc, err := nats.Connect(m.url(), append([]nats.Option{nats.NoReconnect(), nats.Timeout(10 * time.Second)}, options...)...)
			results <- connected{nc, err}
		}()
	}
	t.Cleanup(func() {
		releaseAll()
		for range 2 {
			if r := <-results; r.nc != nil {
				r.nc.Close()
			}
		}
	})
	dial(c.member("n-2"), nats.UserInfo(natscred.ServiceUser, listenerToken), nats.Name("authenticating-listener"))
	dial(c.member("n-10"), held.option(), nats.Name("authenticating-session"))
	testwait.Receive(t, "a held decision", inFlight)
	began := time.Now()
	testwait.Receive(t, "the other held decision", inFlight)

	var during natscensus.Census
	var err error
	for {
		during, err = natscensus.Read(testwait.Context(t), census, natscensus.Options{Servers: slices.Clone(names), Wait: 40 * time.Millisecond})
		if !errors.Is(err, natscensus.ErrPartial) || time.Since(began) > time.Second {
			break
		}
	}
	require.NoError(t, err)
	authenticating := map[string]natscensus.Connection{
		"listener": one(t, during, "n-2", "authenticating-listener"),
		"session":  one(t, during, "n-10", "authenticating-session"),
	}
	for which, conn := range authenticating {
		reported := c.ownConnection(t, c.member(conn.Server), conn.CID)
		require.Empty(t, reported.Account, "the server's own CONNZ of the %s", which)
		require.Equal(t, "$G", conn.Account, "the %s's account while it authenticates", which)
		require.Equal(t, reported.AuthorizedUser, conn.AuthorizedUser, "the %s's authorized user while it authenticates", which)
	}
	require.Less(t, time.Since(began), 1400*time.Millisecond, "the census between the held decisions outran their budget")
	releaseAll()

	after, err := natscensus.Read(testwait.Context(t), census, natscensus.Options{Servers: slices.Clone(names), Wait: wait})
	require.NoError(t, err)
	for which, signed := range map[string]string{"listener": listenerName, "session": "session/" + held.id} {
		conn := authenticating[which]
		admitted := one(t, after, conn.Server, conn.ClientName)
		require.Equal(t, natscensus.Connection{Server: conn.Server, CID: conn.CID, Account: "$G", AuthorizedUser: signed, ClientName: conn.ClientName}, admitted,
			"the %s once admitted", which)
	}
}

// ownConnection is m's own CONNZ answer, with auth on, for connection cid, which the observer asks
// of m alone.
func (c *cluster) ownConnection(t *testing.T, m *member, cid uint64) server.ConnInfo {
	t.Helper()
	body, err := json.Marshal(map[string]any{"auth": true, "cid": cid})
	require.NoError(t, err)
	msg, err := c.observer.RequestWithContext(testwait.Context(t), "$SYS.REQ.SERVER."+m.srv.ID()+".CONNZ", body)
	require.NoError(t, err)
	var answer server.ServerAPIConnzResponse
	require.NoError(t, json.Unmarshal(msg.Data, &answer))
	require.Nil(t, answer.Error)
	require.Len(t, answer.Data.Conns, 1, "%s's own CONNZ of connection %d", m.name, cid)
	return *answer.Data.Conns[0]
}

// containmentStores are the first two store accounts the containment step declares, and its callout
// account.
func containmentStores(t *testing.T) (stores []string, calloutAccount string) {
	t.Helper()
	layout, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	require.NoError(t, err)
	for _, store := range layout.StoreAccounts()[:2] {
		stores = append(stores, store.Name)
	}
	return stores, layout.CalloutAccount
}

// At the containment step, the operator entry connects as two store accounts' operator users with
// one token: Cipher's real decision signs both with the entry's one name and places each in its own
// store account. The census keeps the two apart by their accounts, beside the census reader, which
// the same entry's name signs in $SYS.
func TestTheCensusKeepsAccountsApart(t *testing.T) {
	t.Parallel()
	stores, calloutAccount := containmentStores(t)
	c := startCalloutCluster(t, containmentRender(stores), calloutAccount, natscallout.Deps{ServiceToken: serviceTokens(t), Hold: heldView(t)})
	census := c.connectCensus(t)
	for i, store := range stores {
		connect(t, c.member("n-2"), nats.UserInfo(natslayout.OperatorUser(store), operatorToken), nats.Name(fmt.Sprintf("operator-%d", i)))
	}
	got, err := natscensus.Read(testwait.Context(t), census, natscensus.Options{Servers: slices.Clone(names), Accounts: append([]string{calloutAccount}, stores...), Wait: wait})
	require.NoError(t, err)
	signed := listedServices(t)[0].Name()
	var placed []string
	for _, conn := range got.Connections {
		if conn.AuthorizedUser == signed {
			placed = append(placed, conn.Server+" "+conn.Account+" "+conn.ClientName)
		}
	}
	require.ElementsMatch(t, []string{"n-1 $SYS " + censusUser, "n-2 " + stores[0] + " operator-0", "n-2 " + stores[1] + " operator-1"}, placed,
		"the connections signed %s", signed)
}

// Genuinely admitted connections - a static nkey user, a listener the callout admits and a
// session with a valid token and proof - each name another identity in their CONNECT. The census
// returns each with the account the server holds it in and the authorized user the server reports:
// the static user's nkey, the listener's entry name and the session's canonical name, which Cipher
// signed; each CONNECT name as sent, apart.
func TestTheCensusReturnsTheAuthenticatedAccountAndSignedUser(t *testing.T) {
	t.Parallel()
	stores, calloutAccount := containmentStores(t)
	signedSession := newSession(t, "ses_signed")
	c := startCalloutCluster(t, containmentRender(stores), calloutAccount, natscallout.Deps{
		ServiceToken: serviceTokens(t),
		Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
			return signedSession.introspect(token), nil
		},
		Hold: heldView(t),
	})
	census := c.connectCensus(t)
	static := connect(t, c.member("n-2"), testnats.SeedOption(t, c.staticSeed), nats.Name("session/ses_forged"))
	listener := connect(t, c.member("n-10"), nats.UserInfo(natscred.ServiceUser, listenerToken), nats.Name("operator/forged"))
	sessionConn := connect(t, c.member("n-1"), signedSession.option(), nats.Name(listenerName))
	got, err := natscensus.Read(testwait.Context(t), census, natscensus.Options{Servers: slices.Clone(names), Accounts: append([]string{calloutAccount}, stores...), Wait: wait})
	require.NoError(t, err)
	for _, want := range []natscensus.Connection{
		{Server: "n-2", CID: cidOf(t, static), Account: "CLIENTS", AuthorizedUser: c.staticKey, ClientName: "session/ses_forged"},
		{Server: "n-10", CID: cidOf(t, listener), Account: "CLIENTS", AuthorizedUser: listenerName, ClientName: "operator/forged"},
		{Server: "n-1", CID: cidOf(t, sessionConn), Account: "CLIENTS", AuthorizedUser: "session/" + signedSession.id, ClientName: listenerName},
	} {
		require.Equal(t, want, one(t, got, want.Server, want.ClientName))
	}
}
