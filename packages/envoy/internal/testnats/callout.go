//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

const CalloutAuthTimeout = 2

type CalloutKeys struct {
	ServiceSeed, IssuerSeed, XKeySeed       string
	ServicePublic, IssuerPublic, XKeyPublic string
}

func NewCalloutKeys(t testing.TB) CalloutKeys {
	t.Helper()
	keys, err := MakeCalloutKeys()
	if err != nil {
		t.Fatalf("make the auth callout's keys: %v", err)
	}
	return keys
}

func MakeCalloutKeys() (CalloutKeys, error) {
	var keys CalloutKeys
	for _, key := range []struct {
		create       func() (nkeys.KeyPair, error)
		seed, public *string
	}{
		{nkeys.CreateUser, &keys.ServiceSeed, &keys.ServicePublic},
		{nkeys.CreateAccount, &keys.IssuerSeed, &keys.IssuerPublic},
		{nkeys.CreateCurveKeys, &keys.XKeySeed, &keys.XKeyPublic},
	} {
		pair, err := key.create()
		if err != nil {
			return CalloutKeys{}, err
		}
		seed, err := pair.Seed()
		if err != nil {
			return CalloutKeys{}, err
		}
		public, err := pair.PublicKey()
		if err != nil {
			return CalloutKeys{}, err
		}
		*key.seed, *key.public = string(seed), public
	}
	return keys, nil
}

func (k CalloutKeys) WriteSeeds(dir string) error {
	for name, seed := range map[string]string{
		"service.seed": k.ServiceSeed, "issuer.seed": k.IssuerSeed, "xkey.seed": k.XKeySeed,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(seed), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

type StaticUser struct {
	NKey               string
	Publish, Subscribe []string
}

func CalloutConfig(keys CalloutKeys, static ...StaticUser) string {
	return calloutConfig(keys, nil, static)
}

type CalloutAccounts struct {
	JetStream, Clients                       string
	Services, Streamed, Streams, ToJetStream []string
	// Shared are the Services whose import into Clients carries share: true, so the server writes
	// the requester's user and name tag into the Nats-Request-Info it appends.
	Shared []string
	// Exporters are users of the JetStream account, whom the callout does not decide on, so a test
	// can serve an export there.
	Exporters []StaticUser
}

func CalloutAccountsConfig(keys CalloutKeys, accounts CalloutAccounts, static ...StaticUser) string {
	return calloutConfig(keys, &accounts, static)
}

func CalloutAuthorization(keys CalloutKeys, static ...StaticUser) string {
	return strings.TrimPrefix(calloutConfig(keys, nil, static), "jetstream {}\n")
}

func calloutConfig(keys CalloutKeys, accounts *CalloutAccounts, static []StaticUser) string {
	users := []string{
		userEntry(keys.ServicePublic, []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"}),
	}
	authUsers := []string{fmt.Sprintf("%q", keys.ServicePublic)}
	for _, user := range static {
		users = append(users, userEntry(user.NKey, user.Publish, user.Subscribe))
		authUsers = append(authUsers, fmt.Sprintf("%q", user.NKey))
	}
	xkey := ""
	if keys.XKeyPublic != "" {
		xkey = fmt.Sprintf("\n    xkey: %q", keys.XKeyPublic)
	}
	callout := func(account string) string {
		return fmt.Sprintf("  auth_callout {\n    issuer: %q\n    account: %q\n    auth_users: [ %s ]%s\n  }",
			keys.IssuerPublic, account, strings.Join(authUsers, ", "), xkey)
	}
	if accounts == nil {
		return fmt.Sprintf(`jetstream {}
authorization {
  timeout: %d
  users = [
    %s
  ]
%s
}
`, CalloutAuthTimeout, strings.Join(users, "\n    "), callout("$G"))
	}
	var exports, imports, toJetStream, fromClients, exporters []string
	for _, service := range accounts.Services {
		export := fmt.Sprintf("{ service: %q }", service)
		if slices.Contains(accounts.Streamed, service) {
			export = fmt.Sprintf("{ service: %q, response_type: stream }", service)
		}
		exports = append(exports, export)
		share := ""
		if slices.Contains(accounts.Shared, service) {
			share = ", share: true"
		}
		imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }%s }", accounts.JetStream, service, share))
	}
	for _, user := range accounts.Exporters {
		exporters = append(exporters, userEntry(user.NKey, user.Publish, user.Subscribe))
		authUsers = append(authUsers, fmt.Sprintf("%q", user.NKey))
	}
	for _, stream := range accounts.Streams {
		exports = append(exports, fmt.Sprintf("{ stream: %q }", stream))
		imports = append(imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", accounts.JetStream, stream))
	}
	for _, stream := range accounts.ToJetStream {
		toJetStream = append(toJetStream, fmt.Sprintf("{ stream: %q }", stream))
		fromClients = append(fromClients, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", accounts.Clients, stream))
	}
	list := func(key string, entries []string) string {
		if len(entries) == 0 {
			return ""
		}
		return fmt.Sprintf("\n    %s: [\n      %s\n    ]", key, strings.Join(entries, "\n      "))
	}
	exporterUsers := ""
	if len(exporters) > 0 {
		exporterUsers = fmt.Sprintf("\n    users = [\n      %s\n    ]", strings.Join(exporters, "\n      "))
	}
	return fmt.Sprintf(`jetstream {}
accounts {
  %q {
    jetstream: enabled%s%s%s
  }
  %q {
    users = [
      %s
    ]%s%s
  }
}
authorization {
  timeout: %d
%s
}
`, accounts.JetStream, exporterUsers, list("exports", exports), list("imports", fromClients), accounts.Clients, strings.Join(users, "\n      "),
		list("imports", imports), list("exports", toJetStream), CalloutAuthTimeout, callout(accounts.Clients))
}

func GrantedUsersConfig(users ...StaticUser) string {
	entries := make([]string, len(users))
	for i, user := range users {
		entries[i] = userEntry(user.NKey, user.Publish, user.Subscribe)
	}
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    %s\n  ]\n}\n", strings.Join(entries, "\n    "))
}

func userEntry(nkey string, publish, subscribe []string) string {
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }",
		nkey, quoted(publish), quoted(subscribe))
}

func quoted(subjects []string) string {
	out := make([]string, len(subjects))
	for index, subject := range subjects {
		out[index] = fmt.Sprintf("%q", subject)
	}
	return strings.Join(out, ", ")
}

func StartWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) (url string) {
	t.Helper()
	_, url = StartWithCalloutServer(t, keys, static...)
	return url
}

func StartWithCalloutAccounts(t testing.TB, keys CalloutKeys, accounts CalloutAccounts, static ...StaticUser) (url string) {
	t.Helper()
	server := start(t, CalloutAccountsConfig(keys, accounts, static...), []string{"-js"})
	began := observeBegin()
	awaitSeed(t, server.URL(), keys.ServiceSeed)
	if !began.IsZero() {
		writeTiming(t, "nats-ready", time.Since(began), server.id, "admission", nil)
	}
	return server.URL()
}

func StartWithCalloutServer(t testing.TB, keys CalloutKeys, static ...StaticUser) (*Server, string) {
	t.Helper()
	server := start(t, CalloutConfig(keys, static...), []string{"-js"})
	began := observeBegin()
	awaitSeed(t, server.URL(), keys.ServiceSeed)
	if !began.IsZero() {
		writeTiming(t, "nats-ready", time.Since(began), server.id, "admission", nil)
	}
	return server, server.URL()
}

func StartClusterWithCallout(t testing.TB, n int, keys CalloutKeys, static ...StaticUser) *Cluster {
	t.Helper()
	return noFileStoreLimit.startClusterWithCallout(t, "", n, keys, static...)
}

func (l FileStoreLimit) StartClusterWithCallout(t testing.TB, n int, keys CalloutKeys, static ...StaticUser) *Cluster {
	t.Helper()
	l.require(t)
	return l.startClusterWithCallout(t, "", n, keys, static...)
}

func (l FileStoreLimit) startClusterWithCallout(t testing.TB, parent string, n int, keys CalloutKeys, static ...StaticUser) *Cluster {
	t.Helper()
	readySeed, readyKey := User(t)
	ready := StaticUser{NKey: readyKey, Publish: []string{"$JS.API.INFO"}, Subscribe: []string{"_INBOX.>"}}
	cluster := l.startCluster(t, parent, n, CalloutAuthorization(keys, append(slices.Clone(static), ready)...))
	cluster.readySeed = readySeed
	cluster.awaitInitial(t)
	for _, server := range cluster.Servers {
		began := observeBegin()
		awaitSeed(t, server.URL(), keys.ServiceSeed)
		if !began.IsZero() {
			writeTiming(t, "nats-ready", time.Since(began), server.id, "admission", nil)
		}
	}
	return cluster
}

func awaitSeed(t testing.TB, uri, seed string) {
	t.Helper()
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the seed: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the seed's public key: %v", err)
	}
	end := boundOf(t)
	untilErr(t, end, fmt.Sprintf("NATS at %s to admit the nkey user %s", uri, public), func() (error, bool) {
		conn, err := ConnectSeed(t, uri, seed, endDial(end))
		if errors.Is(err, natsgo.ErrAuthorization) {
			t.Fatalf("NATS at %s refused the nkey user %s (%v): the server's configuration refuses that user, so no later try is admitted", uri, public, err)
		}
		if err != nil {
			return err, false
		}
		conn.Close()
		return nil, true
	})
}
