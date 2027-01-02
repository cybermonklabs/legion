package server_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

type groupMover struct {
	p         *programs
	group     string
	listeners []*programs
	agents    []*agent
	away      []*agent
	note      roles.Group
	openings  []opening

	replicasEndStops bool
}

type letter struct {
	role rolelease.Role
	at   uint64
	key  string
	item contracts.Envelope
}

func (m *groupMover) bringsBack(t *testing.T) {
	t.Helper()
	if len(m.away) == 0 {
		return
	}
	m.awaitNoteRead(t)
	for _, a := range m.away {
		a.listens(t)
	}
	m.away = nil
}

const (
	listenerLooks = 2 * time.Second
	replicaLooks  = 5 * time.Second
)

func (m *groupMover) awaitNote(t *testing.T) {
	t.Helper()
	written := time.Now()
	m.awaitNoteRead(t)
	seen := time.Now()
	testwait.Eventually(t, "each listener and each replica to end the long pause that it was in", func() bool {
		return time.Since(seen) >= listenerLooks && (!m.replicasEndStops || time.Since(written) >= replicaLooks)
	})
}

func (m *groupMover) awaitNoteRead(t *testing.T) {
	t.Helper()
	series := fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=%q} %d\n", m.group, m.note.Side, m.note.Number)
	for _, listener := range m.listeners {
		testwait.Until(t, listener.listener.URL+" to go by note "+strconv.FormatUint(m.note.Number, 10), func() (string, bool) {
			metrics := listener.metrics(t)
			return metrics, strings.Contains(metrics, series)
		})
	}
}

func (m *groupMover) role(t *testing.T, name string) rolelease.Role {
	t.Helper()
	claim, err := contracts.RoleClaimOf(name)
	require.NoError(t, err)
	role, err := rolelease.NewRole(claim.Project, claim.Role)
	require.NoError(t, err)
	return role
}

func holds(mail []letter, one letter) bool {
	return slices.ContainsFunc(mail, func(other letter) bool { return other.role == one.role && other.key == one.key })
}

func (m *groupMover) unreadInTheLog(t *testing.T, log []readMessage) []letter {
	t.Helper()
	floors := map[string]uint64{}
	for _, agent := range m.agents {
		floors[agent.identity] = agent.awaitConfirmed(t)
	}
	marks := map[string]bus.KeptRoleCursor{}
	for _, stored := range log {
		if role, is := strings.CutPrefix(stored.Subject, bus.KeptCursorPrefix); is {
			var mark bus.KeptRoleCursor
			require.NoError(t, json.Unmarshal(stored.Data, &mark), "%s", stored.Data)
			marks[role] = mark
		}
	}
	var mail []letter
	unread := map[string]bool{}
	for _, stored := range log {
		session, direct := strings.CutPrefix(stored.Subject, contracts.AgentTopicPrefix)
		lane, kept := strings.CutPrefix(stored.Subject, bus.KeptRoleSubjectPrefix)
		if !direct && !kept || stored.Header.Get(bus.RoleCopyHeader) != "" || m.isDone(t, stored) {
			continue
		}
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(stored.Data, &item), "%s: %s", stored.Subject, stored.Data)
		name, ofRole := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
		if !ofRole || name == servedRole {
			continue
		}
		item.DedupeKey = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
		one := letter{role: m.role(t, name), at: stored.at, key: item.DedupeKey, item: item}
		if !holds(mail, one) {
			mail = append(mail, one)
		}
		if kept && marks[lane].Standing(stored.at) != bus.KeptDone || direct && stored.at > floors[session] {
			unread[one.role.Key()+" "+one.key] = true
		}
	}
	return slices.DeleteFunc(mail, func(one letter) bool { return !unread[one.role.Key()+" "+one.key] })
}

func (m *groupMover) isDone(t *testing.T, stored readMessage) bool {
	t.Helper()
	place, err := stored.Metadata()
	require.NoError(t, err)
	return m.note.Place.Done(stored.at, place.Timestamp, stored.Header.Get(nats.MsgIdHdr))
}

func (m *groupMover) awaitNothingUnread(t *testing.T) {
	t.Helper()
	var left []string
	defer func() {
		if t.Failed() {
			t.Logf("unread in the log: %d messages, %q", len(left), left[:min(len(left), 10)])
		}
	}()
	testwait.Eventually(t, "the log to have no unread message of the group", func() bool {
		log := m.p.read(t, bus.Stream, "notifications.>", 1, func(_ *nats.Msg, _, behind uint64) bool { return behind == 0 })
		left = nil
		for _, one := range m.unreadInTheLog(t, log) {
			left = append(left, fmt.Sprintf("%s to %s, first at %d", one.item.PayloadSummary, one.role.Key(), one.at))
		}
		return len(left) == 0
	})
}

func (m *groupMover) unreadAtTheService(t *testing.T) []letter {
	t.Helper()
	got := map[string]bool{}
	for _, agent := range m.agents {
		for _, frame := range agent.mail() {
			got[frame.item.PayloadSummary] = true
		}
	}
	return testwait.Until(t, "the receipt of each message that an agent got", func() ([]letter, bool) {
		var stored [topology.RoleMailStreams][]readMessage
		var reads sync.WaitGroup
		for stream := range topology.RoleMailStreams {
			reads.Go(func() {
				stored[stream] = m.p.read(t, stream.Name(), stream.Prefix()+">", 1, func(_ *nats.Msg, _, behind uint64) bool { return behind == 0 })
			})
		}
		reads.Wait()
		var mail []letter
		for _, message := range slices.Concat(stored[:]...) {
			if contracts.IsRoleMailboxCutoff(message.Subject) {
				continue
			}
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(message.Data, &item), "%s: %s", message.Subject, message.Data)
			if got[item.PayloadSummary] {
				return nil, false
			}
			if name := strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix); name != servedRole {
				mail = append(mail, letter{role: m.role(t, name), at: message.at, key: item.DedupeKey, item: item})
			}
		}
		return mail, true
	})
}

func (p *programs) metrics(t *testing.T) string {
	t.Helper()
	status, body := p.call(t, nil, http.MethodGet, "/metrics", nil)
	require.Equal(t, http.StatusOK, status, "%s", body)
	return string(body)
}

func (p *programs) record(t *testing.T, bucket, key string) (*nats.RawStreamMsg, bool) {
	t.Helper()
	stored, err := p.stream.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, false
	}
	require.NoError(t, err)
	return stored, stored.Header.Get("KV-Operation") == ""
}

type readMessage struct {
	*nats.Msg
	at   uint64
	time time.Time
}

func (p *programs) read(t *testing.T, stream, subjects string, from uint64, last func(message *nats.Msg, at, behind uint64) bool) []readMessage {
	t.Helper()
	sub, err := p.stream.SubscribeSync(subjects, nats.BindStream(stream), nats.OrderedConsumer(), nats.StartSequence(max(from, 1)))
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	var read []readMessage
	if waits, err := sub.InitialConsumerPending(); err != nil || waits == 0 {
		require.NoError(t, err)
		return nil
	}
	for {
		message, err := sub.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		place, err := message.Metadata()
		require.NoError(t, err)
		read = append(read, readMessage{message, place.Sequence.Stream, place.Timestamp})
		if last(message, place.Sequence.Stream, place.NumPending) {
			slices.SortFunc(read, func(a, b readMessage) int { return cmp.Compare(a.at, b.at) })
			return read
		}
	}
}
