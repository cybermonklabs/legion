package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

var groupStores = []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}

func TestAListenerWithoutTheRecordsOfBothGroupsServesNoRoleUntilTheyAreBack(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	p.smallGroupHasMoved(t)
	holder, role := p.register(t, "epoch-1"), p.role(openProject)
	epoch := p.takes(t, holder, role)
	small, rest := p.group(t, bus.RoleGroupSmall), p.group(t, bus.RoleGroupRest)

	p.service.Terminate(t)
	p.service.WaitExit(t, "SIGTERM")
	p.stopListener(t)
	for _, bucket := range append([]string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleOutcomesBucket}, groupStores...) {
		rolestoretest.Delete(t, p.admin, "KV_"+bucket)
	}
	for stream := range topology.RoleMailStreams {
		rolestoretest.Delete(t, p.admin, stream.Name())
	}
	p.startListener(t)

	for _, role := range []string{role, p.role(openProject), servedRole} {
		p.nobodyServes(t, holder, role)
	}
	p.reaches(t, holder)

	rolestoretest.ProvisionMissing(t, p.cluster, p.admin)
	for _, bucket := range groupStores {
		rolestoretest.PutGroup(t, p.admin, bucket, bus.RoleGroupSmall, small)
		rolestoretest.PutGroup(t, p.admin, bucket, bus.RoleGroupRest, rest)
	}
	testwait.Until(t, "the listener to serve the role again", func() (string, bool) {
		status, body := p.lookup(t, role)
		return string(body), status == http.StatusOK
	})
	p.requireHolder(t, role, holder, epoch)
	p.getsMail(t, holder, role)
}

func TestAListenerWithoutTheRecordOfTheRestServesTheSmallGroupAlone(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	p.smallGroupHasMoved(t)
	holder, role := p.register(t, "epoch-1"), p.role(openProject)
	p.takes(t, holder, role)
	epoch := p.takes(t, holder, servedRole)

	p.stopListener(t)
	for _, bucket := range groupStores {
		require.NoError(t, p.stream.PurgeStream("KV_"+bucket, &nats.StreamPurgeRequest{Subject: "$KV." + bucket + "." + bus.RoleGroupRest}))
	}
	p.startListener(t)

	p.requireHolder(t, servedRole, holder, epoch)
	p.getsMail(t, holder, servedRole)
	p.nobodyServes(t, holder, role)
	p.reaches(t, holder)
}

// smallGroupHasMoved leaves the small group and its cutoff as a move to the role service does.
func (p *programs) smallGroupHasMoved(t *testing.T) {
	t.Helper()
	small := p.group(t, bus.RoleGroupSmall)
	require.Equal(t, roles.GroupService, small.Side)
	stop := small.Number + 2
	rolestoretest.Put(t, p.admin, bus.RoleClaimBucket, contracts.CutoffKey(contracts.CutoffSmall), contracts.CutoffValue(stop))
	small.Number = stop + 1
	for _, bucket := range groupStores {
		rolestoretest.PutGroup(t, p.admin, bucket, bus.RoleGroupSmall, small)
	}
}

func (p *programs) group(t *testing.T, key string) roles.Group {
	t.Helper()
	stored, err := p.stream.GetLastMsg("KV_"+bus.RoleGroupsBucket, "$KV."+bus.RoleGroupsBucket+"."+key)
	require.NoError(t, err)
	group, err := roles.DecodeGroup(key, stored.Data)
	require.NoError(t, err)
	return group
}

// nobodyServes does each act on role at a listener that cannot know who serves it.
func (p *programs) nobodyServes(t *testing.T, holder *session, role string) {
	t.Helper()
	last, item := p.lastSequence(t), messageOf(p.open)(t, role)
	for _, act := range []struct {
		name, code string
		do         func() (int, []byte)
	}{
		{"a claim", listenerwire.CodeRoleClaimNotWritten, func() (int, []byte) { return p.ask(t, holder, role) }},
		{"a send", listenerwire.CodeNotSent, func() (int, []byte) { return p.publish(t, p.open, item) }},
		{"a lookup", listenerwire.CodeBusUnanswered, func() (int, []byte) { return p.lookup(t, role) }},
		{"a release", listenerwire.CodeBusUnanswered, func() (int, []byte) { return p.release(t, holder, role) }},
	} {
		status, body := act.do()
		var refusal listenerwire.APIError
		require.NoError(t, json.Unmarshal(body, &refusal), "%s: %s", act.name, body)
		if status != http.StatusServiceUnavailable || refusal.Code != act.code {
			t.Errorf("%s for %s answered %d %s, want %q because nobody knows who serves it", act.name, role, status, body, act.code)
		}
	}
	for _, message := range p.storedAfter(t, last) {
		require.NotContains(t, string(message.Data), item.PayloadSummary, "the send was stored on %s", message.Subject)
	}
}

func (p *programs) getsMail(t *testing.T, holder *session, role string) {
	t.Helper()
	item := messageOf(p.open)(t, role)
	status, body := p.publish(t, p.open, item)
	require.Equal(t, http.StatusOK, status, "%s", body)
	p.receivesOnce(t, holder, item.PayloadSummary)
}

// reaches sends a message to the agent itself.
func (p *programs) reaches(t *testing.T, agent *session) {
	t.Helper()
	words := "words " + id.New()
	status, body := p.post(t, p.open, "/v1/messages/send", listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Source: "agent", SourceSession: p.open.identity, Message: words, IdempotencyKey: id.New()},
		TargetSession: agent.identity,
	})
	require.Equal(t, http.StatusOK, status, "%s", body)
	p.receivesOnce(t, agent, words)
}
