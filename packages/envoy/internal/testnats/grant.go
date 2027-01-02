package testnats

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

const MachinePlaceholder = "__MACHINE_ID__"

const (
	ListenerGrantFixture = "listener-permissions.json"
	HostGrantFixture     = "host-permissions.json"
)

//go:embed testdata/listener-permissions.json
var listenerGrantFixture []byte

//go:embed testdata/host-permissions.json
var hostGrantFixture []byte

type Grant struct {
	Publish   GrantRules `json:"publish"`
	Subscribe GrantRules `json:"subscribe"`
}

type GrantRules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
}

// Config is g as the permissions of a user in a server's configuration.
func (g Grant) Config() string {
	return fmt.Sprintf("{ publish: %s, subscribe: %s }", grantRulesConfig(g.Publish), grantRulesConfig(g.Subscribe))
}

func ListenerGrant(t testing.TB, machineID string) Grant {
	t.Helper()
	return fixtureGrant(t, ListenerGrantFixture, listenerGrantFixture, machineID)
}

func HostGrant(t testing.TB, machineID string) Grant {
	t.Helper()
	return fixtureGrant(t, HostGrantFixture, hostGrantFixture, machineID)
}

func fixtureGrant(t testing.TB, name string, data []byte, machineID string) Grant {
	t.Helper()
	var grant Grant
	if err := json.Unmarshal(data, &grant); err != nil {
		t.Fatalf("decode the grant fixture %s: %v", name, err)
	}
	if len(grant.Publish.Allow) == 0 || len(grant.Subscribe.Allow) == 0 {
		t.Fatalf("the grant fixture %s allows no publish or no subscribe: a server reads an empty allow as everything", name)
	}
	for _, rules := range []*GrantRules{&grant.Publish, &grant.Subscribe} {
		for _, subjects := range [][]string{rules.Allow, rules.Deny} {
			for index, subject := range subjects {
				subjects[index] = strings.ReplaceAll(subject, MachinePlaceholder, machineID)
			}
		}
	}
	return grant
}

// GrantedUser logs in with the nkey whose public half is Public, or with User and Password where it
// names a User, as a service logs in through the auth service.
type GrantedUser struct {
	Public         string
	User, Password string
	Grant          Grant
}

const grantedAdmin = "admin"

type Granted struct {
	*Server
	AdminURL string
}

func StartGranted(t testing.TB, users ...GrantedUser) *Granted {
	t.Helper()
	return startGranted(t, grantedConfig(users), false)
}

// StartGrantedInMemory is StartGranted with the server's store where URLInMemory has it.
func StartGrantedInMemory(t testing.TB, users ...GrantedUser) *Granted {
	t.Helper()
	return startGranted(t, grantedConfig(users), false, inMemory)
}

// StartGrantedAnonymously starts a server that gives grant to a client with no credential. It waits a
// minute for a client's login, so a test can hold a connection back between the two.
func StartGrantedAnonymously(t testing.TB, grant Grant) *Granted {
	t.Helper()
	_, public := User(t)
	return startGranted(t, fmt.Sprintf("jetstream {}\nno_auth_user: %q\nauthorization {\n  timeout: 60\n  users = [ %s ]\n}\n",
		public, grantedEntries([]GrantedUser{{Public: public, Grant: grant}})), true)
}

func startGranted(t testing.TB, config string, anonymous bool, options ...StartOption) *Granted {
	t.Helper()
	server, uri := StartConfig(t, config, []string{"-js"}, anonymous, options...)
	admin, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", uri, err)
	}
	admin.User = url.UserPassword(grantedAdmin, grantedAdmin)
	return &Granted{Server: server, AdminURL: admin.String()}
}

func (g *Granted) Regrant(t testing.TB, users ...GrantedUser) {
	t.Helper()
	if err := g.Reload(t, grantedConfig(users)); err != nil {
		t.Fatalf("NATS refused the new grants: %v", err)
	}
}

func grantedConfig(users []GrantedUser) string { return nkeyConfig(grantedEntries(users)) }

func grantedEntries(users []GrantedUser) string {
	entries := []string{fmt.Sprintf("{ user: %q, password: %q }", grantedAdmin, grantedAdmin)}
	for _, user := range users {
		login := fmt.Sprintf("nkey: %q", user.Public)
		if user.User != "" {
			login = fmt.Sprintf("user: %q, password: %q", user.User, user.Password)
		}
		entries = append(entries, fmt.Sprintf("{ %s, permissions: %s }", login, user.Grant.Config()))
	}
	return strings.Join(entries, ", ")
}

func grantRulesConfig(rules GrantRules) string {
	config := "{ allow: " + quotedList(rules.Allow)
	if len(rules.Deny) > 0 {
		config += ", deny: " + quotedList(rules.Deny)
	}
	return config + " }"
}

func quotedList(subjects []string) string {
	quoted := make([]string, len(subjects))
	for index, subject := range subjects {
		quoted[index] = fmt.Sprintf("%q", subject)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
