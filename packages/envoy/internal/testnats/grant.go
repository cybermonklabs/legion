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

type GrantedUser struct {
	Public string
	Grant  Grant
}

const grantedAdmin = "admin"

type Granted struct {
	*Server
	AdminURL string
}

func StartGranted(t testing.TB, users ...GrantedUser) *Granted {
	t.Helper()
	server, uri := StartConfig(t, grantedConfig(users), []string{"-js"}, false)
	admin, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", uri, err)
	}
	admin.User = url.UserPassword(grantedAdmin, grantedAdmin)
	return &Granted{Server: server, AdminURL: admin.String()}
}

// StartGrantedCluster is StartGranted on n servers. A connection with no credential may do everything there.
func StartGrantedCluster(t testing.TB, n int, users ...GrantedUser) *Cluster {
	t.Helper()
	_, admin := User(t)
	entries := append([]string{fmt.Sprintf("{ nkey: %q }", admin)}, grantedEntries(users)...)
	return StartClusterConfig(t, n, fmt.Sprintf("no_auth_user: %q\nauthorization {\n  users = [ %s ]\n}\n", admin, strings.Join(entries, ", ")))
}

func (g *Granted) Regrant(t testing.TB, users ...GrantedUser) {
	t.Helper()
	if err := g.Reload(t, grantedConfig(users)); err != nil {
		t.Fatalf("NATS refused the new grants: %v", err)
	}
}

func grantedConfig(users []GrantedUser) string {
	entries := append([]string{fmt.Sprintf("{ user: %q, password: %q }", grantedAdmin, grantedAdmin)}, grantedEntries(users)...)
	return nkeyConfig(strings.Join(entries, ", "))
}

func grantedEntries(users []GrantedUser) []string {
	entries := make([]string, len(users))
	for i, user := range users {
		entries[i] = fmt.Sprintf("{ nkey: %q, permissions: { publish: %s, subscribe: %s } }",
			user.Public, grantRulesConfig(user.Grant.Publish), grantRulesConfig(user.Grant.Subscribe))
	}
	return entries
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
