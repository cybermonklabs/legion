//go:build natslive

package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsgrant"
)

func createLog(t *testing.T, conn *nats.Conn, replicas int) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the log is made", func() bool {
		_, err := js.AddStream(&nats.StreamConfig{
			Name: native.SessionSendStream, Subjects: []string{"notifications.>"}, Replicas: replicas, Storage: nats.MemoryStorage, Duplicates: 72 * time.Hour,
		})
		return err == nil
	})
	return js
}

func wantLogHolds(t *testing.T, js nats.JetStreamContext, n uint64) {
	t.Helper()
	info, err := js.StreamInfo(native.SessionSendStream)
	if err != nil || info.State.Msgs != n {
		t.Errorf("the log holds %+v (%v), want %d messages", info, err, n)
	}
}

func liveStored(t *testing.T, m *nativeclient.OwnSend, err error) native.SessionSendOutcome {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the end of message "+m.ID(), m.Ended())
	wantSend(t, m, native.SessionSendStored, "", true, false)
	return m.Result().SessionSendOutcome
}

// Against three servers a message is stored once, its repeat is the same one, and one whose answer is lost goes out
// again under the same id and is stored once.
func TestOwnSend_ThreeServersStoreEachMessageOnce(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	js := createLog(t, admin, 3)
	hold := testnats.StartReplyHold(t, cluster.URLs()[0])
	r, hands := newRig(t), clocktest.New(testwait.Now())
	r.config.Rights, r.config.Clock = sendRights(t, "ACME"), hands
	r.config.Dial = nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{hold.URL()}, Session: mySession, Name: "host of " + t.Name()})
	r.start(t)

	m, err := r.SendToAgent(sender, toOther, secretText, named(1))
	if got := liveStored(t, m, err); got.Sequence != 1 || got.Repeat {
		t.Errorf("the first message is stored as %+v", got)
	}
	wantLogHolds(t, js, 1)
	m, err = r.SendToAgent(sender, toOther, secretText, named(1))
	if got := liveStored(t, m, err); got.Sequence != 1 || !got.Repeat {
		t.Errorf("the repeat is stored as %+v, want the first message", got)
	}
	wantLogHolds(t, js, 1)

	lost := hold.Hold(contracts.AgentTopicPrefix)
	m, err = r.SendToAgent(sender, toOther, secretText, named(2))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the answer that gets lost", lost.Withheld())
	hold.Release()
	wantLogHolds(t, js, 2)
	testwait.Eventually(t, "the message goes out again", func() bool {
		hands.Advance(time.Second)
		return isShut(m.Ended())
	})
	if got := liveStored(t, m, nil); got.Sequence != 2 || !got.Repeat {
		t.Errorf("the message whose answer was lost is stored as %+v, want a repeat of number 2", got)
	}
	wantLogHolds(t, js, 2)
	lines := slices.DeleteFunc(sendLines(t, r), func(line string) bool { return strings.HasSuffix(line, sendID(1)) })
	if want := []string{keptLine(2), storedLine(2)}; !slices.Equal(lines, want) {
		t.Errorf("the log says %q of the second message, want %q", lines, want)
	}
}

// Under the grant of a session a message to an agent is stored over the session's own reply address. A subject outside
// the grant ends its message alone, by the server's real words, and the role service's own error ends one to a role.
func TestOwnSend_TheGrantOfASessionCarriesAndRefuses(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	under, err := nativeclient.NewRights(mySession, sendScope("ACME"), testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	under.OwnSends = true
	grant := wireGrant(t, under.Context)
	grant.Publish.Allow = append(grant.Publish.Allow, slices.DeleteFunc(natsgrant.SessionSends(sendScope("ACME")).Publish, func(subject string) bool {
		return !strings.HasPrefix(subject, contracts.AgentTopicPrefix)
	})...)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js := createLog(t, admin, 1)
	if _, err := admin.Subscribe(native.RoleServicePrefix+native.RoleSendVerb+".>", func(asked *nats.Msg) {
		_ = asked.RespondMsg(&nats.Msg{Header: nats.Header{micro.ErrorHeader: {"no"}, micro.ErrorCodeHeader: {"403"}}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.config.Rights = under
	r.config.Dial = nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{server.URL()}, Session: mySession, Name: "host of " + t.Name()})
	r.start(t)

	m, err := r.SendToAgent(sender, toOther, secretText, named(1))
	liveStored(t, m, err)
	stored, err := js.GetMsg(native.SessionSendStream, 1)
	if err != nil || stored.Subject != "notifications.agent.ACME."+otherSession || !strings.Contains(string(stored.Data), secret) {
		t.Errorf("the log holds %+v (%v)", stored, err)
	}
	team, err := r.SendToTeam(sender, "notifications.team.builders", secretText, named(2))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the refusal of the message to a team", team.Ended())
	wantSend(t, team, native.SessionSendRefusedForGood, native.SessionSendRefusalOutsideGrant, true, false)
	role, err := r.SendToRole(sender, toReviewer, secretText, named(3))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the role service's refusal", role.Ended())
	wantSend(t, role, native.SessionSendRefusedForGood, native.SessionSendRefusalRoleService, true, false)
	m, err = r.SendToAgent(sender, toOther, secretText, named(4))
	liveStored(t, m, err)
	wantLogHolds(t, js, 2)
}
