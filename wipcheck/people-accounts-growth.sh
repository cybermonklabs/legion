#!/usr/bin/env bash
# people-accounts-growth.sh: what one more project adds to the hub's file, for each kind of user of the file, without a step and with the step session.
# It takes away the package's own tests in this copy, since some still name the step that went.
cd packages/envoy || exit 1
find infra/gcp -maxdepth 1 -name '*_test.go' -delete
cat > infra/gcp/zz_growth_test.go <<'G'
package gcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	calloutIssuer = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey   = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func key(t *testing.T) string {
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := pair.PublicKey()
	require.NoError(t, err)
	return public
}

type users struct {
	hosts, listeners, webhooks, dispatches, daemons, clickHouses int
	hubListener, sessions                                        bool
}

func (u users) String() string {
	return fmt.Sprintf("%d hosts, %d listeners, %d webhook listeners, %d dispatch, %d daemon, %d clickhouse, hub's own listener %v, sessions' user %v",
		u.hosts, u.listeners, u.webhooks, u.dispatches, u.daemons, u.clickHouses, u.hubListener, u.sessions)
}

func (u users) render(t *testing.T, projects []string, step natslayout.Step) string {
	var list []NATSUserArgs
	machines := []string{"example-hub"}
	add := func(kind string, n int, set func(a *NATSUserArgs, id string)) {
		for i := range n {
			id := fmt.Sprintf("example-%s-%d", kind, i)
			a := NATSUserArgs{Name: id, NKey: key(t)}
			set(&a, id)
			list = append(list, a)
		}
	}
	listed := func(id string) { machines = append(machines, id) }
	add("host", u.hosts, func(a *NATSUserArgs, id string) { a.MachineID = &id })
	add("listener", u.listeners, func(a *NATSUserArgs, id string) { a.ListenerMachineID = &id; listed(id) })
	add("webhook", u.webhooks, func(a *NATSUserArgs, id string) { a.ListenerMachineID, a.GitHubWebhook = &id, true; listed(id) })
	add("dispatch", u.dispatches, func(a *NATSUserArgs, id string) { a.DispatchMachineID = &id; listed(id) })
	add("daemon", u.daemons, func(a *NATSUserArgs, _ string) { a.Daemon = true })
	add("clickhouse", u.clickHouses, func(a *NATSUserArgs, _ string) { a.ClickHouse = true })
	var hub *listenerUser
	if u.hubListener {
		hub = &listenerUser{path: "listener", machineID: "example-hub", nkey: key(t)}
	}
	var session *SessionUserArgs
	if u.sessions {
		session = &SessionUserArgs{Name: "example-sessions", NKey: key(t)}
	}
	auth, err := authorization(list, hub, session, nil, false, nil, &ProtectedConsumersArgs{Projects: projects, ListenerMachineIDs: machines})
	require.NoError(t, err)
	service := core.User{Name: "example-auth", NKey: key(t), Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}, HasSeed: true, Kind: core.KindPermissions}
	auth.Users = append(auth.Users, service)
	auth.Callout = &core.AuthCallout{Issuer: calloutIssuer, ServiceUser: service.Name, XKey: calloutXKey}
	auth.Layout = step
	if step != natslayout.StepNone {
		auth.EdgeMachines = []string{"example-edge"}
	}
	text, err := auth.Render([]string{"example"})
	require.NoError(t, err, "%s at step %q", u, step)
	return text
}

func projects(n, letters int) []string {
	list := make([]string, n)
	for i := range list {
		list[i] = strings.Repeat("A", letters-1) + string(rune('A'+i))
	}
	return list
}

func TestGrowth(t *testing.T) {
	steps := []natslayout.Step{natslayout.StepNone, natslayout.StepSession}
	base := users{hosts: 1, clickHouses: 1}
	for _, row := range []struct {
		name string
		one  func(*users)
	}{
		{"machineId (host)", func(u *users) { u.hosts++ }},
		{"listenerMachineId", func(u *users) { u.listeners++ }},
		{"listenerMachineId with githubWebhook", func(u *users) { u.webhooks++ }},
		{"dispatchMachineId", func(u *users) { u.dispatches++ }},
		{"daemon", func(u *users) { u.daemons++ }},
		{"clickHouse", func(u *users) { u.clickHouses++ }},
		{"the hub's own listener", func(u *users) { u.hubListener = true }},
		{"the sessions' user", func(u *users) { u.sessions = true }},
	} {
		for _, letters := range []int{5, 8} {
			for _, step := range steps {
				with := base
				row.one(&with)
				grew := func(u users) int {
					return len(u.render(t, projects(9, letters), step)) - len(u.render(t, projects(8, letters), step))
				}
				fmt.Printf("KIND %s | key of %d letters | step %q | one more project adds %d bytes for this user\n", row.name, letters, step, grew(with)-grew(base))
			}
		}
	}
	for _, u := range []users{
		{hosts: 1, listeners: 1, webhooks: 1, dispatches: 1, daemons: 1, clickHouses: 1, hubListener: true, sessions: true},
		{hosts: 2, listeners: 4, webhooks: 1, dispatches: 1, daemons: 1, clickHouses: 1, hubListener: true, sessions: true},
		{hosts: 4, listeners: 8, webhooks: 1, dispatches: 1, daemons: 1, clickHouses: 1, hubListener: true, sessions: true},
	} {
		for _, step := range steps {
			eight, nine := len(u.render(t, projects(8, 5), step)), len(u.render(t, projects(9, 5), step))
			fmt.Printf("FILE %s | step %q | eight projects %d | nine %d | one more adds %d\n", u, step, eight, nine, nine-eight)
		}
	}
}
G
go test -tags testhooks -count=1 -v -run TestGrowth ./infra/gcp
