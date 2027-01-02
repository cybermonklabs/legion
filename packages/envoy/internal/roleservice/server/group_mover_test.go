package server_test

import (
	"cmp"
	"encoding/base64"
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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// groupMover stands in for the program that moves a group of roles. It writes the same records in the same order, and
// copies every message in the stop, none ahead of it. It looks after the rest alone, and after one move at a time.
type groupMover struct {
	p         *programs
	listeners []*programs
	agents    []*agent
	away      []*agent
	roles     []string
	inFlight  func() int64
	note      roles.Group
	first     uint64
}

// letter is an unread role message. at is its place in the store that it leaves, and key the id that its sender gave it.
type letter struct {
	role rolelease.Role
	at   uint64
	from string
	key  string
	item contracts.Envelope
}

func (m *groupMover) moves(t *testing.T, goal roles.GroupSide) {
	t.Helper()
	m.note = m.p.group(t, bus.RoleGroupRest)
	from := m.note.Side
	m.note.Goal, m.note.StartedAt = goal, time.Now()
	m.writesNote(t)
	m.first = m.note.Number
	received := m.cutsOff(t, goal)
	m.awaitNote(t)

	m.note.Side, m.note.From = roles.GroupMoving, from
	m.writesNote(t)
	began := time.Now()
	left := m.cutsOff(t, from)
	var mail []letter
	var holders []rolelease.Lease
	if goal == roles.GroupService {
		mail = m.mailToTheService(t, m.note.Place.Number, left[len(left)-1].Number)
		holders = m.holdersToTheService(t)
		m.note.Place = left[len(left)-1]
	} else {
		m.awaitEveryCallToWait(t)
		testwait.Eventually(t, "the service to go by the note of the stop", func() bool { return time.Since(began) >= serviceLooks })
		place := received[0]
		mail, place.Void = m.mailToTheListeners(t)
		holders = m.holdersToTheListeners(t)
		m.note.Place = place
	}
	m.bringsBack(t)
	require.Equal(t, m.note.Number, m.p.group(t, bus.RoleGroupRest).Number, "the number of the stop that another program ended")
	m.note.Side, m.note.From = goal, ""
	m.writesNote(t)
	t.Logf("the stop on the way to the %s lasted %s, with %d messages and %d holders", goal, time.Since(began).Round(time.Millisecond), len(mail), len(holders))

	m.empties(t, from, mail, holders)
	m.note.Goal, m.note.StartedAt = "", time.Time{}
	m.writesNote(t)
}

// bringsBack lets the agents that were away listen again while no side gives out a message. The relay sends ahead of
// the answers, so an agent that came back later could get a newer message before one that it missed.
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

func (m *groupMover) writesNote(t *testing.T) {
	t.Helper()
	m.note.Number++
	for _, bucket := range groupStores {
		rolestoretest.PutGroup(t, m.p.admin, bucket, bus.RoleGroupRest, m.note)
	}
}

// cutsOff writes the cutoffs of one side, and returns where those in the listeners' log lie.
func (m *groupMover) cutsOff(t *testing.T, side roles.GroupSide) []rolelease.Place {
	t.Helper()
	value, key := contracts.CutoffValue(m.note.Number), contracts.CutoffKey(contracts.CutoffRest)
	if side == roles.GroupService {
		for stream := range topology.RoleMailStreams {
			for number := range uint64(topology.RoleMailStreams) {
				_, err := m.p.stream.Publish(contracts.RoleMailboxCutoffSubject(uint64(stream), contracts.CutoffRest, number, m.note.Number), value)
				require.NoError(t, err)
			}
		}
		for range rolestore.KeptValues {
			rolestoretest.Put(t, m.p.admin, bus.RoleLeasesBucket, key, value)
		}
		return nil
	}
	var places []rolelease.Place
	for number := range uint64(topology.RoleMailStreams) {
		stored, err := m.p.stream.Publish(contracts.KeptCutoffSubject(contracts.CutoffRest, number), value)
		require.NoError(t, err)
		cutoff, err := m.p.stream.GetMsg(bus.Stream, stored.Sequence)
		require.NoError(t, err)
		places = append(places, rolelease.Place{Number: stored.Sequence, At: cutoff.Time.Truncate(time.Millisecond)})
	}
	rolestoretest.Put(t, m.p.admin, bus.RoleClaimBucket, key, value)
	return places
}

// listenerLooks is how long a listener waits at the most before it reads the note again while no move is open. A look
// for a call shows it the note of a move and does not shorten that pause.
const listenerLooks = 2 * time.Second

// serviceLooks is how long the service goes by a note before it reads it again.
const serviceLooks = 10 * time.Second

// awaitNote returns once each listener goes by the newest note, and so reads the next one at its short pace.
func (m *groupMover) awaitNote(t *testing.T) {
	t.Helper()
	m.awaitNoteRead(t)
	seen := time.Now()
	testwait.Eventually(t, "each listener to end the long pause that it was in", func() bool { return time.Since(seen) >= listenerLooks })
}

func (m *groupMover) awaitNoteRead(t *testing.T) {
	t.Helper()
	series := fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=%q} %d\n", bus.RoleGroupRest, m.note.Side, m.note.Number)
	for _, listener := range m.listeners {
		testwait.Until(t, listener.listener.URL+" to go by note "+strconv.FormatUint(m.note.Number, 10), func() (string, bool) {
			metrics := listener.metrics(t)
			return metrics, strings.Contains(metrics, series)
		})
	}
}

// awaitEveryCallToWait returns once no call is or gets inside the role service, whose own writes do not hold to the
// cutoffs here.
func (m *groupMover) awaitEveryCallToWait(t *testing.T) {
	t.Helper()
	m.awaitNoteRead(t)
	testwait.Until(t, "every call for a role to wait for the end of the stop", func() (string, bool) {
		open, waiting := m.inFlight(), int64(0)
		for _, listener := range m.listeners {
			_, after, found := strings.Cut(listener.metrics(t), "\nenvoy_listener_role_calls_waiting ")
			require.True(t, found, "the listener does not say how many calls wait")
			value, _, _ := strings.Cut(after, "\n")
			count, err := strconv.ParseInt(value, 10, 64)
			require.NoError(t, err)
			waiting += count
		}
		return fmt.Sprintf("%d of %d calls wait", waiting, open), waiting == open
	})
}

func (m *groupMover) role(t *testing.T, name string) rolelease.Role {
	t.Helper()
	claim, err := contracts.RoleClaimOf(name)
	require.NoError(t, err)
	role, err := rolelease.NewRole(claim.Project, claim.Role)
	require.NoError(t, err)
	return role
}

func (m *groupMover) mailToTheService(t *testing.T, after, through uint64) []letter {
	t.Helper()
	log := m.p.read(t, bus.Stream, "notifications.>", after+1, func(message *nats.Msg, at uint64, _ uint64) bool { return at >= through })
	mail := m.unreadInTheLog(t, log)
	var subjects []string
	for _, one := range mail {
		sender := rolelease.Sender{Kind: rolelease.CallerSession, Session: one.item.SourceSession}
		record, err := rolelease.NewCopy(rolelease.Message{
			To: one.role, Public: func(string) rolelease.Answer { return rolelease.No }, From: sender, ID: one.key, Origin: one.item.Topic,
			Mentions: rolelease.Mentions{Projects: []string{one.role.Project}, Placed: true}, NoticeID: id.New(), NoticeEventID: id.New(),
		})
		require.NoError(t, err)
		record.Move = m.first
		text, err := rolelease.EncodeCopy(record)
		require.NoError(t, err)
		body, err := json.Marshal(one.item)
		require.NoError(t, err)
		mailbox, _ := strings.CutPrefix(one.role.Mailbox(), native.RoleMailboxPrefix)
		subject := topology.RoleMailStreamOf(one.role.Project, one.role.Name).Prefix() + mailbox + "." + m.copyID(one)
		subjects = append(subjects, subject)
		_, err = m.p.stream.PublishMsgAsync(&nats.Msg{Subject: subject, Data: body, Header: nats.Header{
			nats.ExpectedLastSubjSeqHdr: {"0"}, "Envoy-Role-Record": {base64.StdEncoding.EncodeToString(text)},
		}})
		require.NoError(t, err)
	}
	m.awaitStored(t)
	still := m.unreadInTheLog(t, log)
	for i, one := range mail {
		if !holds(still, one) {
			require.NoError(t, m.p.stream.PurgeStream(mailStreamOf(subjects[i]), &nats.StreamPurgeRequest{Subject: subjects[i]}))
		}
	}
	return still
}

// copyID is a name of its own for each copy that a move writes.
func (m *groupMover) copyID(one letter) string {
	sender := rolelease.Sender{Kind: rolelease.CallerSession, Session: one.item.SourceSession}
	return rolelease.CopyID(sender, fmt.Sprintf("%s in move %d", one.key, m.first), one.role)
}

func holds(mail []letter, one letter) bool {
	return slices.ContainsFunc(mail, func(other letter) bool { return other.role == one.role && other.key == one.key })
}

func mailStreamOf(subject string) string {
	number, _, _ := strings.Cut(strings.TrimPrefix(subject, native.RoleMailboxPrefix), ".")
	return "ENVOY_ROLE_MAILBOXES_" + number
}

func (m *groupMover) awaitStored(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the copies of a move to be stored", m.p.stream.PublishAsyncComplete())
	require.Zero(t, m.p.stream.PublishAsyncPending())
}

// unreadInTheLog are the role messages that no holder has confirmed, each once, in the order in which they were first
// stored. It waits for the confirmation of each message that an agent got before the stop.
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

// isDone says whether an earlier move has carried a message over.
func (m *groupMover) isDone(t *testing.T, stored readMessage) bool {
	t.Helper()
	place, err := stored.Metadata()
	require.NoError(t, err)
	return m.note.Place.Done(stored.at, place.Timestamp, stored.Header.Get(nats.MsgIdHdr))
}

// awaitNothingUnread returns once the log has no message of the group that a listener would still give out.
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

func (m *groupMover) mailToTheListeners(t *testing.T) (mail []letter, void []string) {
	t.Helper()
	mail = m.unreadAtTheService(t)
	for _, one := range mail {
		body, err := json.Marshal(one.item)
		require.NoError(t, err)
		_, err = m.p.stream.PublishMsgAsync(&nats.Msg{Subject: bus.KeptRoleSubject(one.role.Key()), Data: body, Header: nats.Header{
			nats.MsgIdHdr: {m.copyID(one)}, native.RoleMoveHeader: {strconv.FormatUint(m.first, 10)}, native.HeaderOriginSubject: {one.item.Topic},
			bus.KeptSinceHeader: {strconv.FormatInt(time.Now().UnixMilli(), 10)},
		}})
		require.NoError(t, err)
	}
	m.awaitStored(t)
	still := m.unreadAtTheService(t)
	for _, one := range mail {
		if !holds(still, one) {
			void = append(void, m.copyID(one))
		}
	}
	return still, void
}

// unreadAtTheService are the copies in the mailboxes, in the order of each mailbox. It waits for the receipt of each
// message that an agent got before the stop.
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
				mail = append(mail, letter{role: m.role(t, name), at: message.at, from: message.Subject, key: item.DedupeKey, item: item})
			}
		}
		return mail, true
	})
}

// holdersToTheService copies each claim into a lease, and returns the leases.
func (m *groupMover) holdersToTheService(t *testing.T) []rolelease.Lease {
	t.Helper()
	var holders []rolelease.Lease
	for _, name := range m.roles {
		role := m.role(t, name)
		stored, found := m.p.record(t, bus.RoleClaimBucket, role.Key())
		if !found {
			continue
		}
		claim, err := store.DecodeRoleClaim(stored.Data)
		require.NoError(t, err)
		lease := rolelease.Lease{Role: role, Epoch: claim.HolderEpoch(), Holder: &rolelease.Holder{
			Session: claim.HolderSessionID, Process: claim.ClientInstanceID, ClaimedAt: time.UnixMilli(claim.ClaimedAt),
		}}
		for _, agent := range m.agents {
			if agent.identity == claim.HolderSessionID {
				lease.Holder.Principal = roleservice.PrincipalOf(agent.scope)
				lease.Holder.Sees = rolelease.Visibility{Known: true, Projects: agent.scope.Projects}
			}
		}
		m.writesLease(t, lease)
		holders = append(holders, lease)
	}
	return holders
}

func (m *groupMover) writesLease(t *testing.T, lease rolelease.Lease) {
	t.Helper()
	value, err := rolelease.EncodeLease(lease)
	require.NoError(t, err)
	rolestoretest.Put(t, m.p.admin, bus.RoleLeasesBucket, lease.Role.Key(), value)
}

func (m *groupMover) holdersToTheListeners(t *testing.T) []rolelease.Lease {
	t.Helper()
	var holders []rolelease.Lease
	for _, name := range m.roles {
		role := m.role(t, name)
		stored, found := m.p.record(t, bus.RoleLeasesBucket, role.Key())
		if !found {
			continue
		}
		lease, err := rolelease.DecodeLease(role, stored.Data)
		require.NoError(t, err)
		if lease.Holder == nil {
			continue
		}
		claim, err := json.Marshal(store.RoleClaim{
			HolderSessionID: lease.Holder.Session, ClaimedAt: lease.Holder.ClaimedAt.UnixMilli(), ClientInstanceID: lease.Holder.Process,
			GrantID: strconv.FormatUint(lease.Epoch, 10) + "-" + id.New(), RenewedAt: time.Now().UnixMilli(), RenewedWithoutProcess: lease.Holder.Process == "",
		})
		require.NoError(t, err)
		rolestoretest.Put(t, m.p.admin, bus.RoleClaimBucket, role.Key(), claim)
		holders = append(holders, lease)
	}
	return holders
}

// empties leaves no holder and no unread message on the side that the group has left.
func (m *groupMover) empties(t *testing.T, side roles.GroupSide, mail []letter, holders []rolelease.Lease) {
	t.Helper()
	if side == roles.GroupService {
		for _, lease := range holders {
			m.writesLease(t, rolelease.Lease{Role: lease.Role, Epoch: lease.Epoch, GapAt: lease.GapAt, ReleasedAt: time.Now()})
		}
		for _, one := range mail {
			require.NoError(t, m.p.stream.PurgeStream(mailStreamOf(one.from), &nats.StreamPurgeRequest{Subject: one.from}))
		}
		return
	}
	for _, lease := range holders {
		_, err := m.p.stream.PublishMsg(&nats.Msg{Subject: "$KV." + bus.RoleClaimBucket + "." + lease.Role.Key(), Header: nats.Header{
			"KV-Operation": {"DEL"}, "Envoy-Holder-Epoch": {strconv.FormatUint(lease.Epoch, 10)},
		}})
		require.NoError(t, err)
	}
	mark, err := json.Marshal(bus.KeptRoleCursor{Kept: m.note.Place.Number})
	require.NoError(t, err)
	for _, name := range m.roles {
		key := m.role(t, name).Key()
		switch _, err := m.p.stream.GetLastMsg(bus.Stream, bus.KeptRoleSubject(key)); {
		case errors.Is(err, nats.ErrMsgNotFound):
			continue
		default:
			require.NoError(t, err)
		}
		_, err := m.p.stream.Publish(bus.KeptRoleCursorSubject(key), mark)
		require.NoError(t, err)
	}
}

func (p *programs) metrics(t *testing.T) string {
	t.Helper()
	status, body := p.call(t, nil, http.MethodGet, "/metrics", nil)
	require.Equal(t, http.StatusOK, status, "%s", body)
	return string(body)
}

// record is the newest value of a key, if it is no mark of a delete.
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

// read reads a stream from a sequence on, up to the message that is the last one by its sequence or by how many lie behind it.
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
		read = append(read, readMessage{message, place.Sequence.Stream, place.Timestamp.Truncate(time.Millisecond)})
		if last(message, place.Sequence.Stream, place.NumPending) {
			slices.SortFunc(read, func(a, b readMessage) int { return cmp.Compare(a.at, b.at) })
			return read
		}
	}
}
