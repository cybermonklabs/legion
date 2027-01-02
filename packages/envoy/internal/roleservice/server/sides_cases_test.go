package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	everyMailbox         = "notifications.envoy.mailbox.role.>"
	listenersConnection  = " role-rules="
	roleStoresConnection = "envoy-role-service-stores"
)

func TestTheBuiltProgramsFollowWhoServesARole(t *testing.T) {
	t.Parallel()
	p, holder := startSides(t)

	t.Run("listener", func(t *testing.T) { p.eachActOnce(t, holder, false) })
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	t.Run("service", func(t *testing.T) { p.eachActOnce(t, holder, true) })

	role := p.role(openProject)
	epoch := p.takes(t, holder, role)
	goOn := rolestoretest.Stop(t, p.admin, roles.Group{Side: roles.GroupListener}, roles.Group{Side: roles.GroupMoving, From: roles.GroupService, StartedAt: time.Now()})
	p.awaitSide(t, roles.GroupMoving)
	t.Run("moving", func(t *testing.T) { p.nothingMoves(t, holder, role) })
	goOn()
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	p.requireHolder(t, role, holder, epoch)
}

func TestTheBuiltProgramsServeARoleAfterAStopOfTheListenersServer(t *testing.T) {
	t.Parallel()
	actsAfterAStop(t, listenersConnection)
}

func TestTheBuiltProgramsServeARoleAfterAStopOfTheRoleServicesServer(t *testing.T) {
	t.Parallel()
	actsAfterAStop(t, roleStoresConnection)
}

func startSides(t *testing.T) (*programs, *session) {
	t.Helper()
	p := startProgramsOn(t, hubServers, func(servers []string) string { return strings.Join(servers, ",") })
	p.awaitEveryCopy(t)
	return p, p.register(t, "epoch-1")
}

func actsAfterAStop(t *testing.T, connection string) {
	t.Helper()
	p, holder := startSides(t)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	role := p.role(openProject)
	epoch := p.takes(t, holder, role)
	p.eachActAfterAStop(t, holder, connection)
	p.requireHolder(t, role, holder, epoch)
}

// leaveTo gives every role to the side of group, and returns once the listener and the role service act on it.
func (p *programs) leaveTo(t *testing.T, group roles.Group) {
	t.Helper()
	rolestoretest.Serve(t, p.admin, roles.Group{Side: roles.GroupListener}, group)
	p.awaitSide(t, group.Side)
	free := p.role(openProject)
	testwait.Until(t, "the serving side to say that nobody holds "+free, func() (string, bool) {
		status, body := p.lookup(t, free)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusNotFound
	})
}

func (p *programs) awaitSide(t *testing.T, side roles.GroupSide) {
	t.Helper()
	series := fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=%q} ", bus.RoleGroupRest, side)
	testwait.Until(t, "the listener to read that the roles are on "+string(side), func() (string, bool) {
		_, metrics := p.call(t, nil, http.MethodGet, "/metrics", nil)
		return string(metrics), strings.Contains(string(metrics), series)
	})
}

func (p *programs) eachActOnce(t *testing.T, holder *session, service bool) {
	role, held := p.role(openProject), p.heldRoles(t, holder)
	with := slices.Sorted(slices.Values(append(slices.Clone(held), role)))

	epoch := p.takes(t, holder, role)
	require.Equal(t, !service, p.written(t, bus.RoleClaimBucket, role) != 0, "a claim at the listener")
	require.Equal(t, service, p.written(t, bus.RoleLeasesBucket, role) != 0, "a lease at the role service")

	claimed := p.written(t, bus.RoleClaimBucket, role)
	status, body := p.heartbeat(t, holder)
	require.Equal(t, http.StatusOK, status, "%s", body)
	require.Equal(t, with, rolesNamed(t, body), "the roles that a heartbeat names")
	if service {
		require.Equal(t, claimed, p.written(t, bus.RoleClaimBucket, role), "the heartbeat wrote a claim at the listener")
	}

	mail, item := p.mailboxes(t), messageOf(p.open)(t, role)
	status, body = p.publish(t, p.open, item)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var sent listenerwire.PublishResponse
	require.NoError(t, json.Unmarshal(body, &sent))
	require.Equal(t, holder.identity, sent.Holder, "%s", body)
	require.False(t, sent.Kept, "%s", body)
	if service {
		p.requireMail(t, mail, holder, item)
		p.receivesOnce(t, holder, item.PayloadSummary)
	} else {
		require.Equal(t, sent.EventID, p.receivesOnce(t, holder, item.PayloadSummary).EventID)
		count, _, err := mail.Pending()
		require.NoError(t, err)
		require.Zero(t, count, "the messages in the role service's mailboxes after a send at the listener")
	}

	p.requireHolder(t, role, holder, epoch)
	require.Equal(t, with, p.heldRoles(t, holder), "the list of the session's roles")

	status, body = p.release(t, holder, role)
	require.Equal(t, http.StatusOK, status, "%s", body)
	require.Contains(t, string(body), contracts.RoleTopicPrefix+role)
	status, body = p.lookup(t, role)
	require.Equal(t, http.StatusNotFound, status, "%s", body)
	require.Equal(t, held, p.heldRoles(t, holder), "the list after the release")
}

// nothingMoves does each act on a role that holder holds while its group leaves the role service.
func (p *programs) nothingMoves(t *testing.T, holder *session, role string) {
	type records struct{ claim, lease uint64 }
	now := func() records {
		return records{p.written(t, bus.RoleClaimBucket, role), p.written(t, bus.RoleLeasesBucket, role)}
	}
	before, last := now(), p.lastSequence(t)
	mail, item := p.mailboxes(t), messageOf(p.open)(t, role)
	type answer struct {
		status int
		body   []byte
	}
	acts := []struct {
		name, code string
		do         func() (int, []byte)
	}{
		{"a claim", listenerwire.CodeRoleClaimNotWritten, func() (int, []byte) { return p.ask(t, holder, role) }},
		{"a send", listenerwire.CodeNotSent, func() (int, []byte) { return p.publish(t, p.open, item) }},
		{"a lookup", listenerwire.CodeBusUnanswered, func() (int, []byte) { return p.lookup(t, role) }},
		{"a release", listenerwire.CodeBusUnanswered, func() (int, []byte) { return p.release(t, holder, role) }},
	}
	answers := make([]answer, len(acts))
	var asked sync.WaitGroup
	for i, act := range acts {
		asked.Go(func() { answers[i].status, answers[i].body = act.do() })
	}
	asked.Wait()
	if t.Failed() {
		return
	}
	for i, act := range acts {
		status, body := answers[i].status, answers[i].body
		var refusal listenerwire.APIError
		require.NoError(t, json.Unmarshal(body, &refusal), "%s: %s", act.name, body)
		if status != http.StatusServiceUnavailable || refusal.Code != act.code || !strings.Contains(refusal.Error, "is moving between the listener and the role service") {
			t.Errorf("%s answered %d %s, want %q because the role moves", act.name, status, body, act.code)
		}
	}
	require.Equal(t, before, now(), "the claim and the lease of a role that moves")
	for _, message := range p.storedAfter(t, last) {
		require.NotContains(t, string(message.Data), item.PayloadSummary, "a send to a role that moves was stored on %s", message.Subject)
	}
	count, _, err := mail.Pending()
	require.NoError(t, err)
	require.Zero(t, count, "the messages in the role service's mailboxes after a send to a role that moves")

	status, body := p.heartbeat(t, holder)
	require.Equal(t, http.StatusOK, status, "%s", body)
	require.Contains(t, rolesNamed(t, body), role, "the roles that a heartbeat names")
	require.Contains(t, p.heldRoles(t, holder), role, "the list of the session's roles")
	require.Equal(t, before, now(), "the claim and the lease after a heartbeat")
}

// eachActAfterAStop stops the server that the named connection is on, and repeats each act from before the stop
// until it succeeds after it, so that each of them meets the outage.
func (p *programs) eachActAfterAStop(t *testing.T, holder *session, connection string) {
	taken, held, given := p.role(openProject), p.role(openProject), p.role(openProject)
	epoch := p.takes(t, holder, held)
	p.takes(t, holder, given)
	at := p.serverOf(t, connection)
	p.administer(t, (at+1)%len(p.cluster.Servers))
	mail, item := p.mailboxes(t), messageOf(p.open)(t, held)

	answers := make(map[string][]byte)
	var stopped atomic.Bool
	var mu sync.Mutex
	var acts sync.WaitGroup
	for name, do := range map[string]func() (int, []byte){
		"claim":     func() (int, []byte) { return p.ask(t, holder, taken) },
		"heartbeat": func() (int, []byte) { return p.heartbeat(t, holder) },
		"send":      func() (int, []byte) { return p.publish(t, p.open, item) },
		"lookup":    func() (int, []byte) { return p.lookup(t, held) },
		"list":      func() (int, []byte) { return p.list(t, holder) },
		"release":   func() (int, []byte) { return p.release(t, holder, given) },
	} {
		acts.Go(func() {
			answer := p.untilDone(t, holder, name, &stopped, do)
			mu.Lock()
			defer mu.Unlock()
			answers[name] = answer
		})
	}
	p.cluster.Servers[at].Stop(t)
	stopped.Store(true)
	acts.Wait()
	if t.Failed() {
		return
	}
	require.NotEqual(t, at, p.serverOf(t, connection), "the server of the connection after the stop")

	var claim listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal(answers["claim"], &claim))
	p.requireHolder(t, taken, holder, claim.HolderEpoch)
	require.Subset(t, rolesNamed(t, answers["heartbeat"]), []string{held}, "the roles that the heartbeat names")
	p.requireMail(t, mail, holder, item)
	var found listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal(answers["lookup"], &found))
	require.Equal(t, holder.identity, found.Holder, "%s", answers["lookup"])
	require.Equal(t, epoch, found.HolderEpoch, "%s", answers["lookup"])
	require.Subset(t, rolesListed(t, answers["list"]), []string{held}, "the list of the session's roles")
	status, body := p.lookup(t, given)
	require.Equal(t, http.StatusNotFound, status, "%s", body)
	now := p.heldRoles(t, holder)
	require.Subset(t, now, []string{held, taken}, "the list once every act succeeded")
	require.NotContains(t, now, given, "the list once every act succeeded")
}

// awaitEveryCopy returns once each stream that a program uses, and each consumer of it, has a current copy on each of its
// servers. Without the consumers, the next server could stop while one of them has a single current copy left. Nobody
// answers for it then.
func (p *programs) awaitEveryCopy(t *testing.T) {
	t.Helper()
	for _, stream := range p.names(t, "STREAM.NAMES") {
		if stream != bustest.MarkerStream {
			testnats.AwaitStreamCopies(t, p.stream, stream, len(p.cluster.Servers))
			for _, consumer := range p.names(t, "CONSUMER.NAMES."+stream) {
				p.awaitCopiesOfConsumer(t, stream, consumer)
			}
		}
	}
}

// names asks again each second. The answer to a request can be lost with a server that stops.
func (p *programs) names(t *testing.T, list string) []string {
	t.Helper()
	return testwait.Until(t, "the answer to "+list, func() ([]string, bool) {
		var page struct {
			Error              *nats.APIError
			Total              int
			Streams, Consumers []string
		}
		answer, err := p.admin.Request("$JS.API."+list, nil, time.Second)
		if err != nil || json.Unmarshal(answer.Data, &page) != nil || page.Error != nil {
			return nil, false
		}
		names := append(page.Streams, page.Consumers...)
		return names, len(names) == page.Total
	})
}

func (p *programs) awaitCopiesOfConsumer(t *testing.T, stream, consumer string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("each copy of the consumer %s of %s to be current", consumer, stream), func() (string, bool) {
		info, err := p.stream.ConsumerInfo(stream, consumer, nats.MaxWait(time.Second))
		switch {
		case errors.Is(err, nats.ErrConsumerNotFound):
			return "", true
		case err != nil:
			return err.Error(), false
		}
		behind := slices.ContainsFunc(info.Cluster.Replicas, func(r *nats.PeerInfo) bool { return r.Offline || !r.Current })
		return fmt.Sprintf("leader %q, a copy is behind: %t", info.Cluster.Leader, behind), info.Cluster.Leader != "" && !behind
	})
}

// untilDone repeats an act until it succeeds after the stop. Each answer before that is a success or "try again".
// A heartbeat goes with each refusal, since a session that is not heard for a while no longer counts as live.
func (p *programs) untilDone(t *testing.T, holder *session, name string, stopped *atomic.Bool, do func() (int, []byte)) []byte {
	t.Helper()
	tries, refused, heard, began := 0, 0, map[string]int{}, time.Now()
	answer := testwait.Until(t, "the "+name+" to succeed after a server stopped", func() (string, bool) {
		after := stopped.Load()
		status, body := do()
		tries++
		switch status {
		case http.StatusOK:
			return string(body), after
		case http.StatusServiceUnavailable:
			refused++
			heard[string(body)]++
			if beat, said := p.heartbeat(t, holder); beat != http.StatusOK && beat != http.StatusServiceUnavailable {
				t.Errorf("the heartbeat beside a %s answered %d %s", name, beat, said)
			}
			return string(body), false
		}
		t.Errorf("the %s answered %d %s after %s, want it done or \"try again\"", name, status, body, time.Since(began).Round(time.Millisecond))
		return string(body), true
	})
	t.Logf("the %s was tried %d times, heard \"try again\" %d times, and was done after %s: %v", name, tries, refused, time.Since(began).Round(time.Millisecond), heard)
	return []byte(answer)
}

// administer has the test speak to another server, one that it does not stop.
func (p *programs) administer(t *testing.T, server int) {
	t.Helper()
	admin, err := testnats.ConnectSeed(t, p.cluster.Servers[server].URL(), p.adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	p.admin = admin
	p.stream, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
}

func (p *programs) serverOf(t *testing.T, connection string) int {
	t.Helper()
	return testwait.Until(t, "one server to have the connection "+connection, func() (int, bool) {
		found := []int{}
		for i, server := range p.cluster.Servers {
			list, err := server.Connz()
			if err != nil {
				continue
			}
			for _, one := range list.Conns {
				if strings.Contains(one.Name, connection) {
					found = append(found, i)
				}
			}
		}
		if len(found) != 1 {
			return -1, false
		}
		return found[0], true
	})
}

func (p *programs) mailboxes(t *testing.T) *nats.Subscription {
	t.Helper()
	mail, err := p.admin.SubscribeSync(everyMailbox)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mail.Unsubscribe() })
	require.NoError(t, p.admin.FlushWithContext(testnats.Context(t)))
	return mail
}

func (p *programs) requireMail(t *testing.T, mail *nats.Subscription, holder *session, item contracts.Envelope) {
	t.Helper()
	stored, err := mail.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Contains(t, string(stored.Data), item.PayloadSummary)
	testwait.Eventually(t, "the listener to store the message for "+holder.identity, func() bool {
		return len(p.stored(t, item.PayloadSummary, "."+holder.identity)) > 0
	})
	for _, message := range p.storedAfter(t, 0) {
		if strings.Contains(string(message.Data), item.PayloadSummary) {
			require.NotEmpty(t, message.Header.Get(bus.RoleCopyHeader), "a send to the role service is in the listener's lane %s", message.Subject)
		}
	}
}

func (p *programs) requireHolder(t *testing.T, role string, holder *session, epoch uint64) {
	t.Helper()
	status, body := p.lookup(t, role)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var found listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal(body, &found))
	require.Equal(t, holder.identity, found.Holder, "%s", body)
	require.Equal(t, epoch, found.HolderEpoch, "%s", body)
}

func (p *programs) ask(t *testing.T, s *session, role string) (int, []byte) {
	t.Helper()
	return p.post(t, s, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: s.identity, Role: role, ClientInstanceID: s.process})
}

func (p *programs) lookup(t *testing.T, role string) (int, []byte) {
	t.Helper()
	return p.call(t, p.open, http.MethodGet, "/v1/roles/"+role, nil)
}

func (p *programs) list(t *testing.T, s *session) (int, []byte) {
	t.Helper()
	return p.call(t, s, http.MethodGet, "/v1/sessions?ids="+s.identity, nil)
}

func (p *programs) release(t *testing.T, s *session, role string) (int, []byte) {
	t.Helper()
	return p.post(t, s, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
		SessionID: s.identity, Topics: []string{contracts.RoleTopicPrefix + role}, ClientInstanceID: s.process,
	})
}

func (p *programs) heartbeat(t *testing.T, s *session) (int, []byte) {
	t.Helper()
	return p.post(t, s, "/v1/interests/subscribe", registration(s))
}

func rolesNamed(t *testing.T, heartbeat []byte) []string {
	t.Helper()
	var row struct{ Topics []string }
	require.NoError(t, json.Unmarshal(heartbeat, &row))
	named := []string{}
	for _, topic := range row.Topics {
		if role, is := strings.CutPrefix(topic, contracts.RoleTopicPrefix); is {
			named = append(named, role)
		}
	}
	return slices.Sorted(slices.Values(named))
}

func rolesListed(t *testing.T, list []byte) []string {
	t.Helper()
	var rows []listenerwire.SessionInfo
	require.NoError(t, json.Unmarshal(list, &rows), "%s", list)
	require.Len(t, rows, 1, "%s", list)
	return slices.Sorted(slices.Values(rows[0].Roles))
}

// heldRoles is the list of the roles that s holds. It can be an error while the two sides read a new record.
func (p *programs) heldRoles(t *testing.T, s *session) []string {
	t.Helper()
	return rolesListed(t, []byte(testwait.Until(t, "the list of the roles of "+s.identity, func() (string, bool) {
		status, body := p.list(t, s)
		if status != http.StatusOK && status != http.StatusServiceUnavailable {
			t.Fatalf("the list answered %d %s", status, body)
		}
		return string(body), status == http.StatusOK
	})))
}

func (p *programs) takes(t *testing.T, s *session, role string) uint64 {
	t.Helper()
	status, body := p.ask(t, s, role)
	require.Equal(t, http.StatusOK, status, "%s", body)
	var claim listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal(body, &claim))
	require.NotZero(t, claim.HolderEpoch, "%s", body)
	return claim.HolderEpoch
}

// written is the revision of the record of role in bucket, 0 where it has none.
func (p *programs) written(t *testing.T, bucket, role string) uint64 {
	t.Helper()
	message, err := p.stream.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+role)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0
	}
	require.NoError(t, err)
	return message.Sequence
}
