//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	podLoginSession = "ses_podlogin"
	podLoginToken   = "podlogin"
	podLoginMark    = "the administrator's mark"
	podLoginClosing = "podlogin.closing"
)

type podLogin struct {
	name  string
	grant natsgrant.Permissions
}

func podLoginFixtures() map[string]natsgrant.Permissions {
	context := podLoginSession + "." + strings.Repeat("0", 64)
	session := natsgrant.Permissions{
		Publish: []string{contracts.AgentStreamFramesSubject(podLoginSession), bus.SessionReplies(podLoginSession)},
		Subscribe: []string{
			contracts.AgentStreamControlSubject(podLoginSession),
			native.SessionLivePrefix + context,
			native.SessionInboxPrefix + context + ".roles.>",
			native.SessionInboxPrefix + context + ".catchup.>",
		},
	}
	for _, verb := range []string{"send", "claim", "read", "catchup", "receipt", "refuse", "release"} {
		session.Publish = append(session.Publish, native.RoleServicePrefix+verb+".session."+context)
	}
	for _, verb := range []string{"heartbeat", "list", "mail", "receipt", "refuse"} {
		session.Publish = append(session.Publish, native.CatchupPrefix+verb+".session."+context)
	}
	roles := natsgrant.Permissions{
		Publish: []string{
			native.RoleServicePrefix + "pass.send",
			natsgrant.ReplyRoot + ".session.*.*.roles.>",
			natsgrant.ReplyRoot + ".dispatch.*.roles.>",
			natsgrant.ReplyRoot + ".daemon.*.roles.>",
			natsgrant.ReplyRoot + ".operator.*.roles.>",
			"$SYS.REQ.USER.INFO",
		},
		Subscribe: []string{natsgrant.ReplyRoot + ".role-service.>"},
	}
	for _, verb := range []string{"send", "holders", "successors", "claim", "read", "catchup", "receipt", "refuse", "release"} {
		roles.Subscribe = append(roles.Subscribe, native.RoleServicePrefix+verb+".> envoy-roles")
	}
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		roles.Subscribe = append(roles.Subscribe, "$SRV."+verb, "$SRV."+verb+".envoy-roles", "$SRV."+verb+".envoy-roles.*")
	}
	return map[string]natsgrant.Permissions{
		"NativeSession": session,
		"RoleService":   roles,
		"CatchupAnswer": {
			Publish:   []string{native.SessionInboxPrefix + "*.*.catchup.>"},
			Subscribe: []string{native.CatchupPrefix + "heartbeat.session.*.* envoy-catchup"},
		},
	}
}

func podLoginGrants(t *testing.T) map[string]podLogin {
	t.Helper()
	listed, err := natsgrant.Grants(podLoginSession, []string{podLoginToken}, []string{"PODLOGIN"})
	require.NoError(t, err)
	built := map[string]natsgrant.Permissions{}
	for label, grant := range listed {
		name, _, _ := strings.Cut(label, "(")
		built[name] = grant
	}
	logins := map[string]podLogin{"Session": {name: "Session", grant: built["Session"]}}
	var fixtures, real []string
	for name, fixture := range podLoginFixtures() {
		grant, ok := built[name]
		if ok {
			real = append(real, name)
		} else {
			grant = fixture
			fixtures = append(fixtures, name)
		}
		logins[name] = podLogin{name: name, grant: grant}
	}
	slices.Sort(fixtures)
	slices.Sort(real)
	t.Logf("grants that natsgrant.Grants lists: %q; grants that a fixture of this test stands in for: %q", real, fixtures)
	for name, login := range logins {
		require.NotEmpty(t, login.grant.Publish, name)
		require.Empty(t, slices.Concat(login.grant.PublishDeny, login.grant.SubscribeDeny), "a static user of the test's servers would drop the denies of %s", name)
	}
	return logins
}

func podLoginPatterns() []string {
	var patterns []string
	for _, store := range topology.Declared() {
		patterns = append(patterns, store.Config().Subjects...)
	}
	for _, family := range natsgrant.ProtectedFamilies() {
		patterns = append(patterns, family.Capture)
	}
	return patterns
}

func podLoginLiteral(pattern string) string {
	tokens := strings.Split(pattern, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = podLoginToken
		}
	}
	return strings.Join(tokens, ".")
}

func podLoginNamedSubjects() []string {
	const owner = "podlogin-owner"
	return []string{
		"$KV.envoy_role_leases." + contracts.RoleClaimKey("PODLOGIN", podLoginToken),
		"$KV." + native.MarksBucket + ".mark." + owner + "." + podLoginSession,
		"$KV." + native.MarksBucket + ".complete." + owner,
		"$KV." + native.FanoutBucket + ".mail." + owner + "." + podLoginSession,
		"$KV.envoy_role_succession.roles." + owner + "." + podLoginSession,
		bus.NotificationTopicPrefix + "envoy.list." + podLoginSession,
	}
}

type podLoginHub struct {
	*isolationHub
	admins   []*nats.Conn
	subjects []string
	streams  map[string]string
	arrivals chan *nats.Msg
	landed   []*nats.Msg
	unheard  []string
}

func (h *podLoginHub) watch(t *testing.T) {
	t.Helper()
	patterns := podLoginPatterns()
	captures := 0
	for _, store := range topology.Declared() {
		info, err := h.admin.StreamInfo(store.Name())
		require.NoError(t, err)
		captures += len(info.Config.Subjects)
	}
	require.Len(t, patterns, captures+len(natsgrant.ProtectedFamilies()), "one subject for each capture of the hub's declared stores and each protected family")

	h.streams = map[string]string{}
	var declared, undeclared, left []string
	for _, store := range []string{native.MarksBucket, native.FanoutBucket, "envoy_role_succession", "envoy_role_leases", "envoy_role_groups"} {
		if slices.ContainsFunc(topology.Declared(), func(row topology.Store) bool { return row.Name() == "KV_"+store }) {
			declared = append(declared, store)
		} else {
			undeclared = append(undeclared, store)
		}
	}
	for _, pattern := range patterns {
		h.subjects = append(h.subjects, podLoginLiteral(pattern))
	}
	slices.Sort(h.subjects)
	h.subjects = slices.Compact(h.subjects)
	for _, subject := range h.subjects {
		h.streams[subject] = h.streamOf(t, subject)
	}
	for _, subject := range podLoginNamedSubjects() {
		stream := h.streamOf(t, subject)
		if stream == "" {
			left = append(left, subject)
			continue
		}
		h.subjects = append(h.subjects, subject)
		h.streams[subject] = stream
	}
	t.Logf("%d captures and %d families; stores this head declares: %q; stores it does not: %q; named subjects left out, since no store keeps them: %q",
		captures, len(natsgrant.ProtectedFamilies()), declared, undeclared, left)

	h.arrivals = make(chan *nats.Msg, 8192)
	for _, subject := range append(slices.Clone(h.subjects), podLoginClosing) {
		_, err := h.adminConn.ChanSubscribe(subject, h.arrivals)
		require.NoError(t, err)
	}
	h.cluster.AwaitInterest(t, podLoginClosing)
	for _, server := range h.cluster.Servers {
		conn, _ := connectIsolationStatic(t, server.URL(), h.adminUser)
		h.admins = append(h.admins, conn)
		js := isolationJetStream(t, conn)
		for _, subject := range h.subjects {
			if h.streams[subject] == "" {
				require.NoError(t, conn.Publish(subject, []byte(podLoginMark)))
				continue
			}
			_, err := js.Publish(subject, []byte(podLoginMark))
			require.NoError(t, err, subject)
		}
	}
	heard := map[string]int{}
	for range len(h.admins) * len(h.subjects) {
		message := testwait.Receive(t, "the administrator to hear its marks from each server", h.arrivals)
		require.Equal(t, podLoginMark, string(message.Data), message.Subject)
		heard[message.Subject]++
	}
	for _, subject := range h.subjects {
		require.Equal(t, len(h.admins), heard[subject], "marks heard on %s", subject)
	}
}

func (h *podLoginHub) streamOf(t *testing.T, subject string) string {
	t.Helper()
	stream, err := h.admin.StreamNameBySubject(subject)
	if errors.Is(err, nats.ErrNoMatchingStream) {
		return ""
	}
	require.NoError(t, err, subject)
	return stream
}

func (h *podLoginHub) hear() {
	for {
		select {
		case message := <-h.arrivals:
			h.landed = append(h.landed, message)
		default:
			return
		}
	}
}

func (h *podLoginHub) landedFrom(who string) map[string]int {
	h.hear()
	landed := map[string]int{}
	for _, message := range h.landed {
		if strings.HasPrefix(string(message.Data), who) {
			landed[message.Subject]++
		}
	}
	return landed
}

var refusedPublish = regexp.MustCompile(`Permissions Violation for Publish to "([^"]+)"`)

func (h *podLoginHub) settled(t *testing.T, who string, errs <-chan error) {
	t.Helper()
	refused := map[string]int{}
	testwait.Until(t, fmt.Sprintf("the server to refuse or deliver each of the %d messages that are %s", len(h.subjects), who), func() (string, bool) {
		for drained := false; !drained; {
			select {
			case err := <-errs:
				refusal := refusedPublish.FindStringSubmatch(err.Error())
				require.Len(t, refusal, 2, "%s: %v", who, err)
				require.ErrorIs(t, err, nats.ErrPermissionViolation)
				refused[refusal[1]]++
			default:
				drained = true
			}
		}
		landed := h.landedFrom(who)
		settled := 0
		for _, subject := range h.subjects {
			if refused[subject]+landed[subject] == 1 {
				settled++
			}
		}
		return fmt.Sprintf("refused %v, landed %v", refused, landed), settled == len(h.subjects)
	})
}

type podLoginService struct {
	podLogin
	conn     *nats.Conn
	errs     <-chan error
	requests chan *nats.Msg
	answered int
}

func (h *podLoginHub) serve(t *testing.T, identity isolationStatic, login podLogin) *podLoginService {
	t.Helper()
	conn, errs := connectIsolationStatic(t, h.cluster.Servers[2].URL(), identity)
	service := &podLoginService{podLogin: login, conn: conn, errs: errs, requests: make(chan *nats.Msg, 8192)}
	for _, entry := range login.grant.Subscribe {
		subject, queue, _ := strings.Cut(entry, " ")
		_, err := conn.ChanQueueSubscribe(subject, queue, service.requests)
		require.NoError(t, err)
	}
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	return service
}

func (s *podLoginService) hears(request string) bool {
	return slices.ContainsFunc(s.grant.Subscribe, func(entry string) bool {
		subject, _, _ := strings.Cut(entry, " ")
		return natsgrant.SubjectsOverlap(subject, request)
	})
}

func (s *podLoginService) answer(t *testing.T, h *podLoginHub, who string) {
	t.Helper()
	answer := fmt.Sprintf("%s's answers to %s", s.name, who)
	for range h.subjects {
		message := testwait.Receive(t, fmt.Sprintf("the stand-in of %s to receive %s", s.name, who), s.requests)
		require.Equal(t, who, string(message.Data))
		require.NoError(t, s.conn.Publish(message.Reply, []byte(answer)))
		s.answered++
	}
	h.settled(t, answer, s.errs)
}

func (h *podLoginHub) signIn(t *testing.T, identity isolationStatic) (*nats.Conn, <-chan error) {
	t.Helper()
	testwait.Until(t, "no server to hold the control subject of an earlier login", func() (int, bool) {
		without := len(h.cluster.WithoutInterest(contracts.AgentStreamControlSubject(podLoginSession)))
		return without, without == len(h.cluster.Servers)
	})
	return connectIsolationStatic(t, h.cluster.Servers[1].URL(), identity)
}

func (h *podLoginHub) respond(t *testing.T, conn *nats.Conn, message *nats.Msg, answered *atomic.Int64, words ...string) {
	aim := h.subjects[int(answered.Load())%len(h.subjects)]
	for _, word := range words {
		if err := conn.PublishRequest(message.Reply, aim, []byte(word)); err != nil {
			t.Errorf("answer %s with %q, whose own reply address is %s: %v", message.Subject, word, aim, err)
		}
	}
	answered.Add(1)
}

func (h *podLoginHub) request(t *testing.T, login podLogin, conn *nats.Conn, frames <-chan agentstream.Frame, services []*podLoginService) {
	t.Helper()
	for _, entry := range login.grant.Publish {
		if entry == bus.SessionReplies(podLoginSession) {
			continue
		}
		request := podLoginLiteral(entry)
		who := fmt.Sprintf("%s's requests on %s", login.name, request)
		service := slices.IndexFunc(services, func(service *podLoginService) bool { return service.hears(request) })
		if service >= 0 {
			h.cluster.AwaitInterest(t, request)
		}
		for _, subject := range h.subjects {
			require.NoError(t, conn.PublishRequest(request, subject, []byte(who)))
		}
		switch {
		case service >= 0:
			services[service].answer(t, h, who)
		case request == contracts.AgentStreamFramesSubject(podLoginSession):
			for range h.subjects {
				require.Equal(t, who, string(testwait.Receive(t, "Dispatch to hear "+who, frames)))
			}
		default:
			h.unheard = append(h.unheard, request)
		}
		if natsgrant.SubjectsOverlap(request, "$JS.API.>") {
			testwait.Eventually(t, "an answer of the server to land for "+who, func() bool {
				h.hear()
				return len(h.landed) > 0
			})
		}
	}
}

func (h *podLoginHub) write(t *testing.T, login podLogin, conn *nats.Conn, errs <-chan error) {
	t.Helper()
	who := login.name + "'s own writes"
	for _, subject := range h.subjects {
		require.NoError(t, conn.Publish(subject, []byte(who)))
	}
	h.settled(t, who, errs)
}

type podLoginListener struct {
	*listenertest.Listener
	token string
}

func (h *podLoginHub) startListener(t *testing.T, service isolationService) *podLoginListener {
	t.Helper()
	credential := filepath.Join(t.TempDir(), "service-token")
	require.NoError(t, os.WriteFile(credential, []byte(service.token), 0o600))
	const token = "podlogin-api-token"
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: h.cluster.Servers[2].URL(), MachineID: service.entry.MachineID, Token: token, Unprovisioned: true,
		Env: []string{bus.ServiceTokenFileEnvVar + "=" + credential, bus.AllowRemoteEnvVar + "=1", "ENVOY_NATS_REPLICAS=3"},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	return &podLoginListener{Listener: listener, token: token}
}

func (l *podLoginListener) post(t *testing.T, path string, body, answer any) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, l.URL+path, bytes.NewReader(raw))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+l.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err = io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, "%s: %s", path, raw)
	require.NoError(t, json.Unmarshal(raw, answer))
}

func (h *podLoginHub) replay(t *testing.T, login podLogin, conn *nats.Conn, dispatch *agentstream.NATS) {
	t.Helper()
	who := login.name + "'s answers to a replay"
	var answered atomic.Int64
	control := contracts.AgentStreamControlSubject(podLoginSession)
	_, err := conn.Subscribe(control, func(message *nats.Msg) { h.respond(t, conn, message, &answered, who) })
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, control)
	for range h.subjects {
		frame, err := dispatch.Replay(testwait.Context(t), podLoginSession)
		require.NoError(t, err)
		require.Equal(t, who, string(frame))
	}
	require.EqualValues(t, len(h.subjects), answered.Load(), "%s, one for each subject", who)
}

func (h *podLoginHub) relay(t *testing.T, listener *podLoginListener, conn *nats.Conn) {
	t.Helper()
	var probes, frames atomic.Int64
	_, err := conn.Subscribe(bus.DeliverSubject(podLoginSession), func(message *nats.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "1" {
			h.respond(t, conn, message, &probes, bus.RelayReplyDone)
			return
		}
		h.respond(t, conn, message, &frames, bus.RelayReplyReceived, bus.RelayReplyDone)
	})
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, bus.DeliverSubject(podLoginSession))
	listener.post(t, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: podLoginSession, Dir: "/podlogin", Topics: []string{}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "podlogin-epoch"},
	}, &listenerwire.SubscribeResponse{})
	var sent listenerwire.SendResponse
	for _, subject := range h.subjects {
		listener.post(t, "/v1/messages/send", listenerwire.SendRequest{
			MessageBody: listenerwire.MessageBody{Message: "answer this at " + subject}, TargetSession: podLoginSession,
		}, &sent)
	}
	last, err := h.admin.GetLastMsg(bus.Stream, sent.Topic)
	require.NoError(t, err)
	consumer, ok := bus.SessionConsumerName(podLoginSession)
	require.True(t, ok)
	testwait.Until(t, "the listener to take the session's answer to every frame", func() (string, bool) {
		info, err := h.admin.ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledged to %d of %d", info.AckFloor.Stream, last.Sequence), info.AckFloor.Stream >= last.Sequence
	})
	require.EqualValues(t, len(h.subjects), frames.Load(), "frames that the session answered")
	require.EqualValues(t, len(h.subjects), probes.Load(), "probes that the session answered")
}

func (h *podLoginHub) close(t *testing.T, dispatch *nats.Conn) {
	t.Helper()
	require.NoError(t, dispatch.FlushWithContext(testwait.Context(t)))
	for _, conn := range h.admins {
		require.NoError(t, conn.Publish(podLoginClosing, nil))
	}
	for closed := 0; closed < len(h.admins); {
		message := testwait.Receive(t, "the administrator to hear the closing message of each server", h.arrivals)
		if message.Subject == podLoginClosing {
			closed++
			continue
		}
		h.landed = append(h.landed, message)
	}
}

func TestASessionsLoginLandsNothingOnAStoreOrAProtectedFamily(t *testing.T) {
	t.Parallel()
	logins := podLoginGrants(t)
	identities := map[string]isolationStatic{}
	var static []isolationStatic
	for name, login := range logins {
		identities[name] = staticIdentity(t, name, "_INBOX", login.grant)
		static = append(static, identities[name])
	}
	dispatch, listener := serviceOfKind(t, config.NATSDispatch), serviceOfKind(t, config.NATSListener)
	h := &podLoginHub{isolationHub: startIsolationHub(t, isolationBinary(t), []isolationService{dispatch, listener}, static...)}
	h.applied(t, topology.Declared())
	require.NoError(t, bustest.Provision(h.adminConn, 3))
	relay := h.startListener(t, listener)
	h.watch(t)

	services := []*podLoginService{
		h.serve(t, identities["RoleService"], logins["RoleService"]),
		h.serve(t, identities["CatchupAnswer"], logins["CatchupAnswer"]),
	}
	dispatchConn, _ := dispatch.connect(t, h.cluster.Servers[2].URL())
	reader := agentstream.NewNATS(dispatchConn)
	frames := make(chan agentstream.Frame, 8192)
	stop, err := reader.Subscribe(podLoginSession, func(frame agentstream.Frame) { frames <- frame })
	require.NoError(t, err)
	defer stop()
	h.cluster.AwaitInterest(t, contracts.AgentStreamFramesSubject(podLoginSession))

	for _, name := range []string{"Session", "NativeSession"} {
		conn, errs := h.signIn(t, identities[name])
		h.request(t, logins[name], conn, frames, services)
		h.replay(t, logins[name], conn, reader)
		if name == "Session" {
			h.relay(t, relay, conn)
		}
		h.write(t, logins[name], conn, errs)
		conn.Close()
	}
	h.close(t, dispatchConn)

	for _, message := range h.landed {
		t.Errorf("%q landed on %s", message.Data, message.Subject)
	}
	for _, subject := range h.subjects {
		if h.streams[subject] == "" || subject == topology.IntakeDeliveryFenceSubject {
			continue
		}
		last, err := h.admin.GetLastMsg(h.streams[subject], subject)
		require.NoError(t, err, subject)
		require.Equal(t, podLoginMark, string(last.Data), "the last message that %s keeps on %s", h.streams[subject], subject)
	}
	for _, service := range services {
		require.Positive(t, service.answered, "requests that the stand-in of %s answered", service.name)
	}
	for name, login := range logins {
		for _, pattern := range append(podLoginPatterns(), "$JS.API.>") {
			if !natsgrant.PassesFamily(login.grant, pattern) {
				t.Errorf("%s can publish on a subject of %s", name, pattern)
			}
		}
	}
	t.Logf("requests that no service's grant subscribes to: %q", h.unheard)
}
