//go:build unix

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The accounts the test's token files name, and their tokens: jsreadAccount is listed in
// -services as a jsread entry, topologyAccount as a topology entry, and unlistedAccount in no entry.
const (
	jsreadAccount   = "system:serviceaccount:envoy:jsread"
	jsreadToken     = "token-of-the-jsread-account"
	topologyAccount = "system:serviceaccount:envoy:topology"
	topologyToken   = "token-of-the-topology-account"
	unlistedAccount = "system:serviceaccount:envoy:unlisted"
	unlistedToken   = "token-of-the-unlisted-account"
)

// exampleStream is the stream an admin makes on the hub, which the jsread service reads.
const exampleStream = "EXAMPLE"

// hub is a server with the auth callout and the directory of the three seeds calloutd reads from
// -keys.
type hub struct {
	url, keys string
}

// startHub starts a server with the auth callout (testnats.StartWithCallout) on keys the test
// makes, with static as its static users, and writes the seeds of those keys to a directory of
// their own, each readable by its owner alone, as natsd -callout-keys writes them.
func startHub(t *testing.T, static ...testnats.StaticUser) hub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	dir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(dir))
	return hub{url: testnats.StartWithCallout(t, keys, static...), keys: dir}
}

// startCalloutd starts binary on h's keys and server with args after -keys and -nats, and returns
// it once it has printed its ready line, with the moment the test read that line.
func (h hub) startCalloutd(t *testing.T, binary string, args ...string) (*cmdtest.Process, time.Time) {
	t.Helper()
	process := cmdtest.Start(t, "calloutd", exec.Command(binary, append([]string{"-keys", h.keys, "-nats", h.url}, args...)...))
	process.WaitForOutput(t, "calloutd: ready")
	return process, time.Now()
}

// writeTokens writes each account's token to a file named by the account, in a directory of its
// own, which it returns. Each file ends with a newline, which calloutd reads as no part of the
// token.
func writeTokens(t *testing.T, tokens map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for account, token := range tokens {
		require.NoError(t, os.WriteFile(filepath.Join(dir, account), []byte(token+"\n"), 0o600))
	}
	return dir
}

// writeGrant writes grant as the -service-grants file of kind in dir, through a file of its own
// renamed over it, so no decision reads a file half written.
func writeGrant(t *testing.T, dir, kind string, grant natsgrant.Permissions) {
	t.Helper()
	raw, err := json.Marshal(grant)
	require.NoError(t, err)
	written := filepath.Join(dir, kind+".json.written")
	require.NoError(t, os.WriteFile(written, raw, 0o600))
	require.NoError(t, os.Rename(written, filepath.Join(dir, kind+".json")))
}

// requireReadsExample requires conn's grant to serve the example stream's info.
func requireReadsExample(t *testing.T, conn *nats.Conn, msgAndArgs ...any) {
	t.Helper()
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	stream, err := js.Stream(testwait.Context(t), exampleStream)
	require.NoError(t, err, msgAndArgs...)
	require.Equal(t, []string{"example.>"}, stream.CachedInfo().Config.Subjects)
}

// requireRefused requires the server to refuse conn's publish to subject, which it reports in errs.
func requireRefused(t *testing.T, conn *nats.Conn, errs *serverErrors, subject string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, nil))
	require.NoError(t, conn.Flush())
	want := `Permissions Violation for Publish to "` + subject + `"`
	testwait.Until(t, want, func() (string, bool) {
		seen := errs.String()
		return seen, strings.Contains(seen, want)
	})
}

// serverErrors keeps every asynchronous error the server sends a connection.
type serverErrors struct {
	mu    sync.Mutex
	lines []string
}

func (e *serverErrors) handle(_ *nats.Conn, _ *nats.Subscription, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, err.Error())
}

// String is every error the server sent, one a line.
func (e *serverErrors) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

// connectService connects to url as a service asks for entry: the CONNECT user entry.User() and
// token as its password, its inboxes under inbox, and every asynchronous error the server sends it
// kept in errs. It returns the server's answer, which for a refused connection is the error.
func connectService(url string, entry config.NATSService, token, inbox string, errs *serverErrors) (*nats.Conn, error) {
	return nats.Connect(url, nats.UserInfo(entry.User(), token), nats.CustomInboxPrefix(inbox),
		nats.ErrorHandler(errs.handle), nats.Timeout(10*time.Second), nats.NoReconnect())
}

// stopped stops calloutd with SIGTERM, as a deploy stops it, and returns its whole output, which
// ends with the auth service's last report of the refusals it counted: the service writes it as it
// closes, each kind of refusal with its first one's reason and cause.
func stopped(t *testing.T, calloutd *cmdtest.Process) string {
	t.Helper()
	calloutd.Terminate(t)
	calloutd.WaitExit(t, "SIGTERM")
	return calloutd.Output.String()
}

// calloutd admits the services -services lists by the tokens the files of -service-tokens hold:
// the listed jsread account's token is answered with natsgrant.JSRead, which serves the stream's
// info and refuses a stream create by name; an unlisted account's token, a token no file holds and,
// with no -introspect, a session are each refused with an authorization violation, and calloutd's
// report names each refusal's reason. With -refuse-services-for 5s, the listed account's token is
// refused on its first request and admitted once the 5 seconds have passed since it. With
// -service-grants, a kind whose file the directory holds is answered with that file's grant, read
// again at the next decision once the file changes, and a kind with no file keeps its own grant. The
// callers' own flags, -keys, -nats and -introspect alone, still start it, and it admits no service
// then; with neither -introspect nor -services it refuses to start.
func TestCalloutdAdmitsAListedServiceByItsTokenFile(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "calloutd")
	services := "jsread/-/*=" + jsreadAccount
	listed, err := config.ParseNATSServices(services, boot.Settings{})
	require.NoError(t, err)
	jsread := listed[0]
	tokens := writeTokens(t, map[string]string{jsreadAccount: jsreadToken, unlistedAccount: unlistedToken})

	t.Run("with -services and -service-tokens and no -introspect", func(t *testing.T) {
		adminSeed, adminKey := testnats.User(t)
		h := startHub(t, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
		admin, err := testnats.ConnectSeed(t, h.url, adminSeed)
		require.NoError(t, err)
		t.Cleanup(admin.Close)
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: exampleStream, Subjects: []string{"example.>"}, Storage: nats.MemoryStorage})
		calloutd, _ := h.startCalloutd(t, binary, "-services", services, "-service-tokens", tokens)

		t.Run("the listed account's token is answered with the jsread grant", func(t *testing.T) {
			errs := &serverErrors{}
			reader, err := connectService(h.url, jsread, jsreadToken, natsgrant.JSReadInbox, errs)
			require.NoError(t, err, "the listed account's token was refused")
			t.Cleanup(reader.Close)
			js, err := jetstream.New(reader)
			require.NoError(t, err)
			stream, err := js.Stream(testwait.Context(t), exampleStream)
			require.NoError(t, err, "the stream's info was not served")
			require.Equal(t, []string{"example.>"}, stream.CachedInfo().Config.Subjects)

			create := "$JS.API.STREAM.CREATE.EXAMPLE_MADE"
			require.NoError(t, reader.Publish(create, []byte(`{"name":"EXAMPLE_MADE","subjects":["made.>"]}`)))
			require.NoError(t, reader.Flush())
			want := `Permissions Violation for Publish to "` + create + `"`
			testwait.Until(t, want, func() (string, bool) {
				seen := errs.String()
				return seen, strings.Contains(seen, want)
			})
		})

		for _, row := range []struct{ name, token string }{
			{"an unlisted account's token is refused", unlistedToken},
			{"a token no file holds is refused", "token-of-no-file"},
		} {
			t.Run(row.name, func(t *testing.T) {
				conn, err := connectService(h.url, jsread, row.token, natsgrant.JSReadInbox, &serverErrors{})
				if err == nil {
					conn.Close()
				}
				require.ErrorIs(t, err, nats.ErrAuthorization)
			})
		}

		t.Run("a session is refused", func(t *testing.T) {
			// The service asks its introspection of a session's token before it reads the proof, so
			// any token beside any proof reaches that step.
			proof := func([]byte) ([]byte, error) { return []byte("a session's proof"), nil }
			conn, err := nats.Connect(h.url, nats.UserJWT(func() (string, error) { return "-", nil }, proof),
				nats.Token("token-of-a-session"), nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				conn.Close()
			}
			require.ErrorIs(t, err, nats.ErrAuthorization)
		})

		t.Run("each refusal names its reason", func(t *testing.T) {
			output := stopped(t, calloutd)
			for _, reason := range []string{
				"service not listed: " + unlistedAccount,
				"no file of -service-tokens holds the token",
				"calloutd was started with no -introspect",
			} {
				require.Contains(t, output, reason)
			}
		})
	})

	t.Run("with -refuse-services-for 5s", func(t *testing.T) {
		const refusal = 5 * time.Second
		h := startHub(t)
		calloutd, ready := h.startCalloutd(t, binary, "-services", services, "-service-tokens", tokens, "-refuse-services-for", refusal.String())

		// A window counted from the ready line would have ended by now; one counted from the first
		// service request has not begun.
		testwait.Span(t, time.Until(ready.Add(refusal)), "a window counted from calloutd's ready line would end on its own clock once -refuse-services-for has passed, "+
			"and no state of calloutd's that the test can read shows that moment before it comes")
		conn, err := connectService(h.url, jsread, jsreadToken, natsgrant.JSReadInbox, &serverErrors{})
		if err == nil {
			conn.Close()
			t.Fatalf("the listed account's token was admitted on its first request, within -refuse-services-for %s", refusal)
		}
		require.ErrorIs(t, err, nats.ErrAuthorization)
		// calloutd took that request, the first, before this connect returned, so its window has
		// ended by refusal after now.
		answered := time.Now()

		testwait.Span(t, time.Until(answered.Add(refusal)), "calloutd's refusal ends on its own clock once -refuse-services-for has passed since its first service request, "+
			"and no state of calloutd's that the test can read, and no later action's effect, shows that moment before it comes")
		conn, err = connectService(h.url, jsread, jsreadToken, natsgrant.JSReadInbox, &serverErrors{})
		require.NoError(t, err, "the listed account's token was refused once -refuse-services-for had passed since its first service request")
		conn.Close()
		require.Contains(t, stopped(t, calloutd), "calloutd refuses every service for -refuse-services-for 5s after its first service request")
	})

	t.Run("with -service-grants", func(t *testing.T) {
		adminSeed, adminKey := testnats.User(t)
		h := startHub(t, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
		admin, err := testnats.ConnectSeed(t, h.url, adminSeed)
		require.NoError(t, err)
		t.Cleanup(admin.Close)
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: exampleStream, Subjects: []string{"example.>"}, Storage: nats.MemoryStorage})
		both := services + " topology/-/*=" + topologyAccount
		entries, err := config.ParseNATSServices(both, boot.Settings{})
		require.NoError(t, err)
		topologyService := entries[1]
		info := "$JS.API.STREAM.INFO." + exampleStream
		inbox := []string{natsgrant.TopologyInbox + ".>"}
		grants := t.TempDir()
		// The topology kind's own grant (natsgrant.Topology) reads no stream outside the table, so
		// the example stream's info served to it is the file's grant.
		writeGrant(t, grants, "topology", natsgrant.Permissions{Publish: []string{info}, Subscribe: inbox})
		h.startCalloutd(t, binary, "-services", both, "-service-grants", grants,
			"-service-tokens", writeTokens(t, map[string]string{jsreadAccount: jsreadToken, topologyAccount: topologyToken}))

		first, err := connectService(h.url, topologyService, topologyToken, natsgrant.TopologyInbox, &serverErrors{})
		require.NoError(t, err, "the topology account's token was refused")
		t.Cleanup(first.Close)
		requireReadsExample(t, first, "the topology kind was not answered with its file's grant")

		writeGrant(t, grants, "topology", natsgrant.Permissions{Publish: []string{"$JS.API.INFO"}, Subscribe: inbox})
		errs := &serverErrors{}
		changed, err := connectService(h.url, topologyService, topologyToken, natsgrant.TopologyInbox, errs)
		require.NoError(t, err, "the topology account's token was refused once its file changed")
		t.Cleanup(changed.Close)
		js, err := jetstream.New(changed)
		require.NoError(t, err)
		_, err = js.AccountInfo(testwait.Context(t))
		require.NoError(t, err, "the changed file's grant was not read at the next decision")
		requireRefused(t, changed, errs, info)

		// jsread has no file, so it keeps natsgrant.JSRead, which reads every stream's info.
		reader, err := connectService(h.url, jsread, jsreadToken, natsgrant.JSReadInbox, &serverErrors{})
		require.NoError(t, err, "the jsread account's token was refused")
		t.Cleanup(reader.Close)
		requireReadsExample(t, reader, "the jsread kind, which has no file, was not answered with its own grant")
	})

	t.Run("the callers' flags: -keys, -nats and -introspect alone", func(t *testing.T) {
		h := startHub(t)
		calloutd, _ := h.startCalloutd(t, binary, "-introspect", "http://127.0.0.1:1/v1/oauth/introspect")
		conn, err := connectService(h.url, jsread, jsreadToken, natsgrant.JSReadInbox, &serverErrors{})
		if err == nil {
			conn.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "calloutd with no -services admitted a service")
		stopped(t, calloutd)
	})

	t.Run("with neither -introspect nor -services it refuses to start", func(t *testing.T) {
		calloutd := cmdtest.Start(t, "calloutd", exec.Command(binary, "-keys", t.TempDir(), "-nats", "nats://127.0.0.1:1"))
		calloutd.WaitExit(t, "its start with neither -introspect nor -services")
		require.Equal(t, 1, calloutd.Cmd.ProcessState.ExitCode(), calloutd.Output.String())
		require.Contains(t, calloutd.Output.String(), "-introspect")
	})
}
