package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// TestARunningSessionHasItsRoleBackAfterALossOfTheLeases has a session that only sends heartbeats, each with the
// epochs from before the loss, as a client does that knows no role service.
func TestARunningSessionHasItsRoleBackAfterALossOfTheLeases(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	running, other := p.newAgent(t, "ses_running"), p.newAgent(t, "ses_other")
	own, taken, freed := p.role(openProject), p.role(openProject), p.role(openProject)
	before := map[string]uint64{}
	for _, role := range []string{own, taken, freed} {
		before[role] = p.takes(t, running.session, role)
	}
	running.role = own
	given, lostBefore := p.role(openProject), p.role(openProject)
	p.takes(t, running.session, given)
	status, body := p.release(t, running.session, given)
	require.Equal(t, http.StatusOK, status, "%s", body)
	p.takes(t, running.session, lostBefore)
	p.takes(t, other.session, lostBefore)
	p.beatsWith(t, running.session, before)
	status, body = p.heartbeat(t, running.session)
	require.Equal(t, http.StatusOK, status, "%s", body)
	named := rolesNamed(t, body)
	require.NotContains(t, named, given, "a role that the session gave back before the loss")

	rolestoretest.Lose(t, p.cluster, p.admin, "KV_"+bus.RoleLeasesBucket)
	nothingClaimed := func(when string) {
		t.Helper()
		for range 3 {
			p.beatsWith(t, running.session, before)
		}
		for role := range before {
			require.Nil(t, p.leaseOf(t, role), "a lease of %s %s", role, when)
		}
	}
	nothingClaimed("without a noted loss")
	p.notesLoss(t, time.Now().Add(-73*time.Hour))
	testwait.Until(t, "the service to know of no holder of "+own, func() (native.RoleLeaseRead, bool) {
		read := p.daemon.asks(t, own)
		return read, read.Result == native.LeaseResultNoLease
	})
	nothingClaimed("73 hours after the noted loss")

	p.notesLoss(t, time.Now().Add(-31*time.Second))
	for _, role := range []string{taken, freed} {
		p.takes(t, other.session, role)
	}
	status, body = p.release(t, other.session, freed)
	require.Equal(t, http.StatusOK, status, "%s", body)

	back := testwait.Until(t, "the running session to have its role back", func() (*rolelease.Lease, bool) {
		p.beatsWith(t, running.session, before)
		lease := p.leaseOf(t, own)
		return lease, lease != nil && lease.Holder != nil && lease.Holder.Session == running.identity
	})
	require.Greater(t, back.Epoch, before[own], "the epoch after the loss")
	for range 3 {
		p.beatsWith(t, running.session, before)
	}
	p.requireHolder(t, own, running.session, back.Epoch)
	require.Equal(t, other.identity, p.leaseOf(t, taken).Holder.Session, "the holder of the role that another session took after the loss")
	require.Nil(t, p.leaseOf(t, freed).Holder, "the holder of the role that another session took and gave back after the loss")
	require.Nil(t, p.leaseOf(t, given), "a lease of the role that the session gave back before the loss")
	require.Nil(t, p.leaseOf(t, lostBefore), "a lease of the role that another session had taken before the loss")

	item := messageOf(p.open)(t, own)
	status, body = p.publish(t, p.open, item)
	require.Equal(t, http.StatusOK, status, "%s", body)
	testwait.Until(t, "the running session to get a message to its role", func() (string, bool) {
		got := running.heardSoFar()
		return got, strings.Contains(got, item.PayloadSummary)
	})
}

func (p *programs) beatsWith(t *testing.T, s *session, epochs map[string]uint64) {
	t.Helper()
	request := registration(s)
	request.HolderEpochs = epochs
	status, body := p.post(t, s, "/v1/interests/subscribe", request)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var answer listenerwire.SubscribeResponse
	require.NoError(t, json.Unmarshal(body, &answer))
	for _, refusal := range answer.RoleRefusals {
		lease := p.leaseOf(t, refusal.Role)
		require.True(t, lease != nil && (lease.Holder == nil || lease.Holder.Session != s.identity),
			"a heartbeat says that %s lost %s, and its lease is %+v", s.identity, refusal.Role, lease)
	}
}

func (p *programs) leaseOf(t *testing.T, name string) *rolelease.Lease {
	t.Helper()
	claim, err := contracts.RoleClaimOf(name)
	require.NoError(t, err)
	role, err := rolelease.NewRole(claim.Project, claim.Role)
	require.NoError(t, err)
	stored, found := p.record(t, bus.RoleLeasesBucket, role.Key())
	if !found {
		return nil
	}
	lease, err := rolelease.DecodeLease(role, stored.Data)
	require.NoError(t, err)
	return &lease
}

func (p *programs) notesLoss(t *testing.T, at time.Time) {
	t.Helper()
	rolestoretest.Serve(t, p.admin, roles.Group{Side: roles.GroupListener}, roles.Group{Side: roles.GroupService, LeasesLostAt: at.Truncate(time.Millisecond)})
	stored, found := p.record(t, bus.RoleGroupsBucket, bus.RoleGroupRest)
	require.True(t, found)
	group, err := roles.DecodeGroup(bus.RoleGroupRest, stored.Data)
	require.NoError(t, err)
	series := fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=%q} %d\n", bus.RoleGroupRest, roles.GroupService, group.Number)
	testwait.Until(t, "the listener to read of the loss", func() (string, bool) {
		metrics := p.metrics(t)
		return metrics, strings.Contains(metrics, series)
	})
}
