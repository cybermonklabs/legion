package programcalls

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const dispatchName = "system:serviceaccount:envoy:dispatch"

var script = Caller{Principal: "system:serviceaccount:jobs:nightly"}

func scopeOf(projects []string) native.CanonicalScope {
	scope := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: "person:fleet@example.com"}
	if len(projects) > 0 {
		scope.Scope, scope.Projects, scope.Owner, scope.BindingGeneration = native.RoleScopeNamed, projects, "fleet", 1
	}
	return scope
}

func agent(session string, projects ...string) Caller {
	scope := scopeOf(projects)
	return Caller{Broker: true, Token: ciphertoken.Caller{Session: session, Projects: projects, Authority: &scope}}
}

type callerKey struct{}

type hub struct {
	t           *testing.T
	server      *testnats.Server
	url         string
	admin       *nats.Conn
	js          nats.JetStreamContext
	client      *bus.Client
	metrics     *metrics.Registry
	roles       *roleServiceFake
	front       *Front
	routes      *http.ServeMux
	knowsHidden bool
}

func newHub(t *testing.T) *hub {
	t.Helper()
	server, url := testnats.Start(t)
	h := &hub{t: t, server: server, url: url, admin: testnats.Connect(t, url), metrics: metrics.New()}
	t.Cleanup(h.admin.Close)
	js, err := h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h.js = js
	log := bustest.DeployedThreeCopyStream(func(config *nats.StreamConfig) {
		config.Replicas = 1
		config.Subjects = append(config.Subjects, native.SessionListPrefix+">")
	})
	_, err = js.AddStream(&log)
	require.NoError(t, err)
	h.createPrivateProjects()
	testnats.CreateKeyValueOn(t, h.admin, &nats.KeyValueConfig{Bucket: native.PresenceBucket, TTL: time.Hour})
	h.client = bustest.Client(t, url)
	h.roles = startRoleService(t, h.admin)
	return h
}

func (h *hub) heard() {
	h.t.Helper()
	h.heardFor(time.Hour)
}

func (h *hub) heardFor(span time.Duration) {
	h.t.Helper()
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-span), Previous: now})
	require.NoError(h.t, err)
	_, err = kvpublish.Put(testwait.Context(h.t), h.admin, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	require.NoError(h.t, err)
}

func (h *hub) createPrivateProjects() {
	h.t.Helper()
	require.NoError(h.t, bustest.ProvisionPrivateProjects(h.js, 1))
}

func (h *hub) unfinishedPrivateProjects() {
	h.t.Helper()
	_, err := h.js.Publish("$KV."+bus.PrivateProjectsBucket+".VAULT", []byte("1"))
	require.NoError(h.t, err)
}

func (h *hub) moves(session string, record []byte) {
	h.t.Helper()
	_, err := h.js.Publish("$KV."+native.TransfersBucket+"."+session, record)
	require.NoError(h.t, err)
}

func (h *hub) legionAgents(issues map[string]string) {
	h.t.Helper()
	agents, err := legionagents.Open(testwait.Context(h.t), h.admin)
	require.NoError(h.t, err)
	for session, issue := range issues {
		project, _ := contracts.IssueProject(issue)
		token, err := listenerwire.LegionProjectToken(project)
		require.NoError(h.t, err)
		_, err = agents.Put(testwait.Context(h.t), legionagents.Entry{
			SessionID: session, LegionProject: token, Issue: issue, Role: "implementer",
			RoleToken: "legion-" + token + "-" + strings.ToLower(issue) + "-implementer", Title: "an agent", Harness: "omp",
			StartedAt: time.Now().UTC().Format(time.RFC3339),
		})
		require.NoError(h.t, err)
	}
}

func (h *hub) privateProjects(projects ...string) {
	h.t.Helper()
	writer, err := bus.ConnectPrivateProjects([]string{h.url}, bus.WithName("private-projects-writer"), bus.WithEnvironment(testnats.SeedOnly("")))
	require.NoError(h.t, err)
	defer writer.Close()
	says := make(map[string]bus.ProjectPrivacy, len(projects))
	for _, project := range projects {
		says[project] = bus.ProjectPrivacy{Explained: true, Newest: 1, NewestState: "committed"}
	}
	synced, err := writer.Sync(testwait.Context(h.t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) { return says, nil })
	require.NoError(h.t, err)
	require.True(h.t, synced.Complete, "%+v", synced)
	h.knowsHidden = true
}

func (h *hub) writeList(session string, projects []string, list listentry.List) {
	h.t.Helper()
	scope, err := native.EncodeTokenAnswer(scopeOf(projects))
	require.NoError(h.t, err)
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list", scope, map[string][]string{}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: list})
	require.NoError(h.t, err)
	_, err = h.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(h.t, err)
}

func (h *hub) follows(session string, projects []string, topics ...string) {
	h.t.Helper()
	h.writeList(session, projects, listentry.List{Topics: append([]string{}, topics...)})
}

func (h *hub) runs(session, title string, capabilities ...string) {
	h.t.Helper()
	_, err := presence.Write(testwait.Context(h.t), h.admin, session, native.Presence{
		SessionID: session, ClientInstanceID: session + "-1", Plugin: "pi", PluginVersion: "1.0.0", MachineID: "box", Host: "box",
		Dir: "/work/" + session, Title: title, Capabilities: capabilities,
	})
	require.NoError(h.t, err)
}

func (h *hub) stops(session string) {
	h.t.Helper()
	require.NoError(h.t, presence.End(testwait.Context(h.t), h.admin, session, session+"-1"))
}

func (h *hub) config() Config {
	return Config{
		Client: h.client, Clock: clock.Real(), Logger: logging.NewWithWriter("listener-test", io.Discard), Metrics: h.metrics, MachineID: "listener-test",
		Caller: func(r *http.Request) Caller {
			caller, _ := r.Context().Value(callerKey{}).(Caller)
			return caller
		},
		Followers: store.OpenListFollowers(h.t.Context(), h.client, clock.Real(), slog.New(slog.DiscardHandler), store.WithAllListTopics()),
	}
}

func (h *hub) open(changes ...func(*Config)) {
	h.t.Helper()
	config := h.config()
	for _, change := range changes {
		change(&config)
	}
	front, err := New(h.t.Context(), config)
	require.NoError(h.t, err)
	h.front, h.routes = front, http.NewServeMux()
	front.Register(h.routes)
	if h.knowsHidden {
		testwait.Until(h.t, "the listener to read the private projects", func() (visible.PrivateList, bool) {
			list := front.private()
			return list, list.State == visible.ListWhole
		})
	}
}

type answer struct {
	status int
	header http.Header
	body   string
}

type said struct {
	Code             string                    `json:"code"`
	Error            string                    `json:"error"`
	Reason           string                    `json:"reason"`
	Expected         []string                  `json:"expected"`
	EventID          string                    `json:"event_id"`
	PayloadSummary   string                    `json:"payload_summary"`
	Sender           *contracts.EnvelopeSender `json:"sender"`
	State            string                    `json:"state"`
	Recipient        string                    `json:"recipient"`
	RecipientState   string                    `json:"recipient_state"`
	Duplicate        bool                      `json:"duplicate"`
	Kept             bool                      `json:"kept"`
	Holder           string                    `json:"holder"`
	HolderState      string                    `json:"holder_state"`
	HolderEpoch      uint64                    `json:"holder_epoch"`
	Recipients       *int                      `json:"recipients"`
	Connected        *int                      `json:"recipients_connected"`
	Warnings         []string                  `json:"warnings"`
	SessionID        string                    `json:"session_id"`
	ClientInstanceID string                    `json:"client_instance_id"`
	Title            string                    `json:"title"`
	Dir              string                    `json:"dir"`
	Topics           []string                  `json:"topics"`
	Roles            []string                  `json:"roles"`
	LastSeen         int64                     `json:"last_seen"`
	FromRecord       bool                      `json:"from_record"`
}

func (a answer) says(t *testing.T, status int) said {
	t.Helper()
	require.Equal(t, status, a.status, a.body)
	var body said
	require.NoError(t, json.Unmarshal([]byte(a.body), &body), a.body)
	return body
}

func (h *hub) call(caller Caller, method, path string, body any, headers ...string) answer {
	h.t.Helper()
	var text io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		require.NoError(h.t, err)
		text = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(context.WithValue(h.t.Context(), callerKey{}, caller), method, path, text)
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	return h.serve(request)
}

func (h *hub) serve(request *http.Request) answer {
	response := httptest.NewRecorder()
	h.routes.ServeHTTP(response, request)
	return answer{status: response.Code, header: response.Header(), body: response.Body.String()}
}

func (h *hub) requests(subject string) func() []string {
	h.t.Helper()
	heard, err := h.admin.SubscribeSync(subject)
	require.NoError(h.t, err)
	require.NoError(h.t, h.admin.Flush())
	return func() []string {
		h.t.Helper()
		require.NoError(h.t, h.admin.Flush())
		var bodies []string
		for {
			pending, _, err := heard.Pending()
			require.NoError(h.t, err)
			if pending == 0 {
				return bodies
			}
			request, err := heard.NextMsg(time.Second)
			require.NoError(h.t, err)
			bodies = append(bodies, string(request.Data))
		}
	}
}

type fields = map[string]any

func (h *hub) send(caller Caller, body fields, headers ...string) answer {
	h.t.Helper()
	return h.call(caller, http.MethodPost, sendRoute, body, headers...)
}

func (h *hub) publish(caller Caller, body fields, headers ...string) answer {
	h.t.Helper()
	return h.call(caller, http.MethodPost, publishRoute, body, headers...)
}

func (h *hub) get(caller Caller, path string) answer {
	h.t.Helper()
	return h.call(caller, http.MethodGet, path, nil)
}

func (h *hub) stored(chosen func(subject string) bool) []contracts.Envelope {
	h.t.Helper()
	info, err := h.js.StreamInfo(bus.Stream)
	require.NoError(h.t, err)
	var found []contracts.Envelope
	for seq := max(1, info.State.FirstSeq); seq <= info.State.LastSeq; seq++ {
		message, err := h.js.GetMsg(bus.Stream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		require.NoError(h.t, err)
		if !chosen(message.Subject) {
			continue
		}
		item, err := roleframe.DecodeEnvelope(message.Data)
		require.NoError(h.t, err)
		found = append(found, item)
	}
	return found
}

func (h *hub) mailOf(session string) []contracts.Envelope {
	h.t.Helper()
	return h.stored(func(subject string) bool { return contracts.SubjectSession(subject) == session })
}

func (h *hub) onTopic(topic string) []contracts.Envelope {
	h.t.Helper()
	return h.stored(func(subject string) bool { return subject == topic })
}

func (h *hub) messages() []contracts.Envelope {
	h.t.Helper()
	return h.stored(func(subject string) bool { return !strings.HasPrefix(subject, native.SessionListPrefix) })
}

func counted(counter *metrics.Counter, label, value string) int64 {
	var total int64
	for _, sample := range counter.Samples() {
		if value == "" || slices.Contains(sample.Labels, [2]string{label, value}) {
			total += sample.Value
		}
	}
	return total
}

var errHushed = errors.New("the fake answers nothing")

type roleServiceFake struct {
	mu      sync.Mutex
	held    []native.RoleHeldBy
	states  map[string]native.HolderState
	unread  []native.RoleName
	nobody  native.LeaseResult
	answer  native.RoleSendAnswer
	garbled bool
	silent  bool
	asks    map[string]int
	sends   []native.RoleSendRequest
	service *nats.Subscription
}

func startRoleService(t *testing.T, conn *nats.Conn) *roleServiceFake {
	t.Helper()
	s := &roleServiceFake{states: map[string]native.HolderState{}, asks: map[string]int{}}
	service, err := conn.Subscribe(native.RoleServicePrefix+">", s.serve)
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	s.service = service
	return s
}

func (s *roleServiceFake) holds(session, project, role string, state native.HolderState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = append(slices.DeleteFunc(s.held, func(held native.RoleHeldBy) bool { return held.Project == project && held.Role == role }), native.RoleHeldBy{
		HeldRole: native.HeldRole{Role: role, Project: project, HolderEpoch: 3}, Session: session, ClientInstanceID: session + "-1",
	})
	slices.SortFunc(s.held, func(a, b native.RoleHeldBy) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Role, b.Role))
	})
	s.states[session] = state
}

func (s *roleServiceFake) answers(answer native.RoleSendAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func (s *roleServiceFake) garbles(garbled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.garbled = garbled
}

func (s *roleServiceFake) hushes() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = true
}

func (s *roleServiceFake) saysOfARoleThatNobodyHolds(result native.LeaseResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nobody = result
}

func (s *roleServiceFake) cannotRead(roles ...native.RoleName) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unread = roles
}

func (s *roleServiceFake) asked(verb string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asks[verb]
}

func (s *roleServiceFake) took() []native.RoleSendRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sends)
}

func (s *roleServiceFake) serve(question *nats.Msg) {
	verb, _, known := native.ParseRoleServiceSubject(question.Subject)
	if !known || question.Reply == "" {
		return
	}
	body, err := s.answerTo(verb, question)
	if errors.Is(err, errHushed) {
		return
	}
	reply := nats.NewMsg(question.Reply)
	reply.Data = body
	if err != nil {
		reply.Header.Set(micro.ErrorCodeHeader, "400")
		reply.Header.Set(micro.ErrorHeader, err.Error())
	}
	_ = question.RespondMsg(reply)
}

func (s *roleServiceFake) answerTo(verb string, question *nats.Msg) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks[verb]++
	if s.silent {
		return nil, errHushed
	}
	if s.garbled {
		return []byte("{}"), nil
	}
	if verb == native.RoleSendVerb {
		send, err := native.DecodeRoleSendRequest(question.Data)
		if err != nil {
			return nil, err
		}
		s.sends = append(s.sends, send)
		answer := s.answer
		answer.PublicationID = send.PublicationID
		return native.EncodeRoleSendAnswer(answer)
	}
	if _, err := native.DecodeRoleRequestAuthority([]byte(question.Header.Get(native.RoleAuthorityHeader))); err != nil {
		return nil, err
	}
	switch verb {
	case native.RoleHoldersVerb:
		asked, err := native.DecodeRoleHoldersRequest(question.Data)
		if err != nil {
			return nil, err
		}
		keyOf := func(held native.RoleHeldBy) string { return contracts.RoleClaimKey(held.Project, held.Role) }
		readable := slices.DeleteFunc(slices.Clone(s.held), func(held native.RoleHeldBy) bool {
			return slices.Contains(s.unread, native.RoleName{Project: held.Project, Role: held.Role})
		})
		rest := readable[1+slices.IndexFunc(readable, func(held native.RoleHeldBy) bool { return keyOf(held) == asked.After }):]
		side := native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1}
		page := native.RoleHoldersAnswer{
			Result: native.RoleHoldersResultPage, Small: side, Rest: side, Unreadable: s.unread, Holders: rest[:min(1, len(rest))],
		}
		if len(rest) > 1 {
			page.Next = keyOf(rest[0])
		}
		return native.EncodeRoleHoldersAnswer(page)
	case native.RoleCallVerbRead:
		asked, err := native.DecodeRoleLeaseReadRequest(question.Data)
		if err != nil {
			return nil, err
		}
		for _, held := range s.held {
			if held.Role == asked.Role && held.Project == asked.Project {
				return native.EncodeRoleLeaseRead(native.RoleLeaseRead{
					Result: native.LeaseResultLease, HolderEpoch: held.HolderEpoch,
					Holder: &native.RoleLeaseHolder{Session: held.Session, ClientInstanceID: held.ClientInstanceID, HolderState: s.states[held.Session]},
				})
			}
		}
		if s.nobody == native.LeaseResultUnavailable {
			return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: s.nobody, RetryAfterMs: 5000})
		}
		return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
	}
	return nil, errors.New("the fake serves no " + verb)
}
