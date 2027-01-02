package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestANativeSessionIsBoundToItsSessionAndItsContext(t *testing.T) {
	contextID := strings.Repeat("a", 64)
	grant, err := natsgrant.NativeSession("ses_a", contextID)
	require.NoError(t, err)
	own := ".session.ses_a." + contextID
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.roles.v1.send" + own, "envoy.roles.v1.claim" + own, "envoy.roles.v1.read" + own, "envoy.roles.v1.catchup" + own,
			"envoy.roles.v1.receipt" + own, "envoy.roles.v1.refuse" + own, "envoy.roles.v1.release" + own,
			"envoy.catchup.v1.heartbeat" + own, "envoy.catchup.v1.list" + own, "envoy.catchup.v1.mail" + own,
			"envoy.catchup.v1.receipt" + own, "envoy.catchup.v1.refuse" + own, "envoy.catchup.v1.read" + own,
			"_INBOX.*.ses_a.>", "agentstream.ses_a.frames", "envoy.acp.ses_a.up.*",
		},
		Subscribe: []string{
			"_INBOX_envoy" + own + ".roles.>", "envoy.live" + own, "_INBOX_envoy" + own + ".catchup.>", "agentstream.ses_a.control",
			"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*",
		},
	}, grant)
	for _, row := range [][2]string{{"*", contextID}, {"ses.a", contextID}, {"ses:a", contextID}, {"", contextID}, {"ses_a", "*"}, {"ses_a", ""}, {"ses_a", "projects"}} {
		_, err := natsgrant.NativeSession(row[0], row[1])
		require.Error(t, err, row)
	}
}

func TestAFullMembersSessionAloneStoresMessagesUnderItsProjectsAndATeams(t *testing.T) {
	t.Parallel()
	person := func(edit func(*native.TokenAnswer)) native.TokenAnswer {
		rights := native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: []string{"P1", "P2"}, OnBehalfOf: "person:a@example.com", Member: native.TokenMemberFull}
		edit(&rights)
		return rights
	}
	agents := []string{"notifications.agent._.*", "notifications.agent.P1.*", "notifications.agent.P2.*"}
	for name, row := range map[string]struct {
		rights natsgrant.Permissions
		token  native.TokenAnswer
	}{
		"a full member": {natsgrant.Permissions{Publish: append([]string{"notifications.team.>"}, agents...), PublishDeny: []string{"notifications.team.program.>"}},
			person(func(*native.TokenAnswer) {})},
		"a full member with no project": {natsgrant.Permissions{Publish: []string{"notifications.team.>", agents[0]}, PublishDeny: []string{"notifications.team.program.>"}},
			person(func(r *native.TokenAnswer) { r.Projects = nil })},
		"a limited member":                       {natsgrant.Permissions{}, person(func(r *native.TokenAnswer) { r.Member = native.TokenMemberLimited })},
		"a token that does not say who it is of": {natsgrant.Permissions{}, person(func(r *native.TokenAnswer) { r.Member = "" })},
		"read only":                              {natsgrant.Permissions{}, person(func(r *native.TokenAnswer) { r.ReadOnly = true })},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.rights, natsgrant.SessionSends(row.token))
		})
	}
}
