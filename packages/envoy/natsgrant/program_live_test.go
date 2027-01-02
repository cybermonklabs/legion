//go:build natslive

package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	programName      = "program_billing_watch_0123456789abcdef0123456789abcdef"
	otherProgramName = "program_billing_watch_fedcba9876543210fedcba9876543210"
)

func TestAProgramReachesTheReadServiceAloneOnAServer(t *testing.T) {
	contextID, otherContext := strings.Repeat("a", 64), strings.Repeat("b", 64)
	grant, err := natsgrant.Program(programName, contextID)
	require.NoError(t, err)
	own, anotherProgram := ".session."+programName+"."+contextID, ".session."+otherProgramName+"."+contextID
	anotherContext, anAgent := ".session."+programName+"."+otherContext, ".session.ses_a."+contextID

	var ownCalls, foreignPublishes []string
	foreignSubscribes := []string{
		">", "notifications.>", "notifications.agent.>", "notifications.envoy.deliver." + programName, "notifications.github.example.example.>",
		"_INBOX.>", "_INBOX_envoy.>", "_INBOX_envoy" + own + ".>", "_INBOX_envoy" + own + ".roles.>", "envoy.live.session.>",
		"envoy.catchup.v1.heartbeat" + own, "envoy.roles.v1.>", "agentstream." + programName + ".control", "envoy.acp." + programName + ".open",
		"$JS.EVENT.>", "$SYS.>",
	}
	for _, verb := range []string{"heartbeat", "list", "mail", "receipt", "refuse", "read"} {
		call := "envoy.catchup.v1." + verb
		ownCalls = append(ownCalls, call+own)
		foreignPublishes = append(foreignPublishes, call+anotherProgram, call+anotherContext, call+anAgent, call+own+".x")
	}
	for _, another := range []string{anotherProgram, anotherContext, anAgent} {
		foreignSubscribes = append(foreignSubscribes, "_INBOX_envoy"+another+".catchup.>", "envoy.live"+another)
	}
	for _, verb := range []string{"send", "claim", "read", "catchup", "receipt", "refuse", "release", "holders"} {
		foreignPublishes = append(foreignPublishes, "envoy.roles.v1."+verb+own)
	}
	foreignPublishes = append(foreignPublishes,
		"envoy.catchup.v1.delete"+own, "envoy.catchup.v1.report.operator", "envoy.catchup.v1.give_again.operator", "envoy.catchup.v1.move_end.tool.x",
		"envoy.roles.v1.pass.send", "_INBOX_envoy"+own+".catchup.x", "_INBOX_envoy"+own+".roles.x", "_INBOX.x", "_INBOX.x."+programName+".x",
		"envoy.live"+own, "agentstream."+programName+".frames", "envoy.acp."+programName+".up.x",
		"notifications.github.example.example.push", "notifications.agent.ses_a", "notifications.role.example", "notifications.program.example",
		"$JS.API.INFO", "$JS.API.STREAM.INFO.ENVOY", "$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES", "$JS.API.STREAM.MSG.DELETE.ENVOY",
		"$JS.API.STREAM.PURGE.ENVOY", "$JS.API.STREAM.DELETE.ENVOY", "$JS.API.CONSUMER.CREATE.ENVOY.x", "$JS.API.CONSUMER.MSG.NEXT.ENVOY.x",
		"$JS.API.DIRECT.GET.KV_envoy_presence", "$JS.ACK.ENVOY.x.1.1.1.1.0", "$JS.FC.ENVOY.x", "$SYS.REQ.USER.INFO",
	)
	for _, patterns := range storedByStream(t) {
		for _, pattern := range patterns {
			foreignPublishes = append(foreignPublishes, literal(pattern))
		}
	}
	slices.Sort(foreignPublishes)
	requireReach(t, grant, reach{
		own: own, calls: ownCalls, publishes: ownCalls, subscribes: []string{"_INBOX_envoy" + own + ".catchup.>", "envoy.live" + own},
		foreignPublishes: slices.Compact(foreignPublishes), foreignSubscribes: foreignSubscribes,
	})
}

func TestAnAgentHearsNothingOfAProgram(t *testing.T) {
	contextID := strings.Repeat("a", 64)
	agent, err := natsgrant.NativeSession("ses_a", contextID)
	require.NoError(t, err)
	programs := ".session." + programName + "." + contextID
	ofPrograms := []string{
		"_INBOX_envoy" + programs + ".catchup.>", "_INBOX_envoy" + programs + ".>", "_INBOX_envoy.session.*.*.catchup.>", "_INBOX_envoy.>",
		"envoy.live" + programs, "envoy.live.session.>",
	}
	for _, row := range []struct {
		name      string
		subscribe []string
		hears     bool
	}{
		{"with an agent's rights", agent.Subscribe, false},
		{"control: with these subjects as well", slices.Concat(agent.Subscribe, ofPrograms), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			agentSeed, agentKey := testnats.User(t)
			serviceSeed, serviceKey := testnats.User(t)
			_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
				testnats.StaticUser{NKey: agentKey, Publish: agent.Publish, Subscribe: row.subscribe},
				testnats.StaticUser{NKey: serviceKey, Publish: []string{">"}, Subscribe: []string{">"}},
			), nil, false)
			session, _ := grantedConnection(t, uri, agentSeed)
			service, _ := grantedConnection(t, uri, serviceSeed)
			require.True(t, hears(t, session, service, "_INBOX_envoy.session.ses_a."+contextID+".catchup.>"), "its own answers")
			for _, pattern := range ofPrograms {
				require.Equal(t, row.hears, hears(t, session, service, pattern), pattern)
			}
		})
	}
}
