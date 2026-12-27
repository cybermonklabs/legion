//go:build onemachine

package singlenodetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	roleProject        = "SETUP"
	hiddenProject      = "HIDDEN"
	roleServiceAccount = "system:serviceaccount:envoy:role-service"
	dispatchIdentity   = "single-node"
	quietWindow        = 5 * time.Second
	atOnce             = 5 * time.Second
)

type roleSend struct {
	Project   string
	Role      string
	Key       string
	Message   string
	SubjectOf string
	Source    string
}

type roleReply struct {
	Subject string                `json:"subject"`
	Token   string                `json:"token"`
	Ms      int                   `json:"ms"`
	Answer  string                `json:"answer"`
	Headers string                `json:"headers"`
	Error   string                `json:"error"`
	Sent    native.RoleSendAnswer `json:"-"`
}

func (s *scenario) hubURL(t *testing.T) string {
	t.Helper()
	return "nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")
}

func (s *scenario) sendRole(t *testing.T, p *process, session string, send roleSend) roleReply {
	t.Helper()
	op := map[string]any{
		"op": "role-send", "session": session, "server": s.hubURL(t),
		"projects": s.projects, "project": send.Project, "role": send.Role, "publication": bus.PublishDedupePrefix + send.Key, "message": send.Message,
	}
	if send.SubjectOf != "" {
		op["subjectOf"] = send.SubjectOf
	}
	if send.Source != "" {
		op["source"] = send.Source
	}
	var reply roleReply
	p.do(t, op, &reply)
	if reply.Answer != "" {
		answer, err := native.DecodeRoleSendAnswer([]byte(reply.Answer))
		require.NoError(t, err, "the role service answered %s with no send answer: %s %s", reply.Subject, reply.Headers, reply.Answer)
		require.Equal(t, bus.PublishDedupePrefix+send.Key, answer.PublicationID)
		reply.Sent = answer
	}
	t.Logf("session %s sent to role %s.%s: %s%s in %d ms", session, send.Project, send.Role, reply.Answer, reply.Error, reply.Ms)
	return reply
}

func publishRole(t *testing.T, p *process, url, session string, send roleSend) callReply {
	t.Helper()
	var published callReply
	p.do(t, map[string]any{
		"op": "call", "session": session, "url": url + "/v1/messages/publish", "method": "POST",
		"body": map[string]any{
			"topic": "notifications.role." + send.Project + "." + send.Role, "message": send.Message,
			"source": "agent", "source_session": session, "idempotency_key": send.Key,
		},
	}, &published)
	return published
}

func holdRole(t *testing.T, p *process, url, holder, project, role string) {
	t.Helper()
	var registered struct {
		Session string `json:"session"`
	}
	p.do(t, map[string]any{"op": "register", "session": holder, "url": url}, &registered)
	require.Equal(t, holder, registered.Session)
	var claimed callReply
	p.do(t, map[string]any{
		"op": "call", "session": holder, "url": url + "/v1/roles/set", "method": "POST",
		"body": map[string]string{"session_id": holder, "role": project + "." + role},
	}, &claimed)
	require.Equal(t, 2, claimed.Status/100, "%s's claim of %s.%s: %d %s", holder, project, role, claimed.Status, claimed.Body)
}

func receivedBy(t *testing.T, p *process, url, holder, text string) []string {
	t.Helper()
	var received struct {
		Messages []string `json:"messages"`
	}
	p.do(t, map[string]any{
		"op": "receive", "session": holder, "url": url, "text": text, "quietMs": int(quietWindow / time.Millisecond),
	}, &received)
	return received.Messages
}

func requireOne(t *testing.T, messages []string, holder, sender, role string) {
	t.Helper()
	require.Len(t, messages, 1, "%s got the message %d times, want once", holder, len(messages))
	var envelope struct {
		SourceSession string `json:"source_session"`
		Topic         string `json:"topic"`
	}
	require.NoError(t, json.Unmarshal([]byte(messages[0]), &envelope))
	require.Equal(t, sender, envelope.SourceSession, "the sender that the holder reads")
	require.Contains(t, messages[0], role, "the message names no role %s", role)
}

func (s *scenario) serviceToken(t *testing.T, user, volume string) nats.Option {
	t.Helper()
	return nats.UserInfo(user, strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, volume)+"/nats")))
}

func (s *scenario) storedCopies(t *testing.T, text string) []string {
	t.Helper()
	conn, err := nats.Connect(s.hubURL(t), s.serviceToken(t, natscred.ServiceUser, "listener-token"), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	var copies []string
	for sequence := info.State.FirstSeq; sequence != 0 && sequence <= info.State.LastSeq; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		if bytes.Contains(message.Data, []byte(text)) {
			copies = append(copies, fmt.Sprintf("%d %s", sequence, message.Subject))
		}
	}
	return copies
}

func dispatchEnvelope(send roleSend, key, sourceEvent string) contracts.Envelope {
	return contracts.Envelope{
		EventID: id.New(), Source: "dispatch", SourceEventID: sourceEvent, Topic: contracts.RoleTopicPrefix + send.Project + "." + send.Role,
		DedupeKey: key, IssuedAt: contracts.NowMillis(), PayloadSummary: send.Message, TraceID: id.New(),
	}
}

func commentOf(send roleSend) listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: uuid.NewSHA1(uuid.NameSpaceURL, []byte(send.Key)).String()}
}

func dispatchComment(send roleSend) contracts.Envelope {
	return dispatchEnvelope(send, bus.PublishDedupePrefix+send.Key, bus.DispatchPostEventID(commentOf(send)))
}

func dispatchEvent(send roleSend) contracts.Envelope {
	return dispatchEnvelope(send, "dispatch.event."+send.Key, send.Key)
}

func (s *scenario) dispatchHub(t *testing.T) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(s.hubURL(t), nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token"))), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the hub refused Dispatch's NATS token")
	t.Cleanup(conn.Close)
	return conn
}

func (s *scenario) sendAsDispatch(t *testing.T, item contracts.Envelope) native.RoleSendAnswer {
	t.Helper()
	claim, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	require.NoError(t, err)
	envelope, err := json.Marshal(item)
	require.NoError(t, err)
	body, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: claim.Role, Project: claim.Project, Projects: []string{claim.Project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &native.CanonicalScope{Scope: native.RoleScopeAll, Projects: []string{}}},
	})
	require.NoError(t, err)
	subject, err := native.RoleSendSubject(native.RoleCallerDispatch, dispatchIdentity, "")
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerDispatch, dispatchIdentity, "")
	require.NoError(t, err)
	conn := s.dispatchHub(t)
	defer conn.Close()
	reply := prefix + "." + word(t)
	answers, err := conn.SubscribeSync(reply)
	require.NoError(t, err)
	require.NoError(t, conn.PublishRequest(subject, reply, body))
	message, err := answers.NextMsg(native.RolePassWait + 5*time.Second)
	require.NoError(t, err, "Dispatch's send on %s got no answer (the hub said %v)", subject, conn.LastError())
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err, "the role service answered Dispatch with no send answer: %v %s", message.Header, message.Data)
	t.Logf("Dispatch sent %s to %s: %s", item.DedupeKey, item.Topic, message.Data)
	return answer
}

func (s *scenario) routeAsDispatch(t *testing.T, send roleSend) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"topic": contracts.RoleTopicPrefix + send.Project + "." + send.Role, "message": send.Message,
		"source": "dispatch", "idempotency_key": send.Key, "dispatch_post": commentOf(send),
	})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listenerURL(t, "/v1/messages/publish"), bytes.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(mustSudo(t, "cat", s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]+"/token")))
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 30 * time.Second}
	answer, err := client.Do(request)
	require.NoError(t, err)
	defer answer.Body.Close()
	said, err := io.ReadAll(answer.Body)
	require.NoError(t, err)
	require.Equal(t, 2, answer.StatusCode/100, "the listener's own route answered Dispatch %d: %s", answer.StatusCode, said)
	return eventID(t, string(said))
}

func (s *scenario) storeAsDispatch(t *testing.T, item contracts.Envelope) {
	t.Helper()
	claim, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	require.NoError(t, err)
	data, err := json.Marshal(item)
	require.NoError(t, err)
	conn := s.dispatchHub(t)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	_, err = js.Publish(bus.KeptRoleSubject(claim.Key), data, nats.MsgId(bus.KeptAttemptMsgID(item.DedupeKey, claim.Key, 1)))
	require.NoError(t, err, "Dispatch's own write of an event into the stream")
}

func eventID(t *testing.T, body string) string {
	t.Helper()
	var published listenerwire.PublishResponse
	require.NoError(t, json.Unmarshal([]byte(body), &published))
	require.NotEmpty(t, published.EventID, "the answer names no event: %s", body)
	return published.EventID
}

func (s *scenario) liveHolder(t *testing.T) {
	p := s.startSession(t)
	holder, sender, role, message := "holder-"+word(t), "sender-"+word(t), "live-"+word(t), "live message "+word(t)
	holdRole(t, p, s.listenerURL(t, ""), holder, roleProject, role)
	sent := s.sendRole(t, p, sender, roleSend{Project: roleProject, Role: role, Key: word(t), Message: message})
	require.Equal(t, native.RoleSendOutcomeDelivered, sent.Sent.Outcome, "a send to a role with a live holder: %s%s", sent.Answer, sent.Error)
	require.NotNil(t, sent.Sent.Holder)
	require.Equal(t, holder, sent.Sent.Holder.Session)
	requireOne(t, receivedBy(t, p, s.listenerURL(t, ""), holder, message), holder, sender, role)
	s.evidence(t, "live-holder.json", map[string]any{"send": sent, "copies": s.storedCopies(t, message)})
}

func (s *scenario) noHolder(t *testing.T) {
	p := s.startSession(t)
	sender := "sender-" + word(t)
	for _, row := range []struct {
		what, sender string
		send         func(*testing.T, roleSend) native.RoleSendAnswer
	}{
		{"a session's message", sender, func(t *testing.T, send roleSend) native.RoleSendAnswer {
			t.Helper()
			return s.sendRole(t, p, sender, send).Sent
		}},
		{"Dispatch's comment", "", func(t *testing.T, send roleSend) native.RoleSendAnswer {
			t.Helper()
			return s.sendAsDispatch(t, dispatchComment(send))
		}},
		{"Dispatch's event of an issue", "", func(t *testing.T, send roleSend) native.RoleSendAnswer {
			t.Helper()
			return s.sendAsDispatch(t, dispatchEvent(send))
		}},
	} {
		text, role, other := "waiting message "+word(t), "waits-"+word(t), "other-"+word(t)
		for _, target := range []string{role, other} {
			answer := row.send(t, roleSend{Project: roleProject, Role: target, Key: word(t), Message: text + " for " + target})
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%s to a role with no holder: %+v", row.what, answer)
			require.NotEmpty(t, answer.EventID)
		}
		holder := "next-" + word(t)
		holdRole(t, p, s.listenerURL(t, ""), holder, roleProject, role)
		requireOne(t, receivedBy(t, p, s.listenerURL(t, ""), holder, text), holder, row.sender, role)
	}
}

func (s *scenario) sameID(t *testing.T) {
	p := s.startSession(t)
	sender := "sender-" + word(t)
	send := roleSend{Project: roleProject, Role: "repeat-" + word(t), Key: word(t), Message: "repeated message " + word(t)}
	first := s.sendRole(t, p, sender, send).Sent
	require.Equal(t, native.RoleSendOutcomeStored, first.Outcome)
	copies := s.storedCopies(t, send.Message)
	require.Len(t, copies, 1)
	second := s.sendRole(t, p, sender, send).Sent
	require.Equal(t, native.RoleSendOutcomeStored, second.Outcome)
	require.Equal(t, first.EventID, second.EventID, "the repeat's answer names another event")
	require.Equal(t, copies, s.storedCopies(t, send.Message), "the same id again stored more")
	send.Key = word(t)
	require.Equal(t, native.RoleSendOutcomeStored, s.sendRole(t, p, sender, send).Sent.Outcome)
	require.Len(t, s.storedCopies(t, send.Message), 2, "control: another id stored nothing, so the unchanged copies above prove nothing")
}

func (s *scenario) bothRoutes(t *testing.T) {
	p := s.startSession(t)
	sender := "sender-" + word(t)
	stored := func(t *testing.T, answer native.RoleSendAnswer) string {
		t.Helper()
		require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
		return answer.EventID
	}
	type way struct {
		name string
		send func(*testing.T, roleSend) string
	}
	messageByService := way{"a session's message by the role service", func(t *testing.T, send roleSend) string {
		t.Helper()
		return stored(t, s.sendRole(t, p, sender, send).Sent)
	}}
	messageByRoute := way{"a session's message by the listener's own route", func(t *testing.T, send roleSend) string {
		t.Helper()
		published := publishRole(t, p, s.listenerURL(t, ""), sender, send)
		require.Equal(t, 2, published.Status/100, "%d %s", published.Status, published.Body)
		return eventID(t, published.Body)
	}}
	commentByService := way{"Dispatch's comment by the role service", func(t *testing.T, send roleSend) string {
		t.Helper()
		return stored(t, s.sendAsDispatch(t, dispatchComment(send)))
	}}
	commentByRoute := way{"Dispatch's comment by the listener's own route", s.routeAsDispatch}
	eventByStream := way{"Dispatch's own write of an event", func(t *testing.T, send roleSend) string {
		t.Helper()
		item := dispatchEvent(send)
		s.storeAsDispatch(t, item)
		return item.EventID
	}}
	eventByService := way{"Dispatch's event by the role service", func(t *testing.T, send roleSend) string {
		t.Helper()
		return stored(t, s.sendAsDispatch(t, dispatchEvent(send)))
	}}
	for _, order := range [][2]way{
		{messageByService, messageByRoute}, {messageByRoute, messageByService},
		{commentByRoute, commentByService}, {commentByService, commentByRoute},
		{eventByStream, eventByService},
	} {
		send := roleSend{Project: roleProject, Role: "routes-" + word(t), Key: word(t), Message: "message by two routes " + word(t)}
		first := order[0].send(t, send)
		copies := s.storedCopies(t, send.Message)
		require.Len(t, copies, 1, "%s stored %v", order[0].name, copies)
		require.Equal(t, first, order[1].send(t, send), "%s, then %s under the same id, names another event", order[0].name, order[1].name)
		require.Equal(t, copies, s.storedCopies(t, send.Message), "%s, then %s under the same id, stored more", order[0].name, order[1].name)
		send.Key = word(t)
		require.NotEqual(t, first, order[1].send(t, send))
		require.Len(t, s.storedCopies(t, send.Message), 2, "control: %s under another id stored nothing, so the unchanged copies above prove nothing", order[1].name)
	}
}

func (s *scenario) noListener(t *testing.T) {
	p := s.startSession(t)
	sender := "sender-" + word(t)
	send := roleSend{Project: roleProject, Role: "nobody-" + word(t), Key: word(t), Message: "unserved message " + word(t)}
	var unserved roleReply
	func() {
		mustDocker(t, "stop", s.ids["listener"])
		defer mustDocker(t, "start", s.ids["listener"])
		unserved = s.sendRole(t, p, sender, send)
	}()
	s.waitReady(t, readyBound, "after the listener started again")
	require.Equal(t, native.RoleSendOutcomeUnavailable, unserved.Sent.Outcome, "a send while no listener ran: %s%s", unserved.Answer, unserved.Error)
	require.Empty(t, unserved.Sent.Reason, "a send that no listener took may not be stored")
	require.Less(t, unserved.Ms, int(atOnce/time.Millisecond), "the role service waited for a listener that does not run")
	require.Empty(t, s.storedCopies(t, send.Message), "a send that no listener took was stored")
	served := s.sendRole(t, p, sender, send)
	require.Equal(t, native.RoleSendOutcomeStored, served.Sent.Outcome, "the same id once a listener ran again: %s%s", served.Answer, served.Error)
	require.Len(t, s.storedCopies(t, send.Message), 1)
}

func handOver(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	envelope, err := json.Marshal(item)
	require.NoError(t, err)
	body, err := native.EncodeRolePassRequest(native.RolePassRequest{
		PublicationID: item.DedupeKey, Envelope: envelope, DeliveryMode: native.RoleDeliveryOrdinary,
		Caller: native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: dispatchIdentity, Scope: native.CanonicalScope{Scope: native.RoleScopeAll, Projects: []string{}}},
	})
	require.NoError(t, err)
	return body
}

func refusedAtHub(t *testing.T, url string, act func(*nats.Conn) error, options ...nats.Option) string {
	t.Helper()
	refusals := make(chan error, 16)
	conn, err := nats.Connect(url, append([]nats.Option{nats.NoReconnect(), nats.Timeout(10 * time.Second),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refusals <- err })}, options...)...)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, act(conn))
	require.NoError(t, conn.FlushTimeout(10*time.Second))
	select {
	case refused := <-refusals:
		return refused.Error()
	case <-time.After(time.Second):
		return ""
	}
}

func (s *scenario) forgedHandOver(t *testing.T) {
	url, reply := s.hubURL(t), natsgrant.RoleServiceInbox+".forged"
	send := roleSend{Project: roleProject, Role: "closed-" + word(t), Key: word(t), Message: "forged message " + word(t)}
	forged := handOver(t, dispatchComment(send))
	publish := func(conn *nats.Conn) error { return conn.PublishRequest(native.RolePassSubject, reply, forged) }
	subscribe := func(conn *nats.Conn) error {
		_, err := conn.SubscribeSync(native.RolePassSubject)
		return err
	}
	join := func(conn *nats.Conn) error {
		_, err := conn.QueueSubscribeSync(native.RolePassSubject, native.RolePassQueue)
		return err
	}
	seed := filepath.Join(t.TempDir(), "buckets.seed")
	require.NoError(t, os.WriteFile(seed, []byte(mustSudo(t, "cat", s.volumePath(t, "provision-seed")+"/buckets.seed")), 0o600))
	bucketsUser, err := nats.NkeyOptionFromSeed(seed)
	require.NoError(t, err)
	dispatch := nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token")))
	listener, roleService := s.serviceToken(t, natscred.ServiceUser, "listener-token"), s.serviceToken(t, natscred.RoleServiceUser, "role-service-token")
	for _, row := range []struct {
		who, what string
		as        nats.Option
		act       func(*nats.Conn) error
		admitted  bool
	}{
		{"Dispatch", "publish", dispatch, publish, false},
		{"Dispatch", "subscribe", dispatch, subscribe, false},
		{"Dispatch", "join the queue", dispatch, join, false},
		{"the hub's buckets user", "publish", bucketsUser, publish, false},
		{"the hub's buckets user", "subscribe", bucketsUser, subscribe, false},
		{"the hub's buckets user", "join the queue", bucketsUser, join, false},
		{"the listener", "publish", listener, publish, false},
		{"the listener", "subscribe outside the queue", listener, subscribe, false},
		{"the listener", "join the queue", listener, join, true},
		{"the role service", "subscribe", roleService, subscribe, false},
		{"the role service", "join the queue", roleService, join, false},
		{"the role service", "publish", roleService, func(conn *nats.Conn) error {
			return conn.Publish(native.RolePassSubject, []byte("{}"))
		}, true},
	} {
		refused := refusedAtHub(t, url, row.act, row.as)
		if row.admitted {
			require.Empty(t, refused, "control: %s may not %s on %s", row.who, row.what, native.RolePassSubject)
			continue
		}
		require.Contains(t, strings.ToLower(refused), "permissions violation", "%s may %s on %s", row.who, row.what, native.RolePassSubject)
		require.Contains(t, refused, native.RolePassSubject)
	}

	p := s.startSession(t)
	session, other := "closed-"+word(t), "other-"+word(t)
	var answered struct {
		Refusals []string `json:"refusals"`
	}
	p.do(t, map[string]any{"op": "hub-refusals", "session": session, "server": url, "commands": []string{
		fmt.Sprintf("PUB %s %s %d\r\n%s", native.RolePassSubject, reply, len(forged), forged),
		"SUB " + native.RolePassSubject + " 1",
		"SUB " + native.RolePassSubject + " " + native.RolePassQueue + " 2",
	}}, &answered)
	require.Len(t, answered.Refusals, 3, "the hub's refusals of a session at the hand-over: %v", answered.Refusals)
	for _, refusal := range answered.Refusals {
		require.Contains(t, refusal, "Permissions Violation")
		require.Contains(t, refusal, native.RolePassSubject)
	}
	require.Empty(t, s.storedCopies(t, send.Message), "a forged hand-over was stored")
	send.SubjectOf = other
	foreign := s.sendRole(t, p, session, send)
	require.Contains(t, foreign.Error, "Permissions Violation for Publish", "a session sent on another session's subject: %s", foreign.Answer)
	send.SubjectOf, send.Source = "", other
	misnamed := s.sendRole(t, p, session, send)
	require.Equal(t, native.RoleSendOutcomeRefused, misnamed.Sent.Outcome, "a session sent as another session: %s%s", misnamed.Answer, misnamed.Error)
	require.Equal(t, native.RoleSendRefusalSenderMismatch, misnamed.Sent.Reason)
	require.Empty(t, s.storedCopies(t, send.Message), "a refused send was stored")
	send.Source = ""
	own := s.sendRole(t, p, session, send)
	require.Equal(t, native.RoleSendOutcomeStored, own.Sent.Outcome, "control: the same send under the session's own name: %s%s", own.Answer, own.Error)
}

func (s *scenario) privateProject(t *testing.T) {
	require.Contains(t, mustDocker(t, "logs", s.ids["provision"]), "envoy_private_projects", "the setup's provisioning made no bucket for the private projects")
	var made struct {
		Key string `json:"key"`
	}
	s.dispatchRequest(t, "/api/v2/projects", map[string]any{
		"key": hiddenProject, "name": "Private project", "default_assignee": "setup-owner@example.com",
		"actor": map[string]string{"kind": "session", "id": "setup-proof"},
	}, &made)
	require.Equal(t, hiddenProject, made.Key)
	p := s.startSession(t)
	sender := "sender-" + word(t)
	to := func(project string) roleSend {
		return roleSend{Project: project, Role: "private-" + word(t), Key: word(t), Message: "private message " + word(t)}
	}
	s.dispatchQuery(t, "UPDATE projects SET owner = 'setup-owner@example.com', visibility = 'private' WHERE key = '"+hiddenProject+"'")
	var published callReply
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		published = publishRole(t, p, s.listenerURL(t, ""), sender, to(hiddenProject))
		return published.Status == http.StatusForbidden
	}), "the listener's own route took a message for a private project that the sender's token does not name: %d %s", published.Status, published.Body)
	hidden := to(hiddenProject)
	refused := s.sendRole(t, p, sender, hidden)
	require.Equal(t, native.RoleSendOutcomeRefused, refused.Sent.Outcome, "a send to a private project that the sender's token does not name: %s%s", refused.Answer, refused.Error)
	require.Equal(t, native.RoleSendRefusalForbiddenCaller, refused.Sent.Reason)
	require.Empty(t, s.storedCopies(t, hidden.Message), "a refused send was stored")
	require.Equal(t, native.RoleSendOutcomeStored, s.sendRole(t, p, sender, to(roleProject)).Sent.Outcome, "control: the same sender's send to a public project")
	fromDispatch := s.sendAsDispatch(t, dispatchComment(to(hiddenProject)))
	require.Equal(t, native.RoleSendOutcomeStored, fromDispatch.Outcome, "Dispatch's send to a private project: %+v", fromDispatch)

	s.set(t, "ENVOY_PRIVATE_PROJECTS", hiddenProject)
	s.projects = []string{hiddenProject}
	s.up(t)
	s.waitReady(t, readyBound, "after the sessions' projects changed")
	named := s.sendRole(t, s.startSession(t), "named-"+word(t), to(hiddenProject))
	require.Equal(t, native.RoleSendOutcomeStored, named.Sent.Outcome, "a send to a private project that the sender's token names: %s%s", named.Answer, named.Error)
}

func (s *scenario) storedRole(t *testing.T, p *process, session, when string) (roleSend, roleReply) {
	t.Helper()
	send := roleSend{Project: roleProject, Role: "kept-" + word(t), Key: word(t), Message: when + " " + word(t)}
	sent := s.sendRole(t, p, session, send)
	require.Equal(t, native.RoleSendOutcomeStored, sent.Sent.Outcome, "a role send %s: %s%s", when, sent.Answer, sent.Error)
	return send, sent
}
