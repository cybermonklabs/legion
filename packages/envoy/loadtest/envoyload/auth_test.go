package envoyload

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// authTestPassword is every fixture user's test credential.
var authTestPassword = strings.Join([]string{"example", "fixture"}, "-")

// The generations of authTestSpec.
const (
	authListenerG0 = ProgramListener + "-l0.g0"
	authListenerG1 = ProgramListener + "-l0.g1"
	authEdgeG0     = ProgramEdge + "-e0.g0"
	authEdgeG1     = ProgramEdge + "-e0.g1"
	authDispatchG0 = ProgramDispatch + "-d0.g0"
	authSessionA   = ProgramSession + "-ses_a"
	authSessionB   = ProgramSession + "-ses_b"
)

// authTestSpec is the authorization of a run with two generations of one listener, two of one edge
// listener, each on a fresh machine id, one of Dispatch, two simulated sessions and the harness's
// users, NOJS among the accounts, and a consumer limit of 64.
func authTestSpec(t *testing.T) AuthClusterSpec {
	t.Helper()
	must := func(u AuthUserSpec, err error) AuthUserSpec {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	users := []AuthUserSpec{
		must(NewListenerGenerationUser("l0.g0", "example-host-a", authTestPassword)),
		must(NewListenerGenerationUser("l0.g1", "example-host-a", authTestPassword)),
		must(NewEdgeGenerationUser("e0.g0", "example-edge-0", []string{"EXAMPLE"}, authTestPassword)),
		must(NewEdgeGenerationUser("e0.g1", "example-edge-1", []string{"EXAMPLE"}, authTestPassword)),
		must(NewDispatchGenerationUser("d0.g0", "example-dispatch", authTestPassword)),
		must(NewSessionUser("ses_a", authTestPassword)),
		must(NewSessionUser("ses_b", authTestPassword)),
	}
	return AuthClusterSpec{Users: append(users, NewHarnessUsers(authTestPassword, true)...), IncludeNOJS: true, MaxConsumers: 64}
}

// authUser is the user named name of spec, failing t where spec has none.
func authUser(t *testing.T, spec AuthClusterSpec, name string) AuthUserSpec {
	t.Helper()
	u, ok := spec.User(name)
	if !ok {
		t.Fatalf("the authorization has no user %s", name)
	}
	return u
}

// sameGrant reports whether a and b hold the same lists, an absent list and an empty one alike.
func sameGrant(a, b natsgrant.Permissions) bool {
	return slices.Equal(a.Publish, b.Publish) && slices.Equal(a.Subscribe, b.Subscribe) &&
		slices.Equal(a.PublishDeny, b.PublishDeny) && slices.Equal(a.SubscribeDeny, b.SubscribeDeny)
}

// parsedAuthUser is one user as nats-server's config parser read it from a file of users.
type parsedAuthUser struct {
	password string
	grant    natsgrant.Permissions
}

// parsedAccountUsers is each user of account in accounts, the parsed config's accounts block.
func parsedAccountUsers(t *testing.T, accounts map[string]any, account string) map[string]parsedAuthUser {
	t.Helper()
	list, ok := testBlock(t, accounts, account)["users"].([]any)
	if !ok {
		t.Fatalf("account %s has users %T, not a list", account, testBlock(t, accounts, account)["users"])
	}
	out := make(map[string]parsedAuthUser, len(list))
	for _, entry := range list {
		user, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("account %s has a user %T, not a block", account, entry)
		}
		name, _ := user["user"].(string)
		password, _ := user["password"].(string)
		permissions := testBlock(t, user, "permissions")
		publish, subscribe := testBlock(t, permissions, "publish"), testBlock(t, permissions, "subscribe")
		out[name] = parsedAuthUser{password: password, grant: natsgrant.Permissions{
			Publish:       confStrings(t, publish["allow"]),
			PublishDeny:   confStrings(t, publish["deny"]),
			Subscribe:     confStrings(t, subscribe["allow"]),
			SubscribeDeny: confStrings(t, subscribe["deny"]),
		}}
	}
	return out
}

// confStrings is v, a parsed list of strings, or nil where v is unset.
func confStrings(t *testing.T, v any) []string {
	t.Helper()
	if v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("%v is a %T, not a list", v, v)
	}
	out := make([]string, len(list))
	for i, entry := range list {
		if out[i], ok = entry.(string); !ok {
			t.Fatalf("%v is a %T, not a string", entry, entry)
		}
	}
	return out
}

// TestTheAuthorizationFileGivesEachUserItsGrant: the files WriteAuthDir writes, included in the
// server config RenderServerConfig renders, parse with nats-server's own parser into each
// account's users, each with its password and exactly its grant: in ENVOY each measured
// generation's user and each session's, and the harness's, which reads the census bucket and
// writes none of it; harness-audit in AUDIT, harness-sys in SYS and harness-nojs in NOJS. Each
// generation has a user of its own, the listener's two holding one grant and the edge's two each
// its fresh machine's, under that machine's inbox prefix. A spec no server should take is refused
// with nothing written, and each refusal maker narrows only the user it names, only by a subject
// that user was granted.
func TestTheAuthorizationFileGivesEachUserItsGrant(t *testing.T) {
	t.Parallel()
	spec := authTestSpec(t)
	dir := t.TempDir()
	if err := WriteAuthDir(filepath.Join(dir, "auth"), spec); err != nil {
		t.Fatal(err)
	}
	rendered, err := RenderServerConfig(natsConfTemplate, spec.ServerOptions(testServerOptions(0, false), "auth"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "nats-0.conf")
	if err := os.WriteFile(path, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := conf.ParseFile(path)
	if err != nil {
		t.Fatalf("the config and its files of users do not parse: %v\n%s", err, rendered)
	}
	accounts := testBlock(t, parsed, "accounts")

	// A row for each account: exactly its users, each with its password and its grant.
	for account, want := range map[string][]string{
		AccountENVOY: {authListenerG0, authListenerG1, authEdgeG0, authEdgeG1, authDispatchG0, authSessionA, authSessionB, HarnessUser, HarnessAdminUser},
		AccountAUDIT: {HarnessAuditUser},
		AccountSYS:   {HarnessSysUser},
		AccountNOJS:  {HarnessNOJSUser},
	} {
		users := parsedAccountUsers(t, accounts, account)
		got := make([]string, 0, len(users))
		for name := range users {
			got = append(got, name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("account %s has users %v, want %v", account, got, want)
		}
		for name, user := range users {
			specUser := authUser(t, spec, name)
			if specUser.Account != account {
				t.Errorf("user %s is in %s, and the spec puts it in %s", name, account, specUser.Account)
			}
			if user.password != authTestPassword {
				t.Errorf("user %s has password %q, want the spec's", name, user.password)
			}
			if !sameGrant(user.grant, specUser.Permissions) {
				t.Errorf("user %s of %s has grant\n%+v\nwant\n%+v", name, account, user.grant, specUser.Permissions)
			}
		}
	}

	// The harness's user reads the census bucket for the settle's read of census/frontier, and
	// writes none of it.
	harness := authUser(t, spec, HarnessUser)
	censusStream := authKVStream + bus.CensusBucket
	for _, subject := range []string{authJSAPI + "STREAM.INFO." + censusStream, authJSAPI + "DIRECT.GET." + censusStream + ".>", authJSAPI + "STREAM.MSG.GET." + censusStream} {
		if !slices.Contains(harness.Permissions.Publish, subject) {
			t.Errorf("the harness's user cannot publish %s, a read of %s", subject, bus.CensusBucket)
		}
	}
	for _, write := range []string{authKVKeys + bus.CensusBucket + ".>", authJSAPI + "STREAM.CREATE." + authKVStream + bus.CensusBucket} {
		if slices.Contains(harness.Permissions.Publish, write) {
			t.Errorf("the harness's user may publish %s, a write of %s", write, bus.CensusBucket)
		}
	}
	if audit := authUser(t, spec, HarnessAuditUser); !slices.Equal(audit.Permissions.Subscribe, []string{">"}) || !slices.Equal(audit.Permissions.Publish, []string{advisorySubject}) {
		t.Errorf("harness-audit holds %+v, want every subject of AUDIT and its marker alone", audit.Permissions)
	}
	if sys := authUser(t, spec, HarnessSysUser); !slices.Equal(sys.Permissions.Publish, []string{"$SYS.REQ.SERVER.*.VARZ"}) || !slices.Equal(sys.Permissions.Subscribe, []string{"_INBOX.>"}) {
		t.Errorf("harness-sys holds %+v, want the VARZ request and its inbox", sys.Permissions)
	}

	// The accounts stand beside their includes: ENVOY's consumer limit is the spec's, and AUDIT
	// imports each other account's advisories.
	envoy := testBlock(t, accounts, AccountENVOY)
	if limit := testBlock(t, envoy, "jetstream")["max_consumers"]; limit != int64(spec.MaxConsumers) {
		t.Errorf("ENVOY's max_consumers is %v, want MaxConsumers %d", limit, spec.MaxConsumers)
	}
	for _, account := range []string{AccountENVOY, AccountSYS, AccountNOJS} {
		if testBlock(t, accounts, account)["exports"] == nil {
			t.Errorf("account %s lost its export to AUDIT beside its include", account)
		}
	}
	if imports, _ := testBlock(t, accounts, AccountAUDIT)["imports"].([]any); len(imports) != 3 {
		t.Errorf("AUDIT has imports %v, want ENVOY's, SYS's and NOJS's", imports)
	}

	// Each generation has a user of its own: the listener's two hold one grant, each edge
	// generation its own fresh machine's, under that machine's inbox prefix.
	g0, g1 := authUser(t, spec, authListenerG0), authUser(t, spec, authListenerG1)
	if !sameGrant(g0.Permissions, g1.Permissions) || !sameGrant(g0.Permissions, natsgrant.Listener("example-host-a")) {
		t.Errorf("the listener's two generations hold %+v and %+v, want natsgrant.Listener of their machine each", g0.Permissions, g1.Permissions)
	}
	for _, name := range []string{authListenerG0, authListenerG1, authEdgeG0, authEdgeG1, authDispatchG0} {
		if u := authUser(t, spec, name); !u.Measured || u.InstanceID == "" || u.MachineID == "" {
			t.Errorf("generation %s is %+v, want a measured user naming its instance and machine", name, u)
		}
	}
	e0, e1 := authUser(t, spec, authEdgeG0), authUser(t, spec, authEdgeG1)
	if e0.MachineID == e1.MachineID {
		t.Errorf("the edge's two generations share machine id %s", e0.MachineID)
	}
	for _, edge := range []AuthUserSpec{e0, e1} {
		grant, err := natsgrant.Edge(edge.MachineID, []string{"EXAMPLE"})
		if err != nil {
			t.Fatal(err)
		}
		if !sameGrant(edge.Permissions, grant) {
			t.Errorf("edge generation %s holds %+v, want natsgrant.Edge of its machine", edge.Name, edge.Permissions)
		}
		if edge.InboxPrefix != natsgrant.EdgeInboxPrefix(edge.MachineID) || !slices.Contains(edge.Permissions.Subscribe, edge.InboxPrefix+".>") {
			t.Errorf("edge generation %s replies under %q, which its grant does not subscribe", edge.Name, edge.InboxPrefix)
		}
	}
	if d := authUser(t, spec, authDispatchG0); !sameGrant(d.Permissions, natsgrant.Dispatch("example-dispatch")) {
		t.Errorf("Dispatch's generation holds %+v, want natsgrant.Dispatch", d.Permissions)
	}
	session, err := natsgrant.Session("ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if s := authUser(t, spec, authSessionA); !sameGrant(s.Permissions, session) || s.Measured {
		t.Errorf("session ses_a is %+v, want an unmeasured user holding natsgrant.Session", s)
	}

	// A spec no server should take is refused, and nothing is written.
	for _, row := range []struct {
		name   string
		change func(s *AuthClusterSpec)
	}{
		{"a user named twice", func(s *AuthClusterSpec) { s.Users = append(s.Users, s.Users[0]) }},
		{"a user of NOJS in a cluster without it", func(s *AuthClusterSpec) { s.IncludeNOJS = false }},
		{"a user of an account the cluster lacks", func(s *AuthClusterSpec) { s.Users[0].Account = "ELSEWHERE" }},
		{"two edge generations on one machine id", func(s *AuthClusterSpec) {
			i := slices.IndexFunc(s.Users, func(u AuthUserSpec) bool { return u.Name == authEdgeG1 })
			s.Users[i].MachineID = authUser(t, *s, authEdgeG0).MachineID
		}},
		{"an empty publish allow list", func(s *AuthClusterSpec) { s.Users[0].Permissions.Publish = nil }},
		{"an empty password", func(s *AuthClusterSpec) { s.Users[0].Password = "" }},
		{"a password with a quote", func(s *AuthClusterSpec) { s.Users[0].Password = `pass"word` }},
		{"a subject with a backslash", func(s *AuthClusterSpec) { s.Users[0].Permissions.PublishDeny = []string{`a\b`} }},
		{"a negative consumer limit", func(s *AuthClusterSpec) { s.MaxConsumers = -1 }},
	} {
		s := authTestSpec(t)
		row.change(&s)
		out := filepath.Join(t.TempDir(), "auth")
		if err := WriteAuthDir(out, s); err == nil {
			t.Errorf("WriteAuthDir took %s", row.name)
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("WriteAuthDir refused %s and still wrote %s (%v)", row.name, out, err)
		}
	}
	if _, err := NewEdgeGenerationUser("e1.g0", "example-edge-2", nil, authTestPassword); err == nil {
		t.Error("an edge generation serving no project was built")
	}
	if _, err := NewListenerGenerationUser("l 0", "example-host-a", authTestPassword); err == nil {
		t.Error("a generation whose instance id holds a space was built")
	}

	// A revocation drops the one user; a refusal maker adds its subjects to the deny of the one
	// user it names, each a subject that user was granted, and refuses a user granted none.
	revoked, err := RevokeUser(spec, authListenerG0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := revoked.User(authListenerG0); ok || len(revoked.Users) != len(spec.Users)-1 {
		t.Errorf("the revocation left %d users, %s among them: %t", len(revoked.Users), authListenerG0, ok)
	}
	if _, ok := spec.User(authListenerG0); !ok {
		t.Error("the revocation changed the spec it was given")
	}
	for _, row := range []struct {
		name     string
		refuse   func(AuthClusterSpec, string) (AuthClusterSpec, error)
		user     string
		subjects []string
	}{
		{"the known-session read", RefuseKnownSessionRead, authListenerG1, KnownSessionReadSubjects()},
		{"the edge's release write", RefuseEdgeReleaseWrite, authEdgeG1, EdgeReleaseWriteSubjects()},
		{"the session consumers' create", RefuseSessionConsumerCreate, authListenerG1, SessionConsumerCreateSubjects()},
		{"the interest store's put", RefuseInterestPut, authListenerG1, InterestPutSubjects()},
	} {
		before := authUser(t, spec, row.user)
		narrowed, err := row.refuse(spec, row.user)
		if err != nil {
			t.Errorf("%s: %v", row.name, err)
			continue
		}
		after := authUser(t, narrowed, row.user)
		for _, subject := range row.subjects {
			if !slices.Contains(before.Permissions.Publish, subject) || !slices.Contains(after.Permissions.PublishDeny, subject) {
				t.Errorf("%s: user %s's deny is %v, want %s, a subject it was granted", row.name, row.user, after.Permissions.PublishDeny, subject)
			}
		}
		if want := append(slices.Clone(before.Permissions.PublishDeny), row.subjects...); !slices.Equal(after.Permissions.PublishDeny, want) {
			t.Errorf("%s: user %s's deny is %v, want %v", row.name, row.user, after.Permissions.PublishDeny, want)
		}
		if !slices.Equal(authUser(t, spec, row.user).Permissions.PublishDeny, before.Permissions.PublishDeny) {
			t.Errorf("%s changed the spec it was given", row.name)
		}
		for _, other := range narrowed.Users {
			if other.Name != row.user && !sameGrant(other.Permissions, authUser(t, spec, other.Name).Permissions) {
				t.Errorf("%s changed user %s's grant too", row.name, other.Name)
			}
		}
		if _, err := row.refuse(spec, authSessionA); err == nil {
			t.Errorf("%s was refused to a session, which holds no grant of it", row.name)
		}
		if err := WriteAuthDir(filepath.Join(t.TempDir(), "auth"), narrowed); err != nil {
			t.Errorf("%s: the narrowed authorization is not written: %v", row.name, err)
		}
	}
}

// TestAReloadRevokesAUserAndRefusesAGrant: a nats-server in this process, started from the
// rendered config and the files WriteAuthDir wrote, admits every user and serves each account.
// Once the files are written again without one listener generation and with the other refused the
// interest store's put, a reload closes the revoked user's connection and refuses it a new one,
// refuses the narrowed user's publish on that subject on the connection it already has while its
// other grants stand, and keeps every account: AUDIT still receives ENVOY's advisory stream, SYS
// still answers VARZ, and NOJS still takes its user.
func TestAReloadRevokesAUserAndRefusesAGrant(t *testing.T) {
	t.Parallel()
	spec := authTestSpec(t)
	dir := t.TempDir()
	authDir := filepath.Join(dir, "auth")
	if err := WriteAuthDir(authDir, spec); err != nil {
		t.Fatal(err)
	}
	ports := authFreePorts(t, 4)
	options := ServerConfigOptions{
		ServerName:  "nats-0",
		ClusterName: "envoyload",
		ClientPort:  ports[0],
		ClusterPort: ports[1],
		MonitorPort: ports[2],
		ProfPort:    ports[3],
		StoreDir:    filepath.Join(dir, "jetstream"),
		// The one route is the server's own cluster port, which it recognises and ignores.
		Routes: []string{fmt.Sprintf("nats://127.0.0.1:%d", ports[1])},
	}
	rendered, err := RenderServerConfig(natsConfTemplate, spec.ServerOptions(options, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(confPath, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, logs := authStartServer(t, confPath)
	url := srv.ClientURL()

	admin := authMustConnect(t, url, HarnessAdminUser)
	keys, err := admin.SubscribeSync(authKVKeys + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	var closeOnce sync.Once
	closed := make(chan struct{})
	revokedConn := authMustConnect(t, url, authListenerG0, nats.ClosedHandler(func(*nats.Conn) { closeOnce.Do(func() { close(closed) }) }))
	refusals := &authPublishRefusals{}
	narrowedConn := authMustConnect(t, url, authListenerG1, nats.ErrorHandler(refusals.record))

	interest := authKVKeys + bus.InterestBucket + ".ses_a"
	roles := authKVKeys + bus.RoleClaimBucket + ".ses_a"
	for _, c := range []struct {
		conn *nats.Conn
		data string
	}{{revokedConn, "before-revoked"}, {narrowedConn, "before-narrowed"}} {
		if err := c.conn.Publish(interest, []byte(c.data)); err != nil {
			t.Fatal(err)
		}
		if err := c.conn.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	got := []string{string(authNextMsg(t, keys).Data), string(authNextMsg(t, keys).Data)}
	slices.Sort(got)
	if !slices.Equal(got, []string{"before-narrowed", "before-revoked"}) {
		t.Fatalf("before the reload the admin read %v on %s, want each generation's put", got, interest)
	}
	authCheckAccounts(t, srv, url, admin, "before the reload")

	next, err := RevokeUser(spec, authListenerG0)
	if err != nil {
		t.Fatal(err)
	}
	if next, err = RefuseInterestPut(next, authListenerG1); err != nil {
		t.Fatal(err)
	}
	if err := WriteAuthDir(authDir, next); err != nil {
		t.Fatal(err)
	}
	if err := srv.Reload(); err != nil {
		t.Fatalf("the reload failed: %v\nthe server's log:\n%s", err, logs)
	}

	// The revoked user: its connection is closed, and a new one refused.
	testwait.Receive(t, "the revoked user's connection to close", closed)
	if conn, err := authConnect(url, authListenerG0); err == nil {
		conn.Close()
		t.Error("the revoked user connected after the reload")
	} else if !strings.Contains(strings.ToLower(err.Error()), "authorization") {
		t.Errorf("the revoked user's connect failed with %v, want an authorization violation", err)
	}

	// The narrowed user: on the connection it had, the put is refused, and a write the deny does
	// not name still reaches the admin, after nothing of the refused put.
	if err := narrowedConn.Publish(interest, []byte("after-narrowed")); err != nil {
		t.Fatal(err)
	}
	if err := narrowedConn.Publish(roles, []byte("fence")); err != nil {
		t.Fatal(err)
	}
	if err := narrowedConn.Flush(); err != nil {
		t.Fatal(err)
	}
	if msg := authNextMsg(t, keys); msg.Subject != roles || string(msg.Data) != "fence" {
		t.Errorf("after the reload the admin read %q on %s, want the narrowed user's write of %s and nothing of its refused put", msg.Data, msg.Subject, roles)
	}
	testwait.Eventually(t, "the server to refuse the narrowed user's put", func() bool { return refusals.has(interest) })
	if !narrowedConn.IsConnected() || !admin.IsConnected() {
		t.Error("the reload closed a connection of a user it kept")
	}

	authCheckAccounts(t, srv, url, admin, "after the reload")
}

// authFreePorts are n loopback ports nothing listened on a moment ago.
func authFreePorts(t *testing.T, n int) []int {
	t.Helper()
	listeners := make([]net.Listener, 0, n)
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	ports := make([]int, 0, n)
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports
}

// authStartServer starts nats-server in this process from confPath, as `nats-server -c` loads
// it, with its log kept for a failure's message, and shuts it down when the test ends. Every port
// is in the file, so a reload of the file asks to change none.
func authStartServer(t *testing.T, confPath string) (*natsserver.Server, *authServerLog) {
	t.Helper()
	opts, err := natsserver.ProcessConfigFile(confPath)
	if err != nil {
		t.Fatalf("the written config does not load: %v", err)
	}
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("the written config starts no server: %v", err)
	}
	logs := &authServerLog{}
	srv.SetLoggerV2(logs, false, false, false)
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(30 * time.Second) {
		t.Fatalf("the server did not start; its log:\n%s", logs)
	}
	return srv, logs
}

// authServerLog keeps an in-process server's log lines, one line a call.
type authServerLog struct{ logtest.Buffer }

func (l *authServerLog) logf(level, format string, v ...any) {
	fmt.Fprintf(&l.Buffer, level+" "+format+"\n", v...)
}

func (l *authServerLog) Noticef(format string, v ...any) { l.logf("INF", format, v...) }
func (l *authServerLog) Warnf(format string, v ...any)   { l.logf("WRN", format, v...) }
func (l *authServerLog) Fatalf(format string, v ...any)  { l.logf("FTL", format, v...) }
func (l *authServerLog) Errorf(format string, v ...any)  { l.logf("ERR", format, v...) }
func (l *authServerLog) Debugf(format string, v ...any)  { l.logf("DBG", format, v...) }
func (l *authServerLog) Tracef(format string, v ...any)  { l.logf("TRC", format, v...) }

// authConnect connects to url as user, with the fixture password, named for the user, and never
// reconnects.
func authConnect(url, user string, options ...nats.Option) (*nats.Conn, error) {
	return nats.Connect(url, append([]nats.Option{
		nats.UserInfo(user, authTestPassword), nats.Name(user), nats.NoReconnect(), nats.Timeout(5 * time.Second),
	}, options...)...)
}

// authMustConnect is authConnect, failing t where it fails, closed when the test ends.
func authMustConnect(t *testing.T, url, user string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := authConnect(url, user, options...)
	if err != nil {
		t.Fatalf("connect as %s: %v", user, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// authNextMsg is sub's next message, waited for until the test's give-up.
func authNextMsg(t *testing.T, sub *nats.Subscription) *nats.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the next message of %s: %v", sub.Subject, err)
	}
	return msg
}

// authPublishRefusals records each subject the server refused a connection's publish to.
type authPublishRefusals struct {
	mu       sync.Mutex
	subjects []string
}

func (r *authPublishRefusals) record(_ *nats.Conn, _ *nats.Subscription, err error) {
	const violation = `publish to "`
	text := err.Error()
	at := strings.Index(strings.ToLower(text), violation)
	if at < 0 {
		return
	}
	subject, _, _ := strings.Cut(text[at+len(violation):], `"`)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subjects = append(r.subjects, subject)
}

func (r *authPublishRefusals) has(subject string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.subjects, subject)
}

// authCheckAccounts holds every account of the cluster to serving: the server has each, SYS is its
// system account, AUDIT receives ENVOY's advisory stream under ENVOY's prefix (here the admin's
// publish on the advisory subject), SYS answers harness-sys's VARZ request with the server's id,
// and NOJS takes harness-nojs.
func authCheckAccounts(t *testing.T, srv *natsserver.Server, url string, admin *nats.Conn, when string) {
	t.Helper()
	for _, name := range []string{AccountENVOY, AccountAUDIT, AccountSYS, AccountNOJS} {
		if _, err := srv.LookupAccount(name); err != nil {
			t.Errorf("%s: the server has no account %s: %v", when, name, err)
		}
	}
	if sys := srv.SystemAccount(); sys == nil || sys.GetName() != AccountSYS {
		t.Errorf("%s: the system account is %v, want %s", when, sys, AccountSYS)
	}

	audit := authMustConnect(t, url, HarnessAuditUser)
	advisories, err := audit.SubscribeSync(AccountENVOY + "." + advisorySubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Flush(); err != nil {
		t.Fatal(err)
	}
	marker := "advisory " + when
	if err := admin.Publish(advisorySubject, []byte(marker)); err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	// The server's own advisories may come first; the tally closes on its marker alone.
	for {
		if msg := authNextMsg(t, advisories); string(msg.Data) == marker {
			break
		}
	}
	audit.Close()

	sys := authMustConnect(t, url, HarnessSysUser)
	reply, err := sys.RequestWithContext(testwait.Context(t), "$SYS.REQ.SERVER."+srv.ID()+".VARZ", nil)
	if err != nil {
		t.Fatalf("%s: harness-sys's VARZ request: %v", when, err)
	}
	var varz struct {
		Data struct {
			ID string `json:"server_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(reply.Data, &varz); err != nil || varz.Data.ID != srv.ID() {
		t.Errorf("%s: SYS answered VARZ with %s (%v), want server %s", when, reply.Data, err, srv.ID())
	}
	sys.Close()

	nojs := authMustConnect(t, url, HarnessNOJSUser)
	if err := nojs.Flush(); err != nil {
		t.Errorf("%s: harness-nojs: %v", when, err)
	}
	nojs.Close()
}
