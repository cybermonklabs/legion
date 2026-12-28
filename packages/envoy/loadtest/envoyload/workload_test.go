package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testexec"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		return storetest.RunProcesses(1, 1, func(int) int { return testwait.Run(m) }, false)
	}))
}

type workloadTestRig struct {
	mu                         sync.Mutex
	conn                       *nats.Conn
	js                         nats.JetStreamContext
	kv                         nats.KeyValue
	registrations              map[string]listenerwire.SubscribeRequest
	roles                      map[string]string
	sequence                   atomic.Uint64
	probes                     atomic.Int64
	frames                     atomic.Int64
	webhooks                   atomic.Int64
	metricsReads               atomic.Int64
	secretFile                 string
	subscribes                 []workloadTestSubscribe
	unsubscribes               []workloadTestUnsubscribe
	roleInstances              map[string]string
	deletes                    []workloadTestDelete
	beforeSubscribe            func(*http.Request, listenerwire.SubscribeRequest) error
	withhold                   bool
	loadBefore                 bool
	refuseWebhook              func() int
	refuseRegistration, lapsed func(session string) bool
	metrics                    []byte
	countAtSend                bool
	sessionHosts               map[string]string
	relayed                    map[string]int64
	unheard                    map[string][]*nats.Msg
	unanswered                 map[string]map[*nats.Msg]bool
	roleSets                   []workloadTestRoleSet
	discard                    func(string, *nats.RawStreamMsg) error
	rolePublishes              []workloadTestRolePublish
	lostRows                   func(host, session string) bool
	refuseRows                 bool
	relay                      func(host, recipient, text string, publish func())
	answerAfter                func(path, body string) time.Duration
	held                       *heldTimes
	kept                       map[string][]func(session string) error
}

type workloadTestRoleSet struct {
	role    string
	session string
	at      time.Time
}

type workloadTestRolePublish struct {
	host          string
	role          string
	sourceSession string
	authorization string
	at            time.Time
}

type workloadTestSubscribe struct {
	session  string
	instance string
	at       time.Time
	answered time.Time
}

type workloadTestUnsubscribe struct {
	session  string
	topics   []string
	instance string
}

type workloadTestDelete struct {
	session  string
	instance string
}

func (r *workloadTestRig) listener(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(r.answering(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if session, ok := strings.CutPrefix(req.URL.Path, "/v1/sessions/"); ok && req.Method == http.MethodDelete {
			r.mu.Lock()
			delete(r.registrations, session)
			r.deletes = append(r.deletes, workloadTestDelete{session: session, instance: req.URL.Query().Get("client_instance_id")})
			r.mu.Unlock()
			_, _ = w.Write([]byte(`{"deleted":true}`))
			return
		}
		if role, ok := strings.CutPrefix(req.URL.Path, "/v1/roles/"); ok && req.Method == http.MethodGet {
			r.mu.Lock()
			holder, instance := r.roles[role], r.roleInstances[role]
			r.mu.Unlock()
			if holder == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no session holds the role","reason":"unclaimed","claim_revision":0}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"holder": holder, "client_instance_id": instance, "claim_revision": 1})
			return
		}
		switch req.URL.Path {
		case "/readyz":
			if file := r.webhookSecretFile(); file != "" {
				if _, err := os.Stat(file); err != nil {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
					return
				}
			}
			_, _ = w.Write([]byte(`{"status":"serving"}`))
		case "/v1":
			r.probes.Add(1)
			http.NotFound(w, req)
		case "/metrics":
			r.probes.Add(1)
			r.metricsReads.Add(1)
			r.mu.Lock()
			body := r.metrics
			if r.countAtSend {
				body = faultTestMetrics(r.relayed[req.Host])
			}
			r.mu.Unlock()
			if body == nil {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = w.Write(body)
		case "/v1/interests/subscribe":
			var body listenerwire.SubscribeRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			if r.refuseRegistration != nil && r.refuseRegistration(body.SessionID) {
				http.Error(w, `{"error":"the session consumer could not be read or created","reason":"consumer_error"}`, http.StatusServiceUnavailable)
				return
			}
			if r.beforeSubscribe != nil {
				if err := r.beforeSubscribe(req, body); err != nil {
					http.Error(w, err.Error(), http.StatusRequestTimeout)
					return
				}
			}
			r.mu.Lock()
			r.registrations[body.SessionID] = body
			if r.sessionHosts == nil {
				r.sessionHosts = map[string]string{}
			}
			from := r.sessionHosts[body.SessionID]
			r.sessionHosts[body.SessionID] = req.Host
			r.subscribes = append(r.subscribes, workloadTestSubscribe{session: body.SessionID, instance: body.ClientInstanceID, at: time.Now()})
			taken, unheard := len(r.subscribes)-1, r.unheard[body.SessionID]
			delete(r.unheard, body.SessionID)
			if from != "" && from != req.Host {
				unheard = slices.AppendSeq(unheard, maps.Keys(r.unanswered[body.SessionID]))
			}
			r.mu.Unlock()
			for _, frame := range unheard {
				if err := r.conn.PublishMsg(frame); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
			if _, err := r.kv.Put(body.SessionID, workloadRaw(body)); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			r.mu.Lock()
			r.subscribes[taken].answered = time.Now()
			r.mu.Unlock()
			_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
				Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "load-test-stream", ConsumerStart: 1,
			}})
		case "/v1/interests/unsubscribe":
			var body listenerwire.UnsubscribeRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			r.mu.Lock()
			if registration, ok := r.registrations[body.SessionID]; ok && len(body.Topics) > 0 {
				registration.Topics = slices.DeleteFunc(slices.Clone(registration.Topics), func(topic string) bool { return slices.Contains(body.Topics, topic) })
				r.registrations[body.SessionID] = registration
			} else {
				delete(r.registrations, body.SessionID)
			}
			for _, topic := range body.Topics {
				if role, ok := strings.CutPrefix(topic, "notifications.role."); ok && r.roles[role] == body.SessionID {
					delete(r.roles, role)
				}
			}
			r.unsubscribes = append(r.unsubscribes, workloadTestUnsubscribe{session: body.SessionID, topics: body.Topics, instance: body.ClientInstanceID})
			r.mu.Unlock()
			_ = json.NewEncoder(w).Encode(listenerwire.UnsubscribeResponse{Removed: append([]string{}, body.Topics...)})
		case "/v1/interests/":
			if r.refuseRows {
				http.Error(w, `{"error":"the list is being read again"}`, http.StatusServiceUnavailable)
				return
			}
			rows := []listenerwire.InterestRow{}
			r.mu.Lock()
			for id, registration := range r.registrations {
				if r.lostRows != nil && r.lostRows(req.Host, id) {
					continue
				}
				topics := slices.Clone(registration.Topics)
				for role, holder := range r.roles {
					if holder == id {
						topics = append(topics, contracts.RoleTopicPrefix+role)
					}
				}
				rows = append(rows, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: topics}, LastSeen: time.Now().UnixMilli()})
			}
			r.mu.Unlock()
			_ = json.NewEncoder(w).Encode(rows)
		case "/v1/roles/set":
			var body listenerwire.RoleSetRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			r.mu.Lock()
			r.roles[body.Role] = body.SessionID
			r.roleSets = append(r.roleSets, workloadTestRoleSet{role: body.Role, session: body.SessionID, at: time.Now()})
			if r.roleInstances == nil {
				r.roleInstances = map[string]string{}
			}
			r.roleInstances[body.Role] = body.ClientInstanceID
			forwards := r.kept[body.Role]
			delete(r.kept, body.Role)
			r.mu.Unlock()
			for _, forward := range forwards {
				if err := forward(body.SessionID); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v1/messages/send":
			var body listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			if r.lapsed != nil && r.lapsed(body.TargetSession) {
				http.Error(w, `{"error":"no live session `+body.TargetSession+`","state":"unresponsive"}`, http.StatusNotFound)
				return
			}
			subject := "notifications.agent." + body.TargetSession
			if err := r.deliver(req.Host, subject, subject, "", body.SourceSession, body.Message, []string{body.TargetSession}); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v1/messages/publish":
			var body listenerwire.PublishRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			var recipients []string
			subject, role := body.Topic, ""
			r.mu.Lock()
			if strings.HasPrefix(subject, "notifications.role.") {
				role = strings.TrimPrefix(subject, "notifications.role.")
				r.rolePublishes = append(r.rolePublishes, workloadTestRolePublish{host: req.Host, role: role, sourceSession: body.SourceSession,
					authorization: req.Header.Get("Authorization"), at: time.Now()})
				holder, held := r.roles[role]
				if !held && body.SourceSession == "" {
					r.mu.Unlock()
					http.Error(w, `{"error":"no holder for role `+role+`; nothing was kept","reason":"unclaimed"}`, http.StatusNotFound)
					return
				}
				if !held {
					id := fmt.Sprintf("stub-%d", r.sequence.Add(1))
					if r.kept == nil {
						r.kept = map[string][]func(string) error{}
					}
					r.kept[role] = append(r.kept[role], func(session string) error {
						return r.deliverAs(req.Host, id, "notifications.agent."+session, body.Topic, role, body.SourceSession, body.Message, []string{session})
					})
					r.mu.Unlock()
					if err := r.deliverAs(req.Host, id, bus.KeptRoleSubject(role), body.Topic, role, body.SourceSession, body.Message, nil); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					_, _ = w.Write([]byte(`{}`))
					return
				}
				if r.lapsed != nil && r.lapsed(holder) {
					r.mu.Unlock()
					http.Error(w, `{"error":"role `+role+` holder `+holder+` lapsed; claim retained","reason":"holder_lapsed","holder":"`+holder+`"}`, http.StatusNotFound)
					return
				}
				recipients = append(recipients, holder)
				subject = "notifications.agent." + holder
			} else {
				for id, registration := range r.registrations {
					if slices.Contains(registration.Topics, subject) {
						recipients = append(recipients, id)
					}
				}
			}
			r.mu.Unlock()
			if err := r.deliver(req.Host, subject, body.Topic, role, body.SourceSession, body.Message, recipients); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/webhook/github", "/webhook/slack":
			r.webhooks.Add(1)
			if r.refuseWebhook != nil {
				if status := r.refuseWebhook(); status != 0 {
					http.Error(w, "refused", status)
					return
				}
			}
			if req.Header.Get("X-Hub-Signature-256") == "" && req.Header.Get("X-Slack-Signature") == "" {
				http.Error(w, "no signature", 401)
				return
			}
			if file := r.webhookSecretFile(); file != "" {
				signed, err := signedWithSecretIn(req, file)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				if !signed {
					http.Error(w, "signed with another secret", 401)
					return
				}
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (r *workloadTestRig) answering(serve http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.answerAfter == nil {
			serve(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		serve(answer, req)
		if err := r.held.sleep(req.Context(), r.answerAfter(req.URL.Path, string(body))); err != nil {
			return
		}
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	})
}

func (r *workloadTestRig) awaitRegistered(ctx context.Context, session, host string) bool {
	registered := func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.sessionHosts[session] == host
	}
	for !registered() {
		if workloadSleep(ctx, time.Millisecond) != nil {
			return false
		}
	}
	return true
}

// A slow session needs each message to wait for it before it gives the receipt of the one before, and a busy machine
// can pause for longer than its interval between two sends.
func (r *workloadTestRig) relayTogether(count int, of func(text string) bool) {
	var mu sync.Mutex
	var waiting []func()
	r.relay = func(_, _, text string, publish func()) {
		if !of(text) {
			publish()
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if waiting = append(waiting, publish); len(waiting) == count {
			for _, publish := range waiting {
				publish()
			}
			waiting = nil
		}
	}
}

func (r *workloadTestRig) holdMoves(ctx context.Context, after func(text string) time.Duration) {
	r.relay = func(host, recipient, text string, publish func()) {
		wait, moves := after(text), movesSessions(text)
		if wait == 0 && !moves {
			publish()
			return
		}
		go func() {
			if moves && !r.awaitRegistered(ctx, recipient, host) {
				return
			}
			if r.held.sleep(ctx, wait) == nil {
				publish()
			}
		}()
	}
}

func movesSessions(text string) bool {
	return strings.Contains(text, "rolling_restart") || strings.Contains(text, "kill_delivering_replica")
}

func (r *workloadTestRig) webhookSecretFile() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.secretFile
}

func (r *workloadTestRig) subscribeTimes(session string) []time.Time {
	var times []time.Time
	for _, subscribe := range r.subscribesOf(session) {
		times = append(times, subscribe.at)
	}
	return times
}

func (r *workloadTestRig) subscribesOf(session string) []workloadTestSubscribe {
	r.mu.Lock()
	defer r.mu.Unlock()
	var subscribes []workloadTestSubscribe
	for _, subscribe := range r.subscribes {
		if subscribe.session == session {
			subscribes = append(subscribes, subscribe)
		}
	}
	return subscribes
}

func (r *workloadTestRig) sessionSubscribes() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := map[string]int{}
	for _, subscribe := range r.subscribes {
		if strings.HasPrefix(subscribe.session, "load-session-") {
			counts[subscribe.session]++
		}
	}
	return counts
}

func (r *workloadTestRig) sessionUnsubscribes() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := map[string]int{}
	for _, unsubscribe := range r.unsubscribes {
		if len(unsubscribe.topics) == 0 {
			counts[unsubscribe.session]++
		}
	}
	return counts
}

func (r *workloadTestRig) instanceOf(session string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, subscribe := range r.subscribes {
		if subscribe.session == session {
			return subscribe.instance
		}
	}
	return ""
}

func (r *workloadTestRig) roleInstance(role string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.roleInstances[role]
}

func (r *workloadTestRig) sessionDeletes() []workloadTestDelete {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.deletes)
}

func (r *workloadTestRig) claimsOf(role string) []workloadTestRoleSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	var claims []workloadTestRoleSet
	for _, set := range r.roleSets {
		if set.role == role {
			claims = append(claims, set)
		}
	}
	return claims
}

func scheduleTopics(count int) []string {
	topics := make([]string, count)
	for i := range topics {
		topics[i] = scheduleTopic(i)
	}
	return topics
}

func (r *workloadTestRig) publishedToRoles() []workloadTestRolePublish {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.rolePublishes)
}

func signedWithSecretIn(req *http.Request, file string) (bool, error) {
	secret, err := os.ReadFile(file)
	if err != nil {
		return false, err
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return false, err
	}
	if req.URL.Path == "/webhook/github" {
		return req.Header.Get("X-Hub-Signature-256") == SignGitHubDelivery(string(secret), body), nil
	}
	ts, err := strconv.ParseInt(req.Header.Get("X-Slack-Request-Timestamp"), 10, 64)
	if err != nil {
		return false, nil
	}
	_, signature := SignSlackDelivery(string(secret), time.Unix(ts, 0), body)
	return req.Header.Get("X-Slack-Signature") == signature, nil
}

func (r *workloadTestRig) deliver(host, subject, original, role, sender, text string, recipients []string) error {
	if r.loadBefore && strings.HasPrefix(text, "load event ") {
		if err := r.deliver(host, subject, original, role, "", "Load workload", recipients); err != nil {
			return err
		}
	}
	return r.deliverAs(host, fmt.Sprintf("stub-%d", r.sequence.Add(1)), subject, original, role, sender, text, recipients)
}

func (r *workloadTestRig) deliverAs(host, id, subject, original, role, sender, text string, recipients []string) error {
	envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id,
		Topic: original, Role: role, SourceSession: sender, DedupeKey: id, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "Stub delivery", Payload: text}
	ack, err := r.js.Publish(subject, workloadRaw(envelope))
	if err != nil {
		return err
	}
	stored, err := r.js.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		return err
	}
	if r.withhold {
		return nil
	}
	return r.relayStored(host, stored, original, recipients)
}

func (r *workloadTestRig) relayTopics(options *WorkloadRuntimeOptions, work func() *loadWorkload) {
	options.SetupHooks = append(options.SetupHooks, NamedSetupHook{Name: "stub-relay", Hook: func(_ context.Context, setup *SetupContext) error {
		work().js = workloadTestRelay{JetStream: setup.JetStream, rig: r}
		return nil
	}})
}

type workloadTestRelay struct {
	jetstream.JetStream
	rig *workloadTestRig
}

func (s workloadTestRelay) Publish(ctx context.Context, subject string, data []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	ack, err := s.JetStream.Publish(ctx, subject, data, opts...)
	if err != nil {
		return nil, err
	}
	var followers []string
	s.rig.mu.Lock()
	for id, registration := range s.rig.registrations {
		if slices.Contains(registration.Topics, subject) {
			followers = append(followers, id)
		}
	}
	s.rig.mu.Unlock()
	stored, err := s.rig.js.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		return nil, err
	}
	return ack, s.rig.relayStored("", stored, subject, followers)
}

func (r *workloadTestRig) relayStored(host string, stored *nats.RawStreamMsg, original string, recipients []string) error {
	for _, recipient := range recipients {
		if r.discard != nil {
			if err := r.discard(recipient, stored); err != nil {
				if errors.Is(err, errTestStoredDiscard) {
					continue
				}
				return err
			}
		}
		message := nats.NewMsg(bus.DeliverSubject(recipient))
		message.Reply = nats.NewInbox() + "." + recipient + ".answer"
		message.Data = stored.Data
		message.Header.Set(listenerclient.HeaderSubject, original)
		message.Header.Set(listenerclient.HeaderStreamSeq, strconv.FormatUint(stored.Sequence, 10))
		message.Header.Set(listenerclient.HeaderStreamID, "load-test-stream")
		message.Header.Set(listenerclient.HeaderStoredAt, stored.Time.Format(time.RFC3339Nano))
		message.Header.Set(listenerclient.HeaderDelivered, "1")
		sent := time.Now()
		if _, err := r.conn.Subscribe(message.Reply, func(answer *nats.Msg) {
			r.mu.Lock()
			delete(r.unanswered[recipient], message)
			r.mu.Unlock()
			if answer.Header.Get("Status") == "503" {
				r.keepUnheard(recipient, message, sent)
			}
		}); err != nil {
			return err
		}
		publish := func() error {
			r.mu.Lock()
			if r.unanswered == nil {
				r.unanswered = map[string]map[*nats.Msg]bool{}
			}
			if r.unanswered[recipient] == nil {
				r.unanswered[recipient] = map[*nats.Msg]bool{}
			}
			r.unanswered[recipient][message] = true
			r.mu.Unlock()
			return r.conn.PublishMsg(message)
		}
		if r.relay != nil {
			r.relay(host, recipient, string(stored.Data), func() { _ = publish() })
		} else if err := publish(); err != nil {
			return err
		}
		r.frames.Add(1)
		r.mu.Lock()
		if r.relayed == nil {
			r.relayed = map[string]int64{}
		}
		r.relayed[r.sessionHosts[recipient]]++
		r.mu.Unlock()
	}
	return r.conn.Flush()
}

func (r *workloadTestRig) keepUnheard(recipient string, frame *nats.Msg, sent time.Time) {
	r.mu.Lock()
	registered := slices.ContainsFunc(r.subscribes, func(s workloadTestSubscribe) bool { return s.session == recipient && s.at.After(sent) })
	if !registered {
		if r.unheard == nil {
			r.unheard = map[string][]*nats.Msg{}
		}
		r.unheard[recipient] = append(r.unheard[recipient], frame)
	}
	r.mu.Unlock()
	if registered {
		_ = r.conn.PublishMsg(frame)
	}
}

type workloadTestNodes struct {
	killed  atomic.Bool
	started atomic.Bool
	leader  atomic.Value
	conn    *nats.Conn
}

func (n *workloadTestNodes) KillServer(context.Context, string) error {
	n.killed.Store(true)
	return nil
}
func (n *workloadTestNodes) RestartServer(context.Context, string) error {
	n.started.Store(true)
	return nil
}
func (n *workloadTestNodes) WaitServer(context.Context, string) error { return nil }
func (n *workloadTestNodes) ServerID(context.Context, string) (string, error) {
	switch {
	case !n.killed.Load():
		return "first process", nil
	case !n.started.Load():
		return "", syscall.ECONNREFUSED
	}
	return "second process", nil
}
func (n *workloadTestNodes) MoveStreamLeader(_ context.Context, name string) (string, error) {
	n.leader.Store(name)
	return "stub-leader", nil
}
func (n *workloadTestNodes) StreamLeadership(context.Context) (StreamLeadership, error) {
	leads := StreamLeadership{Stream: "stub-leader", Meta: "stub-leader"}
	if name, moved := n.leader.Load().(string); moved && !n.killed.Load() {
		leads.Stream = name
	}
	return leads, nil
}
func (n *workloadTestNodes) WaitStreamAccepts(ctx context.Context) (StreamAcceptance, error) {
	js, err := n.conn.JetStream()
	if err != nil {
		return StreamAcceptance{}, err
	}
	sent := time.Now()
	_, err = js.Publish("notifications.load.recovery", []byte(`{}`), nats.Context(ctx))
	return StreamAcceptance{SentAt: sent, AcceptedAt: time.Now()}, err
}

func workloadTestPorts(t *testing.T) []int {
	t.Helper()
	ports := make([]int, 4)
	for i := range ports {
		reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			t.Fatalf("reserve a loopback port: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Close(reservation) })
		ports[i] = port
	}
	return ports
}

func TestLoadWorkloadRunsEndToEndWithInProcessStubs(t *testing.T) {
	t.Parallel()
	for _, failBuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_build=%t", failBuild), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			rig := &workloadTestRig{registrations: map[string]listenerwire.SubscribeRequest{}, roles: map[string]string{}}
			first, second := rig.listener(t), rig.listener(t)
			pf, err := CommittedProfiles()
			if err != nil {
				t.Fatal(err)
			}
			version := pf.Versions[0].Name
			axes := map[string]float64{"live_sessions": 3.0 / 2169, "roles_held": 1.0 / 2008}
			profile, err := ResolveProfile(pf, version, "1", axes)
			if err != nil {
				t.Fatal(err)
			}
			profile.Axes.QuestionMapPerS.Value = 0
			program := func(machine, id, address string) RunProgram {
				return RunProgram{Program: "listener", MachineID: machine, Generations: []RunGeneration{{InstanceID: id, Address: strings.TrimPrefix(address, "http://"), InboxPrefix: "_INBOX." + id, NATSUser: "listener-" + id}}}
			}
			events := []ScheduledEvent{
				{Name: "reconnect_all", Phase: "steady", At: 200 * time.Millisecond},
				{Name: "kill_nats_server", Phase: "steady", At: 350 * time.Millisecond, Params: map[string]any{"server": "stub-peer", "down_for": "0s"}},
				{Name: "kill_delivering_replica", Phase: "steady", At: 500 * time.Millisecond, Params: map[string]any{"machine_id": "machine-0", "messages_after_move": 2}},
				{Name: "revoke_credential", Phase: "steady", At: 800 * time.Millisecond, Params: map[string]any{"sessions": 1}},
			}
			effective := &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}, Settle: 2 * time.Second,
				Builds: []BuildSpec{{Program: "listener", Commit: testHarnessCommit, BeforeCounters: true},
					{Program: "dispatch", Digest: "example.invalid/load@sha256:" + strings.Repeat("a", 64), BeforeCounters: true}},
				Run: RunFile{Executor: ExecutorLoad, Driver: "listener", Seed: 7, Dispatch: "off", ObserverServer: "nats-0",
					Programs: []RunProgram{program("machine-0", "listener-0", first.URL), program("machine-1", "listener-1", second.URL)},
					Sessions: []SessionShare{{MachineID: "machine-0", Share: 0.5}, {MachineID: "machine-1", Share: 0.5}},
					Phases:   []RunPhase{{Name: "steady", Profile: version, Scale: "1", Axes: axes}},
				},
				Phases: []EffectivePhase{{Name: "steady", Profiles: []ResolvedProfile{profile}, Duration: 3 * time.Minute, Events: events}},
			}
			store := newMemoryStore()
			rec := testRecorder(store, "load-e2e", "pod-1", time.Now().UTC(), ExecutorLoad)
			workDir := t.TempDir()
			var builds, fetches atomic.Int64
			builder := func(_ context.Context, _ BuildSpec, out string) error {
				builds.Add(1)
				return testexec.WriteFile(out, []byte("#!/bin/sh\nprintf 'instance=%s\\n' \"$ENVOY_INSTANCE_ID\"\nprintf 'stderr complete\\n' >&2\nexec sleep 60\n"), 0o755)
			}
			fetcher := func(_ context.Context, _, _, out string) error {
				fetches.Add(1)
				if failBuild {
					return errors.New("injected image fetch failure")
				}
				return testexec.WriteFile(out, []byte("unused built Dispatch"), 0o755)
			}
			ports := workloadTestPorts(t)
			fixtureRead := capturedStepReader(t)
			noAudit := capturedBytes(t, "audit/subsz-ENVOY-before.json")
			nodes := &workloadTestNodes{}
			var server *natsserver.Server
			var clusterStarts atomic.Int64
			options := WorkloadRuntimeOptions{
				Servers: []WorkloadServer{{Name: "nats-0", ClientPort: ports[0], MonitorPort: ports[1], ProfPort: ports[2], ClusterPort: ports[3]}},
				Fetch:   fetcher, Build: builder, ReadyTimeout: 5 * time.Second, SampleInterval: 100 * time.Millisecond,
				NATSController: nodes, LeaderSettle: time.Millisecond, RevokedWatch: 500 * time.Millisecond,
				ReadStep: func(ctx context.Context, node StepServer, path string) ([]byte, error) {
					if strings.HasPrefix(path, "/subsz?") {
						return noAudit, nil
					}
					return fixtureRead(ctx, node, path)
				},
				StartCluster: func(_ context.Context, auth AuthClusterSpec, configs []string) error {
					clusterStarts.Add(1)
					if _, err := store.ReadObject(ctx, startedObject, ""); err != nil {
						return fmt.Errorf("cluster started before started.json: %w", err)
					}
					rawConf, err := os.ReadFile(configs[0])
					if err != nil {
						return err
					}
					standalone := regexp.MustCompile(`(?s)"cluster":\s*\{.*?\},\s*`).ReplaceAll(rawConf, nil)
					if err := os.WriteFile(configs[0], standalone, 0o600); err != nil {
						return err
					}
					config, err := natsserver.ProcessConfigFile(configs[0])
					if err != nil {
						return err
					}
					config.NoSigs, config.NoLog = true, true
					server, err = natsserver.NewServer(config)
					if err != nil {
						return err
					}
					go server.Start()
					t.Cleanup(server.Shutdown)
					if !workloadTestServerReady(t, server) {
						return errors.New("in-process NATS did not become ready")
					}
					user, _ := auth.User(HarnessAdminUser)
					rig.conn, err = nats.Connect(server.ClientURL(), nats.UserInfo(user.Name, user.Password))
					if err != nil {
						return err
					}
					t.Cleanup(rig.conn.Close)
					nodes.conn = rig.conn
					rig.js, err = rig.conn.JetStream(nats.MaxWait(workloadTestJetStreamWait))
					if err != nil {
						return err
					}
					ready, stop := context.WithTimeout(ctx, 10*time.Second)
					defer stop()
					var lastErr error
					for {
						rig.kv, lastErr = rig.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "load_measurements", Storage: nats.FileStorage, Replicas: 1})
						if lastErr == nil {
							return nil
						}
						if err := workloadSleep(ready, 20*time.Millisecond); err != nil {
							return fmt.Errorf("CreateKeyValue: %w (last=%v)", err, lastErr)
						}
					}
				},
				ReloadAuth: func(context.Context, AuthClusterSpec) error { return server.Reload() },
				Schedule: func(resolved ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
					if live, held := peakNear(resolved.Axes.LiveSessions.Value), peakNear(resolved.Axes.RolesHeld.Value); live != 3 || held != 1 {
						return Schedule{}, fmt.Errorf("the schedule is asked for %d sessions and %d roles, want the effective axes' 3 and 1", live, held)
					}
					return resolvePhysicalSchedule(withAnswerRoom(Schedule{Seed: seed, Duration: time.Second,
						Sessions: []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}, {ID: 1, Topics: 1, RegistrationInterval: time.Hour}, {ID: 2, Topics: 1, RegistrationInterval: time.Hour}},
						Roles:    []ProfileRole{{ID: 0, Session: 0}},
						Messages: []ProfileMessage{
							{At: 20 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{0}}}},
							{At: 30 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{1}}}},
							{At: 40 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: "role", IDs: []int{0}}}},
							{At: 60 * time.Millisecond, Family: "other"},
						}, Webhooks: []ProfileWebhook{{At: 80 * time.Millisecond, Route: "github", Event: "push"}},
					}))
				},
			}
			fakeEvaluatorRuntime(t, &options)
			var work *loadWorkload
			rig.relayTopics(&options, func() *loadWorkload { return work })
			rig.holdMoves(ctx, func(string) time.Duration { return 0 })
			ctx = WithWorkloadRuntimeOptions(ctx, options)
			attempt := &runAttempt{eff: effective, rec: rec, workDir: workDir, controlsDir: t.TempDir(), bound: 3 * time.Second,
				fetch: fetcher, build: builder, workload: func(ctx context.Context, oc *ObserverContext) (LoadWorkload, error) {
					built, err := buildLoadWorkload(ctx, oc)
					work, _ = built.(*loadWorkload)
					return built, err
				}}
			end, err := attempt.run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if builds.Load() != 1 || fetches.Load() != 1 {
				t.Fatalf("each target must be built once: builds=%d fetches=%d", builds.Load(), fetches.Load())
			}
			if len(end.Builds) != 2 {
				t.Fatalf("build records: %+v", end.Builds)
			}
			if failBuild {
				if end.Status != StatusFailed || end.LoadOffered || len(end.ProcessOutput) != 0 || clusterStarts.Load() != 0 {
					t.Fatalf("A3 offered load or started runtime: %+v", end)
				}
				if !slices.Equal(store.names(), []string{failedObject, startedObject}) {
					t.Fatalf("A3 objects: %v", store.names())
				}
				failed := storedEnd(t, store, failedObject)
				if failed.Builds[1].Error == nil || !strings.Contains(*failed.Builds[1].Error, "injected image fetch failure") {
					t.Fatalf("failed build evidence: %+v", failed.Builds)
				}
				return
			}
			if end.Status != StatusComplete || !end.LoadOffered || len(end.Failures) != 0 {
				t.Fatalf("end: status=%s failures=%q", end.Status, workloadRaw(end.Failures))
			}
			if len(end.ProcessOutput) != 3 {
				t.Fatalf("process output: %+v", end.ProcessOutput)
			}
			for _, output := range end.ProcessOutput {
				if problems := output.Problems(); len(problems) != 0 {
					t.Fatalf("unflushed child output: %v", problems)
				}
			}
			if clusterStarts.Load() != 1 || rig.probes.Load() < 4 || rig.frames.Load() == 0 || !nodes.killed.Load() || !nodes.started.Load() {
				t.Fatalf("missing runtime stages: cluster=%d probes=%d frames=%d", clusterStarts.Load(), rig.probes.Load(), rig.frames.Load())
			}
			if end.LoadSections == nil || len(end.EventParts) < 3 {
				t.Fatalf("load evidence: %+v", end.LoadSections)
			}
			var steps []StepRecord
			if err := json.Unmarshal(end.Steps, &steps); err != nil || len(steps) != 1 || !steps[0].Collection.Within5S {
				t.Fatalf("step collector: %+v %v", steps, err)
			}
			if len(steps[0].Servers[0].AdvisorySubscribers) == 0 {
				t.Fatal("the step omitted CheckNoAuditSubscribers")
			}
			var notRun []map[string]any
			if err := json.Unmarshal(end.NotRun, &notRun); err != nil || len(notRun) == 0 {
				t.Fatalf("404 not_served evidence: %s %v", end.NotRun, err)
			}
			summary, err := SummarizeR3(end)
			if err != nil {
				t.Fatal(err)
			}
			if missing := summary.Missing(); len(missing) != 0 {
				t.Fatalf("missing R3 fields: %v", missing)
			}
			var phases []struct {
				RampEndAt time.Time `json:"ramp_end_at"`
				EndedAt   time.Time `json:"ended_at"`
				Offered   struct {
					RoleSendsPerS float64 `json:"role_sends_per_s"`
				} `json:"offered"`
				RequestAnswers ObservationParts `json:"request_answers"`
			}
			if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the record's phases do not read as one: %v (%s)", err, end.LoadSections.Phases)
			}
			sends, control := 0, 0
			for _, line := range timingTestLines(t, store, phases[0].RequestAnswers.Parts) {
				var answer workloadAnswer
				if json.Unmarshal(line.Value, &answer) == nil && answer.Kind == "send_role" && !answer.StartedAt.Before(phases[0].RampEndAt) && answer.StartedAt.Before(phases[0].EndedAt) {
					if answer.Control {
						control++
					} else {
						sends++
					}
				}
			}
			if got := phases[0].Offered.RoleSendsPerS * phases[0].EndedAt.Sub(phases[0].RampEndAt).Seconds(); sends == 0 || control == 0 || math.Abs(got-float64(sends)) > 1e-6 {
				t.Errorf("the window's rows hold %d role sends of its schedule and %d of its events, and %g are counted as offered", sends, control, got)
			}
			if len(end.Finalizers) != 1 || end.Finalizers[0].Verdict != VerdictPass {
				t.Fatalf("observer finalization: %+v", end.Finalizers)
			}
			published := storedEnd(t, store, resultsObject)
			if published.Status != StatusComplete || !slices.Contains(store.names(), startedObject) || slices.Contains(store.names(), failedObject) {
				t.Fatalf("single durable results object: %v", store.names())
			}
			if _, err := os.Stat(filepath.Join(workDir, "bin", "ready")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Every event that a real listener serves shows its effect there, and so does a lost publish
// answer: each record is made, which its maker allows only once it has seen the effect. The slow
// recipients wait longer than the listener does before it sends a frame again.
func TestTheEventsShowTheirEffectsOnRealListeners(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Minute)
	defer cancel()
	one := map[string]any{"sessions": 1}
	events := []ScheduledEvent{
		{Name: "register", Params: map[string]any{"sessions": 5}},
		{Name: "reconnect", Params: one},
		{Name: "new_delivery_epoch", Params: one},
		{Name: "slow_recipients", Params: map[string]any{"share": 0.2}},
		{Name: "absent_recipients", Params: map[string]any{"share": 0.1}},
		{Name: "revoke_credential", Params: one},
		{Name: "rolling_restart", Params: map[string]any{"machine_id": "machine-0", "new_instance_id": "listener-0-b", "messages_after_move": 2}},
		{Name: "clean_stop", Params: one},
		{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "machine-1", "messages_after_move": 2}},
	}
	for i := range events {
		events[i].Phase, events[i].At = "steady", time.Duration(100+50*i)*time.Millisecond
	}
	run := newWorkloadTestRun(ctx, t, events)
	run.effective.Settle, run.options.ReadyTimeout, run.options.SlowInterval = 30*time.Second, time.Minute, 3500*time.Millisecond
	run.effective.Phases[0].Fault = &ScheduledEvent{Name: "lost_publish_answer", Phase: "steady"}
	driverTestUseRealListeners(t, run, listenertest.Binary(t, listenertest.Build{}))
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &run.effective.Run.Programs[0]
	restarted.Generations = append(restarted.Generations, RunGeneration{InstanceID: "listener-0-b", Address: net.JoinHostPort(host, strconv.Itoa(ports[0])),
		InboxPrefix: "_INBOX.listener-0-b", NATSUser: "listener-listener-0-b"})
	end := run.run(ctx, t, "events-on-real-listeners")

	type record struct {
		Outcome      string          `json:"outcome"`
		Error        *string         `json:"error"`
		Sessions     json.RawMessage `json:"sessions"`
		ReceiptWaits LatencySummary  `json:"receipt_waits"`
		Agree        bool            `json:"agree"`
	}
	var made, faults map[string][]record
	if err := errors.Join(json.Unmarshal(end.LoadSections.Events, &made), json.Unmarshal(end.LoadSections.Faults, &faults)); err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if records := made[event.Name]; len(records) != 1 || records[0].Outcome != "made" {
			t.Errorf("%s is recorded as %s, want it made once", event.Name, workloadRaw(records))
		}
	}
	if lost := faults["lost_publish_answer"]; len(lost) != 1 || lost[0].Outcome != "made" || !lost[0].Agree {
		t.Errorf("lost_publish_answer is recorded as %s, want it made with its three sides in agreement", workloadRaw(lost))
	}
	if slow := made["slow_recipients"]; len(slow) == 1 && (slow[0].ReceiptWaits.Count != 4 || slow[0].ReceiptWaits.P50MS == nil || *slow[0].ReceiptWaits.P50MS < 3450) {
		t.Errorf("the slow sessions' messages waited %s, want 4 waits of 3.5 seconds or more", workloadRaw(slow[0].ReceiptWaits))
	}
	var phases []jvPhase
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil {
		t.Fatal(err)
	}
	wakes, leftOut := 0, 0
	for _, p := range phases {
		leftOut += p.Load.ControlWakes
		var stored []StoredMessage
		if err := json.Unmarshal(p.StoredRows, &stored); err != nil {
			t.Fatal(err)
		}
		for _, m := range stored {
			if m.Subject == bus.LegionWakeTopic && m.Control {
				wakes++
			}
		}
	}
	if wakes == 0 || leftOut != wakes {
		t.Errorf("%d wakes that the listeners stored for the events' own messages are marked as such, and the load leaves out %d, want the same number and some", wakes, leftOut)
	}
	if end.Status != StatusComplete || len(end.Failures) != 0 || t.Failed() {
		t.Fatalf("status %s, failures %s%s", end.Status, workloadRaw(end.Failures), storedProgramOutput(run.store, "listener-"))
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

type workloadFaultRecord struct {
	Outcome          string           `json:"outcome"`
	Error            string           `json:"error"`
	Evidence         []EventEvidence  `json:"evidence"`
	Boundaries       faultBoundaries  `json:"boundaries"`
	Every            int              `json:"every"`
	Dropped          int              `json:"dropped"`
	Lost             int              `json:"lost"`
	LostShare        *float64         `json:"lost_share"`
	AbsentShare      float64          `json:"absent_share"`
	Snapshots        []ObjectRef      `json:"snapshots"`
	DistinctReceipts int64            `json:"distinct_receipts"`
	Excess           int64            `json:"excess"`
	DeliveredCounter map[string]int64 `json:"delivered_counter"`
}

type workloadFaultPhase struct {
	EndedAt         time.Time               `json:"ended_at"`
	Counts          StorageToReceiptSummary `json:"counts"`
	Lost            []LostDelivery          `json:"lost_deliveries"`
	SettledAt       *time.Time              `json:"settled_at"`
	ComparisonCutAt time.Time               `json:"comparison_cut_at"`
	Frames          []FrameTranscript       `json:"recipient_transcripts"`
}

func storedFaultRecord(t *testing.T, store memoryStore, fault string) (workloadFaultRecord, EndRecord) {
	t.Helper()
	recorded := storedEnd(t, store, resultsObject)
	if recorded.LoadSections == nil {
		t.Fatalf("results.json holds no load sections: status %s, failures %s", recorded.Status, workloadRaw(recorded.Failures))
	}
	var faults map[string][]workloadFaultRecord
	if err := json.Unmarshal(recorded.LoadSections.Faults, &faults); err != nil || len(faults[fault]) != 1 {
		t.Fatalf("results.json records the faults %s (%v), want one %s record; failures %s", recorded.LoadSections.Faults, err, fault, workloadRaw(recorded.Failures))
	}
	return faults[fault][0], recorded
}

func storedFaultPhase(t *testing.T, recorded EndRecord) workloadFaultPhase {
	t.Helper()
	var phases []workloadFaultPhase
	if err := json.Unmarshal(recorded.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("results.json records %d phases (%v), want one", len(phases), err)
	}
	return phases[0]
}

func faultEvidenceOf(t *testing.T, evidence []EventEvidence, kind string, value any) {
	t.Helper()
	i := slices.IndexFunc(evidence, func(e EventEvidence) bool { return e.Kind == kind })
	if i < 0 {
		t.Fatalf("the record holds no %s evidence: %+v", kind, evidence)
	}
	if err := json.Unmarshal([]byte(evidence[i].Detail), value); err != nil {
		t.Fatalf("the %s evidence %s does not read: %v", kind, evidence[i].Detail, err)
	}
}

func requireOrderedFaultBoundaries(t *testing.T, b faultBoundaries) {
	t.Helper()
	bounds := []struct {
		name string
		at   *time.Time
	}{{"armed_at", b.ArmedAt}, {"measured_from", b.MeasuredFrom}, {"workload_stopped_at", b.WorkloadStoppedAt},
		{"settled_at", b.SettledAt}, {"comparison_cut_at", b.ComparisonCutAt}, {"removed_at", b.RemovedAt}}
	for i, bound := range bounds {
		if bound.at == nil {
			t.Fatalf("the boundary %s is null: %s", bound.name, workloadRaw(b))
		}
		if i > 0 && bound.at.Before(*bounds[i-1].at) {
			t.Errorf("the boundary %s %v is before %s %v", bound.name, *bound.at, bounds[i-1].name, *bounds[i-1].at)
		}
	}
}

func TestDropAfterStorageIsPlantedOnTheNormalRunPath(t *testing.T) {
	t.Parallel()
	for _, keepLogs := range []bool{true, false} {
		t.Run(fmt.Sprintf("injector logs %v", keepLogs), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			run.effective.Settle = time.Second
			run.effective.Builds[0].Tags = []string{dropBuildTag}
			run.effective.Builds[0].Flags = map[string]string{"harnessDropEveryBuild": "2"}
			var metadataOnce sync.Once
			var metadataErr error
			run.rig.beforeSubscribe = func(_ *http.Request, _ listenerwire.SubscribeRequest) error {
				metadataOnce.Do(func() {
					info, err := run.rig.js.StreamInfo(bus.Stream)
					if err != nil {
						metadataErr = err
						return
					}
					info.Config.Metadata = map[string]string{bus.StreamIDMetadataKey: "load-test-stream"}
					_, metadataErr = run.rig.js.UpdateStream(&info.Config)
				})
				return metadataErr
			}
			phase := &run.effective.Phases[0]
			phase.Ramp = time.Second
			phase.Fault = &ScheduledEvent{Name: "drop_after_storage", Phase: phase.Name, Params: map[string]any{"every": 2}}
			schedule := run.options.Schedule
			run.options.Schedule = func(profile ResolvedProfile, seed int64, d time.Duration) (Schedule, error) {
				s, err := schedule(profile, seed, d)
				s.Duration = 2 * time.Second
				s.Messages = nil
				for i, at := range []time.Duration{20 * time.Millisecond, 60 * time.Millisecond, 1100 * time.Millisecond, 1150 * time.Millisecond, 1200 * time.Millisecond, 1250 * time.Millisecond, 1300 * time.Millisecond, 1350 * time.Millisecond} {
					s.Messages = append(s.Messages, ProfileMessage{At: at, Family: "agent", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{i % 3}}}})
				}
				if err != nil {
					return Schedule{}, err
				}
				return resolvePhysicalSchedule(s)
			}
			pipes := map[string]*os.File{}
			dir := t.TempDir()
			for _, instance := range []string{"listener-0", "listener-1"} {
				name := filepath.Join(dir, instance)
				if err := syscall.Mkfifo(name, 0o600); err != nil {
					t.Fatal(err)
				}
				pipe, err := os.OpenFile(name, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				pipes[instance] = pipe
				t.Cleanup(func() { _ = pipe.Close() })
			}
			run.options.Build = func(_ context.Context, _ BuildSpec, out string) error {
				return testexec.WriteFile(out, []byte("#!/bin/sh\nexec cat '"+dir+"/'\"$ENVOY_INSTANCE_ID\"\n"), 0o755)
			}
			var mu sync.Mutex
			var selected int
			run.rig.discard = func(session string, stored *nats.RawStreamMsg) error {
				mu.Lock()
				defer mu.Unlock()
				selected++
				if selected%2 != 0 {
					return nil
				}
				if keepLogs {
					spec, ok := run.work.sessions.spec(session)
					if !ok {
						return errors.New("discard recipient has no independent session")
					}
					info, err := run.rig.js.StreamInfo(bus.Stream)
					if err != nil {
						return err
					}
					machine := "machine-0"
					if spec.Listener == "listener-1" {
						machine = "machine-1"
					}
					line := discardTestLine(StoredDiscard{At: time.Now().UTC(), MachineID: machine, ProcessID: strconv.Itoa(run.work.children[spec.Listener].PID()),
						SessionID: session, StreamID: info.Config.Metadata[bus.StreamIDMetadataKey], StreamSeq: stored.Sequence, Subject: stored.Subject,
						StoredAt: stored.Time, Delivered: 1, AckSent: true})
					if _, err := pipes[spec.Listener].Write(line); err != nil {
						return err
					}
				}
				return errTestStoredDiscard
			}
			run.run(ctx, t, "fault-drop-normal-path")
			record, recorded := storedFaultRecord(t, run.store, "drop_after_storage")
			phaseRecord := storedFaultPhase(t, recorded)
			if (record.Outcome == "made") != keepLogs {
				t.Fatalf("outcome=%s error=%q, injector logs=%v", record.Outcome, record.Error, keepLogs)
			}
			if phaseRecord.Counts.Lost != 3 || phaseRecord.Counts.Delivered != 3 || len(phaseRecord.Lost) != 3 || record.Lost != 3 {
				t.Fatalf("independent stored-to-recipient accounting changed with logs=%v: %+v, lost %+v", keepLogs, phaseRecord.Counts, phaseRecord.Lost)
			}
			var lostEvidence []LostDelivery
			faultEvidenceOf(t, record.Evidence, "lost_deliveries", &lostEvidence)
			if !slices.EqualFunc(phaseRecord.Lost, lostEvidence, sameLostDelivery) {
				t.Fatal("fault evidence replaced the independent full lost set")
			}
			for _, lost := range phaseRecord.Lost {
				raw, err := run.rig.js.GetMsg(bus.Stream, lost.StreamSeq)
				if err != nil {
					t.Fatalf("read physical store %d: %v", lost.StreamSeq, err)
				}
				if raw.Subject != lost.Subject || !raw.Time.Equal(lost.StoredAt) {
					t.Fatalf("lost identity has no physical store: %+v", lost)
				}
				if slices.ContainsFunc(phaseRecord.Frames, func(f FrameTranscript) bool { return f.SessionID == lost.SessionID && f.StreamSeq == lost.StreamSeq }) {
					t.Fatal("discard became a recipient transcript")
				}
			}
			requireOrderedFaultBoundaries(t, record.Boundaries)
			requireStoredRecordSchema(t, run.store, resultsObject)
		})
	}
}

var errTestStoredDiscard = errors.New("selected stored delivery discarded")

func TestDropAfterStorageIsRefusedOnTheNormalRunPathWithoutTheTaggedBuild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.effective.Phases[0].Fault = &ScheduledEvent{Name: "drop_after_storage"}
	run.run(ctx, t, "drop-untagged")
	record, recorded := storedFaultRecord(t, run.store, "drop_after_storage")
	if record.Outcome != "failed" || !strings.Contains(record.Error, dropBuildTag) || record.Boundaries.ArmedAt != nil || len(requireRecordPhases(t, recorded)) != 0 || run.rig.frames.Load() != 0 {
		t.Fatalf("untagged drop reached the schedule: %+v", record)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

func sameLostDelivery(a, b LostDelivery) bool {
	return a.SessionID == b.SessionID && a.StreamSeq == b.StreamSeq && a.Subject == b.Subject && a.StoredAt.Equal(b.StoredAt)
}

// Each step's record names the deliveries its count found lost, and whether that count followed the
// step's drain and settle. A settled step that lost nothing names an empty list beside a settled_at
// at or after its end and at or before its comparison cut. Beside stubs that store each message and
// relay none of its frames, a step that the sampler's failure ends before its settle names each
// delivery it owed at its cut, each a distinct pair with the subject and storage time the stream
// holds at its sequence, and a null settled_at. results.json keeps the schema in both.
func TestEachStepNamesTheDeliveriesItCountsLostAndWhetherItSettled(t *testing.T) {
	t.Parallel()
	for _, cutShort := range []bool{false, true} {
		t.Run(fmt.Sprintf("cut short %v", cutShort), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			var injected atomic.Bool
			if cutShort {
				run.rig.withhold = true
				read := run.options.ReadStep
				run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
					if path == "/varz" && run.rig.sequence.Load() >= 2 && injected.CompareAndSwap(false, true) {
						return nil, errors.New("injected process sample failure")
					}
					return read(ctx, server, path)
				}
			}
			end := run.run(ctx, t, "load-lost-identities")
			if injected.Load() != cutShort || (end.Status == StatusComplete) == cutShort {
				t.Fatalf("status %s with a sample failure injected %v; want it injected, and the run incomplete, only when cut short; failures %s", end.Status, injected.Load(), workloadRaw(end.Failures))
			}
			var phases []workloadFaultPhase
			if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
			}
			phase := phases[0]
			counts := phase.Counts
			if phase.ComparisonCutAt.Before(phase.EndedAt) {
				t.Errorf("comparison_cut_at %v is before ended_at %v", phase.ComparisonCutAt, phase.EndedAt)
			}
			if !cutShort {
				if phase.SettledAt == nil || phase.SettledAt.Before(phase.EndedAt) || phase.ComparisonCutAt.Before(*phase.SettledAt) {
					t.Errorf("settled_at %v, want a time from ended_at %v to comparison_cut_at %v", phase.SettledAt, phase.EndedAt, phase.ComparisonCutAt)
				}
				if phase.Lost == nil || len(phase.Lost) != 0 || counts.Lost != 0 || counts.Delivered == 0 {
					t.Errorf("the settled step delivered %d and lost %d, naming %#v; want deliveries, no loss and an empty list", counts.Delivered, counts.Lost, phase.Lost)
				}
				requireStoredRecordSchema(t, run.store, resultsObject)
				return
			}
			if phase.SettledAt != nil {
				t.Errorf("the step cut short of its settle has settled_at %v, want null", *phase.SettledAt)
			}
			if counts.Delivered != 0 || counts.Lost == 0 || counts.Lost != counts.Eligible-counts.Absent || len(phase.Lost) != counts.Lost {
				t.Errorf("the step owing every delivery counts %+v and names %d lost, want every eligible delivery lost and named", counts, len(phase.Lost))
			}
			type delivery struct {
				session string
				seq     uint64
			}
			named := map[delivery]bool{}
			for _, l := range phase.Lost {
				named[delivery{l.SessionID, l.StreamSeq}] = true
				stored, err := run.rig.js.GetMsg(bus.Stream, l.StreamSeq)
				if err != nil || stored.Subject != l.Subject || !stored.Time.Equal(l.StoredAt) || !strings.HasPrefix(l.SessionID, "load-session-") {
					t.Errorf("the lost delivery %+v is not a load session's delivery of the stream's message at its sequence (%v)", l, err)
				}
			}
			if len(named) != len(phase.Lost) {
				t.Errorf("the step names %d lost deliveries, %d of them distinct: %+v", len(phase.Lost), len(named), phase.Lost)
			}
			requireStoredRecordSchema(t, run.store, resultsObject)
		})
	}
}

func countAtSendRun(ctx context.Context, t *testing.T, runID string, tags []string) (*workloadTestRun, EndRecord) {
	t.Helper()
	run := newWorkloadTestRun(ctx, t, nil)
	run.rig.countAtSend = true
	run.effective.Builds[0].Tags = tags
	phase := &run.effective.Phases[0]
	phase.Fault = &ScheduledEvent{Name: "count_at_send", Phase: phase.Name, Params: map[string]any{"absent_share": 0.5}}
	phase.Profiles[0].Axes.LiveSessions.Value = 4
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		s := Schedule{Seed: seed, Duration: 2 * time.Second, Roles: []ProfileRole{{ID: 0, Session: 0}}}
		for id := range 4 {
			s.Sessions = append(s.Sessions, ProfileSession{ID: id, Topics: 1, RegistrationInterval: time.Hour})
		}
		for _, at := range []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 500 * time.Millisecond} {
			for id := range 4 {
				s.Messages = append(s.Messages, ProfileMessage{At: at + time.Duration(id)*time.Millisecond, Family: "agent",
					Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{id}}}})
			}
		}
		return resolvePhysicalSchedule(s)
	}
	return run, run.run(ctx, t, runID)
}

// count_at_send on the normal run path: the step checks the listeners' tagged build and plants the
// fault through the workload's own fault context, reads each listener's raw /metrics before the
// clock, at the start of the measured window and before the comparison cut, and compares each
// listener's delivered delta between the last two with its sessions' distinct receipts. The stored record is made: its
// excess is the delivered delta less the distinct receipts, above 0; the delta is every frame the
// stubs relayed, the receipts the window's delivered count and the excess its absent count; and
// its six snapshots, each listener's three reads, are objects of the run's store with their
// digests. results.json keeps the schema.
func TestCountAtSendIsPlantedOnTheNormalRunPath(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run, _ := countAtSendRun(ctx, t, "fault-count-at-send-normal-path", []string{faultBuildTag})
	record, recorded := storedFaultRecord(t, run.store, "count_at_send")
	phase := storedFaultPhase(t, recorded)
	if record.Outcome != "made" || record.Error != "" {
		t.Fatalf("count_at_send is %s with error %q, want it made; failures %s", record.Outcome, record.Error, workloadRaw(recorded.Failures))
	}
	delta := record.DeliveredCounter["delta"]
	if record.Excess <= 0 || record.Excess != delta-record.DistinctReceipts {
		t.Errorf("excess %d of delivered delta %d and %d distinct receipts, want the delta less the receipts, above 0", record.Excess, delta, record.DistinctReceipts)
	}
	if relayed := run.rig.frames.Load(); delta != relayed {
		t.Errorf("the delivered delta is %d, want the %d frames the stubs relayed", delta, relayed)
	}
	if counts := phase.Counts; counts.Absent == 0 || record.Excess != int64(counts.Absent) || record.DistinctReceipts != int64(counts.Delivered) {
		t.Errorf("excess %d and %d distinct receipts, want the window's %d absent and %d delivered deliveries", record.Excess, record.DistinctReceipts, counts.Absent, counts.Delivered)
	}
	var before, start, after []ListenerMetricsRead
	faultEvidenceOf(t, record.Evidence, "metrics_before", &before)
	faultEvidenceOf(t, record.Evidence, "metrics_start", &start)
	faultEvidenceOf(t, record.Evidence, "metrics_after", &after)
	reads := slices.Concat(before, start, after)
	if len(record.Snapshots) != 6 || len(reads) != 6 {
		t.Fatalf("the record holds the snapshots %+v and the reads %+v, want each listener's read before the clock and at both ends of the window", record.Snapshots, reads)
	}
	if from := record.Boundaries.MeasuredFrom; from == nil || start[0].AskedAt.Before(*from) {
		t.Errorf("the window's first read was asked for at %v, before the measured window began at %v", start[0].AskedAt, from)
	}
	for i, read := range reads {
		snapshot := record.Snapshots[i]
		if want := []string{"listener-0", "listener-1"}[i%2]; read.InstanceID != want || read.Object != snapshot {
			t.Errorf("read %d is %+v, want %s's, stored as the snapshot %+v", i, read, want, snapshot)
		}
		data, err := run.store.ReadObject(ctx, snapshot.Object, "")
		if err != nil || sha256Hex(data) != snapshot.SHA256 || uint64(len(data)) != snapshot.Bytes {
			t.Errorf("the snapshot %+v holds %d bytes (%v), want an object of the run's store with its digest", snapshot, len(data), err)
		}
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// count_at_send on the normal run path with a listener built without the tag envoyharnessfault:
// the workload's own build check refuses the fault before the schedule's clock, so no operation
// runs and the stubs relay no frame. The stored record is the partial one, failed naming the tag:
// nothing armed, no window and nothing removed, no session made absent and no snapshot, its
// absent_share kept, and no phase record, since the step's clock never started. The run is
// incomplete with the refusal as its workload failure, as a step that fails leaves it.
func TestCountAtSendIsRefusedOnTheNormalRunPathWithoutTheTaggedBuild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run, end := countAtSendRun(ctx, t, "fault-count-at-send-untagged", nil)
	record, recorded := storedFaultRecord(t, run.store, "count_at_send")
	if record.Outcome != "failed" || !strings.Contains(record.Error, faultBuildTag) {
		t.Errorf("count_at_send is %s with error %q, want it failed naming %s", record.Outcome, record.Error, faultBuildTag)
	}
	if b := record.Boundaries; b.ArmedAt != nil || b.MeasuredFrom != nil || b.WorkloadStoppedAt != nil || b.SettledAt != nil || b.RemovedAt != nil {
		t.Errorf("the boundaries are %s, want nothing armed, no window and nothing removed", workloadRaw(b))
	}
	if phases := requireRecordPhases(t, recorded); len(phases) != 0 {
		t.Errorf("results.json records %d phases, want none from a step its refusal ended before its clock", len(phases))
	}
	planted := slices.ContainsFunc(record.Evidence, func(e EventEvidence) bool { return e.Kind == "absent_recipients" || e.Kind == "metrics_before" })
	if record.AbsentShare != 0.5 || len(record.Snapshots) != 0 || planted {
		t.Errorf("absent_share %v, snapshots %+v, evidence %+v; want the share kept, and no session made absent and no /metrics read", record.AbsentShare, record.Snapshots, record.Evidence)
	}
	if relayed := run.rig.frames.Load(); relayed != 0 {
		t.Errorf("the stubs relayed %d frames, want none: the schedule's clock never started", relayed)
	}
	refused := slices.ContainsFunc(recorded.Failures, func(f FailureRecord) bool { return f.Kind == "workload" && strings.Contains(f.Detail, faultBuildTag) })
	if end.Status != StatusIncomplete || recorded.Status != StatusIncomplete || !refused {
		t.Errorf("status %s, results.json %s with failures %s; want incomplete, the refusal naming %s its workload failure", end.Status, recorded.Status, workloadRaw(recorded.Failures), faultBuildTag)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// A workload whose attempt reached the deadline reserve before it began writes results.json
// cut_short with no load offered and every load section: cluster null, since it observed no
// cluster, and each collection empty, since no work began. Both records keep the schema.
func TestLoadWorkloadStopsAtTheDeadlineReserve(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	rec := startedRecorder(t, store, "reserve", "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.DeadlineAt = time.Now().Add(DeadlineReserve - time.Second)
	work, err := buildLoadWorkload(context.Background(), &ObserverContext{
		Run: &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}}, Recorder: rec, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	end, err := runLoadExecutor(context.Background(), ExecutorInput{Recorder: rec, Workload: work, Bound: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if end.Status != StatusCutShort || end.LoadOffered || !slices.Contains(failureKinds(end.Failures), "cut_short") {
		t.Fatalf("deadline reserve: %+v", end)
	}
	if !slices.Contains(store.names(), resultsObject) || slices.Contains(store.names(), failedObject) {
		t.Fatalf("A7 objects: %v", store.names())
	}
	requireLoadSectionsBeforeWork(t, store)
	requireStoredRecordSchema(t, store, startedObject)
	requireStoredRecordSchema(t, store, resultsObject)
}

// A cluster preparation that fails after one server answered keeps that server in the record:
// the second server never answers, so the attempt ends incomplete without offering load, and its
// cluster names the one server it observed and no stream, which the schema takes.
func TestAClusterPreparationThatFailsKeepsWhatItObserved(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	ports := workloadTestPorts(t)
	_, refusedPort, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	ports[0], err = strconv.Atoi(refusedPort)
	if err != nil {
		t.Fatal(err)
	}
	run.options.Servers = append(run.options.Servers, WorkloadServer{Name: "nats-1", ClientPort: ports[0], MonitorPort: ports[1], ProfPort: ports[2], ClusterPort: ports[3]})
	end := run.run(ctx, t, "load-partial-cluster")
	unanswered := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, "connect nats-1") })
	if end.Status != StatusIncomplete || end.LoadOffered || !unanswered {
		t.Fatalf("status=%s load_offered=%t failures=%+v, want incomplete without load, for the unanswered nats-1", end.Status, end.LoadOffered, end.Failures)
	}
	var cluster struct {
		Version string `json:"nats_server_version"`
		Servers []struct {
			Name string `json:"name"`
		} `json:"servers"`
		Streams []json.RawMessage `json:"streams"`
	}
	if err := json.Unmarshal(end.Cluster, &cluster); err != nil || cluster.Version == "" || len(cluster.Servers) != 1 ||
		cluster.Servers[0].Name != "nats-0" || cluster.Streams == nil || len(cluster.Streams) != 0 {
		t.Fatalf("cluster %s (%v), want nats-0 alone and no stream", end.Cluster, err)
	}
	requireStoredRecordSchema(t, run.store, startedObject)
	requireStoredRecordSchema(t, run.store, resultsObject)
}

type workloadTestRun struct {
	store      memoryStore
	rig        *workloadTestRig
	effective  *EffectiveRun
	options    WorkloadRuntimeOptions
	work       *loadWorkload
	server     *natsserver.Server
	meta       *RunMeta
	deadlineAt time.Time
	bound      time.Duration
	listener   listenertest.Build
	built      func(*loadWorkload)
}

const workloadTestJetStreamWait = 5 * time.Second

func newWorkloadTestRun(ctx context.Context, t *testing.T, events []ScheduledEvent) *workloadTestRun {
	t.Helper()
	r := &workloadTestRun{store: newMemoryStore(), rig: &workloadTestRig{registrations: map[string]listenerwire.SubscribeRequest{}, roles: map[string]string{}}}
	first, second := r.rig.listener(t), r.rig.listener(t)
	pf, err := CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	version := pf.Versions[0].Name
	const lessThanOneStore = 1e-6
	axes := map[string]float64{"live_sessions": 3.0 / 2169, "roles_held": 1.0 / 2008, "stored_per_s_by_family": lessThanOneStore}
	profile, err := ResolveProfile(pf, version, "1", axes)
	if err != nil {
		t.Fatal(err)
	}
	profile.Axes.QuestionMapPerS.Value = 0
	program := func(machine, id, address string) RunProgram {
		return RunProgram{Program: "listener", MachineID: machine, Generations: []RunGeneration{{InstanceID: id, Address: strings.TrimPrefix(address, "http://"), InboxPrefix: "_INBOX." + id, NATSUser: "listener-" + id}}}
	}
	r.effective = &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}, Settle: 2 * time.Second,
		Builds: []BuildSpec{{Program: "listener", Commit: testHarnessCommit, BeforeCounters: true},
			{Program: "dispatch", Digest: "example.invalid/load@sha256:" + strings.Repeat("a", 64), BeforeCounters: true}},
		Run: RunFile{Executor: ExecutorLoad, Driver: "listener", Seed: 7, Dispatch: "off", ObserverServer: "nats-0",
			Programs: []RunProgram{program("machine-0", "listener-0", first.URL), program("machine-1", "listener-1", second.URL)},
			Sessions: []SessionShare{{MachineID: "machine-0", Share: 0.5}, {MachineID: "machine-1", Share: 0.5}},
			Phases:   []RunPhase{{Name: "steady", Profile: version, Scale: "1", Axes: axes}},
		},
		Phases: []EffectivePhase{{Name: "steady", Profiles: []ResolvedProfile{profile}, Duration: 3 * time.Minute, Events: events}},
	}
	ports := workloadTestPorts(t)
	fixtureRead := capturedStepReader(t)
	noAudit := capturedBytes(t, "audit/subsz-ENVOY-before.json")
	nodes := &workloadTestNodes{}
	var server *natsserver.Server
	r.options = WorkloadRuntimeOptions{
		Servers: []WorkloadServer{{Name: "nats-0", ClientPort: ports[0], MonitorPort: ports[1], ProfPort: ports[2], ClusterPort: ports[3]}},
		Fetch: func(_ context.Context, _, _, out string) error {
			return testexec.WriteFile(out, []byte("unused built Dispatch"), 0o755)
		},
		Build: func(_ context.Context, _ BuildSpec, out string) error {
			return testexec.WriteFile(out, []byte("#!/bin/sh\nprintf 'instance=%s\\n' \"$ENVOY_INSTANCE_ID\"\nexec sleep 60\n"), 0o755)
		},
		ReadyTimeout: 5 * time.Second, SampleInterval: 100 * time.Millisecond, NATSController: nodes,
		LeaderSettle: time.Millisecond, RevokedWatch: 2 * time.Second,
		ReadStep: func(ctx context.Context, node StepServer, path string) ([]byte, error) {
			if strings.HasPrefix(path, "/subsz?") {
				return noAudit, nil
			}
			return fixtureRead(ctx, node, path)
		},
		StartCluster: func(_ context.Context, auth AuthClusterSpec, configs []string) error {
			rawConf, err := os.ReadFile(configs[0])
			if err != nil {
				return err
			}
			standalone := regexp.MustCompile(`(?s)"cluster":\s*\{.*?\},\s*`).ReplaceAll(rawConf, nil)
			if err := os.WriteFile(configs[0], standalone, 0o600); err != nil {
				return err
			}
			config, err := natsserver.ProcessConfigFile(configs[0])
			if err != nil {
				return err
			}
			config.NoSigs, config.NoLog = true, true
			logFile := r.options.Servers[0].LogFile
			if logFile != "" {
				config.NoLog, config.LogFile = false, logFile
			}
			server, err = natsserver.NewServer(config)
			if err != nil {
				return err
			}
			if logFile != "" {
				server.ConfigureLogger()
			}
			r.server = server
			go server.Start()
			t.Cleanup(server.Shutdown)
			if !workloadTestServerReady(t, server) {
				return errors.New("in-process NATS did not become ready")
			}
			user, _ := auth.User(HarnessAdminUser)
			if r.rig.conn, err = nats.Connect(server.ClientURL(), nats.UserInfo(user.Name, user.Password)); err != nil {
				return err
			}
			t.Cleanup(r.rig.conn.Close)
			nodes.conn = r.rig.conn
			if r.rig.js, err = r.rig.conn.JetStream(nats.MaxWait(workloadTestJetStreamWait)); err != nil {
				return err
			}
			ready, stop := context.WithTimeout(ctx, 10*time.Second)
			defer stop()
			for {
				var lastErr error
				r.rig.kv, lastErr = r.rig.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "load_measurements", Storage: nats.FileStorage, Replicas: 1})
				if lastErr == nil {
					return nil
				}
				if err := workloadSleep(ready, 20*time.Millisecond); err != nil {
					return fmt.Errorf("CreateKeyValue: %w (last=%v)", err, lastErr)
				}
			}
		},
		ReloadAuth: func(context.Context, AuthClusterSpec) error { return server.Reload() },
		Schedule: func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
			return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: time.Second,
				Sessions: []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}, {ID: 1, Topics: 1, RegistrationInterval: time.Hour}, {ID: 2, Topics: 1, RegistrationInterval: time.Hour}},
				Roles:    []ProfileRole{{ID: 0, Session: 0}},
				Messages: []ProfileMessage{
					{At: 20 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0}}}},
					{At: 25 * time.Millisecond, Family: "github"},
					{At: 40 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{0}}}},
					{At: 45 * time.Millisecond, Family: "dispatch"},
				},
			})
		},
	}
	fakeEvaluatorRuntime(t, &r.options)
	return r
}

func (r *workloadTestRun) run(ctx context.Context, t *testing.T, runID string) EndRecord {
	t.Helper()
	rec := testRecorder(r.store, runID, "pod-1", time.Now().UTC(), ExecutorLoad)
	if r.meta != nil {
		rec.Run = *r.meta
	}
	attempt := &runAttempt{eff: r.effective, rec: rec, workDir: t.TempDir(), controlsDir: t.TempDir(), bound: cmp.Or(r.bound, 3*time.Second),
		fetch: r.options.Fetch, build: r.options.Build, workload: func(ctx context.Context, oc *ObserverContext) (LoadWorkload, error) {
			work, err := buildLoadWorkload(ctx, oc)
			if err == nil {
				r.work = work.(*loadWorkload)
				if r.built != nil {
					r.built(r.work)
				}
			}
			return work, err
		}}
	options := r.options
	if options.Schedule != nil {
		options.Schedule = func(profile ResolvedProfile, seed int64, duration time.Duration) (Schedule, error) {
			schedule, err := r.options.Schedule(profile, seed, duration)
			return withAnswerRoom(schedule), err
		}
	}
	end, err := attempt.run(WithWorkloadRuntimeOptions(ctx, options))
	if err != nil {
		t.Fatal(err)
	}
	if end.LoadSections == nil {
		t.Fatalf("the attempt wrote no load sections: status %s, failures %q", end.Status, workloadRaw(end.Failures))
	}
	return end
}

type workloadAuditReads struct {
	*auditFakeReads
	mu   sync.Mutex
	cmds []*exec.Cmd
}

func (r *workloadAuditReads) command(_ context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd)
	r.mu.Unlock()
	r.note("program start")
	return cmd
}

func (r *workloadAuditReads) Varz(ctx context.Context, server string) ([]byte, error) {
	r.clock.Advance(time.Second)
	return r.auditFakeReads.Varz(ctx, server)
}

func (r *workloadAuditReads) SystemVarz(ctx context.Context, serverID string) ([]byte, error) {
	r.mu.Lock()
	running := 0
	for _, cmd := range r.cmds {
		if cmd.Process != nil && syscall.Kill(cmd.Process.Pid, 0) == nil {
			running++
		}
	}
	r.mu.Unlock()
	r.note(fmt.Sprintf("programs running %d", running))
	return r.auditFakeReads.SystemVarz(ctx, serverID)
}

func noteIndex(notes []string, from int, entry string) int {
	if from < 0 {
		return -1
	}
	for i := from; i < len(notes); i++ {
		if notes[i] == entry {
			return i
		}
	}
	return -1
}

type pipeListener struct{ conns chan net.Conn }

func (l pipeListener) Accept() (net.Conn, error) {
	conn, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return conn, nil
}

func (l pipeListener) Close() error   { return nil }
func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func workloadWithNoPhase(t *testing.T) *loadWorkload {
	t.Helper()
	built, err := buildLoadWorkload(t.Context(), &ObserverContext{Run: &EffectiveRun{}, WorkDir: t.TempDir(),
		Recorder: testRecorder(newMemoryStore(), "load-connections", "pod-1", time.Now().UTC(), ExecutorLoad)})
	if err != nil {
		t.Fatal(err)
	}
	return built.(*loadWorkload)
}

func workloadOverPipes(t *testing.T, server *http.Server, beforeDial func()) (work *loadWorkload, end func()) {
	t.Helper()
	listener := pipeListener{make(chan net.Conn)}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	work = workloadWithNoPhase(t)
	transport := work.opts.HTTP.Transport.(workloadTransport).base.(*http.Transport).Clone()
	transport.DialContext = countedDial(func(context.Context, string, string) (net.Conn, error) {
		beforeDial()
		client, conn := net.Pipe()
		listener.conns <- conn
		return client, nil
	})
	work.opts.HTTP.Transport = workloadTransport{base: transport, work: work}
	return work, func() {
		transport.CloseIdleConnections()
		close(listener.conns)
		if err := <-served; !errors.Is(err, net.ErrClosed) {
			t.Errorf("the server ended with %v", err)
		}
	}
}

func postOverPipes(t *testing.T, work *loadWorkload, path string) (pooled bool) {
	t.Helper()
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { pooled = info.Reused }})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1"+path, strings.NewReader("{}"))
	if err != nil {
		t.Error(err)
		return false
	}
	answer, err := work.opts.HTTP.Do(request)
	if err != nil {
		t.Error(err)
		return pooled
	}
	if _, err := io.Copy(io.Discard, answer.Body); err != nil {
		t.Error(err)
	}
	_ = answer.Body.Close()
	return pooled
}

func workloadWithAnUnusedConnection(t *testing.T, server *http.Server) (work *loadWorkload, end func()) {
	t.Helper()
	answer, secondDial := make(chan struct{}), make(chan struct{})
	handler := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/webhook/held" {
			<-answer
			return
		}
		handler.ServeHTTP(w, r)
	})
	var dials atomic.Int32
	work, end = workloadOverPipes(t, server, func() {
		if dials.Add(1) == 2 {
			<-secondDial
		}
	})
	var sends sync.WaitGroup
	sends.Go(func() { postOverPipes(t, work, "/webhook/held") })
	synctest.Wait()
	sends.Go(func() { postOverPipes(t, work, "/webhook/github") })
	synctest.Wait()
	close(answer)
	sends.Wait()
	close(secondDial)
	synctest.Wait()
	if got := dials.Load(); got != 2 {
		t.Fatalf("the two requests dialled %d connections, want one that served both and one that served none", got)
	}
	return work, end
}

// A listener built before the counters closes a connection that is idle for 60 seconds, and Go's
// client never sends again a POST it lost to that close. So the workload's client drops an idle
// connection well before then, and uses a busy one again.
func TestTheWorkloadSendsNoRequestOnAConnectionAListenerMayBeClosing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		work, end := workloadOverPipes(t, &http.Server{IdleTimeout: 60 * time.Second, Handler: http.NotFoundHandler()}, func() {})
		for _, send := range []struct {
			idle   time.Duration
			pooled bool
		}{{0, false}, {4 * time.Second, true}, {59 * time.Second, false}} {
			time.Sleep(send.idle)
			if pooled := postOverPipes(t, work, "/webhook/github"); pooled != send.pooled {
				t.Errorf("after %s idle the connection was used again: %t, want %t", send.idle, pooled, send.pooled)
			}
		}
		end()
	})
}

// A listener closes a connection that has carried no request at its 10-second header limit. The
// client's pool gets one when a request waits for a dial and another connection serves it first, so
// the workload's client drops such a connection before the listener does.
func TestTheWorkloadSendsNoRequestOnAPooledConnectionThatCarriedNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		work, end := workloadWithAnUnusedConnection(t, &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 650 * time.Second, Handler: http.NotFoundHandler()})
		time.Sleep(9 * time.Second)
		if postOverPipes(t, work, "/webhook/github") {
			t.Error("a request 1 second before the listener's header limit went out on a pooled connection")
		}
		end()
	})
}

// A run with audit reads readiness and each server's quiet point before any program starts, reads
// /varz again at the end of each step, and only after every program has ended drains, asks
// the system account's VARZ and takes the marker; the record holds the audit and marks each step
// as including the audit advisories. Its options add no setup hook, so it runs the registered ones
// alone.
func TestLoadWorkloadRunsTheAuditRunAroundItsPrograms(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	reads, _, connections := driverTestAudit(run)
	captured, listed := run.options.ReadStep, capturedBytes(t, "audit/subsz-ENVOY-after.json")
	run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		if strings.HasPrefix(path, "/subsz?") {
			return listed, nil
		}
		return captured(ctx, server, path)
	}
	var jetStream []*natsserver.JSInfo
	reads.server("nats-0").onVarz = func(*auditFakeServer) {
		info, err := run.server.Jsz(&natsserver.JSzOptions{})
		if err != nil {
			t.Error(err)
			info = &natsserver.JSInfo{}
		}
		jetStream = append(jetStream, info)
	}
	end := run.run(ctx, t, "load-audit")
	if end.Status != StatusComplete || !end.LoadOffered {
		t.Fatalf("end: status=%s offered=%t failures=%+v", end.Status, end.LoadOffered, end.Failures)
	}
	connected := connections()
	if len(connected) != 1 || connected[0].User != HarnessAuditUser || connected[0].URL != fmt.Sprintf("nats://127.0.0.1:%d", run.options.Servers[0].ClientPort) || connected[0].PendingMsgs != 4096 || connected[0].PendingBytes != 1<<24 {
		t.Errorf("the audit connections are %+v, want one as %s to nats-0's own client port with the run's pending limits", connected, HarnessAuditUser)
	}

	notes := reads.notes()
	quiet := noteIndex(notes, 0, "varz nats-0")
	start := noteIndex(notes, 0, "program start")
	if quiet < 0 || start < quiet {
		t.Fatalf("the quiet point's /varz read does not come before the first program starts: %v", notes)
	}
	if first, last := jetStream[0], jetStream[len(jetStream)-1]; first.Streams == 0 || first.Consumers != 0 || last.Consumers == 0 {
		t.Errorf("nats-0 holds %d streams and %d consumers at the first /varz read and %d consumers at the last, want the harness's streams made and its own consumer started only after the quiet point",
			first.Streams, first.Consumers, last.Consumers)
	}
	last := start
	for i := start; i >= 0; i = noteIndex(notes, i+1, "program start") {
		last = i
	}
	stepRead := noteIndex(notes, last, "varz nats-0")
	stopped := noteIndex(notes, stepRead, "programs running 0")
	system := noteIndex(notes, stopped, "system nats-0")
	marker := noteIndex(notes, system, "marker nats-0")
	if stepRead < 0 || stopped < 0 || system < 0 || marker < 0 {
		t.Fatalf("the reads are %v, want the step's /varz read, every program ended, then the system VARZ and the marker", notes)
	}

	var audit AuditRecord
	if err := json.Unmarshal(end.LoadSections.Audit, &audit); err != nil {
		t.Fatalf("the record's audit does not read: %v (%s)", err, end.LoadSections.Audit)
	}
	if len(audit.Readiness) != 3 || slices.ContainsFunc(audit.Readiness, func(r AuditReadinessRecord) bool { return !r.Listed }) {
		t.Errorf("readiness reads %+v, want AUDIT, ENVOY and SYS each listing the audit connection", audit.Readiness)
	}
	if len(audit.QuietPoint) != 1 || audit.QuietPoint[0].Server != "nats-0" {
		t.Errorf("the quiet point is %+v", audit.QuietPoint)
	}
	if at := audit.StreamConsumerStartedAt; at == nil || len(audit.QuietPoint) == 1 && at.Before(audit.QuietPoint[0].Now) {
		t.Errorf("the harness's own consumer started at %v, want after the quiet point %+v", at, audit.QuietPoint)
	}
	if len(audit.Steps) != 1 || audit.Steps[0].Phase != "steady" || audit.Steps[0].Index != 0 {
		t.Errorf("the audit's steps are %+v, want steady/0", audit.Steps)
	}
	if len(audit.Drain) != 1 || audit.Drain[0].TimedOut || len(audit.Drain[0].EqualReads) < 2 || audit.Drain[0].SystemVarz.AnsweredAt == nil || audit.Drain[0].Marker.ReceivedAt == nil {
		t.Errorf("the drain is %+v, want two equal reads, the system VARZ answer and the marker taken", audit.Drain)
	}
	if audit.Subjects.Object != auditSubjectsObject {
		t.Errorf("the audit's subjects are %+v, want %s", audit.Subjects, auditSubjectsObject)
	}
	if _, err := run.store.ReadObject(ctx, auditSubjectsObject, ""); err != nil {
		t.Errorf("the run stored no %s: %v", auditSubjectsObject, err)
	}
	var steps []StepRecord
	if err := json.Unmarshal(end.Steps, &steps); err != nil || len(steps) != 1 || !steps[0].IncludingAuditAdvisories {
		t.Errorf("the R4 steps are %+v (%v), want one marked as including the audit advisories", steps, err)
	}
	var events map[string][]map[string]any
	if err := json.Unmarshal(end.Events, &events); err != nil || len(events["run_end_stop"]) != 1 {
		t.Errorf("the events are %s (%v), want run_end_stop once", end.Events, err)
	}
	hooks, err := setupHooksOf(nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := run.store.ReadObject(ctx, resultsObject, "")
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	setup, ok := record["setup"]
	if len(hooks) == 0 && (ok || end.Setup != nil) {
		t.Errorf("results.json holds setup %s, want no setup key", setup)
	}
	if len(hooks) > 0 {
		var entries []SetupRecord
		if err := json.Unmarshal(setup, &entries); err != nil || len(entries) != len(hooks) {
			t.Fatalf("results.json holds setup %s (%v), want one entry for each of the %d registered hooks", setup, err, len(hooks))
		}
		for i, hook := range hooks {
			if entries[i].Name != hook.Name {
				t.Errorf("setup entry %d is %s, want the registered hook %s", i, entries[i].Name, hook.Name)
			}
		}
	}
}

const setupTestSubject = "notifications.load.setup"

type setupTestHook struct {
	runs, metricsReads, subscribes int
	seed                           int64
	seq                            uint64
}

func (seen *setupTestHook) plant(run *workloadTestRun, fail error) NamedSetupHook {
	return NamedSetupHook{Name: "plant", Hook: func(ctx context.Context, s *SetupContext) error {
		seen.runs++
		seen.seed, seen.metricsReads, seen.subscribes = s.Run.Seed, int(run.rig.metricsReads.Load()), len(run.rig.sessionSubscribes())
		ack, err := s.JetStream.Publish(ctx, setupTestSubject, []byte(`{"planted":true}`))
		if err != nil {
			return err
		}
		seen.seq = ack.Sequence
		s.AddEvidence("planted", ack.Sequence)
		return fail
	}}
}

func setupTestStream(t *testing.T, run *workloadTestRun) map[uint64]string {
	t.Helper()
	info, err := run.rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	subjects := map[uint64]string{}
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		message, err := run.rig.js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("stream sequence %d: %v", seq, err)
		}
		subjects[seq] = message.Subject
	}
	return subjects
}

func setupTestRecord(t *testing.T, end EndRecord, seq uint64) SetupRecord {
	t.Helper()
	n := registeredSetupHooks(t)
	var setup []SetupRecord
	if err := json.Unmarshal(end.Setup, &setup); err != nil || len(setup) != n+1 || setup[n].Name != "plant" {
		t.Fatalf("the setup section is %s (%v), want the entries of the %d hooks registered at init, then plant's", end.Setup, err, n)
	}
	record := setup[n]
	if len(record.Evidence) != 1 || record.Evidence[0].Kind != "planted" || record.Evidence[0].Detail != strconv.FormatUint(seq, 10) {
		t.Fatalf("plant's evidence is %+v, want its message's sequence %d", record.Evidence, seq)
	}
	if at := record.Evidence[0].At; at.Before(record.StartedAt) || record.EndedAt.Before(at) {
		t.Errorf("plant ran from %v to %v and added its evidence at %v, want the evidence within its run", record.StartedAt, record.EndedAt, at)
	}
	return record
}

func registeredSetupHooks(t *testing.T) int {
	t.Helper()
	hooks, err := setupHooksOf(nil)
	if err != nil {
		t.Fatal(err)
	}
	return len(hooks)
}

// A setup hook the run's runtime options add runs once, with the run file, after every program is
// ready and before the route probe, the rule evaluator's /metrics reads and every session: the
// message it stores through the harness's own JetStream is the notification stream's first, below
// each message the run's sessions caused, and the record's setup section holds the hook's name,
// times and evidence and keeps the schema. A hook whose error ends the run is named in the run's
// workload failure and in its setup entry, and no session starts: the record has no phase and no
// step, the stubs took no registration and relayed no frame, and the stream holds the hook's
// message alone.
func TestASetupHookRunsOnceBeforeAnythingElseTheRunStores(t *testing.T) {
	t.Parallel()
	t.Run("its message is the stream's first", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		run := newWorkloadTestRun(ctx, t, nil)
		var seen setupTestHook
		run.options.SetupHooks = []NamedSetupHook{seen.plant(run, nil)}
		end := run.run(ctx, t, "setup-hook")
		if end.Status != StatusComplete || len(end.Failures) != 0 {
			t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
		}
		if seen.runs != 1 || seen.seed != run.effective.Run.Seed {
			t.Fatalf("plant ran %d times and saw seed %d, want once with the run file's %d", seen.runs, seen.seed, run.effective.Run.Seed)
		}
		if seen.metricsReads != 0 || seen.subscribes != 0 || run.rig.metricsReads.Load() == 0 || len(run.rig.sessionSubscribes()) == 0 {
			t.Errorf("plant saw %d /metrics reads and %d registrations, and the run made %d and %d; want none before plant and some after", seen.metricsReads, seen.subscribes, run.rig.metricsReads.Load(), len(run.rig.sessionSubscribes()))
		}
		stream := setupTestStream(t, run)
		if stream[seen.seq] != setupTestSubject {
			t.Fatalf("the stream holds %q at plant's sequence %d, want plant's message", stream[seen.seq], seen.seq)
		}
		sessions := 0
		for seq, subject := range stream {
			if seq == seen.seq {
				continue
			}
			if seq < seen.seq {
				t.Errorf("the stream stored %s at %d, before plant's message at %d", subject, seq, seen.seq)
			}
			if strings.HasPrefix(subject, "notifications.agent."+harnessdrop.SessionPrefix) {
				sessions++
			}
		}
		if sessions == 0 {
			t.Errorf("the stream holds no message to a session of the run: %v", stream)
		}
		if record := setupTestRecord(t, end, seen.seq); record.Error != nil {
			t.Errorf("plant's entry holds the error %q, want null", *record.Error)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
	t.Run("its error ends the run before any session", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		run := newWorkloadTestRun(ctx, t, nil)
		var seen setupTestHook
		run.options.SetupHooks = []NamedSetupHook{seen.plant(run, errors.New("plant refused"))}
		end := run.run(ctx, t, "setup-hook-refused")
		named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
			return f.Kind == "workload" && strings.Contains(f.Detail, "setup hook plant: plant refused")
		})
		if end.Status != StatusIncomplete || end.LoadOffered || !named || seen.runs != 1 {
			t.Fatalf("status %s, load offered %t, failures %s, plant ran %d times; want incomplete with no load, the failure naming plant, which ran once", end.Status, end.LoadOffered, workloadRaw(end.Failures), seen.runs)
		}
		if record := setupTestRecord(t, end, seen.seq); record.Error == nil || *record.Error != "plant refused" {
			t.Errorf("plant's entry holds the error %v, want plant refused", record.Error)
		}
		var phases, steps []json.RawMessage
		if err := errors.Join(json.Unmarshal(end.Phases, &phases), json.Unmarshal(end.Steps, &steps)); err != nil || len(phases) != 0 || len(steps) != 0 {
			t.Errorf("phases %s and steps %s (%v), want none", end.Phases, end.Steps, err)
		}
		if subscribes, frames, reads := len(run.rig.sessionSubscribes()), run.rig.frames.Load(), run.rig.metricsReads.Load(); subscribes != 0 || frames != 0 || reads != 0 {
			t.Errorf("the stubs took %d registrations, relayed %d frames and answered %d /metrics reads, want none", subscribes, frames, reads)
		}
		if stream := setupTestStream(t, run); len(stream) != 1 || stream[seen.seq] != setupTestSubject {
			t.Errorf("the stream holds %v, want plant's message alone at %d", stream, seen.seq)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
}

// A setup hook the runtime options add with no name or no function, or with a name another hook of
// the run has, is refused before the run starts, naming why; a registration with no name or no
// function panics and registers nothing.
func TestASetupHookWithNoNameOrATakenNameIsRefused(t *testing.T) {
	t.Parallel()
	hook := func(context.Context, *SetupContext) error { return nil }
	for _, row := range []struct {
		name  string
		hooks []NamedSetupHook
		want  string
	}{
		{"no name", []NamedSetupHook{{Hook: hook}}, "no name or no function"},
		{"no function", []NamedSetupHook{{Name: "plant"}}, "no name or no function"},
		{"a taken name", []NamedSetupHook{{Name: "plant", Hook: hook}, {Name: "plant", Hook: hook}}, "two setup hooks are named plant"},
	} {
		ctx := WithWorkloadRuntimeOptions(context.Background(), WorkloadRuntimeOptions{SetupHooks: row.hooks})
		_, err := buildLoadWorkload(ctx, &ObserverContext{Run: &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}},
			Recorder: testRecorder(newMemoryStore(), "setup-refused", "pod-1", time.Now().UTC(), ExecutorLoad), WorkDir: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: the workload was built (%v), want a refusal naming %q", row.name, err, row.want)
		}
	}
	registered := func() int {
		setupHooks.RLock()
		defer setupHooks.RUnlock()
		return len(setupHooks.hooks)
	}
	before := registered()
	for name, register := range map[string]func(){
		"no name":     func() { RegisterSetupHook("", hook) },
		"no function": func() { RegisterSetupHook("refused", nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a registration with %s did not panic", name)
				}
			}()
			register()
		}()
	}
	if after := registered(); after != before {
		t.Errorf("the registry holds %d setup hooks after the refused registrations, want %d", after, before)
	}
}

func probeTestBinary(t *testing.T, tags []string) string {
	t.Helper()
	var flags []string
	if len(tags) > 0 {
		flags = []string{"-tags", strings.Join(tags, ",")}
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-probe", Dir: filepath.Join("..", ".."), Target: "./cmd/envoy-probe", Flags: flags})
}

func probeTestLines(data []byte) []map[string]any {
	var lines []map[string]any
	for line := range strings.Lines(string(data)) {
		var object map[string]any
		if json.Unmarshal([]byte(line), &object) == nil && object["event"] != nil {
			lines = append(lines, object)
		}
	}
	return lines
}

func probeTestLine(lines []map[string]any, event string, want map[string]any) map[string]any {
	for _, line := range lines {
		if line["event"] != event {
			continue
		}
		matches := true
		for key, value := range want {
			matches = matches && line[key] == value
		}
		if matches {
			return line
		}
	}
	return nil
}

func probeTestGet(ctx context.Context, address, path string) int {
	if address == "" {
		return 0
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		return 0
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode
}

type probeTestControl struct {
	ran                                int
	nilProbe                           bool
	first, killed, next                ProbeGeneration
	firstReady                         map[string]any
	firstClock, nextMetrics, nextClock int
	busy, killErr, nextErr, noneLeft   error
	runsAfterKill                      bool
	generations                        []ProbeGeneration
}

func (c *probeTestControl) act(ctx context.Context, store ObjectReader, p ProbeControl) {
	c.ran++
	if p == nil {
		c.nilProbe = true
		return
	}
	first, ok := p.Current()
	if !ok {
		return
	}
	c.first = first
	for c.firstReady == nil && ctx.Err() == nil {
		data, _ := first.Spool.Snapshot(ctx, store)
		if c.firstReady = probeTestLine(probeTestLines(data), "ready", nil); c.firstReady == nil {
			_ = workloadSleep(ctx, 20*time.Millisecond)
		}
	}
	c.firstClock = probeTestGet(ctx, first.ControlAddress, "/test/clock")
	_, c.busy = p.StartNext(ctx)
	c.killed, c.killErr = p.Kill(ctx)
	_, c.runsAfterKill = p.Current()
	c.next, c.nextErr = p.StartNext(ctx)
	c.nextMetrics = probeTestGet(ctx, c.next.MetricsAddress, "/metrics")
	c.nextClock = probeTestGet(ctx, c.next.ControlAddress, "/test/clock")
	_, c.noneLeft = p.StartNext(ctx)
	c.generations = p.Generations()
}

// A run that names the probe starts a real probe, built from cmd/envoy-probe, after the setup
// hooks and the route probe, which asks it nothing, and before the rule evaluator, which reads its
// /metrics at its start; it is ready once its /metrics answers 200. Its environment holds each
// setting that names a resource of the run, with which it dials the run's NATS as its session's
// user and registers at the stub listener with the run's bearer, its build's timing, its control
// address in the observation build alone, whose control server answers there, and nothing else
// but the harness's own environment. Through the run's EventContext.Probe a bracket hook reads the
// generation's spool, kills it with SIGKILL, which the record keeps, and starts the next
// generation, ready on its own address; the control refuses a start while a generation runs and
// once none is left. The record holds each generation's entry of programs, its process lines,
// resources and process output, and keeps the schema.
func TestTheRunStartsTheProbeAndItsControlKillsAndStartsItsGenerations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		tags []string
	}{{"the normal build", nil}, {"the observation build", []string{observationBuildTag}}} {
		t.Run(row.name, func(t *testing.T) {
			binary := probeTestBinary(t, row.tags)
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "register", Phase: "steady", At: 200 * time.Millisecond, Params: map[string]any{"sessions": 1}}})
			ports := workloadTestPorts(t)
			probeProgram := RunProgram{Program: programProbe, Generations: []RunGeneration{
				{InstanceID: "probe-a", Address: fmt.Sprintf("127.0.0.1:%d", ports[0]), InboxPrefix: "_INBOX.probe-a", NATSUser: "probe-a"},
				{InstanceID: "probe-b", Address: fmt.Sprintf("127.0.0.1:%d", ports[1]), InboxPrefix: "_INBOX.probe-b", NATSUser: "probe-b"},
			}}
			run.effective.Run.Programs = append(run.effective.Run.Programs, probeProgram)
			run.effective.Builds = append(run.effective.Builds, BuildSpec{Program: programProbe, Commit: testHarnessCommit, Tags: row.tags,
				Settings: map[string]string{probe.IntervalSetting: "1h", probe.ReceiptBoundSetting: "2h"}})
			stub := run.options.Build
			run.options.Build = func(ctx context.Context, spec BuildSpec, out string) error {
				if spec.Program != programProbe {
					return stub(ctx, spec, out)
				}
				return os.Symlink(binary, out)
			}
			var commands struct {
				sync.Mutex
				started []*exec.Cmd
			}
			run.options.Command = func(_ context.Context, name string, args ...string) *exec.Cmd {
				cmd := exec.Command(name, args...)
				commands.Lock()
				commands.started = append(commands.started, cmd)
				commands.Unlock()
				return cmd
			}
			startedOf := func(program string) []*exec.Cmd {
				commands.Lock()
				defer commands.Unlock()
				return slices.DeleteFunc(slices.Clone(commands.started), func(cmd *exec.Cmd) bool { return filepath.Base(cmd.Path) != program })
			}
			probesAtSetup := -1
			run.options.SetupHooks = []NamedSetupHook{{Name: "probe-order", Hook: func(context.Context, *SetupContext) error {
				probesAtSetup = len(startedOf(programProbe))
				return nil
			}}}
			var control probeTestControl
			run.options.EventBracketHooks = []EventBracketHook{func(ctx context.Context, e *EventContext, event ScheduledEvent, maker func(context.Context) (EventRecord, error)) (EventRecord, error) {
				record, err := maker(ctx)
				if event.Name == "register" {
					control.act(ctx, run.store, e.Probe)
				}
				return record, err
			}}
			end := run.run(ctx, t, "probe-"+strings.ReplaceAll(row.name, " ", "-"))
			if end.Status != StatusComplete || len(end.Failures) != 0 {
				t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
			}

			if control.ran != 1 || control.nilProbe || len(control.generations) != 2 {
				t.Fatalf("the hook ran %d times, saw a nil probe %t and %d generations, want once with the probe and its two generations", control.ran, control.nilProbe, len(control.generations))
			}
			observed := len(row.tags) > 0
			for i, g := range control.generations {
				generation := probeProgram.Generations[i]
				if g.InstanceID != generation.InstanceID || g.MetricsAddress != generation.Address || g.SessionID != "probe-"+generation.InstanceID ||
					g.SenderID != "probe-"+generation.InstanceID+"-sender" || g.Role != "LOAD.probe" || g.Spool == nil || g.StartedAt.IsZero() {
					t.Errorf("generation %d is %+v, want %s's identities, spool and start", i, g, generation.InstanceID)
				}
				if (g.ControlAddress != "") != observed || (observed && !loopbackAddress(g.ControlAddress)) {
					t.Errorf("generation %s's control address is %q, want a loopback address only in the observation build", g.InstanceID, g.ControlAddress)
				}
				if _, port, _ := net.SplitHostPort(g.ControlAddress); observed && port == "0" {
					t.Errorf("generation %s's recorded control address %s has port 0, want the port its control server bound", g.InstanceID, g.ControlAddress)
				}
			}
			first, next := control.generations[0], control.generations[1]
			if control.firstReady == nil || control.firstReady["session"] != first.SessionID || control.firstReady["sender"] != first.SenderID || control.firstReady["role"] != first.Role {
				t.Errorf("probe-a's ready line in its spool is %v, want its sessions and role", control.firstReady)
			}
			if control.busy == nil || !strings.Contains(control.busy.Error(), "probe generation probe-a still runs") {
				t.Errorf("StartNext while probe-a ran answered %v, want a refusal naming it", control.busy)
			}
			if control.killErr != nil || control.killed.InstanceID != "probe-a" || control.killed.EndedAt == nil || control.runsAfterKill || first.EndedAt == nil {
				t.Errorf("Kill answered %+v, %v, and a generation ran after it: %t; want probe-a ended", control.killed, control.killErr, control.runsAfterKill)
			}
			if control.nextErr != nil || control.next.InstanceID != "probe-b" || control.nextMetrics != http.StatusOK || next.EndedAt != nil ||
				(first.EndedAt != nil && next.StartedAt.Before(*first.EndedAt)) {
				t.Errorf("StartNext answered %+v, %v, its /metrics %d; want probe-b started after probe-a ended, running and ready on its address", control.next, control.nextErr, control.nextMetrics)
			}
			wantClock := 0
			if observed {
				wantClock = http.StatusOK
			}
			if control.firstClock != wantClock || control.nextClock != wantClock {
				t.Errorf("the control addresses answered GET /test/clock %d and %d, want %d", control.firstClock, control.nextClock, wantClock)
			}
			if control.noneLeft == nil || !strings.Contains(control.noneLeft.Error(), "no probe generation is left to start") {
				t.Errorf("StartNext with no generation left answered %v, want a refusal naming that", control.noneLeft)
			}

			probes, listeners := startedOf(programProbe), startedOf(programListener)
			if len(probes) != 2 || len(listeners) == 0 {
				t.Fatalf("the run started %d probes and %d listeners, want 2 and some", len(probes), len(listeners))
			}
			envOf := func(cmd *exec.Cmd) map[string]string {
				env := map[string]string{}
				for _, entry := range cmd.Env {
					key, value, _ := strings.Cut(entry, "=")
					env[key] = value
				}
				return env
			}
			listenerEnv, workDir := envOf(listeners[0]), listeners[0].Dir
			listenerNATS, err := url.Parse(listenerEnv["NATS_URLS"])
			if err != nil {
				t.Fatal(err)
			}
			secret, _ := listenerNATS.User.Password()
			token := filepath.Join(workDir, "probe-bearer")
			if info, err := os.Stat(token); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("the probe's token file %s: %v, want mode 0600", token, err)
			}
			if bearer, err := os.ReadFile(token); err != nil || string(bearer) != listenerEnv["ENVOY_API_TOKEN"] || len(bearer) == 0 {
				t.Errorf("the probe's token file holds %q (%v), want the bearer the listeners admit", bearer, err)
			}
			for i, cmd := range probes {
				g, generation, env := control.generations[i], probeProgram.Generations[i], envOf(cmd)
				want := map[string]string{
					probe.ListenerURLSetting:  "http://" + run.effective.Run.Programs[0].Generations[0].Address,
					probe.NATSURLsSetting:     (&url.URL{Scheme: "nats", Host: listenerNATS.Host, User: url.UserPassword(generation.NATSUser, secret)}).String(),
					probe.MetricsAddrSetting:  generation.Address,
					probe.TokenFileSetting:    token,
					probe.SessionSetting:      g.SessionID,
					probe.SenderSetting:       g.SenderID,
					probe.RoleSetting:         g.Role,
					probe.IntervalSetting:     "1h",
					probe.ReceiptBoundSetting: "2h",
					"HOME":                    filepath.Join(workDir, "home-"+generation.InstanceID),
				}
				if observed {
					want[probe.ControlAddrSetting] = "127.0.0.1:0"
				}
				for key, value := range want {
					if got, ok := env[key]; !ok || got != value {
						t.Errorf("%s's environment holds %s=%q, want %q", generation.InstanceID, key, got, value)
					}
				}
				for key, value := range env {
					if inherited, ok := os.LookupEnv(key); want[key] == "" && (!ok || inherited != value) {
						t.Errorf("%s's environment holds %s=%q, which is neither a setting the run gives the probe nor the harness's own", generation.InstanceID, key, value)
					}
				}
				if _, set := env[probe.ControlAddrSetting]; set != observed {
					t.Errorf("%s's environment sets %s: %t, want it set in the observation build alone", generation.InstanceID, probe.ControlAddrSetting, set)
				}
			}

			var setup []SetupRecord
			var routes, programs []map[string]any
			var processes []R3Process
			var evaluator EvaluatorRecord
			if err := errors.Join(json.Unmarshal(end.Setup, &setup), json.Unmarshal(end.Routes, &routes), json.Unmarshal(end.Programs, &programs),
				json.Unmarshal(end.Processes, &processes), json.Unmarshal(end.Evaluator, &evaluator)); err != nil {
				t.Fatal(err)
			}
			programs = slices.DeleteFunc(programs, func(p map[string]any) bool { return p["program"] != programProbe })
			if len(programs) != 2 {
				t.Fatalf("the record's programs hold %d probe generations, want 2: %v", len(programs), programs)
			}
			for i, entry := range programs {
				g, generation := control.generations[i], probeProgram.Generations[i]
				var controlAddress any
				if observed {
					controlAddress = g.ControlAddress
				}
				for key, value := range map[string]any{
					"instance_id": generation.InstanceID, "address": generation.Address, "inbox_prefix": generation.InboxPrefix,
					"nats_user": generation.NATSUser, "build": programProbe, "measured": true, "mode": nil, "machine_id": nil, "edge": false,
					"account": AccountENVOY, "session_id": g.SessionID, "sender_id": g.SenderID, "role": g.Role,
					"control_address": controlAddress, "pid": float64(g.Spool.PID()),
				} {
					if entry[key] != value {
						t.Errorf("%s's entry of programs holds %s %v, want %v", generation.InstanceID, key, entry[key], value)
					}
				}
				if names, _ := entry["connection_names"].([]any); !slices.Equal(names, []any{"envoy-probe"}) {
					t.Errorf("%s's connection names are %v, want the probe's own, envoy-probe", generation.InstanceID, entry["connection_names"])
				}
				if (entry["ended_at"] == nil) != (i == 1) {
					t.Errorf("%s's ended_at is %v, want probe-a's kill and none for probe-b, which ran to the run's end", generation.InstanceID, entry["ended_at"])
				}
			}
			probeStarted, err := time.Parse(time.RFC3339Nano, programs[0]["started_at"].(string))
			if err != nil {
				t.Fatal(err)
			}
			n := registeredSetupHooks(t)
			if probesAtSetup != 0 || len(setup) != n+1 || setup[n].Name != "probe-order" || setup[n].EndedAt.After(probeStarted) {
				t.Errorf("the setup hook saw %d probes started, the setup section is %v after %d hooks registered at init, probe-a started at %v; want probe-order's entry after them, ended before the probe started", probesAtSetup, setup, n, probeStarted)
			}
			if len(routes) == 0 || slices.ContainsFunc(routes, func(r map[string]any) bool { return r["build"] == programProbe }) {
				t.Errorf("the route probe asked %v, want the listeners' routes and none of the probe", routes)
			}
			reads := slices.DeleteFunc(slices.Clone(evaluator.MetricsAtStart), func(m MetricsAtStart) bool { return m.Program != programProbe })
			if len(reads) != 1 || reads[0].InstanceID != "probe-a" || reads[0].Status != http.StatusOK || reads[0].ReadAt.Before(probeStarted) {
				t.Errorf("the evaluator read the probe's /metrics at its start as %+v, want probe-a's once it started, answered 200", reads)
			}
			outputs := map[string]ProcessOutput{}
			for _, output := range end.ProcessOutput {
				outputs[output.InstanceID] = output
			}
			if prometheus := outputs[evaluatorInstanceID]; prometheus.StartedAt.Before(outputs["probe-a"].StartedAt) {
				t.Errorf("the evaluator's Prometheus started at %v, before probe-a at %v", prometheus.StartedAt, outputs["probe-a"].StartedAt)
			}
			if a := outputs["probe-a"].WaitResult; a == nil || a.Signal == nil || *a.Signal != "killed" {
				t.Errorf("probe-a's process output ends %s, want its SIGKILL", workloadRaw(a))
			}
			if b := outputs["probe-b"].WaitResult; b == nil || !b.Succeeded() {
				t.Errorf("probe-b's process output ends %s, want its exit 0 at the run's SIGTERM", workloadRaw(b))
			}
			for _, id := range []string{"probe-a", "probe-b"} {
				if problems := outputs[id].Problems(); len(problems) > 0 {
					t.Errorf("%s's process output is incomplete: %v", id, problems)
				}
				if !slices.ContainsFunc(processes, func(p R3Process) bool { return p.Name == id && p.Kind == "program" }) {
					t.Errorf("the record's processes %v hold no program %s", processes, id)
				}
			}
			stdout, err := ReconstructStream(ctx, run.store, outputs["probe-a"].Streams[0])
			if err != nil {
				t.Fatal(err)
			}
			lines := probeTestLines(stdout)
			if probeTestLine(lines, "listening", map[string]any{"server": "metrics", "addr": first.MetricsAddress}) == nil ||
				(observed && probeTestLine(lines, "listening", map[string]any{"server": "control", "addr": first.ControlAddress}) == nil) {
				t.Errorf("probe-a's stdout %v names no server it listens on at its addresses", lines)
			}
			var parts []string
			for _, part := range end.EventParts {
				parts = append(parts, part.Object)
			}
			schema := resultsSchema(t, "#/$defs/event_part_line")
			order := map[string]int{}
			for i, line := range timingTestLines(t, run.store, parts) {
				var value map[string]any
				_ = json.Unmarshal(line.Value, &value)
				key := line.Kind
				if line.Kind == "process_start" || line.Kind == "process_end" {
					key += " " + fmt.Sprint(value["instance_id"])
				}
				if _, seen := order[key]; !seen {
					order[key] = i
				}
				if line.Kind != "process_end" {
					continue
				}
				if err := eventPartLineSchemaError(schema, line); err != nil {
					t.Errorf("the process_end line violates event_part_line: %v", err)
				}
				wait, _ := value["wait"].(map[string]any)
				if value["instance_id"] != "probe-a" || value["signal"] != "SIGKILL" || wait["signal"] != "killed" || wait["stdout_eof"] != true || wait["stderr_eof"] != true {
					t.Errorf("the process_end line is %s, want probe-a's SIGKILL with its Wait result and both EOFs", line.Value)
				}
			}
			for _, pair := range [][2]string{
				{"route_probe", "process_start probe-a"}, {"process_start probe-a", "process_end probe-a"}, {"process_end probe-a", "process_start probe-b"},
			} {
				before, ok := order[pair[0]]
				after, ok2 := order[pair[1]]
				if !ok || !ok2 || before > after {
					t.Errorf("the event parts hold %s at %d and %s at %d (%t, %t), want both, in that order", pair[0], before, pair[1], after, ok, ok2)
				}
			}
			requireStoredRecordSchema(t, run.store, resultsObject)
		})
	}
}

// A step that runs a drive event gives its makers hooks (WithDriveHooks): the runtime options'
// hooks where a test supplies them, else hooks over the run's own programs and NATS.
func TestLoadWorkloadGivesEachDriveItsHooks(t *testing.T) {
	t.Parallel()
	drive := func(t *testing.T, end EndRecord, name string) map[string]any {
		t.Helper()
		var drives map[string][]map[string]any
		if err := json.Unmarshal(end.Drives, &drives); err != nil || len(drives[name]) != 1 {
			t.Fatalf("the drives are %s (%v), want %s once", end.Drives, err, name)
		}
		return drives[name][0]
	}
	t.Run("options", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "two_failed_requests", Phase: "steady", At: 300 * time.Millisecond}})
		var calls atomic.Int64
		run.options.DriveHooks = &DriveHooks{Build: "options-build", TwoFailedRequests: func(ctx context.Context) (FailedRequestReads, error) {
			calls.Add(1)
			if deadline, shown := ctx.Deadline(); shown {
				t.Errorf("the run's own context shows its requests the deadline %s, which nats.go takes for their limit", deadline)
			}
			return FailedRequestReads{Requests: failedTestRequests(), Tries: 1}, nil
		}}
		record := drive(t, run.run(ctx, t, "load-drive-options"), "two_failed_requests")
		if record["outcome"] != "made" || record["build"] != "options-build" || calls.Load() != 1 {
			t.Fatalf("the drive made %v with build %v after %d calls, want the options' hooks once: %+v", record["outcome"], record["build"], calls.Load(), record)
		}
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "undecodable_role_envelope", Phase: "steady", At: 300 * time.Millisecond}})
		run.effective.Settle = 10 * time.Second
		driverTestUseRealListeners(t, run, listenertest.Binary(t, listenertest.Build{}))
		record := drive(t, run.run(ctx, t, "load-drive-live"), "undecodable_role_envelope")
		if record["outcome"] != "made" || record["build"] != testHarnessCommit {
			t.Fatalf("the drive made %v with build %v, want the listener's commit %s: %+v", record["outcome"], record["build"], testHarnessCommit, record)
		}
		var published struct {
			Subject   string `json:"subject"`
			StreamSeq uint64 `json:"stream_seq"`
		}
		detail, _ := record["evidence"].([]any)[0].(map[string]any)["detail"].(string)
		if err := json.Unmarshal([]byte(detail), &published); err != nil {
			t.Fatalf("the drive's publish evidence %q: %v", detail, err)
		}
		stored, err := run.rig.js.GetMsg(bus.Stream, published.StreamSeq)
		if err != nil {
			t.Fatalf("the stream holds no message at the sequence the drive recorded: %v", err)
		}
		if stored.Subject != published.Subject || !strings.Contains(string(stored.Data), `"source_event_id":"envoyload-control-drive-`) {
			t.Errorf("the message at the recorded sequence, on %s, is not the drive's frame: %.200s", stored.Subject, stored.Data)
		}
	})
}

// A load message to the same session, stored just before each of the event's own, is not taken for
// one: the messages a replica's kill stores after its move, and those a killed role holder owes,
// are the ones the event marked.
func TestAnEventTakesOnlyTheMessagesItMarked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event  ScheduledEvent
		mark   string
		count  int
		stored func(t *testing.T, end EndRecord) []string
	}{
		{ScheduledEvent{Name: "kill_delivering_replica", Phase: "steady", At: 300 * time.Millisecond, Params: map[string]any{"machine_id": "machine-0", "messages_after_move": 4}},
			"kill_delivering_replica", 4, func(t *testing.T, end EndRecord) []string {
				var events map[string][]EventRecord
				if err := json.Unmarshal(end.Events, &events); err != nil || len(events["kill_delivering_replica"]) != 1 {
					t.Fatalf("the events are %s (%v), want one kill", end.Events, err)
				}
				var ids []string
				for _, evidence := range events["kill_delivering_replica"][0].Evidence {
					if evidence.Kind != "post_move_stored" {
						continue
					}
					var moved []MovedMessage
					if err := json.Unmarshal([]byte(evidence.Detail), &moved); err != nil {
						t.Fatal(err)
					}
					for _, message := range moved {
						ids = append(ids, message.Stored.EventID)
					}
				}
				return ids
			}},
		{ScheduledEvent{Name: "role_holder_kill", Phase: "steady", At: 300 * time.Millisecond}, "role_holder_kill", driveRoleMessages, func(t *testing.T, end EndRecord) []string {
			var drives map[string][]struct {
				Read RoleHolderKillReads `json:"deliveries_to_next_holder"`
			}
			if err := json.Unmarshal(end.Drives, &drives); err != nil || len(drives["role_holder_kill"]) != 1 {
				t.Fatalf("the drives are %s (%v), want one holder's kill", end.Drives, err)
			}
			return drives["role_holder_kill"][0].Read.Owed
		}},
	} {
		t.Run(row.event.Name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, []ScheduledEvent{row.event})
			run.rig.loadBefore = true
			ids := row.stored(t, run.run(ctx, t, "load-marked-"+strings.ReplaceAll(row.event.Name, "_", "-")))
			if len(ids) != row.count {
				t.Errorf("the event took %d messages, want its own %d", len(ids), row.count)
			}
			texts := map[string]string{}
			info, err := run.rig.js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			for seq := info.State.LastSeq; seq > 0; seq-- {
				message, err := run.rig.js.GetMsg(bus.Stream, seq)
				if err != nil {
					continue
				}
				var envelope listenerwire.Envelope
				if json.Unmarshal(message.Data, &envelope) == nil {
					texts[envelope.EventID] = fmt.Sprint(envelope.Payload)
				}
				if marked := strings.Contains(string(message.Data), row.mark); harnessdrop.Control(message.Data) != marked {
					t.Errorf("the stored message %s is control: %t, want it exactly where the event marked it (%t)", message.Data, !marked, marked)
				}
			}
			for _, id := range ids {
				if !strings.Contains(texts[id], row.mark) {
					t.Errorf("the event took message %s, whose text is %q, for one it marked %q", id, texts[id], row.mark)
				}
			}
		})
	}
}

// A drive freezes the stream around the server that holds its listener's connection, which a build
// names with its version after the listener's own name, and an older build without one.
func TestDriveFindsAListenersConnectionWithOrWithoutItsBuild(t *testing.T) {
	t.Parallel()
	for held, want := range map[string]bool{
		"envoy-listener machine-0-a":                true,
		"envoy-listener machine-0-a legion@4fef648": true,
		"envoy-listener machine-0-ab":               false,
		"envoy-listener machine-1-a legion@4fef648": false,
	} {
		if got := connectionOf(held, "envoy-listener machine-0-a"); got != want {
			t.Errorf("the connection %q is machine-0-a's: %t, want %t", held, got, want)
		}
	}
}

// The interest drive's topics take the bytes its run file names, past what the listener stores
// whole, and those the listener finds no other to cover fit one message, or it refuses the
// registration.
func TestDriveTopicsTakeTheirSizeAndFitAManifest(t *testing.T) {
	t.Parallel()
	const maxPayload, header = 1 << 20, 1 << 10
	for _, size := range []int{1182682} {
		topics, err := interestTopics(302, size)
		if err != nil {
			t.Fatal(err)
		}
		list, held := workloadRaw(topics), workloadRaw(store.CoveringTopics(topics))
		if len(slices.Compact(slices.Sorted(slices.Values(topics)))) != 302 || len(list) != size || len(list) <= maxPayload-header {
			t.Errorf("%d topics take %d bytes, want 302 distinct ones of %d", len(topics), len(list), size)
		}
		if len(held) > maxPayload-2*header {
			t.Errorf("the topics of %d bytes that no other covers take %d, past one message", size, len(held))
		}
		for _, topic := range topics {
			if err := bus.CheckFilterSubject(topic); err != nil {
				t.Fatalf("the listener takes no topic of %d bytes: %v", len(topic), err)
			}
		}
	}
}

// The hooks a step builds over the run's own programs, sessions and NATS supply every step each of
// the ten drives of the catalogue takes, so no drive fails as one the run supplies nothing for
// (DriveHooks), and the hand-back's proxy relays to one server as the drive's own Dispatch.
func TestLoadWorkloadDriveHooksSupplyEveryDrive(t *testing.T) {
	t.Parallel()
	w := &loadWorkload{
		oc:      &ObserverContext{Run: &EffectiveRun{}},
		opts:    WorkloadRuntimeOptions{Servers: []WorkloadServer{{Name: "nats-0", ClientPort: 14220}, {Name: "nats-1", ClientPort: 14221}}},
		secret:  "drive-hooks-test",
		clients: map[string]*listenerclient.Client{}, children: map[string]*ProcessSpool{},
	}
	sessions := &workloadSessions{work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	hooks := w.driveHooks(&EventContext{}, sessions)
	interest, handback, lane := hooks.Interest, hooks.Handback, hooks.RoleLane
	supplied := map[string]bool{
		"interest_registration": interest.Register != nil && interest.Claim != nil && interest.ClaimRevision != nil && interest.Heartbeat != nil &&
			interest.RemoveInterest != nil && interest.Record != nil && interest.Keys != nil && interest.SecondCopy != nil,
		"held_first_delivery_mention": hooks.HeldMention != nil,
		"role_holder_kill":            hooks.RoleHolderKill != nil,
		"takeover_stalled_handback": handback.NATSURL != "" && handback.Hold != nil && handback.Acknowledge != nil && handback.HandBack != nil && handback.Lose != nil &&
			handback.TakeOver != nil && handback.Reads != nil && handback.Close != nil,
		"role_lane_refused_revoked":  lane.Take != nil && lane.Restore != nil,
		"two_failed_requests":        hooks.TwoFailedRequests != nil,
		"resend_in_process":          hooks.ResendInProcess != nil,
		"webhook_replay_in_process":  hooks.WebhookReplayInProcess != nil,
		"undecodable_role_envelope":  hooks.Publish != nil && hooks.RoleCopies != nil && hooks.Role != nil,
		"unreadable_role_frame_kept": hooks.Publish != nil && hooks.Role != nil,
	}
	for name := range driveSteps {
		if !supplied[name] {
			t.Errorf("the run's hooks do not supply every step of drive %s", name)
		}
	}
	if len(supplied) != len(driveSteps) {
		t.Errorf("the test names %d drives, the catalogue %d", len(supplied), len(driveSteps))
	}
	if hooks.Logs == nil {
		t.Error("the run's hooks read no program's log")
	}
	through, err := url.Parse(handback.NATSURL)
	if err != nil {
		t.Fatalf("the hand-back's NATS URL does not parse: %v", err)
	}
	if through.Scheme != "nats" || through.Host != "127.0.0.1:14220" || through.User.Username() != handbackHolder {
		t.Errorf("the hand-back's NATS URL reaches %s://%s as %q, want nats://127.0.0.1:14220 as %s", through.Scheme, through.Host, through.User.Username(), handbackHolder)
	}
}

func stagedCorpusClient(t *testing.T, dir, prefix string, change func(name string, data []byte) []byte) (client *StorageClient, reads *atomic.Int64) {
	t.Helper()
	reads = &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		object, inBucket := strings.CutPrefix(r.URL.Path, "/storage/v1/b/corpus-bucket/o/")
		name, staged := strings.CutPrefix(object, prefix)
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if r.Method != http.MethodGet || !inBucket || !staged || err != nil {
			http.NotFound(w, r)
			return
		}
		if change != nil {
			data = change(name, data)
		}
		if r.URL.Query().Get("alt") == "media" {
			reads.Add(1)
			_, _ = w.Write(data)
			return
		}
		writeAnswer(w, http.StatusOK, workloadRaw(StorageObject{Name: object, Bucket: "corpus-bucket", Generation: 7, Size: uint64(len(data))}))
	}))
	t.Cleanup(server.Close)
	return storageTestClient(server), reads
}

// A phase with replay_rate_per_s replays the run's staged corpus in place of the profile's webhook
// axis: the workload reads the corpus back from the run's input folder, signs the knob
// foreign_secret's one delivery with another secret, and records the replay that h-v-replay judges,
// which fails only replay.signature, the run's expected failure.
func TestLoadWorkloadReplaysTheStagedCorpus(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir, manifest := replayFixtureCorpus(t)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	const folder = "load-replay"
	prefix := StageInputPrefix(folder, "corpus/"+manifest.Name)
	client, reads := stagedCorpusClient(t, dir, prefix, nil)
	run := newWorkloadTestRun(ctx, t, nil)
	const hookAt, window = 100 * time.Millisecond, 100*time.Millisecond + answerRoom
	rate := 30.0
	sends := int(math.Round(rate * window.Seconds()))
	rf := &run.effective.Run
	rf.Checks, rf.ResultsFolder, rf.ExpectFail = []string{"h-v-replay"}, folder, []string{"replay.signature"}
	rf.Corpus = &RunCorpus{Name: manifest.Name, ManifestSHA256: sha256Hex(raw)}
	rf.Phases[0].ReplayRatePerS = &rate
	rf.Knobs = map[string]any{"foreign_secret": 1}
	meta, err := run.effective.Meta("runs/h-v-replay.yaml", []byte("replay run file"))
	if err != nil {
		t.Fatal(err)
	}
	run.meta = &meta
	run.options.CorpusClient, run.options.CorpusBucket = client, "corpus-bucket"
	secretFile := filepath.Join(t.TempDir(), "webhook-secret")
	run.rig.mu.Lock()
	run.rig.secretFile = secretFile
	run.rig.mu.Unlock()
	run.options.Build = func(_ context.Context, _ BuildSpec, out string) error {
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$ENVOY_GITHUB_WEBHOOK_SECRET\" > '%[1]s.'\"$ENVOY_INSTANCE_ID\"\nmv '%[1]s.'\"$ENVOY_INSTANCE_ID\" '%[1]s'\nexec sleep 60\n", secretFile)
		return testexec.WriteFile(out, []byte(script), 0o755)
	}
	schedule := run.options.Schedule
	run.options.Schedule = func(resolved ResolvedProfile, seed int64, duration time.Duration) (Schedule, error) {
		s, err := schedule(resolved, seed, duration)
		s.Duration, s.Webhooks = window, []ProfileWebhook{{At: hookAt, Route: "github", Event: "push"}}
		if err != nil {
			return Schedule{}, err
		}
		return resolvePhysicalSchedule(s)
	}
	end := run.run(ctx, t, "load-replay")
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	if got, want := reads.Load(), int64(len(manifest.Files)+1); got != want {
		t.Errorf("the workload read %d staged objects, want manifest.json and its %d files", got, len(manifest.Files))
	}
	var replay workloadReplay
	if err := json.Unmarshal(end.LoadSections.Replay, &replay); err != nil {
		t.Fatalf("the record's replay does not read: %v (%s)", err, end.LoadSections.Replay)
	}
	if c := replay.Corpus; c.ManifestObject != prefix+"manifest.json" || c.ManifestObjectGeneration != "7" || !c.FilesVerified || c.Deliveries != len(manifest.Deliveries) {
		t.Errorf("the replay's corpus is %+v, want %smanifest.json at generation 7, each file checked", c, prefix)
	}
	if replay.Sent != sends || replay.ForeignSecret.Sent != 1 || replay.ForeignSecret.Refused != 1 || replay.Answers.ByStatus["401"] != 1 || replay.Answers.ByStatus["200"] != sends-1 {
		t.Errorf("the replay sent %d, answered %v, with foreign_secret %+v; want %d at %g/s for %s, its one foreign-secret delivery refused with 401", replay.Sent, replay.Answers.ByStatus, replay.ForeignSecret, sends, rate, window)
	}
	if got := run.rig.webhooks.Load(); got != int64(replay.Sent) {
		t.Errorf("the listeners took %d webhook deliveries and the replay sent %d: the profile's webhook was not replaced", got, replay.Sent)
	}
	published := storedEnd(t, run.store, resultsObject)
	ran := *run.effective
	ran.Phases = slices.Clone(ran.Phases)
	ran.Phases[0].Duration = window
	stub := ran.Phases[0].Profiles[0]
	stub.Axes.RegistrationsPerS.Value, stub.Axes.RoleSendsPerS.Value = 0, 1/window.Seconds()
	stub.Axes.SessionStartsAndEndsPerMin.Value, stub.Axes.TopicsPerSession.Value = 0, nil
	ran.Phases[0].Profiles = []ResolvedProfile{stub}
	verdicts, err := judgeReplay(ctx, &JudgeInput{Record: &published, Run: &ran, Attempt: run.store})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range verdicts {
		if want := map[bool]ClauseStatus{true: ClauseFail, false: ClausePass}[v.ID == "replay.signature"]; v.Status != want {
			t.Errorf("%s of the run's own record reads %s (%s), want %s", v.ID, v.Status, v.Detail, want)
		}
	}
}

func TestAReplayReplacesACausalProfilesWebhooksAndTheirStores(t *testing.T) {
	t.Parallel()
	rig := newProfileTransitionRig(t)
	dir, manifest := replayFixtureCorpus(t)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	const folder = "causal-replay"
	rate := 30.0
	rf := &rig.run.effective.Run
	rf.ResultsFolder, rf.Corpus = folder, &RunCorpus{Name: manifest.Name, ManifestSHA256: sha256Hex(raw)}
	rf.Phases[0].ReplayRatePerS = &rate
	rig.work.opts.CorpusClient, _ = stagedCorpusClient(t, dir, StageInputPrefix(folder, "corpus/"+manifest.Name), nil)
	rig.work.opts.CorpusBucket = "corpus-bucket"
	var posted atomic.Int64
	rig.work.opts.HTTP = &http.Client{Transport: profileTransitionTransport{
		base: http.DefaultTransport,
		before: func(req *http.Request) error {
			if strings.HasPrefix(req.URL.Path, "/webhook/") {
				posted.Add(1)
			}
			return nil
		},
	}}
	if err := rig.work.readCorpus(rig.ctx); err != nil {
		t.Fatal(err)
	}

	schedule := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}})
	schedule.Duration = 2 * time.Second
	filters := contracts.GithubFiltersWithoutNamedOnly("notifications.github.*.*")
	schedule.resolved.serviceFilters[0], schedule.resolved.profile.serviceRoles[0].filters = filters, filters
	pull, slack := peakWebhookSubject("pull_request", "opened", 1), contracts.SlackSubject("TPROFILE", "C1", "message")
	schedule.Webhooks = []ProfileWebhook{
		{At: 50 * time.Millisecond, Route: "github", Event: "pull_request", recipe: &peakWebhook{action: "opened", notifying: true, target: 1, serial: 1}},
		{At: 300 * time.Millisecond, Route: "slack", Event: "event_callback", recipe: &peakWebhook{notifying: true, target: 1, serial: 2}},
	}
	vacant := scheduleRoleID(2)
	schedule.Messages = slices.Concat(
		[]ProfileMessage{{At: 50 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: RecipientServiceDurable, IDs: []int{0}}}}},
		schedule.Messages,
		[]ProfileMessage{
			{At: 200 * time.Millisecond, Family: "envoy_kept"},
			{At: 200 * time.Millisecond, Family: "legion"},
			{At: 300 * time.Millisecond, Family: "slack"},
		})
	schedule.resolved.messages = slices.Concat(
		[]resolvedPublication{{path: publicationWebhook, subject: pull, cause: publicationCause{kind: causeWebhook, index: 0}}},
		schedule.resolved.messages,
		[]resolvedPublication{
			{path: publicationKeep, subject: bus.KeptRoleSubject(vacant), sender: scheduleSessionID(1), target: vacant, identity: "replay-kept"},
			{path: publicationObserved, subject: bus.LegionWakeTopic, cause: publicationCause{kind: causeMessage, index: 2}},
			{path: publicationWebhook, subject: slack, cause: publicationCause{kind: causeWebhook, index: 1}},
		})
	if err := rig.step(t, schedule, true); err != nil {
		t.Fatal(err)
	}

	if replay := rig.work.replay; replay.Sent != 60 || !maps.Equal(replay.Answers.ByStatus, map[string]int{"200": 60}) {
		t.Errorf("the replay sent %d, answered %v; want 60 at 30/s for 2s, each accepted", replay.Sent, replay.Answers.ByStatus)
	}
	if got := posted.Load(); got != 60 {
		t.Errorf("the step posted %d webhooks, want the replay's 60 alone", got)
	}
	replayed := 0
	for _, stored := range rig.work.tracker.StoredAfter(0) {
		switch {
		case stored.Subject == pull || stored.Subject == slack:
			t.Errorf("the stream stored %s, which only a replaced profile webhook causes", stored.Subject)
		case strings.HasPrefix(stored.Subject, "notifications.github."):
			replayed++
		}
	}
	if replayed == 0 {
		t.Error("the replayed corpus stored no GitHub notification")
	}
	planned := map[string]float64{}
	for axis, counts := range rig.work.phases[0].Load.Steady {
		planned[axis] = counts.Planned
	}
	if want := map[string]float64{
		"live_sessions": 3, "roles_held": 1, "role_sends_per_s": 2, "burst": 3,
		"stored_per_s_by_family/agent": 1, "stored_per_s_by_family/envoy_kept": 1, "stored_per_s_by_family/legion": 1,
		"recipients_per_message_by_kind/role": 1,
	}; !maps.Equal(planned, want) {
		t.Errorf("the step planned %v, want the profile's load without its webhooks and their stores: %v", planned, want)
	}
	if counts := rig.work.phases[0].Counts; counts.Eligible != 1 || counts.Lost != 0 {
		t.Errorf("the profile's one role message was not delivered beside the replay: %+v", counts)
	}
}

// The workload refuses a staged corpus, before any program starts, where its manifest is not the
// one the run names or a staged file differs from the manifest, and records no replay.
func TestLoadWorkloadRefusesAStagedCorpusThatDiffersFromItsRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(name string, data []byte) []byte
		want   string
	}{
		{"manifest", func(name string, data []byte) []byte {
			if name == "manifest.json" {
				return append(slices.Clone(data), '\n')
			}
			return data
		}, "the run names"},
		{"file", func(name string, data []byte) []byte {
			if strings.HasPrefix(name, "bodies/") {
				data = slices.Clone(data)
				data[len(data)/2] ^= 1
			}
			return data
		}, "actual SHA-256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, manifest := replayFixtureCorpus(t)
			raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			client, _ := stagedCorpusClient(t, dir, StageInputPrefix("load-replay", "corpus/"+manifest.Name), tc.change)
			rate := 30.0
			w := &loadWorkload{
				oc: &ObserverContext{WorkDir: t.TempDir(), Run: &EffectiveRun{
					Run: RunFile{ResultsFolder: "load-replay", Corpus: &RunCorpus{Name: manifest.Name, ManifestSHA256: sha256Hex(raw)},
						Phases: []RunPhase{{Name: "replay", ReplayRatePerS: &rate}}},
					Phases: []EffectivePhase{{Name: "replay", Profiles: []ResolvedProfile{{}}}},
				}},
				opts: WorkloadRuntimeOptions{CorpusClient: client, CorpusBucket: "corpus-bucket"},
			}
			if err := w.readCorpus(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) || w.replay != nil {
				t.Fatalf("readCorpus answered %v with replay %+v, want a refusal naming %q and no replay", err, w.replay, tc.want)
			}
		})
	}
}

// A run carries its sessions from step to step: a later step starts only the sessions its
// schedule adds and stops only those it drops, each as a client's stop does, with a session delete
// naming the client instance its registrations named and no unsubscribe of all its topics; each
// step's phase record holds the stops of its drops with their answers; the role binds through the
// driver with its holder's client instance; and the run's end closes every connection with no
// deregistration.
// Each step also keeps every session's registrations and frames, including the sessions no event
// touches, without carrying the preceding step's records into its own.
// A stepped run goes on past a step whose system refuses its load: with the first step's webhooks
// answered 503, both steps are read and the run is complete, its first step no load point and its
// second one a point. A 404, which says that the harness asked for what is not there, ends the run
// in its first step.
func TestARunGoesOnPastARefusalAndEndsOnTheHarnesssOwnFault(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			phase := &run.effective.Phases[0]
			phase.Profiles = []ResolvedProfile{phase.Profiles[0], phase.Profiles[0]}
			phase.StepDuration = time.Second
			var schedules atomic.Int64
			run.rig.refuseWebhook = func() int {
				if schedules.Load() == 1 {
					return status
				}
				return 0
			}
			run.rig.relayTopics(&run.options, func() *loadWorkload { return run.work })
			run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
				schedules.Add(1)
				return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}},
					Messages: []ProfileMessage{{At: 20 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{0}}}}},
					Webhooks: []ProfileWebhook{{At: 30 * time.Millisecond, Route: "github", Event: "push"}, {At: 40 * time.Millisecond, Route: "github", Event: "push"}},
				})
			}
			end := run.run(ctx, t, "load-refused-"+strconv.Itoa(status))
			if status == http.StatusNotFound {
				if end.Status != StatusIncomplete || len(end.Failures) == 0 || !strings.Contains(end.Failures[0].Detail, "404") || schedules.Load() != 1 {
					t.Fatalf("end: status=%s failures=%+v after %d steps, want it ended in its first step by the 404", end.Status, end.Failures, schedules.Load())
				}
				return
			}
			if end.Status != StatusComplete {
				t.Fatalf("end: status=%s failures=%+v, want a complete run", end.Status, end.Failures)
			}
			var phases []struct {
				Load StepLoad `json:"load"`
			}
			if err := json.Unmarshal(end.Phases, &phases); err != nil {
				t.Fatal(err)
			}
			const webhooks = "webhook_deliveries_per_s/github/push"
			if len(phases) != 2 || phases[0].Load.LoadPoint || !slices.Equal(phases[0].Load.Short, []string{webhooks}) ||
				phases[0].Load.Steady[webhooks] != (LoadCounts{Planned: 2, Sent: 2}) || phases[0].Load.Refused[webhooks].Unexplained["503"] != 2 {
				t.Fatalf("the first step's load is %+v, want two webhooks sent, none accepted and no load point", phases)
			}
			if second := phases[1].Load; !second.LoadPoint || len(second.Refused) != 0 {
				t.Errorf("the second step's load is %+v, want a load point with nothing refused", second)
			}
			var steps []StepRecord
			if err := json.Unmarshal(end.Steps, &steps); err != nil || len(steps) != 2 {
				t.Errorf("the run read %d steps (%v), want both", len(steps), err)
			}
		})
	}
}

// A listener that refuses a session's registrations ends up with no live session, and then answers
// 404 to a message for it and for the role it holds. That is the refusal's result, so it is
// recorded and the run goes on. The control is a listener that accepted each registration and
// still answers 404, which the run did not plan.
func TestASendToASessionTheSystemStoppedRegisteringIsRefusedByTheSystem(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("registration refused %t", refused), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			run.effective.Phases[0].StepDuration = 2 * time.Second
			var registrations atomic.Int64
			run.rig.refuseRegistration = func(session string) bool {
				return session == scheduleSessionID(0) && registrations.Add(1) > 1 && refused
			}
			run.rig.lapsed = func(string) bool { return registrations.Load() > 1 }
			run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
				return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: 2 * time.Second,
					Sessions:      []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}, {ID: 1, Topics: 1, RegistrationInterval: time.Hour}},
					Roles:         []ProfileRole{{ID: 0, Session: 0}},
					Registrations: []ProfileRegistration{{At: 10 * time.Millisecond, Session: 0, Topics: 1}},
					Messages: []ProfileMessage{
						{At: 1500 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0}}}},
						{At: 1600 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{0}}}},
					},
				})
			}
			end := run.run(ctx, t, fmt.Sprintf("load-lapsed-%t", refused))
			if !refused {
				if end.Status != StatusIncomplete || len(end.Failures) == 0 || !strings.Contains(end.Failures[0].Detail, "404") {
					t.Fatalf("end: status=%s failures=%+v, want it ended by the 404", end.Status, end.Failures)
				}
				return
			}
			if end.Status != StatusComplete {
				t.Fatalf("end: status=%s failures=%+v, want a complete run", end.Status, end.Failures)
			}
			var phases []struct {
				Load StepLoad `json:"load"`
			}
			if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the run holds %d phases (%v), want 1", len(phases), err)
			}
			got := phases[0].Load.Refused
			if got["registrations_per_s"].Unexplained["503"] != 1 || got["recipients_per_message_by_kind/session"].Unexplained["404"] != 1 || got["recipients_per_message_by_kind/role"].Unexplained["404"] != 1 {
				t.Errorf("the step records %+v refused, want the registration and both sends", got)
			}
		})
	}
}

// A step's live sessions and held roles are sent as the harness holds them and accepted as a
// listener's own rows hold them, read from each listener in turn. Listeners that lost their rows
// hold none of the harness's three sessions or its role, one of two that lost its rows holds them
// in half of the reads, and one that does not answer for its rows shows none: each of the three
// steps is no load point. The refused reads are on record, and no event explains them.
func TestAStepCountsTheSessionsAndRolesThatAListenerHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		lost    []int
		refuses bool
		share   func(float64) bool
		point   bool
	}{
		{"every row", nil, false, func(share float64) bool { return share == 1 }, true},
		{"no row", []int{0, 1}, false, func(share float64) bool { return share == 0 }, false},
		{"no row at one of two listeners", []int{0}, false, func(share float64) bool { return share > 0 && share < 0.8 }, false},
		{"no answer", nil, true, func(share float64) bool { return share == 0 }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			run.rig.refuseRows = row.refuses
			run.rig.lostRows = func(host, _ string) bool {
				return slices.ContainsFunc(row.lost, func(i int) bool { return run.effective.Run.Programs[i].Generations[0].Address == host })
			}
			end := run.run(ctx, t, "load-rows-"+strings.ReplaceAll(row.name, " ", "-"))
			if end.Status != StatusComplete {
				t.Fatalf("end: status=%s failures=%+v, want a complete run", end.Status, end.Failures)
			}
			requireStoredRecordSchema(t, run.store, resultsObject)
			var phases []struct {
				Load StepLoad `json:"load"`
			}
			if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the run holds %d phases (%v), want 1", len(phases), err)
			}
			load := phases[0].Load
			for axis, held := range map[string]float64{"live_sessions": 3, "roles_held": 1} {
				if got := load.Steady[axis]; got.Planned != held || got.Sent != held || !row.share(got.Accepted/held) {
					t.Errorf("the step records %+v for %s with %s, want %g planned and sent", got, axis, row.name, held)
				}
			}
			if load.LoadPoint != row.point || !row.point && !slices.Equal(load.Short, []string{"live_sessions", "roles_held"}) {
				t.Errorf("with %s the step is a load point: %t, short on %v, want %t", row.name, load.LoadPoint, load.Short, row.point)
			}
			if refused := load.RefusedActions[actionRowRead]; (refused.Unexplained["503"] > 0) != row.refuses || len(refused.Explained) != 0 {
				t.Errorf("the step records %+v of its row reads refused, want some 503: %t", refused, row.refuses)
			}
		})
	}
}

func TestLoadWorkloadCarriesSessionsAcrossStepsAndLeavesThemRegistered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		second                   []int
		subscribes, unsubscribes map[string]int
		deleted                  []string
		steps                    [2][3]int
	}{
		{
			name:         "adds",
			second:       []int{0, 1, 2, 3},
			subscribes:   map[string]int{"load-session-00000000": 1, "load-session-00000001": 1, "load-session-00000002": 1, "load-session-00000003": 1},
			unsubscribes: map[string]int{},
			steps:        [2][3]int{{0, 3, 0}, {3, 1, 0}},
		},
		{
			name:         "drops",
			second:       []int{0, 1},
			subscribes:   map[string]int{"load-session-00000000": 1, "load-session-00000001": 1, "load-session-00000002": 1},
			unsubscribes: map[string]int{},
			deleted:      []string{"load-session-00000002"},
			steps:        [2][3]int{{0, 3, 0}, {2, 0, 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, []ScheduledEvent{
				{At: 100 * time.Millisecond, Name: "slow_recipients", Params: map[string]any{"share": 0.25}},
			})
			run.options.SlowInterval = 300 * time.Millisecond
			run.rig.relayTogether(slowMessages, ofEvent("slow_recipients"))
			phase := &run.effective.Phases[0]
			profile := phase.Profiles[0]
			profile.Axes.LiveSessions.Value = 4
			phase.Profiles = []ResolvedProfile{profile, profile}
			phase.StepDuration = time.Second
			schedules := 0
			run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
				ids := []int{0, 1, 2}
				if schedules++; schedules > 1 {
					ids = tc.second
				}
				sessions := make([]ProfileSession, len(ids))
				for i, id := range ids {
					sessions[i] = ProfileSession{ID: id, Topics: 1, RegistrationInterval: time.Hour}
				}
				schedule := Schedule{Seed: seed, Duration: time.Second, Sessions: sessions, Roles: []ProfileRole{{ID: 0, Session: 0}}}
				for i, id := range ids {
					schedule.Messages = append(schedule.Messages, ProfileMessage{At: time.Duration(i+1) * 20 * time.Millisecond,
						Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{id}}}})
				}
				return resolvePhysicalSchedule(schedule)
			}
			end := run.run(ctx, t, "load-carry-"+tc.name)
			if end.Status != StatusComplete {
				t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
			}
			if schedules != 2 {
				t.Fatalf("the run built %d schedules, want one for each of its two steps", schedules)
			}
			if got := run.rig.sessionSubscribes(); !maps.Equal(got, tc.subscribes) {
				t.Errorf("the sessions registered %v times, want %v: a carried session registers only at its start", got, tc.subscribes)
			}
			if got := run.rig.sessionUnsubscribes(); !maps.Equal(got, tc.unsubscribes) {
				t.Errorf("the sessions unsubscribed all their topics %v times, want %v: a stop is no unsubscribe of all topics, and the run's end deregisters none", got, tc.unsubscribes)
			}
			var wantDeletes []workloadTestDelete
			for _, session := range tc.deleted {
				instance := run.rig.instanceOf(session)
				if instance == "" {
					t.Errorf("%s registered with no client instance", session)
				}
				wantDeletes = append(wantDeletes, workloadTestDelete{session: session, instance: instance})
			}
			if got := run.rig.sessionDeletes(); !slices.Equal(got, wantDeletes) {
				t.Errorf("the run deleted sessions %+v, want %+v: each dropped session once, naming its registration's client instance, and the run's end none", got, wantDeletes)
			}
			if got, want := run.rig.roleInstance("load-role-0"), run.rig.instanceOf("load-session-00000000"); got == "" || got != want {
				t.Errorf("load-role-0 was claimed naming client instance %q, want its holder's registration's %q", got, want)
			}
			var phases []struct {
				PreparedAt time.Time `json:"prepared_at"`
				StartedAt  time.Time `json:"started_at"`
				Sessions   struct {
					Carried        int        `json:"carried"`
					Started        int        `json:"started"`
					Dropped        int        `json:"dropped"`
					DropsStartedAt *time.Time `json:"drops_started_at"`
					DropsEndedAt   *time.Time `json:"drops_ended_at"`
				} `json:"sessions"`
				Offered struct {
					SessionStartsAndEndsPerMin struct {
						Ends float64 `json:"ends"`
					} `json:"session_starts_and_ends_per_min"`
				} `json:"offered"`
				SessionStops  []StopTranscript         `json:"session_stops"`
				Registrations []RegistrationTranscript `json:"registration_transcripts"`
				Frames        []FrameTranscript        `json:"recipient_transcripts"`
			}
			if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 2 {
				t.Fatalf("the record's phases do not read as two steps: %v (%s)", err, end.LoadSections.Phases)
			}
			previousFrames := map[uint64]bool{}
			for i, p := range phases {
				if p.PreparedAt.IsZero() {
					t.Errorf("step %d records no preparation time", i)
				}
				ids := []int{0, 1, 2}
				if i == 1 {
					ids = tc.second
				}
				wantRegistrations, wantFrames := map[string]int{}, map[string]int{}
				for _, id := range ids {
					session := scheduleSessionID(id)
					wantFrames[session] = 1
					if i == 0 && id == 0 {
						wantFrames[session] += slowMessages
					}
					if i == 0 || id == 3 {
						wantRegistrations[session] = 1
					}
				}
				registrations := map[string]int{}
				for _, registration := range p.Registrations {
					registrations[registration.SessionID]++
					if registration.At.Before(p.PreparedAt) || registration.Status != http.StatusOK || registration.Err != "" || registration.ListenerInstance == "" {
						t.Errorf("step %d records registration %+v, want this step's successful answer with its listener", i, registration)
					}
				}
				if !maps.Equal(registrations, wantRegistrations) {
					t.Errorf("step %d records registrations %v, want %v: keep every session's answers from only this step", i, registrations, wantRegistrations)
				}
				frames := map[string]int{}
				for _, frame := range p.Frames {
					frames[frame.SessionID]++
					if frame.ReceivedAt.Before(p.PreparedAt) || frame.StreamSeq == 0 || previousFrames[frame.StreamSeq] ||
						frame.Subject != "notifications.agent."+frame.SessionID || frame.ListenerInstance == "" || frame.ReceiptAt == nil || frame.AnswerWord != "done" || frame.AnswerErr != "" {
						t.Errorf("step %d records frame %+v, want this step's direct delivery and successful answer, not a previous step's frame", i, frame)
					}
				}
				if !maps.Equal(frames, wantFrames) {
					t.Errorf("step %d records frames %v, want %v: keep all sessions' frames, including those the event never touched", i, frames, wantFrames)
				}
				for _, frame := range p.Frames {
					previousFrames[frame.StreamSeq] = true
				}
				if got := [3]int{p.Sessions.Carried, p.Sessions.Started, p.Sessions.Dropped}; got != tc.steps[i] {
					t.Errorf("step %d came by its sessions as carried, started, dropped %v, want %v", i, got, tc.steps[i])
				}
				dropping := p.Sessions.Dropped > 0
				if (p.Sessions.DropsStartedAt != nil) != dropping || (p.Sessions.DropsEndedAt != nil) != dropping {
					t.Errorf("step %d records drop times %v and %v for %d drops", i, p.Sessions.DropsStartedAt, p.Sessions.DropsEndedAt, p.Sessions.Dropped)
				}
				if dropping && p.Sessions.DropsEndedAt.After(p.StartedAt) {
					t.Errorf("step %d's drops ended at %v, after its window started at %v", i, *p.Sessions.DropsEndedAt, p.StartedAt)
				}
				if p.Offered.SessionStartsAndEndsPerMin.Ends != 0 {
					t.Errorf("step %d's window counts %v session ends a minute; a drop's stop is no end of the window", i, p.Offered.SessionStartsAndEndsPerMin.Ends)
				}
				var wantStopped []string
				if i == 1 {
					wantStopped = tc.deleted
				}
				if len(p.SessionStops) != len(wantStopped) {
					t.Errorf("step %d records stops %+v, want one for each of %v", i, p.SessionStops, wantStopped)
					continue
				}
				for j, stop := range p.SessionStops {
					if stop.SessionID != wantStopped[j] || stop.ClientInstanceID != run.rig.instanceOf(wantStopped[j]) || stop.StartedAt.IsZero() || len(stop.RoleHandBacks) != 0 ||
						stop.Delete.Status != http.StatusOK || stop.Delete.Err != "" || stop.Delete.AnsweredAt.IsZero() || stop.Delete.TookMS < 0 {
						t.Errorf("step %d's stop %d is %+v, want %s's delete answered 200 with its time, naming its registration's client instance, and no role handed back", i, j, stop, wantStopped[j])
					}
				}
			}
		})
	}
}

func startFollowsTestRun(ctx context.Context, t *testing.T, runID string) (*workloadTestRun, *loadWorkload, EffectivePhase) {
	t.Helper()
	run := newWorkloadTestRun(ctx, t, nil)
	profile := ResolvedProfile{
		Version: "follows-fixture", Scale: "1",
		Axes: ProfileAxes{LiveSessions: ScalarAxis{Value: 2}},
	}
	phase := EffectivePhase{
		Name: "follows", Duration: 2 * time.Second, StepDuration: time.Second,
		Profiles: []ResolvedProfile{profile, profile},
	}
	run.effective.Phases = []EffectivePhase{phase}
	run.effective.Run.Phases = []RunPhase{{Name: phase.Name, Profile: profile.Version, Scale: profile.Scale}}
	run.options.ProgressBound = progressBound
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program := run.effective.Run.Programs[0]
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	run.effective.Run.Programs = []RunProgram{program}
	run.effective.Run.Sessions = []SessionShare{{MachineID: program.MachineID, Share: 1}}
	w, _ := startWorkloadTestListeners(ctx, t, run, runID, program)
	t.Cleanup(w.abandonSessions)
	return run, w, phase
}

// The listener keeps the row of a stopped session, so a session that a step drops follows nothing
// before it stops: the next step's messages reach only that step's sessions, on the listener and in
// the harness's own count.
func TestADroppedSessionIsNoRecipientOfTheNextStep(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run, w, phase := startFollowsTestRun(ctx, t, "load-drop-follows")
	profile := phase.Profiles[0]
	const topic = "notifications.github.example.load.push.branch.dropped"
	step := func(ids ...int) Schedule {
		schedule := Schedule{
			Version: profile.Version, Scale: profile.Scale, Seed: 7, Duration: time.Second,
			Messages: []ProfileMessage{{
				At: 100 * time.Millisecond, Family: "github",
				Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: ids}},
			}},
			resolved: &resolvedSchedule{messages: []resolvedPublication{{subject: topic, identity: "dropped"}}, sessionTopics: map[int][]string{}},
		}
		schedule.resolved.profile = quietProfile(schedule.Messages, nil)
		for _, id := range ids {
			schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Topics: 1, RegistrationInterval: time.Hour})
			schedule.resolved.sessionTopics[id] = []string{topic}
		}
		return schedule
	}
	if err := w.runStep(ctx, phase, 0, profile, withAnswerRoom(step(0, 1)), false); err != nil {
		t.Fatal(err)
	}
	before, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runStep(ctx, phase, 1, profile, withAnswerRoom(step(0)), true); err != nil {
		t.Fatal(err)
	}
	raw, _, err := w.call(ctx, http.MethodGet, w.clients[run.effective.Run.Programs[0].Generations[0].InstanceID].URL+"/v1/interests/"+scheduleSessionID(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	var row listenerwire.InterestRow
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(row.Topics, topic) {
		t.Errorf("the listener's row of the dropped session still follows %v", row.Topics)
	}
	stored := slices.DeleteFunc(w.tracker.StoredAfter(before.State.LastSeq), func(m StoredMessage) bool {
		return m.Family == "envoy_resume"
	})
	if len(stored) != 1 || stored[0].Subject != topic {
		t.Errorf("beside the stop's resume point the step stored %+v, want its one scheduled message", stored)
	}
	var phases []struct {
		Counts StorageToReceiptSummary `json:"counts"`
	}
	if err := json.Unmarshal(workloadRaw(w.phases), &phases); err != nil || len(phases) != 2 {
		t.Fatalf("phase record = %s (%v), want two steps", workloadRaw(w.phases), err)
	}
	for i, want := range []int{2, 1} {
		if counts := phases[i].Counts; counts.Eligible != want || counts.Delivered != want || counts.Lost != 0 {
			t.Errorf("step %d counts %d eligible, %d delivered and %d lost, want %d, %d and 0", i, counts.Eligible, counts.Delivered, counts.Lost, want, want)
		}
	}
}

func TestCarriedSessionWithChangedTopicsRegistersNewFollows(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run, w, phase := startFollowsTestRun(ctx, t, "load-carry-changed-follows")
	profile, program := phase.Profiles[0], run.effective.Run.Programs[0]
	const topicA = "notifications.github.example.load.push.branch.carry-old"
	const topicB = "notifications.github.example.load.push.branch.carry-new"
	schedule := Schedule{
		Version: profile.Version, Scale: profile.Scale, Seed: 7, Duration: time.Second,
		Sessions: []ProfileSession{
			{ID: 0, Topics: 1, RegistrationInterval: time.Hour},
			{ID: 1, Topics: 1, RegistrationInterval: time.Hour},
		},
		Messages: []ProfileMessage{{
			At: 100 * time.Millisecond, Family: "github",
			Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0, 1}}},
		}},
		resolved: &resolvedSchedule{
			messages:      []resolvedPublication{{subject: topicA, identity: "carry-old"}},
			sessionTopics: map[int][]string{0: {topicA}, 1: {topicA}},
		},
	}
	schedule.resolved.profile = quietProfile(schedule.Messages, nil)
	if err := w.runStep(ctx, phase, 0, profile, withAnswerRoom(schedule), false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"load-session-00000000", "load-session-00000001"} {
		received := 0
		for _, frame := range w.sessions.Transcripts() {
			if frame.SessionID == id && frame.Subject == topicA && frame.ReceiptAt != nil && frame.AnswerErr == "" {
				received++
			}
		}
		if received != 1 {
			t.Fatalf("%s received %d acknowledged old-topic frames before carry, want one", id, received)
		}
	}
	before, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	schedule.Messages = []ProfileMessage{
		{At: 100 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{1}}}},
		{At: 200 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0}}}},
	}
	schedule.resolved = &resolvedSchedule{
		messages:      []resolvedPublication{{subject: topicA, identity: "carry-old"}, {subject: topicB, identity: "carry-new"}},
		sessionTopics: map[int][]string{0: {topicB}, 1: {topicA}},
		profile:       quietProfile(schedule.Messages, nil),
	}
	if err := w.runStep(ctx, phase, 1, profile, withAnswerRoom(schedule), true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id         string
		want, left string
	}{
		{"load-session-00000000", topicB, topicA},
		{"load-session-00000001", topicA, topicB},
	} {
		raw, _, err := w.call(ctx, http.MethodGet, w.clients[program.Generations[0].InstanceID].URL+"/v1/interests/"+tc.id, nil)
		if err != nil {
			t.Fatal(err)
		}
		var row listenerwire.InterestRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(row.Topics, tc.want) || slices.Contains(row.Topics, tc.left) {
			t.Errorf("%s real listener topics = %v, want %s and not %s", tc.id, row.Topics, tc.want, tc.left)
		}
		var frames []FrameTranscript
		for _, frame := range w.sessions.Transcripts() {
			if frame.SessionID == tc.id && frame.StreamSeq > before.State.LastSeq {
				frames = append(frames, frame)
			}
		}
		if len(frames) != 1 {
			t.Errorf("%s received %d frames after carry, want only %s: %+v", tc.id, len(frames), tc.want, frames)
		} else if frame := frames[0]; frame.Subject != tc.want || frame.ReceiptAt == nil || frame.AnswerErr != "" {
			t.Errorf("%s received %+v after carry, want an acknowledged frame on %s", tc.id, frame, tc.want)
		}
		if got := w.ledger.EligibleRecipients(StoredMessage{Subject: tc.want, StoredAt: time.Now()}).Recipients; !slices.Equal(got, []Recipient{{Kind: RecipientSession, ID: tc.id}}) {
			t.Errorf("ledger recipients for %s = %+v, want %s alone", tc.want, got, tc.id)
		}
	}
}

func TestLoadWorkloadStoresEachDeclaredSubjectFamily(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	families := []string{
		"agent", "dispatch", "github", "slack", "legion", "ghostwispr", "whatsapp", "team",
		"envoy_exceptions", "envoy_kept", "envoy_resume", "envoy_takeover", "envoy_direct_send", "envoy_github_rate", "other",
	}
	const ramping = 7
	var fence uint64
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		info, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
		if err != nil {
			return Schedule{}, err
		}
		fence = info.State.LastSeq
		schedule := Schedule{Seed: seed, Duration: time.Second}
		for i, family := range families {
			at := time.Duration(i+1) * 20 * time.Millisecond
			if i >= ramping {
				at += 500 * time.Millisecond
			}
			schedule.Messages = append(schedule.Messages, ProfileMessage{At: at, Family: family})
		}
		return resolvePhysicalSchedule(schedule)
	}
	const ramp, asksForS = 400 * time.Millisecond, 6
	run.effective.Phases[0].Ramp = ramp
	lastAt := time.Duration(len(families))*20*time.Millisecond + 500*time.Millisecond
	asked := &run.effective.Run.Phases[0]
	asked.Axes["stored_per_s_by_family"] = asksForS / (lastAt + answerRoom - ramp).Seconds()
	profiles, err := CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if run.effective.Phases[0].Profiles[0], err = ResolveProfile(profiles, asked.Profile, asked.Scale, asked.Axes); err != nil {
		t.Fatal(err)
	}
	end := run.run(ctx, t, "load-subject-families")
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
	var steps []StepRecord
	if err := json.Unmarshal(end.LoadSections.Steps, &steps); err != nil || len(steps) != 1 {
		t.Fatalf("the record's steps do not read as one: %v (%s)", err, end.LoadSections.Steps)
	}
	var phases []struct {
		RampEndAt      time.Time        `json:"ramp_end_at"`
		EndedAt        time.Time        `json:"ended_at"`
		Load           StepLoad         `json:"load"`
		RequestAnswers ObservationParts `json:"request_answers"`
	}
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("the record's phases do not read as one: %v (%s)", err, end.LoadSections.Phases)
	}
	steady := func(at time.Time) bool { return !at.Before(phases[0].RampEndAt) && at.Before(phases[0].EndedAt) }
	acknowledged := 0
	for _, line := range timingTestLines(t, run.store, phases[0].RequestAnswers.Parts) {
		var answer workloadAnswer
		if json.Unmarshal(line.Value, &answer) == nil && answer.Status == answerPubAck && steady(answer.At) {
			acknowledged++
		}
	}
	if got := steps[0].PublishAck.Count; got != acknowledged {
		t.Errorf("the step's publish_ack counts %d publishes, want the %d acknowledged in its steady window", got, acknowledged)
	}
	load := phases[0].Load
	if short := []string{"agent", "dispatch", "envoy_resume", "github", "legion", "other"}; load.LoadPoint || !slices.EqualFunc(load.Short, short, func(axis, family string) bool { return axis == familyAxis(family) }) {
		t.Errorf("a stream that stored at most one message of each family is short on %v, want each family of which the profile asks for 3 or more, %v", load.Short, short)
	}
	stored := run.work.tracker.StoredAfter(fence)
	if len(stored) != len(families) {
		t.Fatalf("the ordered observer recorded %d stores, want one for each of %d scheduled families: %+v", len(stored), len(families), stored)
	}
	for _, message := range stored {
		if got := load.StoredByFamily[message.Family].Stored; (got == 1) != steady(message.StoredAt) {
			t.Errorf("the step records %g messages of %s in its steady window, and the stream stored its one at %s", got, message.Family, message.StoredAt)
		}
	}
	counts := map[string]int{}
	identities := map[string]bool{}
	for _, message := range stored {
		counts[message.Family]++
		if message.EventID == "" || identities[message.EventID] {
			t.Errorf("stored sequence %d has event identity %q, want a distinct nonempty identity", message.StreamSeq, message.EventID)
		}
		identities[message.EventID] = true
	}
	for _, family := range families {
		if got := counts[family]; got != 1 {
			t.Errorf("the stream stored %d messages classified as %s, want one; actual family counts: %v", got, family, counts)
		}
	}
}

type unreadableMsg struct{ jetstream.Msg }

func (unreadableMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return nil, jetstream.ErrNotJSMessage
}

// Each step reads its service filters with consumers of its own. Each reader begins at its step's
// first message, though an earlier step read the same filters, and none is left after the run,
// whether it completes or a failed read ends it. A message the harness cannot read is counted in
// the step it comes in alone.
func TestEachStepReadsItsServiceFiltersWithConsumersOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, failRead := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_read=%t", failRead), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			runCtx, stopRun := context.WithCancelCause(ctx)
			defer stopRun(nil)
			run := newWorkloadTestRun(ctx, t, nil)
			phase := &run.effective.Phases[0]
			profile := phase.Profiles[0]
			phase.Profiles = []ResolvedProfile{profile, profile, profile, profile}
			phase.StepDuration = time.Second
			populations := []int{1, 2, 1, 2}
			var fences []uint64
			run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
				info, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
				if err != nil {
					return Schedule{}, err
				}
				population := populations[len(fences)]
				fences = append(fences, info.State.LastSeq)
				ids := []int{0}
				if population == 2 {
					ids = append(ids, 1)
				}
				subject := "notifications.github.example.load.push.branch.first"
				if len(fences) >= 3 {
					subject = "notifications.github.example.load.push.branch.changed"
				}
				filters := map[int][]string{}
				for _, id := range ids {
					filters[id] = []string{subject}
				}
				messages := []ProfileMessage{
					{At: 50 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: RecipientServiceDurable, IDs: ids}}},
					{At: 150 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: RecipientServiceDurable, IDs: ids}}},
					{At: 300 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0}}}},
				}
				holder := scheduleSessionID(0)
				return Schedule{Seed: seed, Duration: time.Second, Messages: messages,
					Sessions: []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}},
					resolved: &resolvedSchedule{
						messages: []resolvedPublication{{subject: subject, identity: "first"}, {subject: subject, identity: "second"},
							{path: publicationDirect, subject: contracts.LegacyAgentSubject(holder), sender: holder, target: holder}},
						sessionTopics: map[int][]string{0: scheduleTopics(1)}, serviceFilters: filters, profile: quietProfile(messages, filters),
					},
				}, nil
			}
			var snapshots []map[int]*nats.ConsumerInfo
			read := run.options.ReadStep
			const refused = "service lifetime required read refused"
			run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
				if path == "/raftz" {
					snapshot := map[int]*nats.ConsumerInfo{}
					for info := range run.rig.js.Consumers(bus.Stream, nats.Context(ctx)) {
						if id := standInReader(info.Name); id >= 0 {
							snapshot[id] = info
						}
					}
					snapshots = append(snapshots, snapshot)
					if len(snapshots) == 2 {
						run.work.tracker.recordStreamMsg(unreadableMsg{})
					}
					if failRead && len(snapshots) == 4 {
						stopRun(errors.New(refused))
						return nil, errors.New(refused)
					}
				}
				return read(ctx, server, path)
			}
			end := run.run(runCtx, t, fmt.Sprintf("load-service-lifetime-%t", failRead))
			if failRead {
				if end.Status == StatusComplete || !slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, refused) }) {
					t.Fatalf("a failed required read ended %s with failures %+v, want its visible refusal", end.Status, end.Failures)
				}
			} else if end.Status != StatusComplete {
				t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
			}
			if len(snapshots) != 4 || len(fences) != 4 {
				t.Fatalf("the run captured %d service populations and built %d schedules, want four of each", len(snapshots), len(fences))
			}
			for i, snapshot := range snapshots {
				if len(snapshot) != populations[i] {
					t.Errorf("step %d has %d real service consumers, want %d", i, len(snapshot), populations[i])
				}
				for id, info := range snapshot {
					if info.Delivered.Consumer != 2 || info.Delivered.Stream != fences[i]+2 || info.NumPending != 0 {
						t.Errorf("step %d consumer %s delivered consumer/stream %d/%d with %d pending, want 2/%d and 0: a step's reader never replays history",
							i, info.Name, info.Delivered.Consumer, info.Delivered.Stream, info.NumPending, fences[i]+2)
					}
					for _, earlier := range snapshots[:i] {
						if previous := earlier[id]; previous != nil && (previous.Name == info.Name || !info.Created.After(previous.Created)) {
							t.Errorf("step %d reads service %d with %s, created %s, which an earlier step held as %s, created %s", i, id, info.Name, info.Created, previous.Name, previous.Created)
						}
					}
				}
				if i == 2 && slices.Equal(snapshot[0].Config.FilterSubjects, snapshots[1][0].Config.FilterSubjects) {
					t.Errorf("the step whose filters changed reads %v, as the step before it did", snapshot[0].Config.FilterSubjects)
				}
			}
			var phases []struct {
				Offered    OfferedMeasures         `json:"offered"`
				Counts     StorageToReceiptSummary `json:"counts"`
				Unreadable int                     `json:"unreadable_messages"`
			}
			if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 4 {
				t.Fatalf("the record's phases do not read as four steps: %v (%s)", err, end.LoadSections.Phases)
			}
			for i, phase := range phases {
				want := float64(2*populations[i]) / 3
				if got := phase.Offered.RecipientsPerMessageByKind[RecipientServiceDurable]; got != want {
					t.Errorf("step %d retained service recipient mean %v, want %v from the observed delivered positions", i, got, want)
				}
				if got := phase.Counts; got.Stored != 3 || got.Eligible != 1 || got.Delivered != 1 || got.Lost != 0 || got.DeliveredTwice != 0 {
					t.Errorf("step %d retained counts %+v, want three stored, one eligible and delivered, none lost or duplicated", i, got)
				}
				wantUnreadable := 0
				if i == 1 {
					wantUnreadable = 1
				}
				if phase.Unreadable != wantUnreadable {
					t.Errorf("step %d counts %d messages it could not read, want %d", i, phase.Unreadable, wantUnreadable)
				}
			}
			for info := range run.rig.js.Consumers(bus.Stream, nats.Context(ctx)) {
				if standInReader(info.Name) >= 0 {
					t.Errorf("after the run the consumer %s remains, want no reader of the harness's", info.Name)
				}
			}
		})
	}
}

// Each step releases the roles its schedule bound. A role bound outside the schedule, as an event
// binds one, stays held, and a step that drops it is refused by its name.
func TestAStepThatDropsAHeldRoleIsRefused(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	phase := &run.effective.Phases[0]
	phase.Profiles = []ResolvedProfile{phase.Profiles[0], phase.Profiles[0]}
	schedules := 0
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		sessions := []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}, {ID: 1, Topics: 1, RegistrationInterval: time.Hour}}
		var roles []ProfileRole
		if schedules++; schedules == 1 {
			roles = []ProfileRole{{ID: 0, Session: 0}}
		} else if err := run.work.bindRole(ctx, run.work.currentSessions(), scheduleRoleID(9), scheduleSessionID(0)); err != nil {
			return Schedule{}, err
		}
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: time.Second, Sessions: sessions, Roles: roles})
	}
	end := run.run(ctx, t, "load-drop-held-role")
	if end.Status == StatusComplete {
		t.Fatal("a run whose second step drops a held role ended complete")
	}
	refused := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, "drops role load-role-9") })
	if !refused || schedules != 2 {
		t.Errorf("the run's failures %+v after %d steps do not name the dropped role load-role-9, which the first step's schedule never bound", end.Failures, schedules)
	}
}

// A session's own registration is a keep-alive, sent only after 1.5 of its schedule's intervals
// with no registration, so a session its schedule registers on time sends none of its own and the
// schedule's registrations alone make registrations_per_s.
func TestASessionsOwnRegistrationNeverDoublesTheScheduledOnes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	const duration = 1300 * time.Millisecond
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: duration,
			Sessions: []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: 400 * time.Millisecond}},
			Roles:    []ProfileRole{{ID: 0, Session: 0}},
			Registrations: []ProfileRegistration{{At: 100 * time.Millisecond, Session: 0, Topics: 1},
				{At: 500 * time.Millisecond, Session: 0, Topics: 1}, {At: 900 * time.Millisecond, Session: 0, Topics: 1}},
		})
	}
	end := run.run(ctx, t, "load-keep-alive")
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	times := run.rig.subscribeTimes("load-session-00000000")
	if len(times) == 0 {
		t.Fatal("the session never registered")
	}
	windowEnd := times[0].Add(duration)
	within := 0
	for _, at := range times {
		if !at.After(windowEnd) {
			within++
		}
	}
	if within != 1+3 {
		t.Errorf("the session registered %d times from its start to its schedule's end (at %v), want its start's and the schedule's 3", within, times)
	}
}

func TestAStepsKeyValueWriteRateCoversItsScheduleAlone(t *testing.T) {
	t.Parallel()
	const bucket, sessions = "load_measurements", 3
	for _, row := range []struct {
		name                 string
		cutShort             bool
		duration             time.Duration
		registrations, after int
	}{
		{name: "whole", duration: 2 * time.Second, registrations: 4, after: 1},
		{name: "cut short", cutShort: true, duration: 10 * time.Second, registrations: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
				schedule := Schedule{Seed: seed, Duration: row.duration, Roles: []ProfileRole{{ID: 0, Session: 0}}}
				for id := range sessions {
					schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Topics: 1, RegistrationInterval: time.Hour})
				}
				for i := range row.registrations {
					schedule.Registrations = append(schedule.Registrations, ProfileRegistration{At: time.Duration(i+1) * 50 * time.Millisecond, Session: i % sessions, Topics: 1})
				}
				return resolvePhysicalSchedule(schedule)
			}
			written := func() (int, error) {
				info, err := run.rig.js.StreamInfo("KV_" + bucket)
				if err != nil {
					return 0, err
				}
				return int(info.State.LastSeq), nil
			}
			var injected atomic.Bool
			read := run.options.ReadStep
			run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
				switch {
				case path == "/raftz":
					if _, err := run.rig.kv.Put("after-schedule", []byte(`{}`)); err != nil {
						return nil, err
					}
				case path == "/varz" && row.cutShort:
					writes, err := written()
					if err != nil {
						return nil, err
					}
					if writes >= sessions+row.registrations && injected.CompareAndSwap(false, true) {
						return nil, errors.New("injected process sample failure")
					}
				}
				return read(ctx, server, path)
			}
			end := run.run(ctx, t, "load-kv-window")
			if injected.Load() != row.cutShort || (end.Status == StatusComplete) == row.cutShort {
				t.Fatalf("status %s with a sample failure injected %v; want it injected, and the run incomplete, only when cut short; failures %s", end.Status, injected.Load(), workloadRaw(end.Failures))
			}
			if writes, err := written(); err != nil || writes != sessions+row.registrations+row.after {
				t.Fatalf("the bucket took %d writes (%v), want %d before the clock, %d in the schedule and %d after it", writes, err, sessions, row.registrations, row.after)
			}
			var phases []struct {
				StartedAt    time.Time          `json:"started_at"`
				EndedAt      time.Time          `json:"ended_at"`
				KVWritesPerS map[string]float64 `json:"kv_writes_per_s"`
			}
			if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
			}
			rate, measured := phases[0].KVWritesPerS[bucket]
			window := phases[0].EndedAt.Sub(phases[0].StartedAt).Seconds()
			if counted := rate * window; !measured || math.Abs(counted-float64(row.registrations)) > 1e-6 {
				t.Errorf("the step records %v writes/s (measured %t) over its %.3fs, %.3f writes; want the %d its schedule made, not the %d before its clock or the %d after its end",
					rate, measured, window, counted, row.registrations, sessions, row.after)
			}
		})
	}
}

// The buckets that a step owes a rate are those its cluster holds: the harness's own and those that the
// run's builds create, so a run of 9c715778 owes none of envoy_merge_state, which only a later build
// creates. A bucket made in the step, as a drive's own Dispatch makes one, is rated from no write. Any
// other bucket of the run that a step's first or last read lacks fails the step by its name.
func TestAStepOwesARateOfEachBucketItsRunHolds(t *testing.T) {
	t.Parallel()
	baseline := append(bus.CopiedBuckets(), bus.DPoPProofBucket, bus.LegionAgentBucket)
	for _, row := range []struct {
		file    string
		buckets []string
	}{
		{"runs/h-v-job-9c715778.yaml", baseline},
		{"runs/h-v-job-head.yaml", append(slices.Clone(baseline), bus.MergeStateBucket)},
	} {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			w := readKnobWorkload(t, row.file)
			rig := newProfileServicesRig(t).work
			w.conn, w.js, w.legacy = rig.conn, rig.js, rig.legacy
			for _, bucket := range row.buckets {
				if _, err := w.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bucket}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.sampleConsumers(t.Context(), time.Time{}); err != nil {
				t.Fatal(err)
			}
			startedAt := time.Now()
			first, err := w.kvSequences(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			rates, err := kvWriteRates(w.knownBuckets(), first, first, startedAt, time.Second)
			if got := slices.Sorted(maps.Keys(rates)); err != nil || !slices.Equal(got, slices.Sorted(slices.Values(row.buckets))) {
				t.Fatalf("the step rates %v (%v), want each of %v", got, err, row.buckets)
			}
			made, err := w.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "made_in_the_step"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := made.Put(t.Context(), "key", nil); err != nil {
				t.Fatal(err)
			}
			if _, err := w.sampleConsumers(t.Context(), time.Time{}); err != nil {
				t.Fatal(err)
			}
			grown, err := w.kvSequences(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if rates, err := kvWriteRates(w.knownBuckets(), first, grown, startedAt, time.Second); err != nil || rates["made_in_the_step"] != 1 {
				t.Fatalf("a bucket made in the step rates %v (%v), want its one write", rates, err)
			}
			if err := w.js.DeleteKeyValue(t.Context(), "made_in_the_step"); err != nil {
				t.Fatal(err)
			}
			w.streams = slices.DeleteFunc(w.streams, func(name string) bool { return name == authKVStream+"made_in_the_step" })
			gone := row.buckets[len(row.buckets)-1]
			if err := w.js.DeleteKeyValue(t.Context(), gone); err != nil {
				t.Fatal(err)
			}
			last, err := w.kvSequences(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for name, reads := range map[string][2]map[string]kvSequence{"first": {last, first}, "last": {first, last}, "first and last": {last, last}} {
				rates, err := kvWriteRates(w.knownBuckets(), reads[0], reads[1], startedAt, time.Second)
				if _, rated := rates[gone]; rated || err == nil || !strings.Contains(err.Error(), gone) || !strings.Contains(err.Error(), "missing from the step's "+name+" read") {
					t.Errorf("%s missing from the %s read: rates %v, error %v; want no rate of it and an error that names it", gone, name, rates, err)
				}
			}
			w.conn.Close()
			if _, err := w.kvSequences(t.Context()); err == nil {
				t.Error("a read of the buckets that no server answers is no error")
			}
		})
	}
}

// A bucket that a program makes during a step, after its first read, counts from its creation: the
// run is complete, and the step's record holds the bucket's rate beside the others'.
func TestARunRatesABucketMadeDuringItsStep(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	var made sync.Once
	read := run.options.ReadStep
	run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		progress := &run.work.progress
		progress.mu.Lock()
		stage := progress.value.Stage
		progress.mu.Unlock()
		if path == "/varz" && stage == stageSchedule {
			var err error
			made.Do(func() { _, err = run.rig.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "late_bucket", Replicas: 1}) })
			if err != nil {
				return nil, err
			}
		}
		return read(ctx, server, path)
	}
	end := run.run(ctx, t, "load-late-bucket")
	if end.Status != StatusComplete {
		t.Fatalf("the run ended %s with %s, want it complete", end.Status, workloadRaw(end.Failures))
	}
	var phases []PhaseMeasures
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
	}
	if _, rated := phases[0].KVWritesPerS["late_bucket"]; !rated || len(phases[0].KVWritesPerS) != 2+len(bus.CopiedBuckets()) {
		t.Errorf("the step rates the buckets %v, want late_bucket among them", phases[0].KVWritesPerS)
	}
}

// A session carried into a step keeps registering inside the listener's live window with a plugin
// heartbeat to spare: carried at the one-times interval it keeps 1.5 intervals, and carried into the
// two-times or the ten-times live_sessions interval, where 1.5 intervals pass that bound, it sends
// the plugin's heartbeat, as a real session does.
func TestACarriedSessionKeepsRegisteringInsideTheListenersLiveWindow(t *testing.T) {
	t.Parallel()
	one := registrationInterval(2169, 21.9)
	for _, tc := range []struct {
		name  string
		times float64
		want  time.Duration
	}{
		{"one times", 1, one * 3 / 2},
		{"two times", 2, contracts.SessionHeartbeat},
		{"ten times", 10, contracts.SessionHeartbeat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const id = "load-session-00001444"
			sess := &listenerSession{id: id, listener: "m0a", interval: keepAliveInterval(one), wake: make(chan struct{}, 1)}
			current := SessionSpec{ID: id, Listener: "m0a", RegistrationInterval: one}
			s := &workloadSessions{ListenerSessions: &ListenerSessions{sessions: map[string]*listenerSession{id: sess}},
				work: &loadWorkload{ledger: NewRecipientLedger()}, specs: map[string]SessionSpec{id: current}}
			next := current
			next.RegistrationInterval = registrationInterval(tc.times*2169, 21.9)
			if err := s.carrySession(t.Context(), current, next); err != nil {
				t.Fatal(err)
			}
			sess.mu.Lock()
			got := sess.interval
			sess.mu.Unlock()
			if got != tc.want || got > contracts.SessionLiveWindow-contracts.SessionHeartbeat {
				t.Errorf("carried into a schedule that registers it every %s, the session registers on its own after %s, want %s, at most the listener's %s live window less one %s heartbeat",
					next.RegistrationInterval, got, tc.want, contracts.SessionLiveWindow, contracts.SessionHeartbeat)
			}
		})
	}
}

// The keep-alive is 1.5 scheduled intervals up to the listener's live window less one plugin
// heartbeat, and the plugin's heartbeat past it; a spec that names no interval keeps 0, the
// driver's default.
func TestTheKeepAliveSwitchesToThePluginHeartbeatPastTheLiveWindowLessOneHeartbeat(t *testing.T) {
	t.Parallel()
	bound := contracts.SessionLiveWindow - contracts.SessionHeartbeat
	at := bound * 2 / 3
	for _, tc := range []struct {
		interval, want time.Duration
	}{
		{at, bound},
		{at + time.Millisecond, contracts.SessionHeartbeat},
		{0, 0},
	} {
		if got := keepAliveInterval(tc.interval); got != tc.want {
			t.Errorf("a session its schedule registers every %s registers on its own after %s, want %s", tc.interval, got, tc.want)
		}
	}
}

type keepAliveTestRecord struct {
	RampEndAt time.Time `json:"ramp_end_at"`
	EndedAt   time.Time `json:"ended_at"`
	Load      StepLoad  `json:"load"`
	Offered   struct {
		RegistrationsPerS float64  `json:"registrations_per_s"`
		KeepAlivesPerS    *float64 `json:"keep_alives_per_s"`
	} `json:"offered"`
	Registrations []struct {
		SessionID      string
		At             time.Time
		Topics         []string
		KeepAlive      bool
		KeepAliveLagMS *float64
	} `json:"registration_transcripts"`
}

func keepAliveTestRun(t *testing.T, name string) (*workloadTestRun, keepAliveTestRecord) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	const id = "load-session-00000000"
	followed := scheduleTopics(3)
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "register", Phase: "steady", At: time.Second, Params: map[string]any{"sessions": 1}}})
	var delayed, changed, refused atomic.Bool
	run.rig.beforeSubscribe = func(req *http.Request, body listenerwire.SubscribeRequest) error {
		if body.SessionID == id && slices.Equal(body.Topics, followed) && delayed.CompareAndSwap(false, true) {
			defer changed.Store(true)
			return workloadSleep(req.Context(), time.Second)
		}
		return nil
	}
	run.rig.refuseRegistration = func(session string) bool {
		return session == id && changed.Load() && refused.CompareAndSwap(false, true)
	}
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: 1300 * time.Millisecond,
			Sessions:      []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: 200 * time.Millisecond}},
			Roles:         []ProfileRole{{ID: 0, Session: 0}},
			Registrations: []ProfileRegistration{{At: 50 * time.Millisecond, Session: 0, Topics: 3}},
		})
	}
	run.options.EventBracketHooks = []EventBracketHook{func(ctx context.Context, e *EventContext, event ScheduledEvent, maker func(context.Context) (EventRecord, error)) (EventRecord, error) {
		record, err := maker(ctx)
		if err != nil || event.Name != "register" {
			return record, err
		}
		_, _, err = e.awaitChecks(ctx, e.now().Add(e.bound()), "keep-alive after the scheduled topic registration unanswered", func() (int, []float64) {
			changed := false
			for _, registration := range e.Sessions.Registrations() {
				if registration.SessionID != id || registration.Status/100 != 2 || registration.Err != "" {
					continue
				}
				if !registration.KeepAlive {
					changed = slices.Equal(registration.Topics, followed)
				} else if changed {
					return 0, nil
				}
			}
			return 1, nil
		})
		return record, err
	}}
	end := run.run(ctx, t, name)
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
	var phases []keepAliveTestRecord
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
	}
	return run, phases[0]
}

// A keep-alive names the topics its session follows when it is sent, those of the session's last
// other registration, as the plugin's heartbeat does, so it changes no consumer filter. Its
// transcript marks it a keep-alive and gives how late it was sent against when it came due.
func TestAKeepAliveNamesTheSessionsCurrentTopics(t *testing.T) {
	t.Parallel()
	run, phase := keepAliveTestRun(t, "load-keep-alive-topics")
	const id = "load-session-00000000"
	followed := scheduleTopics(3)
	var current []string
	followedKeepAlives := 0
	for _, r := range phase.Registrations {
		if r.SessionID != id {
			continue
		}
		if !r.KeepAlive {
			current = r.Topics
			continue
		}
		if current == nil || !slices.Equal(r.Topics, current) {
			t.Errorf("a keep-alive at %s names topics %v, want the session's current %v", r.At, r.Topics, current)
		}
		if r.KeepAliveLagMS == nil || *r.KeepAliveLagMS < 0 {
			t.Errorf("the keep-alive at %s records a lag of %v, want how many milliseconds after it came due it was sent", r.At, r.KeepAliveLagMS)
		}
		if slices.Equal(r.Topics, followed) {
			followedKeepAlives++
		}
	}
	if followedKeepAlives == 0 {
		t.Fatalf("no keep-alive of %s names the topics its schedule's registration followed, %v: %+v", id, followed, phase.Registrations)
	}
	run.rig.mu.Lock()
	last := run.rig.registrations[id]
	run.rig.mu.Unlock()
	if !slices.Equal(last.Topics, followed) {
		t.Errorf("the session's last registration, a keep-alive in the settle, sent topics %v, want %v", last.Topics, followed)
	}
}

// The phase's offered load counts the keep-alives answered in its steady window apart from the
// other registrations: keep_alives_per_s is the keep-alives a second, and registrations_per_s the
// window's other registrations a second, the schedule's among them, so it still measures the
// profile's axis while the two together are every registration the listeners took. The one
// keep-alive the listener refused is on record with its session, listener and times and fails the
// check, since no event explains it, and takes nothing from the registrations' axis.
func TestTheRecordCountsKeepAlivesApartFromTheOtherRegistrations(t *testing.T) {
	t.Parallel()
	run, phase := keepAliveTestRun(t, "load-keep-alive-count")
	if got := phase.Load.RefusedActions[actionKeepAlive]; got.Unexplained["503"] != 1 || len(got.Explained) != 0 || len(phase.Load.Refused) != 0 {
		t.Errorf("the step records %+v of its keep-alives refused and %+v of its axes, want the one 503 and no axis", got, phase.Load.Refused)
	}
	end := storedEnd(t, run.store, resultsObject)
	if verdict := refusalsVerdict(readJudgeView(&JudgeInput{Record: &end}), "job.refusals"); verdict.Status != ClauseFail {
		t.Errorf("job.refusals is %s (%s), want the unexplained keep-alive to fail it", verdict.Status, verdict.Detail)
	}
	var refused []LoadError
	for _, line := range driverTestLines(t, run.store, end) {
		if line.Kind != "load_error" {
			continue
		}
		if err := eventPartLineSchemaError(resultsSchema(t, "#/$defs/event_part_line"), line); err != nil {
			t.Errorf("the load error line %s violates its schema: %v", line.Value, err)
		}
		var failed LoadError
		if err := json.Unmarshal(line.Value, &failed); err != nil {
			t.Fatal(err)
		}
		refused = append(refused, failed)
	}
	if len(refused) != 1 || refused[0].Action != actionKeepAlive || refused[0].SessionID == nil || *refused[0].SessionID != "load-session-00000000" ||
		refused[0].Listener == nil || !strings.HasPrefix(*refused[0].Listener, "listener-") || refused[0].StartedAt.Before(refused[0].ScheduledAt) || refused[0].EndedAt.Before(refused[0].StartedAt) {
		t.Errorf("the load error lines are %s, want the keep-alive's with its session, listener and times", workloadRaw(refused))
	}
	seconds := phase.EndedAt.Sub(phase.RampEndAt).Seconds()
	keepAlives, others := 0, 0
	for _, r := range phase.Registrations {
		if r.At.Before(phase.RampEndAt) || !r.At.Before(phase.EndedAt) {
			continue
		}
		if r.KeepAlive {
			keepAlives++
		} else {
			others++
		}
	}
	if keepAlives == 0 || others == 0 {
		t.Fatalf("the window [%s, %s) holds %d keep-alives and %d other registrations, want some of each: %+v", phase.RampEndAt, phase.EndedAt, keepAlives, others, phase.Registrations)
	}
	if got := phase.Offered.KeepAlivesPerS; got == nil || math.Abs(*got-float64(keepAlives)/seconds) > 1e-9 {
		t.Errorf("offered keep_alives_per_s is %v, want the window's %d keep-alives over %.3f s", got, keepAlives, seconds)
	}
	if got := phase.Offered.RegistrationsPerS; math.Abs(got-float64(others)/seconds) > 1e-9 {
		t.Errorf("offered registrations_per_s is %v, want the window's %d other registrations over %.3f s, no keep-alive among them", got, others, seconds)
	}
}

// TestThePhaseWindowIsItsSchedulesWindow runs a phase and requires its record's window to be its
// schedule's: it starts once every initial session's registration was answered, and lasts the
// schedule's duration, so neither the preparation nor the settle dilutes the offered load measured
// over it.
func TestThePhaseWindowIsItsSchedulesWindow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	end := run.run(ctx, t, "load-phase-window")
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	var phases []struct {
		PreparedAt  time.Time        `json:"prepared_at"`
		StartedAt   time.Time        `json:"started_at"`
		RampEndAt   time.Time        `json:"ramp_end_at"`
		EndedAt     time.Time        `json:"ended_at"`
		TCPCounters PhaseTCPCounters `json:"tcp_counters"`
	}
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
	}
	phase := phases[0]
	var firstArrival, lastAnswer time.Time
	for _, session := range []string{"load-session-00000000", "load-session-00000001", "load-session-00000002"} {
		subscribes := run.rig.subscribesOf(session)
		if len(subscribes) == 0 || subscribes[0].answered.IsZero() {
			t.Fatalf("%s's registration was never answered: %+v", session, subscribes)
		}
		if firstArrival.IsZero() || subscribes[0].at.Before(firstArrival) {
			firstArrival = subscribes[0].at
		}
		if subscribes[0].answered.After(lastAnswer) {
			lastAnswer = subscribes[0].answered
		}
	}
	if phase.PreparedAt.After(firstArrival) {
		t.Errorf("prepared_at %v is after the first registration at %v", phase.PreparedAt, firstArrival)
	}
	if !phase.StartedAt.After(lastAnswer) {
		t.Errorf("started_at %v is not after the last initial registration's answer at %v", phase.StartedAt, lastAnswer)
	}
	if !phase.RampEndAt.Equal(phase.StartedAt) {
		t.Errorf("ramp_end_at %v differs from started_at %v with no ramp", phase.RampEndAt, phase.StartedAt)
	}
	schedule, err := run.options.Schedule(ResolvedProfile{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := withAnswerRoom(schedule).Duration
	if window := phase.EndedAt.Sub(phase.StartedAt); window < want || window > want+500*time.Millisecond {
		t.Errorf("the window lasts %v, want the schedule's %v", window, want)
	}
	start, ended := phase.TCPCounters.Start, phase.TCPCounters.End
	if start.ReadAt.Before(lastAnswer) || start.ReadAt.After(phase.StartedAt) || ended.ReadAt.Before(phase.EndedAt) {
		t.Errorf("the TCP counters were read at %v and %v, want just outside the window from %v to %v", start.ReadAt, ended.ReadAt, phase.StartedAt, phase.EndedAt)
	}
	for _, read := range []TCPCounters{start, ended} {
		_, resets := read.TCP["OutRsts"]
		_, overflows := read.TCPExt["ListenOverflows"]
		if read.Error != "" || !resets || !overflows {
			t.Errorf("a read of the TCP counters is %+v, want the kernel's Tcp and TcpExt lines", read)
		}
	}
}

// TestARefusedInitialRegistrationStartsNoWindow refuses one initial session's registration and
// requires the phase to end before its window: the harness learns of the refusal only from that
// registration's answer, so a harness that starts the window without waiting for the answers of
// its initial registrations runs the schedule and stores its messages. A step whose clock never
// started writes no phase record, whose window would read as a measurement.
func TestARefusedInitialRegistrationStartsNoWindow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.rig.beforeSubscribe = func(_ *http.Request, body listenerwire.SubscribeRequest) error {
		if body.SessionID == "load-session-00000001" {
			return errors.New("refused by the test")
		}
		return nil
	}
	end := run.run(ctx, t, "load-refused-registration")
	named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
		return f.Kind == "workload" && strings.Contains(f.Detail, "register load-session-00000001")
	})
	if end.Status != StatusIncomplete || !named {
		t.Fatalf("status=%s failures=%+v, want incomplete with the refused registration named", end.Status, end.Failures)
	}
	if phases := requireRecordPhases(t, end); len(phases) != 0 {
		t.Errorf("the record holds %d phases (%s), want none from a step whose clock never started", len(phases), end.LoadSections.Phases)
	}
}

type cueDeadline struct {
	context.Context
	passed chan struct{}
}

func (d cueDeadline) Done() <-chan struct{} { return d.passed }

func (d cueDeadline) Err() error {
	select {
	case <-d.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// TestADeadlineCutDuringAStepsStartsNamesTheStep holds one session's registration until the
// attempt's work deadline passes, which it does once the step's other two sessions have started, so
// the deadline reserve cuts the run while its step starts its sessions, before the step's clock: the
// record names the step and how many of its sessions had started, and holds no phase, since nothing
// of the step was measured.
func TestADeadlineCutDuringAStepsStartsNamesTheStep(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	held := make(chan struct{})
	hold := sync.OnceFunc(func() { close(held) })
	run.rig.beforeSubscribe = func(req *http.Request, body listenerwire.SubscribeRequest) error {
		if body.SessionID == "load-session-00000001" {
			hold()
			<-req.Context().Done()
			return req.Context().Err()
		}
		return nil
	}
	run.built = func(w *loadWorkload) {
		w.oc.Recorder.DeadlineAt = time.Now().Add(DeadlineReserve)
		w.withDeadline = func(parent context.Context, _ time.Time) (context.Context, context.CancelFunc) {
			deadline := cueDeadline{parent, make(chan struct{})}
			pass := sync.OnceFunc(func() { close(deadline.passed) })
			go func() {
				defer pass()
				select {
				case <-held:
				case <-parent.Done():
				case <-deadline.passed:
				}
				started := func(s *workloadSessions) int {
					s.mu.Lock()
					defer s.mu.Unlock()
					return s.step.Started
				}
				for s := w.currentSessions(); s != nil && started(s) < 2 && workloadSleep(deadline, time.Millisecond) == nil; {
				}
			}()
			return deadline, pass
		}
	}
	end := run.run(ctx, t, "load-cut-during-starts")
	named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
		return f.Kind == "cut_during_starts" && strings.Contains(f.Detail, "phase steady step 0") && strings.Contains(f.Detail, "2 of its 3 sessions had started")
	})
	if end.Status != StatusCutShort || !named {
		t.Fatalf("status=%s failures=%s, want cut_short naming phase steady step 0 and 2 of its 3 sessions started", end.Status, workloadRaw(end.Failures))
	}
	if phases := requireRecordPhases(t, end); len(phases) != 0 {
		t.Errorf("the record holds %d phases (%s), want none from a step its deadline cut before its clock", len(phases), end.LoadSections.Phases)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

func requireRecordPhases(t *testing.T, end EndRecord) []json.RawMessage {
	t.Helper()
	var phases []json.RawMessage
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil {
		t.Fatalf("the record's phases do not read as a list: %v (%s)", err, end.LoadSections.Phases)
	}
	return phases
}

// TestTheEdgeListenerServesTheWorkloadProject starts the run's first listener and then its edge
// from this checkout's listener build as a run starts them (startProgram), each until its /readyz
// answers 200: each waits for the buckets it copies, which preparation makes (prepareCluster), and
// the edge passes its start rule with the environment the run gives it. It holds the workload's
// edge setup to a project the real listener configuration accepts, whose generation grant permits
// only that project's role publishes and whose broker stand-in resolves it to the workload's
// repository.
//
//nolint:paralleltest // testEdgeListenerServesProject gives the process the edge's environment with t.Setenv.
func TestTheEdgeListenerServesTheWorkloadProject(t *testing.T) {
	testEdgeListenerServesProject(t, RunProgram{
		Program: "listener", MachineID: "machine-edge", Edge: true,
		Generations: []RunGeneration{{
			InstanceID: "edge-0", InboxPrefix: natsgrant.EdgeInboxPrefix("machine-edge-g0"), NATSUser: "listener-edge-0",
		}},
	})
}

func startWorkloadTestListeners(ctx context.Context, t *testing.T, run *workloadTestRun, runID string, programs ...RunProgram) (w *loadWorkload, commands []*exec.Cmd) {
	t.Helper()
	w = newLoadWorkload(&ObserverContext{
		Run: run.effective, WorkDir: t.TempDir(),
		Recorder: startedRecorder(t, run.store, runID, "pod-1", time.Now().UTC(), ExecutorLoad),
	}, run.options)
	w.secret, w.apiToken, w.webhookSecret = authTestPassword, "load-api-token", "load-webhook-secret"
	w.opts.HTTP = http.DefaultClient
	w.opts.ReadyTimeout = 90 * time.Second
	binary := listenertest.Binary(t, run.listener)
	w.opts.Command = func(_ context.Context, _ string, _ ...string) *exec.Cmd {
		command := exec.Command(binary)
		commands = append(commands, command)
		return command
	}
	_, err := w.prepareCluster(ctx)
	if w.conn != nil {
		t.Cleanup(w.conn.Close)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := w.tracker.ObserveStream(ctx, w.js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	server, _, err := w.startBroker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	stopIssuer, err := w.startDispatchIdentity()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopIssuer)
	reports := uint64(0)
	for _, program := range programs {
		if !program.Edge {
			reports++
		}
		instance := program.Generations[0].InstanceID
		t.Cleanup(func() {
			if child := w.children[instance]; child != nil {
				_ = child.Signal(os.Kill)
				testwait.Receive(t, "listener "+instance+" to end", child.Done())
			}
		})
		if _, err := w.startProgram(ctx, program, program.Generations[0]); err != nil {
			var output []byte
			if child := w.children[instance]; child != nil {
				output, _ = child.Snapshot(ctx, run.store)
			}
			t.Fatalf("start listener %s: %v\n%s", instance, err, output)
		}
	}
	testwait.Until(t, fmt.Sprintf("%d ready reports to be stored", reports), func() (string, bool) {
		info, err := run.rig.js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: bus.LegionWakeTopic}, nats.Context(ctx))
		if err != nil {
			return err.Error(), false
		}
		stored := info.State.Subjects[bus.LegionWakeTopic]
		return fmt.Sprintf("%d stored", stored), stored >= reports
	})
	if reports > 0 {
		testwait.Until(t, "a listener to make "+bus.MergeStateBucket+", which it does beside its readiness", func() (string, bool) {
			_, err := run.rig.js.KeyValue(bus.MergeStateBucket)
			return fmt.Sprint(err), err == nil
		})
	}
	return w, commands
}

func TestANormalLoadLeavesNoSessionMessageUnacknowledged(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	profiles, err := CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ResolveProfile(profiles, profiles.Versions[0].Name, "1", map[string]float64{
		"live_sessions": 4.0 / 2169, "registrations_per_s": 4.0 / 2169, "roles_held": 1.0 / 2008,
		"stored_per_s_by_family": 1.0 / 40, "burst": 1.0 / 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	run.effective.Phases[0].Profiles = []ResolvedProfile{profile}
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program := run.effective.Run.Programs[0]
	instance := program.Generations[0].InstanceID
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	w, _ := startWorkloadTestListeners(ctx, t, run, "load-settles", program)
	client := w.clients[instance]

	const sessionCount, messageCount = 4, 64
	schedule := Schedule{Seed: run.effective.Run.Seed, Duration: run.effective.Phases[0].Duration / 100}
	interval := registrationInterval(profile.Axes.LiveSessions.Value, profile.Axes.RegistrationsPerS.Value)
	for id := range sessionCount {
		schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Topics: 2, RegistrationInterval: interval})
		schedule.Registrations = append(schedule.Registrations, ProfileRegistration{At: schedule.Duration * time.Duration(2*id+1) / (3 * sessionCount), Session: id, Topics: 2})
	}
	for i := range messageCount {
		schedule.Messages = append(schedule.Messages, ProfileMessage{At: schedule.Duration * time.Duration(2*i+1) / (3 * messageCount), Family: "agent",
			Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{i % sessionCount}}}})
	}
	schedule, err = resolvePhysicalSchedule(schedule)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: w.connectSession, Listeners: map[string]*listenerclient.Client{instance: client}, Seed: schedule.Seed, recipients: w.ledger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Abandon)
	sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	if _, err := RunScheduleOnSessions(ctx, schedule, sessions, nil, ScheduleRunOptions{Events: &EventContext{Replicas: w.liveReplicas()}}); err != nil {
		t.Fatal(err)
	}

	last := map[string]uint64{}
	for _, session := range schedule.Sessions {
		id := scheduleSessionID(session.ID)
		message, err := run.rig.js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(id))
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatal(err)
		}
		last[id] = 0
		if message != nil {
			last[id] = message.Sequence
		}
	}
	var delivered uint64
	testwait.Until(t, "every session's durable consumer to hold no unacknowledged message", func() (map[string]string, bool) {
		held := map[string]string{}
		delivered = 0
		for id, seq := range last {
			name, _ := bus.SessionConsumerName(id)
			info, err := run.rig.js.ConsumerInfo(bus.Stream, name)
			if err != nil {
				t.Fatalf("read consumer %s: %v", name, err)
			}
			delivered += info.Delivered.Consumer
			if info.NumAckPending != 0 || info.NumPending != 0 || info.AckFloor.Stream < seq {
				held[name] = fmt.Sprintf("%d delivered and unacknowledged, %d not delivered, acknowledged through %d of %d",
					info.NumAckPending, info.NumPending, info.AckFloor.Stream, seq)
			}
		}
		return held, len(held) == 0
	})
	if delivered == 0 {
		t.Fatal("the schedule delivered no session a message, so its consumers show nothing of how a session settles one")
	}
}

func testEdgeListenerServesProject(t *testing.T, edgeProgram RunProgram) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	host, ports, err := testport.LoopbackPorts(2)
	if err != nil {
		t.Fatal(err)
	}
	run.effective.Run.Programs[0].Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	shared := run.effective.Run.Programs[0]
	edgeProgram.Generations = slices.Clone(edgeProgram.Generations)
	edgeProgram.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[1]))
	run.effective.Run.Programs = append(run.effective.Run.Programs, edgeProgram)
	w, commands := startWorkloadTestListeners(ctx, t, run, "load-edge-project", shared, edgeProgram)
	generation := edgeProgram.Generations[0]
	command := commands[len(commands)-1]
	for _, entry := range command.Env {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	service, err := config.Load(0)
	if err != nil {
		t.Fatalf("load the edge listener's configuration: %v", err)
	}
	if len(service.EdgeProjects) != 1 {
		t.Fatalf("the edge listener serves projects %v, want exactly one", service.EdgeProjects)
	}
	project := service.EdgeProjects[0]

	refusals := &authPublishRefusals{}
	edge := authMustConnect(t, run.server.ClientURL(), generation.NATSUser,
		nats.CustomInboxPrefix(generation.InboxPrefix), nats.ErrorHandler(refusals.record))
	deliveries := make(chan *nats.Msg, 2)
	if _, err := run.rig.conn.ChanSubscribe(contracts.RoleTopicPrefix+">", deliveries); err != nil {
		t.Fatal(err)
	}
	if err := run.rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	allowed := contracts.RoleSubject(project, "edge-probe")
	denied := contracts.RoleSubject("OTHER", "edge-probe")
	for _, subject := range []string{allowed, denied} {
		if err := edge.Publish(subject, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := edge.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "NATS to refuse the edge's publish outside its project", func() bool {
		return refusals.has(denied)
	})
	if refusals.has(allowed) {
		t.Errorf("NATS refused the edge's publish to its configured project on %s", allowed)
	}
	if err := run.rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if message := testwait.Receive(t, "the edge's publish to its configured project", deliveries); message.Subject != allowed {
		t.Fatalf("the admin received %s, want %s", message.Subject, allowed)
	}
	select {
	case message := <-deliveries:
		t.Errorf("the admin received an unauthorized extra publish on %s", message.Subject)
	default:
	}

	for _, queriedProject := range []string{project, "OTHER"} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			w.brokerURL+brokerRepositoriesPath+"?project="+url.QueryEscape(queriedProject), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+w.apiToken)
		response, err := w.opts.HTTP.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var answer struct {
			Project      string   `json:"project"`
			Repositories []string `json:"repositories"`
			Code         string   `json:"code"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("decode the broker's repositories answer for %s: %v", queriedProject, err)
		}
		if queriedProject == project {
			if response.StatusCode != http.StatusOK || answer.Project != project || !slices.Equal(answer.Repositories, []string{"example/load"}) {
				t.Errorf("the edge's project %s was answered %d %s, want its project and repository example/load", project, response.StatusCode, body)
			}
		} else if response.StatusCode != http.StatusServiceUnavailable || answer.Code != "REPOSITORIES_UNKNOWN" {
			t.Errorf("another project was answered %d %s, want 503 REPOSITORIES_UNKNOWN", response.StatusCode, body)
		}
	}
}

// NATS removes the account's implicit JetStream API import while reloading static authorization.
// Hold the real reload at the revoked connection's synchronous close log, before the import is restored:
// envoy-node's signal acknowledgement must not let applyAuth return or the sampler request then.
func TestAnAuthorizationReloadWaitsForNATSCompletionBeforeSampling(t *testing.T) {
	t.Parallel()
	for _, failMonitor := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_monitor=%t", failMonitor), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			var serving sync.WaitGroup
			defer serving.Wait()
			defer cancel()
			run := newWorkloadTestRun(ctx, t, nil)
			w := &loadWorkload{
				oc: &ObserverContext{Run: run.effective, WorkDir: t.TempDir(),
					Recorder: startedRecorder(t, run.store, "load-auth-reload", "pod-1", time.Now().UTC(), ExecutorLoad)},
				opts: run.options, secret: authTestPassword, tracker: NewOfferedTracker(), ledger: NewRecipientLedger(),
				consumerReads: R3ConsumerReads{Streams: map[string]R3StreamReads{}},
			}
			_, err := w.prepareCluster(ctx)
			if w.conn != nil {
				t.Cleanup(w.conn.Close)
			}
			if err != nil {
				t.Fatal(err)
			}
			const user = "session-load-session-00000000"
			revoked, err := nats.Connect(run.server.ClientURL(), nats.UserInfo(user, w.secret), nats.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(revoked.Close)
			clientID, err := revoked.GetClientID()
			if err != nil {
				t.Fatal(err)
			}
			gate := &workloadReloadLog{ctx: ctx, clientMarker: fmt.Sprintf(" - cid:%d - ", clientID),
				entered: make(chan struct{}), release: make(chan struct{})}
			run.server.SetLoggerV2(gate, true, false, false)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(gate.release) }) }
			defer release()
			reloaded := make(chan error, 1)
			node := &workloadTestNode{dir: t.TempDir(), answer: func(command string) nodeAnswer {
				if command != "reload" {
					return nodeAnswer{Command: command, Error: "unexpected node command"}
				}
				serving.Go(func() { reloaded <- run.server.Reload() })
				select {
				case <-gate.entered:
					return nodeAnswer{Command: command}
				case <-ctx.Done():
					return nodeAnswer{Command: command, Error: ctx.Err().Error()}
				}
			}}
			w.opts.Servers[0].ControlDir = node.dir
			w.opts.ReloadAuth, w.opts.HTTP = nil, http.DefaultClient
			serving.Go(func() { node.serve(ctx, nil) })
			applyCtx, stopApply := context.WithCancel(ctx)
			defer stopApply()
			observed := make(chan struct{})
			var observeOnce sync.Once
			duringReload := func() bool {
				select {
				case <-gate.entered:
					return true
				default:
					return false
				}
			}
			applyCtx = httptrace.WithClientTrace(applyCtx, &httptrace.ClientTrace{
				GotConn: func(httptrace.GotConnInfo) {
					if failMonitor && duringReload() {
						stopApply()
					}
				},
				GotFirstResponseByte: func() {
					if duringReload() {
						observeOnce.Do(func() { close(observed) })
					}
				},
			})
			next, err := RevokeUser(w.auth, user)
			if err != nil {
				t.Fatal(err)
			}
			applied := make(chan error, 1)
			events := &EventContext{SettleBound: time.Minute}
			events.load.event = ScheduledEvent{Name: "revoke_credential"}
			explained := func(action string, status int, body string) bool {
				failed, _ := events.load.outages.keep(LoadError{Action: action, StartedAt: time.Now(), EndedAt: time.Now()},
					&listenerclient.Refusal{Status: status, Body: []byte(body)}, false)
				return failed.Event != nil
			}
			roleSend := func(status int, body string) bool { return explained(actionRoleSend, status, body) }
			const noConsumer = `{"error":"the session consumer of ses_a could not be read or created","reason":"consumer_error"}`
			const noResponder = `{"error":"envoy: the message bus did not answer: nats: no responders available for request"}`
			if roleSend(http.StatusServiceUnavailable, noResponder) {
				t.Error("a 503 before the reload is explained by it")
			}
			serving.Go(func() { applied <- w.applyAuth(applyCtx, events, next) })
			testwait.Receive(t, "NATS to reach the authorization reload's missing-import boundary", gate.entered)
			if _, err := w.conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+bus.Stream, nil); !errors.Is(err, nats.ErrNoResponders) {
				t.Fatalf("the held reload's JetStream API answered %v, want no responders", err)
			}
			if !roleSend(http.StatusServiceUnavailable, noResponder) {
				t.Error("the held reload does not explain a listener's 503 that found no responder")
			}
			if !explained(actionRegistration, http.StatusServiceUnavailable, noConsumer) {
				t.Error("the held reload does not explain a registration whose consumer call found no responder")
			}
			if roleSend(http.StatusServiceUnavailable, noConsumer) || explained(actionRegistration, http.StatusForbidden, noConsumer) {
				t.Error("the held reload explains a consumer error of no registration, or one that is no 503")
			}
			if roleSend(http.StatusServiceUnavailable, `{"error":"the listener is stopping"}`) || roleSend(http.StatusForbidden, `{}`) {
				t.Error("the held reload explains a refusal it does not cause")
			}
			if failMonitor {
				err := testwait.Receive(t, "the reload's monitor read to fail", applied)
				var readErr *url.Error
				if !errors.Is(err, context.Canceled) || !errors.As(err, &readErr) {
					t.Fatalf("applyAuth returned %v, want the canceled HTTP monitor read", err)
				}
				return
			}
			select {
			case err := <-applied:
				t.Fatalf("applyAuth returned before NATS completed its reload: %v", err)
			case <-observed:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			type sampleResult struct {
				start time.Time
				err   error
			}
			sampling := make(chan struct{})
			sampled := make(chan sampleResult, 1)
			previous := time.Now()
			serving.Go(func() {
				close(sampling)
				start, err := w.sampleConsumers(ctx, previous)
				sampled <- sampleResult{start, err}
			})
			testwait.Receive(t, "the consumer sample to start during the held reload", sampling)
			release()
			if err := testwait.Receive(t, "NATS to complete its reload", reloaded); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "applyAuth to observe the completed reload", applied); err != nil {
				t.Fatal(err)
			}
			sample := testwait.Receive(t, "the consumer sample after the completed reload", sampled)
			loadedAt, err := w.serverConfigLoadTime(ctx, w.opts.Servers[0])
			if err != nil {
				t.Fatal(err)
			}
			if roleSend(http.StatusServiceUnavailable, noResponder) || explained(actionRegistration, http.StatusServiceUnavailable, noConsumer) {
				t.Error("a 503 after the reload is explained by it")
			}
			if sample.err != nil || sample.start.Before(loadedAt) || w.consumerReads.Reads != 1 || w.consumerReads.Missed != 0 {
				t.Fatalf("sample start=%v error=%v reads=%+v; want one successful read after reload completion %v",
					sample.start, sample.err, w.consumerReads, loadedAt)
			}
			if w.consumerReads.MaxGapS == nil || *w.consumerReads.MaxGapS < loadedAt.Sub(previous).Seconds() {
				t.Fatalf("consumer-read gap=%v omits the wait for reload completion %v after %v",
					w.consumerReads.MaxGapS, loadedAt, previous)
			}
		})
	}
}

type workloadReloadLog struct {
	authServerLog
	ctx              context.Context
	clientMarker     string
	entered, release chan struct{}
	once             sync.Once
}

func (l *workloadReloadLog) Debugf(format string, args ...any) {
	l.authServerLog.Debugf(format, args...)
	line := fmt.Sprintf(format, args...)
	if strings.Contains(line, l.clientMarker) && strings.HasSuffix(line, " - Client connection closed: Client Closed") {
		l.once.Do(func() { close(l.entered) })
		select {
		case <-l.release:
		case <-l.ctx.Done():
		}
	}
}

// TestTheSamplerKeepsTheSchedulesOffsetsAndItsOwnCadence runs a step whose every process sample
// beside its schedule takes 600 ms of its 1 s sample interval, and whose schedule registers its
// session every 100 ms until a second before its end, since a registration still due at the end is
// never made. The step samples beside its schedule, not in it: each registration reaches the listener
// at its offset, or once the stub answered the registration before it, rather than after a
// sample, and the consumers are read at each tick of the interval, so consumer_reads' max_gap_s
// is shorter than an interval and a sample one after the other.
func TestTheSamplerKeepsTheSchedulesOffsetsAndItsOwnCadence(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	const interval, sampling, duration, tolerance = time.Second, 600 * time.Millisecond, 1700 * time.Millisecond, 400 * time.Millisecond
	run.options.SampleInterval = interval
	read := run.options.ReadStep
	run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		if path == "/varz" && run.work.progress.snapshot().Stage == stageSchedule {
			if err := workloadSleep(ctx, sampling); err != nil {
				return nil, err
			}
		}
		return read(ctx, server, path)
	}
	var registrations []ProfileRegistration
	for at := 100 * time.Millisecond; at < duration-time.Second; at += 100 * time.Millisecond {
		registrations = append(registrations, ProfileRegistration{At: at, Session: 0, Topics: 1})
	}
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: duration,
			Sessions:      []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}},
			Roles:         []ProfileRole{{ID: 0, Session: 0}},
			Registrations: registrations,
		})
	}
	end := run.run(ctx, t, "load-sampler")
	if end.Status != StatusComplete {
		t.Fatalf("end: status=%s failures=%q", end.Status, workloadRaw(end.Failures))
	}
	var phases []struct {
		StartedAt time.Time `json:"started_at"`
		Load      StepLoad  `json:"load"`
	}
	if err := json.Unmarshal(end.LoadSections.Phases, &phases); err != nil || len(phases) != 1 {
		t.Fatalf("the record's phases do not read as one phase: %v (%s)", err, end.LoadSections.Phases)
	}
	taken := run.rig.subscribesOf("load-session-00000000")
	if len(taken) < 1+len(registrations) {
		t.Fatalf("the session registered %d times, want its start's and the schedule's %d: %d were not started and %+v refused", len(taken), len(registrations),
			phases[0].Load.NotStarted, phases[0].Load.Refused)
	}
	for i, registration := range registrations {
		ready := phases[0].StartedAt.Add(registration.At)
		if answered := taken[i].answered; answered.After(ready) {
			ready = answered
		}
		if late := taken[1+i].at.Sub(ready); late > tolerance {
			t.Errorf("the registration due at %v reached the listener %v after its offset and the answer to the one before it", registration.At, late)
		}
	}
	var reads R3ConsumerReads
	if err := json.Unmarshal(end.LoadSections.ConsumerReads, &reads); err != nil {
		t.Fatal(err)
	}
	if reads.MaxGapS == nil {
		t.Fatalf("consumer_reads holds no max_gap_s: %s", end.LoadSections.ConsumerReads)
	}
	if reads.IntervalS != interval.Seconds() || *reads.MaxGapS <= 0 || *reads.MaxGapS >= (interval+sampling).Seconds() {
		t.Errorf("the consumers were read every %vs, at most %vs apart; want every %v, less than a sample's %v late", reads.IntervalS, *reads.MaxGapS, interval, sampling)
	}
}

// A live sample error cancels an in-flight scheduled registration, with the sampler's cause
// before the cancellation symptom in the durable failure record.
func TestASamplerFailureCancelsTheScheduleAndRecordsItsCauseFirst(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	requestEntered := make(chan struct{})
	handlerCanceled := make(chan struct{})
	var registrations atomic.Int64
	run.rig.beforeSubscribe = func(req *http.Request, body listenerwire.SubscribeRequest) error {
		if body.SessionID != "load-session-00000000" || registrations.Add(1) != 2 {
			return nil
		}
		close(requestEntered)
		select {
		case <-req.Context().Done():
			close(handlerCanceled)
			return req.Context().Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	sampleFailure := errors.New("injected process sample failure")
	var injected atomic.Bool
	read := run.options.ReadStep
	run.options.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		if path == "/varz" {
			select {
			case <-requestEntered:
				if injected.CompareAndSwap(false, true) {
					return nil, sampleFailure
				}
			default:
			}
		}
		return read(ctx, server, path)
	}
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: time.Second,
			Sessions:      []ProfileSession{{ID: 0, Topics: 1, RegistrationInterval: time.Hour}},
			Registrations: []ProfileRegistration{{At: 0, Session: 0, Topics: 1}},
		})
	}
	end := run.run(ctx, t, "load-sampler-failure")
	if !injected.Load() {
		t.Fatalf("no sample failure was injected: status=%s failures=%q", end.Status, workloadRaw(end.Failures))
	}
	select {
	case <-handlerCanceled:
	case <-ctx.Done():
		t.Fatalf("the scheduled registration's handler was not canceled: %q", ctx.Err())
	}
	recorded := storedEnd(t, run.store, resultsObject)
	if end.Status == StatusComplete || recorded.Status == StatusComplete {
		t.Fatalf("a sampler failure produced a complete result: status=%s recorded=%s failures=%q", end.Status, recorded.Status, workloadRaw(recorded.Failures))
	}
	var detail string
	for _, failure := range recorded.Failures {
		if failure.Kind == "workload" && strings.Contains(failure.Detail, sampleFailure.Error()) {
			detail = failure.Detail
			break
		}
	}
	cause := "load workload: sampler: " + sampleFailure.Error()
	if !strings.HasPrefix(detail, cause+"\n") || strings.Index(detail, context.Canceled.Error()) < len(cause) {
		t.Fatalf("failure detail=%q, want the labeled sampler cause %q before the schedule's cancellation; all failures=%q", detail, cause, workloadRaw(recorded.Failures))
	}
}

type sampledReply struct {
	delay   time.Duration
	names   []string
	total   int
	refusal *jetstream.APIError
	raw     []byte
}

type sampledConsumerServer struct {
	script map[string][]sampledReply
	locked func() bool
	mu     sync.Mutex
	made   []sampledMade
	counts map[string]int
}

type sampledMade struct {
	name   string
	began  time.Time
	locked bool
}

func (s *sampledConsumerServer) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go s.serve(server)
	return client, nil
}

func (s *sampledConsumerServer) serve(conn net.Conn) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	var writing sync.Mutex
	if _, err := io.WriteString(conn, `INFO {"server_id":"consumer-sampler","version":"2.10.29","proto":1,"headers":true,"max_payload":1048576}`+"\r\n"); err != nil {
		return
	}
	lines := bufio.NewReader(conn)
	subscriptions := map[string]string{}
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "PING":
			writing.Lock()
			_, err := io.WriteString(conn, "PONG\r\n")
			writing.Unlock()
			if err != nil {
				return
			}
		case "SUB":
			subscriptions[fields[1]] = fields[len(fields)-1]
		case "PUB":
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			body := make([]byte, size+2)
			if _, err := io.ReadFull(lines, body); err != nil {
				return
			}
			if len(fields) != 4 {
				continue
			}
			reply := fields[2]
			var sid string
			for subject, id := range subscriptions {
				prefix, wildcard := strings.CutSuffix(subject, ".*")
				if subject == reply || wildcard && strings.HasPrefix(reply, prefix+".") && !strings.Contains(reply[len(prefix)+1:], ".") {
					sid = id
					break
				}
			}
			name, offset, consumer, stream := fields[1], 0, "", bus.Stream
			switch name {
			case "$JS.API.STREAM.INFO." + bus.Stream:
				name = "STREAM.INFO"
			case "$JS.API.STREAM.NAMES":
				name = "STREAM.NAMES"
			default:
				if listed, ok := strings.CutPrefix(name, "$JS.API.CONSUMER.LIST."); ok {
					stream = listed
					var request struct {
						Offset *int `json:"offset"`
					}
					if err := json.Unmarshal(body[:size], &request); err == nil && request.Offset != nil {
						offset = *request.Offset
						name = fmt.Sprintf("CONSUMER.LIST offset %d", offset)
					}
				}
				if asked, ok := strings.CutPrefix(name, "$JS.API.CONSUMER.INFO."); ok {
					stream, consumer, _ = strings.Cut(asked, ".")
					name = "CONSUMER.INFO " + consumer
				}
				if stream != bus.Stream {
					name = stream + " " + name
				}
			}
			s.mu.Lock()
			if s.counts == nil {
				s.counts = map[string]int{}
			}
			n := s.counts[name]
			s.counts[name]++
			s.made = append(s.made, sampledMade{name: name, began: time.Now(), locked: s.locked()})
			s.mu.Unlock()
			script, scripted := s.script[name]
			if name == "STREAM.NAMES" && !scripted {
				script = slices.Repeat([]sampledReply{streamNamesAnswer(bus.Stream)}, n+1)
			}
			if n >= len(script) {
				continue
			}
			answer := script[n]
			var response any
			if consumer != "" {
				reply := struct {
					*jetstream.ConsumerInfo
					Error *jetstream.APIError `json:"error,omitempty"`
				}{Error: answer.refusal}
				if answer.refusal == nil {
					reply.ConsumerInfo = &jetstream.ConsumerInfo{Stream: stream, Name: consumer,
						Config: jetstream.ConsumerConfig{Durable: consumer}, NumPending: 7}
				}
				response = reply
			} else {
				fields := map[string]any{"config": jetstream.StreamConfig{Name: bus.Stream}, "state": jetstream.StreamState{Consumers: answer.total}}
				if name != "STREAM.INFO" {
					consumers := make([]*jetstream.ConsumerInfo, 0, len(answer.names))
					for _, name := range answer.names {
						consumers = append(consumers, &jetstream.ConsumerInfo{Stream: stream, Name: name,
							Config: jetstream.ConsumerConfig{Durable: name}, NumPending: 7})
					}
					fields = map[string]any{"total": answer.total, "offset": offset, "limit": 256, "consumers": consumers}
				}
				if answer.refusal != nil {
					fields["error"] = answer.refusal
				}
				response = fields
			}
			data, err := json.Marshal(response)
			if err != nil {
				return
			}
			if answer.raw != nil {
				data = answer.raw
			}
			go func() {
				timer := time.NewTimer(answer.delay)
				defer timer.Stop()
				select {
				case <-done:
					return
				case <-timer.C:
				}
				writing.Lock()
				defer writing.Unlock()
				_, _ = fmt.Fprintf(conn, "MSG %s %s %d\r\n%s\r\n", reply, sid, len(data), data)
			}()
		}
	}
}

func streamNamesAnswer(streams ...string) sampledReply {
	return sampledReply{raw: workloadRaw(map[string]any{"type": "io.nats.jetstream.api.v1.stream_names_response",
		"total": len(streams), "offset": 0, "limit": 1024, "streams": streams})}
}

func (s *sampledConsumerServer) sentRequests() []sampledMade {
	return slices.DeleteFunc(s.sent(), func(made sampledMade) bool { return made.name == "STREAM.NAMES" })
}

func (s *sampledConsumerServer) sent() []sampledMade {
	synctest.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.made)
}

func consumerSampler(t *testing.T, server *sampledConsumerServer) (*loadWorkload, memoryStore) {
	t.Helper()
	store := newMemoryStore()
	w := newLoadWorkload(&ObserverContext{Recorder: startedRecorder(t, store, "load-consumer-sample", "pod-1", time.Now().UTC(), ExecutorLoad)},
		WorkloadRuntimeOptions{SampleInterval: 10 * time.Second})
	server.locked = func() bool {
		if w.authReloadMu.TryLock() {
			w.authReloadMu.Unlock()
			return false
		}
		return true
	}
	conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(), nats.Name(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	w.conn = conn
	w.js, err = jetstream.New(conn)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	return w, store
}

type sampledConsumerRecord struct {
	consumerSampleRecord
	Values []*jetstream.ConsumerInfo `json:"values"`
	names  []ConsumerReadRequest
}

func sampledRecords(t *testing.T, store memoryStore, want int) []sampledConsumerRecord {
	t.Helper()
	records := make([]sampledConsumerRecord, 0, want)
	for part := range want {
		data, err := store.ReadObject(context.Background(), fmt.Sprintf("events-%d.jsonl", part), "")
		if err != nil {
			t.Fatal(err)
		}
		var line struct {
			Kind  string                `json:"kind"`
			Value sampledConsumerRecord `json:"value"`
		}
		if err := json.Unmarshal(data, &line); err != nil || line.Kind != "consumers" {
			t.Fatalf("consumer event = %s (%v), want a consumers line", data, err)
		}
		line.Value.Requests = slices.DeleteFunc(line.Value.Requests, func(request ConsumerReadRequest) bool {
			if request.Name == "STREAM.NAMES" {
				line.Value.names = append(line.Value.names, request)
			}
			return request.Name == "STREAM.NAMES"
		})
		records = append(records, line.Value)
	}
	return records
}

func sampledNames(record sampledConsumerRecord) []string {
	names := []string{}
	for _, value := range record.Values {
		names = append(names, value.Name)
	}
	return names
}

func requireSampleTiming(t *testing.T, record sampledConsumerRecord, start time.Time, took time.Duration) {
	t.Helper()
	if !record.StartedAt.Equal(start) || record.DurationMS == nil || *record.DurationMS != float64(took)/float64(time.Millisecond) || !record.At.Equal(start.Add(took)) {
		t.Fatalf("sample timing = %v, %v ms, %v; want start %v, whole duration %v and end %v",
			record.StartedAt, record.DurationMS, record.At, start, took, start.Add(took))
	}
	for _, request := range record.Requests {
		if request.StartedAt.Before(start) || request.StartedAt.After(record.At) || request.Sends < 1 {
			t.Fatalf("request evidence %+v lies outside its sample or has no send", request)
		}
		if request.AnsweredAt != nil && (request.AnsweredAt.Before(request.StartedAt) || request.AnsweredAt.After(record.At)) {
			t.Fatalf("request evidence %+v has an answer outside its request or sample", request)
		}
	}
}

func requireReloadLockFree(t *testing.T, w *loadWorkload) {
	t.Helper()
	if !w.authReloadMu.TryLock() {
		t.Fatal("authReloadMu is still held after the sample returned")
	}
	w.authReloadMu.Unlock()
}

// A refusal is an answer, not a lost request; sending it again would erase the refused reply. It
// ends the sample once it answers, keeping the page answered before it.
func TestAConsumerSampleTheServerRefusesIsAMissWithItsEvidenceAndIsNotReadAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		refusal := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
		refused := []byte(`{"total":257,"offset":256,"limit":256,"consumers":[{"name":"incomplete"}],"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{total: 257}},
			"CONSUMER.LIST offset 0": {{names: []string{"load-a"}, total: 257}},
			"CONSUMER.LIST offset 256": {
				{delay: time.Second, raw: refused},
				{names: []string{"load-b"}, total: 257},
			},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		began := time.Now()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if !errors.Is(err, refusal) || time.Since(began) != time.Second {
			t.Fatalf("sample = %v after %v, want the server's refusal once it answers", err, time.Since(began))
		}
		if made := server.sentRequests(); len(made) != 3 {
			t.Fatalf("made %+v, want one stream read and two page reads: a server error is an answer", made)
		}
		requireReloadLockFree(t, w)
		record := sampledRecords(t, store, 1)[0]
		requireSampleTiming(t, record, start, time.Second)
		if names := sampledNames(record); !slices.Equal(names, []string{"load-a"}) || !strings.Contains(record.Error, refusal.Error()) {
			t.Fatalf("sample = %v, %q; want [load-a] and %q", names, record.Error, refusal.Error())
		}
		if len(record.Requests) != 3 || record.Requests[2].Name != "CONSUMER.LIST offset 256" || record.Requests[2].Sends != 1 || record.Requests[2].AnsweredAt == nil {
			t.Fatalf("requests = %+v, want the refused page answered on its one send", record.Requests)
		}
		if len(record.Pages) != 2 {
			t.Fatalf("accepted reply evidence = %+v, want the earlier page and the refused reply", record.Pages)
		}
		requireConsumerPage(t, store, record.Pages[1], refused)
		if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
			t.Fatalf("consumer_reads = %+v, want one read, missed", w.consumerReads)
		}
	})
}

// A cluster answering nothing still gets just the sample's ten seconds, not its caller's hour.
// The sample fails and records its duration, all sends and a null answer time.
func TestAConsumerSampleNoReadAnswersEndsAtTheRequestTimeoutAsAMiss(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{"STREAM.NAMES": {}}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		began := time.Now()
		start, err := w.sampleConsumers(ctx, time.Time{})
		took := time.Since(began)
		if took != bus.RequestTimeout || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("sample = %v after %v, caller error %v; want its own %v deadline and a live caller", err, took, ctx.Err(), bus.RequestTimeout)
		}
		made := server.sentRequests()
		if len(made) < 2 {
			t.Fatalf("made %+v, want STREAM.INFO sent again within the bound", made)
		}
		for _, request := range made {
			if request.name != "STREAM.INFO" || !request.locked || !request.began.Before(began.Add(bus.RequestTimeout)) {
				t.Fatalf("send = %+v, want STREAM.INFO begun within the bound under authReloadMu", request)
			}
		}
		requireReloadLockFree(t, w)
		record := sampledRecords(t, store, 1)[0]
		requireSampleTiming(t, record, start, took)
		if len(record.Values) != 0 || record.Error == "" || record.Error != err.Error() {
			t.Fatalf("sample = %+v, want no consumers and the returned error %q", record, err)
		}
		if len(record.Requests) != 1 || record.Requests[0].Sends != len(made) || record.Requests[0].AnsweredAt != nil {
			t.Fatalf("requests = %+v, want one unanswered request with %d sends", record.Requests, len(made))
		}
		if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
			t.Fatalf("consumer_reads = %+v, want one read, missed", w.consumerReads)
		}
	})
}

// A STREAM.INFO answered within a second is waited for, not sent again, but no request's wait for
// its own answer removes the whole-sample bound, including a final read off the cadence.
func TestConsumerSamplesBoundEachRequestWithinTheWholeSample(t *testing.T) {
	t.Parallel()
	t.Run("a stream read answered within a second is sent once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const delay = 800 * time.Millisecond
			server := &sampledConsumerServer{script: map[string][]sampledReply{
				"STREAM.INFO": {{delay: delay, total: 3}, {delay: delay, total: 3}},
				"CONSUMER.LIST offset 0": {
					{delay: delay, names: []string{"load-a", "load-b", "load-c"}, total: 3},
					{delay: delay, names: []string{"load-a", "load-b", "load-c"}, total: 3},
				},
			}}
			w, store := consumerSampler(t, server)
			defer w.conn.Close()
			firstCtx, cancelFirst := context.WithCancel(t.Context())
			first, err := w.sampleConsumers(firstCtx, time.Time{})
			firstTook := time.Since(first)
			cancelFirst()
			if err != nil || firstTook != 2*delay {
				t.Fatalf("first sample = %v after %v, want two first-send answers in %v", err, firstTook, 2*delay)
			}
			second, err := w.sampleConsumers(t.Context(), first)
			secondTook := time.Since(second)
			if err != nil || secondTook != 2*delay {
				t.Fatalf("next sample = %v after %v, want two first-send answers in %v", err, secondTook, 2*delay)
			}
			records := sampledRecords(t, store, 2)
			for i, record := range records {
				start, took := first, firstTook
				if i == 1 {
					start, took = second, secondTook
				}
				requireSampleTiming(t, record, start, took)
				if !slices.Equal(sampledNames(record), []string{"load-a", "load-b", "load-c"}) || record.Error != "" || len(record.Requests) != 2 {
					t.Fatalf("sample %d = %+v, want all three consumers, two requests and no error", i, record)
				}
				for j, request := range record.Requests {
					if request.Sends != 1 || request.AnsweredAt == nil {
						t.Fatalf("sample %d request %d = %+v, want one send and its answer", i, j, request)
					}
				}
				for _, consumer := range record.Values {
					if consumer.Stream != bus.Stream || consumer.Config.Durable != consumer.Name || consumer.NumPending != 7 {
						t.Fatalf("consumer lost its ConsumerInfo fields: %+v", consumer)
					}
				}
			}
			if made := server.sentRequests(); len(made) != 4 {
				t.Fatalf("made %+v, want each request of each sample sent once", made)
			}
			if w.consumerReads.Reads != 2 || w.consumerReads.Missed != 0 || w.consumerReads.MaxGapS == nil || *w.consumerReads.MaxGapS != second.Sub(first).Seconds() {
				t.Fatalf("consumer_reads = %+v, want two miss-free reads and their actual start-to-start gap %v", w.consumerReads, second.Sub(first))
			}
			requireReloadLockFree(t, w)
		})
	})
	for _, ending := range []string{"cancellation", "deadline"} {
		t.Run("each sample keeps its caller "+ending, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const bound = 100 * time.Millisecond
				server := &sampledConsumerServer{script: map[string][]sampledReply{
					"STREAM.INFO": {{}, {delay: 2 * bound}, {delay: 2 * bound}},
					"CONSUMER.LIST offset 0": {
						{total: 0},
						{names: []string{"load-recovered"}, total: 1},
					},
				}}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				firstCtx, cancelFirst := context.WithCancel(t.Context())
				_, err := w.sampleConsumers(firstCtx, time.Time{})
				cancelFirst()
				if err != nil {
					t.Fatalf("first sample = %v, want success", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				wantErr := context.Canceled
				if ending == "deadline" {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, bound)
					defer stop()
					wantErr = context.DeadlineExceeded
				} else {
					timer := time.AfterFunc(bound, cancel)
					defer timer.Stop()
				}
				start, err := w.sampleConsumers(ctx, time.Time{})
				took := time.Since(start)
				if took != bound || !errors.Is(err, wantErr) {
					t.Fatalf("next sample = %v after %v, want its caller's %v after %v", err, took, wantErr, bound)
				}
				nextCtx, stopNext := context.WithTimeout(t.Context(), 3*bound)
				defer stopNext()
				next, nextErr := w.sampleConsumers(nextCtx, start)
				nextTook := time.Since(next)
				if nextErr != nil || nextTook != 2*bound || nextCtx.Err() != nil {
					t.Fatalf("reused sample = %v after %v, caller error %v; want success after %v under its own live caller",
						nextErr, nextTook, nextCtx.Err(), 2*bound)
				}
				if !errors.Is(ctx.Err(), wantErr) || !errors.Is(err, wantErr) {
					t.Fatalf("the ended caller and sample errors became %v and %v, want %v", ctx.Err(), err, wantErr)
				}
				records := sampledRecords(t, store, 3)
				record := records[1]
				requireSampleTiming(t, record, start, took)
				if len(record.Requests) != 1 || record.Requests[0].Name != "STREAM.INFO" || record.Requests[0].Sends != 1 || record.Requests[0].AnsweredAt != nil || record.Error != err.Error() {
					t.Fatalf("next sample = %+v, want one unanswered stream read and its caller's error", record)
				}
				recovered := records[2]
				requireSampleTiming(t, recovered, next, nextTook)
				if !slices.Equal(sampledNames(recovered), []string{"load-recovered"}) || recovered.Error != "" || len(recovered.Requests) != 2 {
					t.Fatalf("reused sample = %+v, want the recovered consumer, two requests and no error", recovered)
				}
				for _, request := range recovered.Requests {
					if request.Sends != 1 || request.AnsweredAt == nil {
						t.Fatalf("reused sample request = %+v, want its own first-send answer", request)
					}
				}
				for _, request := range server.sentRequests() {
					if !request.locked {
						t.Fatalf("send %+v began without authReloadMu held", request)
					}
				}
				if w.consumerReads.Reads != 3 || w.consumerReads.Missed != 1 {
					t.Fatalf("consumer_reads = %+v, want two hits and one missed read", w.consumerReads)
				}
				requireReloadLockFree(t, w)
			})
		})
	}
	for _, cadence := range []bool{true, false} {
		t.Run(fmt.Sprintf("unanswered page cadence %t", cadence), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &sampledConsumerServer{script: map[string][]sampledReply{
					"STREAM.INFO":            {{total: 257}},
					"CONSUMER.LIST offset 0": {{names: []string{"load-a"}, total: 257}},
				}}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				previous := time.Time{}
				if cadence {
					previous = time.Now().Add(-10 * time.Second)
				}
				start, err := w.sampleConsumers(ctx, previous)
				took := time.Since(start)
				if took != bus.RequestTimeout || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
					t.Fatalf("sample = %v after %v, caller error %v; want a miss at the whole-sample %v bound", err, took, ctx.Err(), bus.RequestTimeout)
				}
				record := sampledRecords(t, store, 1)[0]
				requireSampleTiming(t, record, start, took)
				if !slices.Equal(sampledNames(record), []string{"load-a"}) || record.Error != err.Error() || len(record.Requests) != 3 {
					t.Fatalf("sample = %+v, want the first page, the timeout and three requests", record)
				}
				last := record.Requests[2]
				made := server.sentRequests()
				if last.Name != "CONSUMER.LIST offset 256" || last.AnsweredAt != nil || last.Sends != 2 || len(made) != 4 || !made[3].began.Equal(start.Add(5*time.Second)) {
					t.Fatalf("last request = %+v, sends = %+v; want the unanswered later page sent once more five seconds in and waited for to the bound", last, made)
				}
				if record.Requests[0].Sends != 1 || record.Requests[0].AnsweredAt == nil || record.Requests[1].Sends != 1 || record.Requests[1].AnsweredAt == nil {
					t.Fatalf("earlier requests = %+v, want each answered once", record.Requests[:2])
				}
				if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
					t.Fatalf("consumer_reads = %+v, want one read, missed", w.consumerReads)
				}
				wantGap := 0.0
				if cadence {
					wantGap = 10
				}
				if w.consumerReads.MaxGapS == nil || *w.consumerReads.MaxGapS != wantGap {
					t.Fatalf("consumer-read gap = %v, want %v seconds", w.consumerReads.MaxGapS, wantGap)
				}
				requireReloadLockFree(t, w)
			})
		})
	}
}

type workloadHeldStore struct {
	memoryStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *workloadHeldStore) InsertOnce(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
	if strings.HasPrefix(object, "events-") {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return ObjectRef{}, ctx.Err()
		}
	}
	return s.memoryStore.InsertOnce(ctx, object, contentType, data)
}

type workloadTestAnswer struct{}

func (workloadTestAnswer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

// A request answered while an event part uploads records its answer at once, with its own time:
// the upload holds no lock the answer's record waits for.
func TestAnAnswerDuringAnUploadRecordsItsOwnTime(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := &workloadHeldStore{memoryStore: newMemoryStore(), entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(store.release) })
	defer release()
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, store, "load-held-upload", "pod-1", time.Now().UTC(), ExecutorLoad)}}
	uploaded := make(chan error, 1)
	go func() { uploaded <- w.emit(ctx, "consumers", ConsumerReadRecord{At: time.Now().UTC()}) }()
	select {
	case <-store.entered:
	case <-ctx.Done():
		t.Fatal("the event part never began its upload")
	}
	transport := workloadTransport{base: workloadTestAnswer{}, work: w}
	answered := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://listener.invalid/v1/messages/send", strings.NewReader("{}"))
		if err == nil {
			var response *http.Response
			if response, err = transport.RoundTrip(req); err == nil {
				_ = response.Body.Close()
			}
		}
		answered <- err
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("a request answered during an event part's upload waited for the upload to record its answer")
		release()
		if err := <-answered; err != nil {
			t.Fatal(err)
		}
	}
	release()
	if err := <-uploaded; err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	answers := slices.Clone(w.answers)
	w.mu.Unlock()
	if len(answers) != 1 || answers[0].Kind != "send_direct" || answers[0].Status != "200" || answers[0].MS >= 1000 {
		t.Errorf("the answers recorded are %+v, want the send's 200 in its own time, well under a second", answers)
	}
}

func TestAnEventPartsWriteOnceBegunOutlivesItsCaller(t *testing.T) {
	t.Parallel()
	const callerBound = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), callerBound)
	defer cancel()
	memory := newMemoryStore()
	stored, answer := make(chan time.Duration, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	defer release()
	var hold sync.Once
	store := finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
		if err := ctx.Err(); err != nil {
			return ObjectRef{}, err
		}
		ref, err := memory.InsertOnce(ctx, object, contentType, data)
		if strings.HasPrefix(object, "events-") {
			hold.Do(func() {
				deadline, _ := ctx.Deadline()
				stored <- time.Until(deadline)
				<-answer
			})
		}
		if ctx.Err() != nil {
			return ObjectRef{}, ctx.Err()
		}
		return ref, err
	})
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, store, "load-part-outlives", "pod-1", time.Now().UTC(), ExecutorLoad)}}
	caller, end := context.WithCancel(ctx)
	defer end()
	first := make(chan error, 1)
	go func() { first <- w.emit(caller, "profile_kept_completion", map[string]string{"role": "load-role-0"}) }()
	var left time.Duration
	select {
	case left = <-stored:
	case <-ctx.Done():
		t.Fatal("the first part never reached the store")
	}
	end()
	release()
	if err := <-first; err != nil {
		t.Errorf("the part stored as its caller ended was not recorded: %v", err)
	}
	if left <= callerBound || left > 30*time.Second {
		t.Errorf("the write had %v left as it began, want its own 30s and not its caller's %v", left, callerBound)
	}
	if err := w.emit(ctx, "consumers", map[string]string{"source": "api"}); err != nil {
		t.Errorf("the part after it was not recorded: %v", err)
	}
	if err := w.emit(caller, "process_sample", map[string]string{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a part whose caller had ended before its write began answered %v, want the caller's end", err)
	}
	var parts, kinds []string
	for _, part := range w.oc.Recorder.eventParts {
		parts = append(parts, part.Object)
	}
	for _, line := range timingTestLines(t, memory, parts) {
		kinds = append(kinds, line.Kind)
	}
	if !slices.Equal(parts, []string{"events-0.jsonl", "events-1.jsonl"}) || !slices.Equal(kinds, []string{"profile_kept_completion", "consumers"}) {
		t.Errorf("the record cites the parts %v holding %v, want the stored part and then the next", parts, kinds)
	}
}

func TestPauseConsumerWaitsUntilTheConsumerLeaderAppliesThePause(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnats.StartCluster(t, 3)
	leader := cluster.MetaLeader()
	conn := testnats.Connect(t, cluster.Servers[leader].URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the three-copy stream: %v", err)
	}
	const durable, deliver = "listener-machine-0", "deliver.pause.test"
	consumer, err := js.CreatePushConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: durable, DeliverSubject: deliver, AckPolicy: jetstream.AckExplicitPolicy, Replicas: 3,
	})
	if err != nil {
		t.Fatalf("create the three-copy push consumer: %v", err)
	}
	w := &loadWorkload{conn: conn, js: js, legacy: legacy}
	if err := w.moveLeader(ctx, driveMinBound, "consumer "+durable, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+durable,
		workloadRaw(map[string]any{"placement": map[string]string{"preferred": cluster.Name(leader)}}), cluster.Name(leader),
		func(ctx context.Context) (*nats.ClusterInfo, error) {
			info, err := legacy.ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
			if err != nil {
				return nil, err
			}
			return info.Cluster, nil
		}); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan *nats.Msg, 1)
	if _, err := conn.ChanSubscribe(deliver, delivered); err != nil {
		t.Fatal(err)
	}
	pause := func(d time.Duration) {
		t.Helper()
		asked := make(chan *nats.Msg, 64)
		asks, err := conn.ChanSubscribe("$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, asked)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = asks.Unsubscribe() }()
		thaw := cluster.FreezeRoutes(t)
		defer thaw()
		returned := make(chan error, 1)
		go func() { returned <- w.pauseConsumer(ctx, durable, d) }()
		for range 2 {
			select {
			case err := <-returned:
				t.Fatalf("pauseConsumer for %s returned %v while frozen routes kept the consumer's leader from applying the pause", d, err)
			case <-asked:
			}
		}
		thaw()
		if err := testwait.Receive(t, "pauseConsumer to return once its consumer's leader could apply the pause", returned); err != nil {
			t.Fatalf("pauseConsumer for %s, once the consumer's leader could apply the pause: %v", d, err)
		}
	}

	pause(time.Minute)
	ack, err := js.Publish(ctx, "notifications.team.pause-check", []byte("held"))
	if err != nil {
		t.Fatalf("publish while the consumer is paused: %v", err)
	}
	held := testwait.Until(t, "the consumer's leader to count the message published while it is paused", func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumer.Info(ctx)
		return info, err == nil && info.NumPending+info.Delivered.Consumer == 1
	})
	if !held.Paused || held.Delivered.Consumer != 0 || len(delivered) != 0 {
		t.Fatalf("the consumer's leader reports paused %t with %d messages delivered, and %d reached the subscriber; want it paused with none delivered",
			held.Paused, held.Delivered.Consumer, len(delivered))
	}

	pause(time.Millisecond)
	msg := testwait.Receive(t, "the held message to be delivered once the short pause ended", delivered)
	if meta, err := msg.Metadata(); err != nil || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("the message delivered after the short pause has metadata %+v (%v), want stream sequence %d", meta, err, ack.Sequence)
	}
}

type workloadTestNode struct {
	dir    string
	answer func(command string) nodeAnswer
	took   atomic.Int64
}

func (n *workloadTestNode) serve(ctx context.Context, hold func(context.Context) bool) {
	for ctx.Err() == nil {
		requests, _ := filepath.Glob(filepath.Join(n.dir, "*.req"))
		for _, request := range requests {
			body, err := os.ReadFile(request)
			if err != nil || os.Remove(request) != nil {
				continue
			}
			n.took.Add(1)
			if hold != nil && !hold(ctx) {
				return
			}
			data, err := json.Marshal(n.answer(strings.TrimSpace(string(body))))
			if err != nil {
				return
			}
			base := strings.TrimSuffix(request, ".req")
			if os.WriteFile(base+".done.next", data, 0o644) != nil || os.Rename(base+".done.next", base+".done") != nil {
				return
			}
		}
		_ = workloadSleep(ctx, 5*time.Millisecond)
	}
}

// An ended child keeps its last real resource sample, even when a read of an already-open proc
// file returns malformed or reaped PID-zero data instead of ENOENT.
func TestAChildProcessSampleKeepsTheLastResourcesAfterExit(t *testing.T) {
	t.Parallel()
	status := capturedBytes(t, "node/proc-status")
	stat := capturedBytes(t, "node/proc-stat")
	reapedStatus := []byte("Name:\tchild\nState:\tX (dead)\nPid:\t0\n")
	reapedStat := []byte("0 (child) X " + strings.Repeat("0 ", 21) + "\n")
	for _, tc := range []struct {
		name      string
		finishAt  string
		status    []byte
		stat      []byte
		failAt    string
		readErr   error
		procGone  bool
		wantReads int
	}{
		{name: "already done", finishAt: "before", wantReads: 0},
		{name: "ends between reads", finishAt: "status", wantReads: 2},
		{name: "PID reused before stat returns", finishAt: "stat", stat: []byte(strings.Replace(string(stat), "(nats-server)", "(replacement)", 1)), wantReads: 2},
		{name: "status read fails after exit", finishAt: "status", failAt: "status", readErr: os.ErrPermission, wantReads: 1},
		{name: "stat read fails after exit", finishAt: "stat", failAt: "stat", readErr: os.ErrPermission, wantReads: 2},
		{name: "status parse fails after exit", finishAt: "status", status: []byte("malformed"), wantReads: 1},
		{name: "stat parse fails after exit", finishAt: "stat", stat: []byte("malformed"), wantReads: 2},
		{name: "ends during disappearance check", finishAt: "probe", status: []byte("malformed"), wantReads: 1},
		{name: "reaped status after done", finishAt: "status", status: reapedStatus, wantReads: 1},
		{name: "reaped stat after done", finishAt: "stat", stat: reapedStat, wantReads: 2},
		{name: "status read fails before done", failAt: "status", readErr: os.ErrPermission, procGone: true, wantReads: 1},
		{name: "stat read fails before done", failAt: "stat", readErr: os.ErrPermission, procGone: true, wantReads: 2},
		{name: "reaped status before done", status: reapedStatus, procGone: true, wantReads: 1},
		{name: "reaped stat before done", stat: reapedStat, procGone: true, wantReads: 2},
		{name: "disappears between reads", failAt: "stat", readErr: os.ErrNotExist, wantReads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			done := make(chan struct{})
			if tc.finishAt == "before" {
				close(done)
			}
			child := &ProcessSpool{done: done, cmd: &exec.Cmd{Process: &os.Process{Pid: 29}}}
			resource := &R3Process{Name: "child", Kind: "program", MemorySource: "rss"}
			at := time.Now().UTC().Add(-2 * time.Second)
			if err := resource.Observe(at, 128, time.Second); err != nil {
				t.Fatal(err)
			}
			if err := resource.Observe(at.Add(time.Second), 64, 2*time.Second); err != nil {
				t.Fatal(err)
			}
			before := *resource
			reads, stats := 0, 0
			readFile := func(path string) ([]byte, error) {
				reads++
				if reads > tc.wantReads {
					t.Fatalf("unexpected read of %q after the child ended", path)
				}
				file := strings.TrimPrefix(path, "/proc/29/")
				if file != "status" && file != "stat" {
					t.Fatalf("unexpected proc path %q", path)
				}
				if file == tc.finishAt {
					close(done)
				}
				if file == tc.failAt {
					return nil, tc.readErr
				}
				if file == "status" {
					if tc.status != nil {
						return tc.status, nil
					}
					return status, nil
				}
				if tc.stat != nil {
					return tc.stat, nil
				}
				return stat, nil
			}
			statFile := func(path string) (os.FileInfo, error) {
				stats++
				if path != "/proc/29" {
					t.Fatalf("unexpected disappearance check of %q", path)
				}
				if tc.finishAt == "probe" {
					close(done)
					return nil, nil
				}
				if !tc.procGone {
					t.Fatalf("unexpected disappearance check of a live proc directory %q", path)
				}
				return nil, os.ErrNotExist
			}
			w := &loadWorkload{hz: 100}
			if err := w.sampleChildProcess(child, resource, readFile, statFile); err != nil {
				t.Fatalf("an ended child's sample failed: %q", err)
			}
			if !reflect.DeepEqual(*resource, before) {
				t.Errorf("the ended child's resources changed: before=%+v after=%+v", before, *resource)
			}
			wantStats := 0
			if tc.procGone || tc.finishAt == "probe" {
				wantStats = 1
			}
			if reads != tc.wantReads || stats != wantStats {
				t.Errorf("read %d files and checked disappearance %d times, want %d reads and %d checks", reads, stats, tc.wantReads, wantStats)
			}
		})
	}
}

// Permission and parse errors remain failures when the child's proc directory still exists.
// A failed disappearance check cannot turn a live read or parse error into a successful sample.
func TestAChildProcessSamplePreservesLiveErrors(t *testing.T) {
	t.Parallel()
	status := capturedBytes(t, "node/proc-status")
	stat := capturedBytes(t, "node/proc-stat")
	for _, tc := range []struct {
		name       string
		status     []byte
		stat       []byte
		failAt     string
		probeErr   error
		wantPrefix string
	}{
		{name: "status permission", failAt: "status"},
		{name: "stat permission", failAt: "stat"},
		{name: "malformed status", status: []byte("Name:\tchild\nPid:\t29\nVmRSS:\tbad kB\n"), wantPrefix: "proc status VmRSS:"},
		{name: "PID-zero status", status: []byte("Name:\tchild\nPid:\t0\n"), wantPrefix: "proc status: no Name or Pid"},
		{name: "malformed stat", stat: []byte("malformed"), wantPrefix: "proc stat:"},
		{name: "PID-zero stat", stat: []byte("0 (child) X " + strings.Repeat("0 ", 21)), wantPrefix: "load workload: child 29 proc sample names status PID 29 and stat PID 0"},
		{name: "failed disappearance check", status: []byte("malformed"), probeErr: os.ErrPermission, wantPrefix: "proc status: no Name or Pid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			child := &ProcessSpool{done: make(chan struct{}), cmd: &exec.Cmd{Process: &os.Process{Pid: 29}}}
			resource := &R3Process{Name: "child", Kind: "program", MemorySource: "rss"}
			before := *resource
			readFile := func(path string) ([]byte, error) {
				file := strings.TrimPrefix(path, "/proc/29/")
				if file != "status" && file != "stat" {
					t.Fatalf("unexpected proc path %q", path)
				}
				if file == tc.failAt {
					return nil, os.ErrPermission
				}
				if file == "status" {
					if tc.status != nil {
						return tc.status, nil
					}
					return status, nil
				}
				if tc.stat != nil {
					return tc.stat, nil
				}
				return stat, nil
			}
			stats := 0
			statFile := func(path string) (os.FileInfo, error) {
				stats++
				if path != "/proc/29" {
					t.Fatalf("unexpected disappearance check of %q", path)
				}
				return nil, tc.probeErr
			}
			w := &loadWorkload{hz: 100}
			err := w.sampleChildProcess(child, resource, readFile, statFile)
			if tc.failAt != "" {
				if !errors.Is(err, os.ErrPermission) {
					t.Errorf("live read error=%q, want the permission error", err)
				}
			} else if err == nil || !strings.HasPrefix(err.Error(), tc.wantPrefix) {
				t.Errorf("live parse error=%q, want prefix %q", err, tc.wantPrefix)
			}
			if !reflect.DeepEqual(*resource, before) || stats != 1 {
				t.Errorf("a live failure changed resources or skipped its disappearance check: before=%+v after=%+v checks=%d", before, *resource, stats)
			}
		})
	}
}

// A process sample asks every server's node at once, since each answers at its next poll: nodes
// that answer only once all of them hold a request answer it. The answers apply in server order,
// and the sample fails with the first error in that order.
func TestAProcessSampleAsksEveryServersNodeAtOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	var serving sync.WaitGroup
	defer serving.Wait()
	defer cancel()
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "load-node-sample", "pod-1", time.Now().UTC(), ExecutorLoad)},
		children: map[string]*ProcessSpool{}, resources: map[string]*R3Process{}, hz: 100}
	const servers = 3
	all := make(chan struct{})
	var holding atomic.Int64
	hold := func(ctx context.Context) bool {
		if holding.Add(1) == servers {
			close(all)
		}
		select {
		case <-all:
			return true
		case <-ctx.Done():
			return false
		}
	}
	failures := map[string]string{"nats-1": "nats-1 cannot read its cgroup", "nats-2": "nats-2 cannot read its cgroup"}
	for i := range servers {
		name := fmt.Sprintf("nats-%d", i)
		node := &workloadTestNode{dir: t.TempDir(), answer: func(command string) nodeAnswer {
			return nodeAnswer{Command: command, At: time.Now().UTC(), PID: i + 1, Running: true, Error: failures[name],
				Cgroup: &CgroupSnapshot{MemoryCurrent: 1 << 20}, Proc: &ProcSnapshot{Status: ProcStatus{Pid: i + 1}, Stat: ProcStat{Pid: i + 1, StartTime: 100, UTime: 10, STime: 5}}}
		}}
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: name, ControlDir: node.dir})
		serving.Go(func() { node.serve(ctx, hold) })
	}
	sampleCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := w.sampleProcesses(sampleCtx); err == nil || err.Error() != failures["nats-1"] {
		t.Fatalf("the sample fails with %v, want nats-1's error, the first in server order", err)
	}
	if r := w.resources["nats-0"]; r == nil || r.EndMemoryBytes == nil || *r.EndMemoryBytes != 1<<20 {
		t.Errorf("nats-0's resources are %+v, want its answer applied before nats-1's error", r)
	}
}

// A step reads each server's cgroup files and its store's disk from one read-cgroup answer of its
// node, so they cost the step's window one node round trip.
func TestAStepReadsEachServersCgroupOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	var serving sync.WaitGroup
	defer serving.Wait()
	defer cancel()
	w := &loadWorkload{}
	var nodes []*workloadTestNode
	for i := range 2 {
		node := &workloadTestNode{dir: t.TempDir(), answer: func(command string) nodeAnswer {
			return nodeAnswer{Command: command, At: time.Now().UTC(), Running: true,
				Cgroup: &CgroupSnapshot{MemoryCurrent: uint64(i+1) << 20, MemoryStat: map[string]uint64{"anon": uint64(i + 1)},
					IOStat:     []IOStatEntry{{Device: "259:2", WBytes: uint64(i+1) << 12, WIOs: uint64(i + 1)}},
					IOPressure: map[string]Pressure{"full": {1.67, 2.57, 1.73, 12836496}, "some": {1.67, 2.59, 1.75, 12873977}}},
				Disk: testDiskLine}
		}}
		nodes = append(nodes, node)
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: fmt.Sprintf("nats-%d", i), ControlDir: node.dir})
		serving.Go(func() { node.serve(ctx, nil) })
	}
	read := w.stepReads()
	for i, server := range w.opts.Servers {
		for file, want := range map[string]string{
			"memory.current": fmt.Sprintf("%d\n", (i+1)<<20),
			"memory.stat":    fmt.Sprintf("anon %d\n", i+1),
			"io.stat":        fmt.Sprintf("259:2 rbytes=0 wbytes=%d rios=0 wios=%d dbytes=0 dios=0\n", (i+1)<<12, i+1),
			"io.pressure":    "full avg10=1.67 avg60=2.57 avg300=1.73 total=12836496\nsome avg10=1.67 avg60=2.59 avg300=1.75 total=12873977\n",
			"diskstats":      testDiskLine,
		} {
			if got, err := read(ctx, StepServer{Name: server.Name}, file); err != nil || string(got) != want {
				t.Errorf("%s's %s reads %q, %v, want %q", server.Name, file, got, err, want)
			}
		}
		if took := nodes[i].took.Load(); took != 1 {
			t.Errorf("%s's node took %d requests for the step's cgroup reads, want 1", server.Name, took)
		}
	}
}

func readKnobWorkload(t *testing.T, file string) *loadWorkload {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(file))
	if err != nil {
		t.Fatal(err)
	}
	run, err := planCommittedRun(data)
	if err != nil {
		t.Fatal(err)
	}
	captured, subsz := capturedStepReader(t), capturedBytes(t, "audit/subsz-ENVOY-before.json")
	return newLoadWorkload(
		&ObserverContext{Run: run, Recorder: startedRecorder(t, newMemoryStore(), "read-knobs", "pod-1", time.Now().UTC(), ExecutorLoad)},
		WorkloadRuntimeOptions{
			Servers: []WorkloadServer{{Name: "nats-0"}, {Name: "nats-1"}, {Name: "nats-2"}},
			ReadStep: func(ctx context.Context, server StepServer, path string) ([]byte, error) {
				if strings.HasPrefix(path, "/subsz?") {
					return subsz, nil
				}
				return captured(ctx, server, path)
			},
		})
}

func TestTheRecordHoldsTheReplicasThatEachServersJszNames(t *testing.T) {
	t.Parallel()
	w := readKnobWorkload(t, "runs/h-v-memory.yaml")
	captured := w.opts.ReadStep
	w.opts.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		raw, err := captured(ctx, server, path)
		if err != nil || path != jszPagePath(jszPageLimit, 0) {
			return raw, err
		}
		raw = bytes.ReplaceAll(raw, []byte(`"name": "`+server.Name+`"`), []byte(`"name": "nats-0"`))
		if server.Name != "nats-2" {
			return raw, nil
		}
		var page map[string]any
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		stream := page["account_details"].([]any)[0].(map[string]any)["stream_detail"].([]any)[0].(map[string]any)
		group := stream["cluster"].(map[string]any)
		group["replicas"] = group["replicas"].([]any)[:1]
		return workloadRaw(page), nil
	}
	if err := w.collectStep(t.Context(), "stepped", 0, 1, nil, nil); err != nil {
		t.Fatal(err)
	}
	type row struct {
		Name     string    `json:"name"`
		Server   string    `json:"server"`
		Replicas int       `json:"replicas"`
		Read     TimedRead `json:"read"`
	}
	var cluster struct {
		Streams []row `json:"streams"`
	}
	if err := json.Unmarshal(w.sections(map[string]any{"streams": []any{}}).Cluster, &cluster); err != nil {
		t.Fatal(err)
	}
	held := map[string]int{}
	for _, r := range cluster.Streams {
		held[r.Server+"/"+r.Name] = r.Replicas
		i := slices.IndexFunc(w.steps[0].Servers, func(s StepServerReads) bool { return s.Server == r.Server })
		if i < 0 || r.Read.Object == nil || *r.Read.Object != *w.steps[0].Servers[i].JSZPages[0].Object {
			t.Errorf("%s's row of %s cites %s, not the /jsz page of that server that lists it", r.Server, r.Name, workloadRaw(r.Read))
		}
	}
	want := map[string]int{}
	for _, server := range []string{"nats-0", "nats-1", "nats-2"} {
		for _, stream := range []string{"CAPTURE_DIRECT", "ENVOY_NOTIFICATIONS", "CAPTURE_PAGES", "CAPTURE_PUBLISH"} {
			want[server+"/"+stream] = 3
		}
	}
	want["nats-2/CAPTURE_DIRECT"] = 2
	if len(cluster.Streams) != len(want) || !maps.Equal(held, want) {
		t.Errorf("the record's streams hold the replicas %v in %d rows, want %v", held, len(cluster.Streams), want)
	}
}

// A step is marked as including the audit advisories where a server listed a subscriber to them, so
// an audit run whose subscribers are gone does not carry the mark.
func TestAStepIsMarkedAsAnAuditStepByTheSubscribersItRead(t *testing.T) {
	t.Parallel()
	for _, present := range []bool{false, true} {
		w := readKnobWorkload(t, "runs/h-v-api-audit.yaml")
		captured, listed := w.opts.ReadStep, capturedBytes(t, "audit/subsz-ENVOY-after.json")
		w.opts.ReadStep = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
			if present && strings.HasPrefix(path, "/subsz?") {
				return listed, nil
			}
			return captured(ctx, server, path)
		}
		if err := w.collectStep(t.Context(), "audit", 0, 1, nil, nil); err != nil {
			t.Fatal(err)
		}
		if step := w.steps[0]; step.IncludingAuditAdvisories != present || len(step.Failures) != 0 || len(step.Servers[0].AdvisorySubscribers) == 0 {
			t.Errorf("an audit run whose servers list a subscriber: %t. Its step is marked %t, with the failures %+v and the reads %+v", present, step.IncludingAuditAdvisories, step.Failures, step.Servers[0].AdvisorySubscribers)
		}
	}
}

func TestTheRunFilesReadKnobsDelayOneServersStepReads(t *testing.T) {
	t.Parallel()
	type interval struct{ start, end time.Duration }
	const delay, cut = 6 * time.Second, 2 * time.Second
	for _, tc := range []struct {
		name, file string
		delayed    func(path string) interval
	}{
		{"no knob", "runs/h-v-memory.yaml", nil},
		{"reads_skew", "runs/controls/h-v-memory-skew.yaml", func(string) interval { return interval{delay, delay} }},
		{"reads_response_delay", "runs/controls/memory-late-response.yaml", func(path string) interval {
			switch {
			case strings.HasPrefix(path, "/debug/pprof/"), path == "/varz", path == jszPagePath(jszPageLimit, 0):
				return interval{}
			case path == jszPagePath(jszPageLimit, 1):
				return interval{0, delay}
			}
			return interval{delay, delay}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := readKnobWorkload(t, tc.file)
				if err := w.collectStep(t.Context(), "stepped", 0, 1, nil, nil); err != nil {
					t.Fatal(err)
				}
				step := w.steps[0]
				var delayed []string
				for i := range step.Servers {
					server := &step.Servers[i]
					if len(server.Pages) != 2 || !server.Pages[1].IsTerminalPage() {
						t.Fatalf("%s read %d /jsz pages, want its accounts' page and the empty terminal page", server.Server, len(server.Pages))
					}
					reads := stepReads(server)
					late := slices.ContainsFunc(reads, func(read *TimedRead) bool { return read.FinishedAt.After(step.StartedAt) })
					if late {
						delayed = append(delayed, server.Server)
					}
					for _, read := range reads {
						var want interval
						if late && tc.delayed != nil {
							want = tc.delayed(read.Path)
						}
						got := interval{read.StartedAt.Sub(step.StartedAt), read.FinishedAt.Sub(step.StartedAt)}
						if got != want || read.CompletedAt == nil || read.Error != nil || read.Object == nil {
							t.Errorf("%s's %s ran from %s to %s, completed %t and stored %t; want a stored read from %s to %s", server.Server, read.Path,
								got.start, got.end, read.CompletedAt != nil, read.Object != nil, want.start, want.end)
						}
					}
				}
				wantDelayed, wantSpan := 0, 0.0
				if tc.delayed != nil {
					wantDelayed, wantSpan = 1, 6
				}
				if len(delayed) != wantDelayed {
					t.Errorf("the servers with delayed reads are %v, want %d", delayed, wantDelayed)
				}
				if span := step.Collection.SpanS; span == nil || *span != wantSpan {
					t.Errorf("the collection is %s, want a span of %gs", workloadRaw(step.Collection), wantSpan)
				}
				if within := wantDelayed == 0; step.Collection.Within5S != within || (len(step.Failures) == 0) != within {
					t.Errorf("the step marks its reads within 5 seconds %t with failures %+v, want %t", step.Collection.Within5S, step.Failures, within)
				}
			})
		})
		if tc.delayed == nil {
			continue
		}
		t.Run(tc.name+" cut short", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := readKnobWorkload(t, tc.file)
				stopped := errors.New("the run stopped")
				ctx, cancel := context.WithTimeoutCause(t.Context(), cut, stopped)
				defer cancel()
				began := time.Now()
				err := w.collectStep(ctx, "stepped", 0, 1, nil, nil)
				if took := time.Since(began); !errors.Is(err, stopped) || took != cut {
					t.Fatalf("the step ended after %s with %v, want it to end with the run after %s", took, err, cut)
				}
				var incomplete []string
				for _, server := range w.steps[0].Servers {
					reads := stepReads(&server)
					if !slices.ContainsFunc(reads, func(read *TimedRead) bool { return read.CompletedAt == nil }) {
						continue
					}
					incomplete = append(incomplete, server.Server)
					for _, read := range reads {
						before := tc.delayed(read.Path) == interval{}
						if completed, failed := read.CompletedAt != nil, read.Error != nil; completed != before || failed == before {
							t.Errorf("%s's %s completed %t and failed %t, want completed %t", server.Server, read.Path, completed, failed, before)
						}
					}
				}
				if len(incomplete) != 1 {
					t.Errorf("the servers with cut reads are %v, want the delayed one alone", incomplete)
				}
			})
		})
	}
}

func TestPlannedServerOutagesKeepMemoryAndStitchGenerationCPU(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var serving sync.WaitGroup
	defer serving.Wait()
	defer cancel()
	store := newMemoryStore()
	w := &loadWorkload{
		oc:       &ObserverContext{Recorder: startedRecorder(t, store, "server-generations", "pod-1", time.Now().UTC(), ExecutorLoad)},
		children: map[string]*ProcessSpool{}, resources: map[string]*R3Process{}, hz: 100,
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	pid, start, ticks, memory := 41, uint64(100), uint64(100), uint64(1024)
	down := false
	node := &workloadTestNode{dir: t.TempDir(), answer: func(command string) nodeAnswer {
		at = at.Add(time.Second)
		answer := nodeAnswer{Command: command, At: at, PID: pid, Running: true}
		switch command {
		case "kill":
			down = true
		case "restart":
			start++
			ticks = 7
			down = false
		case "read-cgroup":
			memory += 1024
			answer.Cgroup = &CgroupSnapshot{MemoryCurrent: memory}
			if !down {
				ticks += 10
				answer.Proc = &ProcSnapshot{Status: ProcStatus{Pid: pid}, Stat: ProcStat{Pid: pid, StartTime: start, UTime: ticks}}
			}
		}
		if down {
			answer.PID, answer.Running, answer.PlannedDown = 0, false, true
		}
		return answer
	}}
	w.opts.Servers = []WorkloadServer{{Name: "nats-0", ControlDir: node.dir}}
	serving.Go(func() { node.serve(ctx, nil) })
	sample := func() {
		t.Helper()
		if err := w.sampleProcesses(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sample()
	sample()
	before := w.resources["nats-0"]
	cpu, cores := *before.CPUSeconds, *before.EndCPUCores
	cpuAt := before.lastAt
	if err := (workloadNodes{w}).KillServer(ctx, "nats-0"); err != nil {
		t.Fatal(err)
	}
	sample()
	sample()
	during := w.resources["nats-0"]
	if *during.CPUSeconds != cpu || *during.EndCPUCores != cores || !during.lastAt.Equal(cpuAt) || *during.EndMemoryBytes != 5120 {
		t.Fatalf("outage invented a CPU sample or lost container memory: %+v", during)
	}
	if err := (workloadNodes{w}).RestartServer(ctx, "nats-0"); err != nil {
		t.Fatal(err)
	}
	sample()
	after := w.resources["nats-0"]
	if want := 1.37; *after.CPUSeconds != want || after.MemorySource != "cgroup" || *after.EndMemoryBytes != 6144 {
		t.Fatalf("restart CPU=%g memory=%d source=%s, want CPU=%g memory=6144 source=cgroup",
			*after.CPUSeconds, *after.EndMemoryBytes, after.MemorySource, want)
	}
	if len(w.oc.Recorder.eventParts) != 5 {
		t.Errorf("the sampler did not retain all five successful reads: %d parts", len(w.oc.Recorder.eventParts))
	}
}

func TestServerSamplesRejectUnexpectedDeathAndLiveCorruption(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	live := func(at time.Time, pid int, start, ticks uint64) nodeAnswer {
		return nodeAnswer{At: at, PID: pid, Running: true, Cgroup: &CgroupSnapshot{MemoryCurrent: 1024},
			Proc: &ProcSnapshot{Status: ProcStatus{Pid: pid}, Stat: ProcStat{Pid: pid, StartTime: start, UTime: ticks}}}
	}
	for _, tc := range []struct {
		name    string
		edit    func(*nodeAnswer)
		planned bool
	}{
		{"unexpected death", func(a *nodeAnswer) { a.PID, a.Running, a.Proc = 0, false, nil }, false},
		{"live read error", func(a *nodeAnswer) { a.Error = "permission denied reading live stat" }, false},
		{"missing cgroup during planned outage", func(a *nodeAnswer) {
			a.PID, a.Running, a.Proc, a.PlannedDown, a.Cgroup = 0, false, nil, true, nil
		}, true},
		{"same generation CPU reset", func(a *nodeAnswer) { a.Proc.Stat.UTime = 1 }, false},
		{"unplanned generation change", func(a *nodeAnswer) { a.Proc.Stat.StartTime++ }, false},
		{"PID does not match stat", func(a *nodeAnswer) { a.Proc.Stat.Pid++ }, false},
		{"nonincreasing sample time", func(a *nodeAnswer) { a.At = at }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resource := &R3Process{Name: "nats-0", Kind: "nats_server", MemorySource: "cgroup"}
			w := &loadWorkload{hz: 100, resources: map[string]*R3Process{"nats-0": resource}}
			if err := w.observeServerSample("nats-0", live(at, 41, 100, 100)); err != nil {
				t.Fatal(err)
			}
			before := *resource
			w.serverSample("nats-0").restartExpected = tc.planned
			next := live(at.Add(time.Second), 41, 100, 110)
			tc.edit(&next)
			if err := w.observeServerSample("nats-0", next); err == nil {
				t.Error("a corrupt or missing live sample was accepted")
			}
			if !reflect.DeepEqual(*resource, before) {
				t.Errorf("a rejected read changed the last real resources: %+v", resource)
			}
		})
	}
}

func natsContainerAnswer(command string, at time.Time, oomKills uint64) nodeAnswer {
	return nodeAnswer{Command: command, At: at, PID: 41, Running: true,
		Cgroup: &CgroupSnapshot{MemoryCurrent: 9 << 30, MemoryMax: new("10737418240"),
			MemoryEvents: map[string]uint64{"high": 0, "max": 37, "oom": oomKills, "oom_kill": oomKills},
			IOStat:       []IOStatEntry{{Device: "259:2", WBytes: 446124032, WIOs: 103296}},
			IOPressure:   map[string]Pressure{"full": {1.67, 2.57, 1.73, 12836496}}},
		Proc: &ProcSnapshot{Status: ProcStatus{Pid: 41}, Stat: ProcStat{Pid: 41, StartTime: 100, UTime: 10}, GoMemLimit: new("8192MiB")},
		Disk: testDiskLine}
}

func natsContainerWorkload(t *testing.T, ctx context.Context, serving *sync.WaitGroup, answers ...func(command string) nodeAnswer) *loadWorkload {
	t.Helper()
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "nats-container", "pod-1", time.Now().UTC(), ExecutorLoad)},
		children: map[string]*ProcessSpool{}, resources: map[string]*R3Process{}, hz: 100}
	for i, answer := range answers {
		node := &workloadTestNode{dir: t.TempDir(), answer: answer}
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: fmt.Sprintf("nats-%d", i), ControlDir: node.dir})
		serving.Go(func() { node.serve(ctx, nil) })
	}
	return w
}

// A process sample keeps each NATS container's memory.max, memory.events, io.stat, io.pressure, disk
// and GOMEMLIMIT from its node's answer, and a value the node did not read as null, never as a value.
func TestAProcessSampleKeepsEachNATSContainersMemoryDiskAndGoMemLimit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var serving sync.WaitGroup
	defer serving.Wait()
	defer cancel()
	at := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC)
	w := natsContainerWorkload(t, ctx, &serving,
		func(command string) nodeAnswer { return natsContainerAnswer(command, at, 0) },
		func(command string) nodeAnswer {
			a := natsContainerAnswer(command, at, 0)
			a.Cgroup.MemoryMax, a.Cgroup.MemoryEvents, a.Proc.GoMemLimit = nil, nil, nil
			a.Cgroup.IOStat, a.Cgroup.IOPressure, a.Disk = nil, nil, ""
			return a
		})
	if err := w.sampleProcesses(ctx); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"nats-0": `{"read_at":"2026-12-14T07:00:00Z","memory_current":9663676416,"memory_max":"10737418240","memory_events":{"high":0,"max":37,"oom":0,"oom_kill":0},"io_stat":[{"device":"259:2","rbytes":0,"wbytes":446124032,"rios":0,"wios":103296,"dbytes":0,"dios":0}],"io_pressure":{"full":{"avg10":1.67,"avg60":2.57,"avg300":1.73,"total_us":12836496}},"disk":{"device":"nvme1n1","reads":39709,"read_bytes":1802085888,"writes":564228,"writes_merged":1938248,"write_bytes":34812593152,"busy_ms":219818},"gomemlimit":"8192MiB","lost_at":null}`,
		"nats-1": `{"read_at":"2026-12-14T07:00:00Z","memory_current":9663676416,"memory_max":null,"memory_events":null,"io_stat":null,"io_pressure":null,"disk":null,"gomemlimit":null,"lost_at":null}`,
	}
	schema := resultsSchema(t, "#/$defs/process_resources")
	for name, want := range want {
		resource := w.resources[name]
		if got := string(workloadRaw(resource.Container)); got != want {
			t.Errorf("%s's container is %s, want %s", name, got, want)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(resource)))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Errorf("%s's process record %s violates the schema: %v", name, workloadRaw(resource), err)
		}
	}
}

// An OOM kill that a NATS container's memory.events counts fails the sample, as a dead server does,
// naming the container's state, which the record keeps.
func TestANATSOOMKillFailsTheSampleNamingTheContainersState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*nodeAnswer)
		want []string
	}{
		{"with its server", func(a *nodeAnswer) { a.PID, a.Running, a.Proc, a.Error = 0, false, nil, "the server is not running" },
			[]string{"nats-0 was OOM-killed", "memory.current 9663676416", "memory.max 10737418240", "oom=1 oom_kill=1", "GOMEMLIMIT not read", "server running false", "the server is not running"}},
		{"beside its running server", func(*nodeAnswer) {},
			[]string{"nats-0 was OOM-killed", "memory.max 10737418240", "oom_kill=1", "GOMEMLIMIT 8192MiB", "server running true"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			var serving sync.WaitGroup
			defer serving.Wait()
			defer cancel()
			w := natsContainerWorkload(t, ctx, &serving, func(command string) nodeAnswer {
				a := natsContainerAnswer(command, time.Now().UTC(), 1)
				row.edit(&a)
				return a
			})
			err := w.sampleProcesses(ctx)
			for _, want := range row.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the sample fails with %v, want it to name %q", err, want)
				}
			}
			if c := w.resources["nats-0"].Container; c == nil || c.MemoryEvents["oom_kill"] != 1 {
				t.Errorf("the record keeps the container %+v, want its oom_kill 1", c)
			}
		})
	}
}

// A NATS container whose node stops answering is lost: the sample fails naming its last read, which
// the record keeps with the time it was lost. A sample that its caller ends loses no server.
func TestANATSContainerWhoseNodeStopsAnsweringIsLost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	nodeCtx, endNode := context.WithCancel(ctx)
	var serving sync.WaitGroup
	defer serving.Wait()
	defer cancel()
	at := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC)
	w := natsContainerWorkload(t, nodeCtx, &serving, func(command string) nodeAnswer { return natsContainerAnswer(command, at, 0) })
	if err := w.sampleProcesses(ctx); err != nil {
		t.Fatal(err)
	}
	endNode()
	serving.Wait()

	ended, end := context.WithCancel(ctx)
	end()
	if err := w.sampleProcesses(ended); !errors.Is(err, context.Canceled) || w.resources["nats-0"].Container.LostAt != nil {
		t.Errorf("a sample its caller ended: %v, lost at %v; want the caller's end and no lost server", err, w.resources["nats-0"].Container.LostAt)
	}
	w.opts.NodeLostAfter = 200 * time.Millisecond
	err := w.sampleProcesses(ctx)
	for _, want := range []string{"nats-0 is lost", "answered no read-cgroup within 200ms", "read at 2026-12-14T07:00:00Z", "memory.max 10737418240", "oom_kill=0", "GOMEMLIMIT 8192MiB"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the sample fails with %v, want it to name %q", err, want)
		}
	}
	if c := w.resources["nats-0"].Container; c == nil || c.LostAt == nil || c.ReadAt == nil || !c.ReadAt.Equal(at) || c.MemoryMax == nil || c.GoMemLimit == nil {
		t.Errorf("the record keeps the container %+v, want its last read and the time it was lost", c)
	}
}

// A planted kill of a NATS server, through its real node, is neither an OOM kill nor a lost node:
// the samples of its down_for, longer than NodeLostAfter, each get the node's answer at its next
// poll, with the container's memory.events, whose oom_kill the node's own SIGKILL leaves at 0, and
// no GOMEMLIMIT while no server runs; the sample after the restart reads the server's again.
func TestAPlantedKillOfANATSServerIsNeitherAnOOMKillNorALostNode(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"memory.max":     []byte("10737418240\n"),
		"memory.events":  []byte("low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n"),
	})
	node := &NodeSupervisor{Args: []string{"/bin/sh", "-c", "GOMEMLIMIT=8192MiB exec sleep 600"}, CgroupDir: cgroup}
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	controlDir := t.TempDir()
	var serving sync.WaitGroup
	serving.Go(func() { _ = node.serveControl(ctx, controlDir, "", 200*time.Millisecond) })
	defer func() {
		cancel()
		serving.Wait()
		cleanup, end := context.WithTimeout(context.Background(), DefaultNodeGrace+killGrace)
		defer end()
		_, _ = node.Shutdown(cleanup)
	}()
	execed := func() {
		t.Helper()
		testwait.Eventually(t, "the server to exec sleep", func() bool {
			comm, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(node.PID()), "comm"))
			return string(comm) == "sleep\n"
		})
	}
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "planted-kill", "pod-1", time.Now().UTC(), ExecutorLoad)},
		children: map[string]*ProcessSpool{}, resources: map[string]*R3Process{}, hz: 100}
	w.opts.Servers = []WorkloadServer{{Name: "nats-0", ControlDir: controlDir}}
	w.opts.NodeLostAfter = 3 * time.Second
	sample := func(what, gomemlimit string) {
		t.Helper()
		if err := w.sampleProcesses(ctx); err != nil {
			t.Fatalf("%s: the sample fails: %v", what, err)
		}
		c := w.resources["nats-0"].Container
		if c == nil || c.LostAt != nil || c.MemoryEvents["oom_kill"] != 0 || c.MemoryMax == nil || *c.MemoryMax != "10737418240" ||
			(gomemlimit == "") != (c.GoMemLimit == nil) || (c.GoMemLimit != nil && *c.GoMemLimit != gomemlimit) {
			t.Fatalf("%s: the container is %s, want memory.max 10737418240, oom_kill 0, no lost_at and GOMEMLIMIT %q", what, workloadRaw(c), gomemlimit)
		}
	}
	execed()
	sample("before the kill", "8192MiB")
	if err := (workloadNodes{w}).KillServer(ctx, "nats-0"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := workloadSleep(ctx, 1100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		sample("in the down_for", "")
	}
	if err := (workloadNodes{w}).RestartServer(ctx, "nats-0"); err != nil {
		t.Fatal(err)
	}
	execed()
	sample("after the restart", "8192MiB")
}

type timingTestTransport struct{ sleep func(time.Duration) }

func (tr timingTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if delay, _ := time.ParseDuration(req.URL.Query().Get("delay")); delay > 0 {
		tr.sleep(delay)
	}
	if req.URL.Query().Get("status") == "transport_error" {
		return nil, errors.New("the test transport has no HTTP answer")
	}
	status, _ := strconv.Atoi(req.URL.Query().Get("status"))
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: http.NoBody}, nil
}

type timingTestJetStream struct {
	jetstream.JetStream
	sleep    func(time.Duration)
	mu       sync.Mutex
	outcomes map[string][]timingTestOutcome
	sequence uint64
}

type timingTestOutcome struct {
	delay time.Duration
	err   error
}

func (s *timingTestJetStream) Publish(_ context.Context, subject string, _ []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.mu.Lock()
	var outcome timingTestOutcome
	if script := s.outcomes[subject]; len(script) > 0 {
		outcome, s.outcomes[subject] = script[0], script[1:]
	}
	s.mu.Unlock()
	if outcome.delay > 0 {
		s.sleep(outcome.delay)
	}
	if outcome.err != nil {
		return nil, outcome.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sequence++
	return &jetstream.PubAck{Stream: bus.Stream, Sequence: s.sequence}, nil
}

type timingTestCore struct {
	sleep                    func(time.Duration)
	publishDelay, flushDelay time.Duration
	flushErr                 error
}

func (c timingTestCore) Publish(string, []byte) error {
	if c.publishDelay > 0 {
		c.sleep(c.publishDelay)
	}
	return nil
}

func (c timingTestCore) FlushTimeout(time.Duration) error {
	if c.flushDelay > 0 {
		c.sleep(c.flushDelay)
	}
	return c.flushErr
}

func timingTestWorkload(t *testing.T) (*loadWorkload, memoryStore) {
	t.Helper()
	store := newMemoryStore()
	rec := startedRecorder(t, store, "individual-timings", "pod-1", time.Now().UTC(), ExecutorLoad)
	return newLoadWorkload(&ObserverContext{Recorder: rec, WorkDir: t.TempDir()}, WorkloadRuntimeOptions{}), store
}

func timingTestRequest(t *testing.T, w *loadWorkload, transport timingTestTransport, ctx context.Context, path, body string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://listener.invalid"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	setWorkloadIdentity(req.Header, req.URL.Path, "must-not-be-recorded")
	req.Header.Set("X-GitHub-Delivery", "delivery-public-test")
	response, err := (workloadTransport{base: transport, work: w}).RoundTrip(req)
	if response != nil {
		_ = response.Body.Close()
	}
	return err
}

type timingTestLine struct {
	At    time.Time       `json:"at"`
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

func timingTestLines(t *testing.T, store ObjectReader, parts []string) []timingTestLine {
	t.Helper()
	var lines []timingTestLine
	for _, part := range parts {
		data, err := store.ReadObject(context.Background(), part, "")
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		for {
			var line timingTestLine
			if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
	}
	return lines
}

func eventPartLineSchemaError(schema *jsonschema.Schema, line timingTestLine) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(line)))
	if err != nil {
		return err
	}
	return schema.Validate(value)
}

func timingTestPhase(t *testing.T, w *loadWorkload, name string, index int) map[string]any {
	t.Helper()
	scope := answerScope{name, index}
	ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
	started := time.Now().UTC().Add(-time.Second)
	for _, request := range []struct{ path, body string }{
		{"/v1/messages/send", `{"target_session":"s0"}`},
		{"/v1/messages/publish", `{"topic":"notifications.role.holder"}`},
		{"/v1/messages/publish", `{"topic":"notifications.load.topic"}`},
		{"/webhook/github", `{}`},
	} {
		if err := timingTestRequest(t, w, timingTestTransport{}, ctx, request.path, request.body); err != nil {
			t.Fatal(err)
		}
	}
	ended := time.Now().UTC().Add(time.Nanosecond)
	answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, started, ended})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"name": name, "step": index, "started_at": started, "ramp_end_at": started,
		"ended_at": ended, "stream_reads_through_at": ended, "answers": answers, "request_answers": parts}
}

func phaseRecordOf(t *testing.T, phase map[string]any) PhaseRecord {
	t.Helper()
	var record PhaseRecord
	if err := json.Unmarshal(workloadRaw(phase), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func nativeTimingTestPhase(t *testing.T, w *loadWorkload, name string, index int) map[string]any {
	t.Helper()
	refused := errors.New("the test stream refused the publish")
	w.js = &timingTestJetStream{outcomes: map[string][]timingTestOutcome{
		"notifications.load.other.refused": {{err: refused}},
		"notifications.load.recovery":      {{err: refused}},
	}}
	scope := answerScope{name, index}
	ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
	started := time.Now().UTC().Add(-time.Second)
	for _, request := range []struct{ path, body string }{
		{"/v1/messages/send", `{"target_session":"s0"}`},
		{"/v1/messages/publish", `{"topic":"notifications.role.holder"}`},
		{"/webhook/github", `{}`},
	} {
		if err := timingTestRequest(t, w, timingTestTransport{}, ctx, request.path, request.body); err != nil {
			t.Fatal(err)
		}
	}
	payload := json.RawMessage(`{"payload":"must-not-be-recorded"}`)
	if err := w.publishOffered(ctx, "notifications.load.other.acknowledged", payload); err != nil {
		t.Fatal(err)
	}
	if err := w.publishOffered(ctx, "notifications.load.other.refused", payload); !errors.Is(err, refused) {
		t.Fatalf("the refused publish answered %v", err)
	}
	if _, err := (workloadNodes{w}).WaitStreamAccepts(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.publishFlushed(ctx, timingTestCore{}, "notifications.agent.load-flushed", payload); err != nil {
		t.Fatal(err)
	}
	if err := w.publishFlushed(ctx, timingTestCore{flushErr: nats.ErrTimeout}, "notifications.agent.load-unflushed", payload); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the unflushed publish answered %v", err)
	}
	ended := time.Now().UTC().Add(time.Nanosecond)
	answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, started, ended})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"name": name, "step": index, "started_at": started, "ramp_end_at": started,
		"ended_at": ended, "stream_reads_through_at": ended, "answers": answers, "request_answers": parts}
}

func TestTheRunRetainsEachRequestAnswerAndItsOwnTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, store := timingTestWorkload(t)
		transport := timingTestTransport{sleep: time.Sleep}
		scope := answerScope{"one-times", 2}
		ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
		if err := timingTestRequest(t, w, transport, ctx, "/v1/messages/send?delay=7ms", `{"target_session":"preparing"}`); err != nil {
			t.Fatal(err)
		}
		started := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(time.Nanosecond)
		if err := timingTestRequest(t, w, transport, ctx, "/v1/messages/send?delay=11ms", `{"target_session":"ramping"}`); err != nil {
			t.Fatal(err)
		}
		rampEnd := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(time.Nanosecond)
		slow := make(chan error, 1)
		go func() {
			slow <- timingTestRequest(t, w, transport, ctx, "/v1/messages/send?delay=40ms", `{"target_session":"slow"}`)
		}()
		synctest.Wait()
		if err := timingTestRequest(t, w, transport, ctx, "/v1/messages/send?delay=5ms", `{"target_session":"fast"}`); err != nil {
			t.Fatal(err)
		}
		for _, request := range []struct{ path, body string }{
			{"/v1/messages/publish?delay=9ms&status=503", `{"topic":"notifications.role.holder"}`},
			{"/v1/messages/publish?delay=13ms&status=transport_error", `{"topic":"notifications.load.topic"}`},
			{"/webhook/github?delay=17ms&status=202", `{"secret_body":"must-not-be-recorded"}`},
		} {
			err := timingTestRequest(t, w, transport, ctx, request.path, request.body)
			if strings.Contains(request.path, "transport_error") != (err != nil) {
				t.Fatalf("request %s: %v", request.path, err)
			}
		}
		if err := <-slow; err != nil {
			t.Fatal(err)
		}
		for range answerBatchSize {
			if err := timingTestRequest(t, w, transport, ctx, "/v1/messages/publish", `{"topic":"notifications.load.batch"}`); err != nil {
				t.Fatal(err)
			}
		}
		if len(w.answers) >= answerBatchSize || w.answerFile == nil {
			t.Fatalf("raw observations did not spill in bounded batches: %d, %v", len(w.answers), w.answerFile)
		}
		ended := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(2 * time.Nanosecond)
		if err := timingTestRequest(t, w, transport, ctx, "/v1/messages/send?delay=19ms", `{"target_session":"settling"}`); err != nil {
			t.Fatal(err)
		}
		other := context.WithValue(context.Background(), answerScopeKey{}, answerScope{"previous", 1})
		if err := timingTestRequest(t, w, transport, other, "/v1/messages/send?delay=23ms", `{"target_session":"another-phase"}`); err != nil {
			t.Fatal(err)
		}
		answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, rampEnd, ended})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]workloadAnswer{}
		samples := map[string][]float64{}
		statuses := map[string]map[string]int{}
		seen := map[uint64]bool{}
		lines := timingTestLines(t, store, parts.Parts)
		for _, line := range lines {
			var answer workloadAnswer
			if line.Kind != "request_answer" || json.Unmarshal(line.Value, &answer) != nil || seen[answer.RequestID] {
				t.Fatalf("missing identity or repeated observation: %s", line.Value)
			}
			seen[answer.RequestID] = true
			if !line.At.Equal(answer.At) || math.Abs(float64(answer.At.Sub(answer.StartedAt))/float64(time.Millisecond)-answer.MS) > 0.001 {
				t.Fatalf("answer has another observation's time: %+v", answer)
			}
			if strings.Contains(string(line.Value), "must-not-be-recorded") || strings.Contains(string(line.Value), "secret_body") {
				t.Fatalf("request credentials or body were retained: %s", line.Value)
			}
			if answer.SessionID != nil {
				got[*answer.SessionID] = answer
			}
			if answer.Window == "steady" && answer.Phase != nil && *answer.Phase == scope.phase {
				samples[answer.Kind] = append(samples[answer.Kind], answer.MS)
				if statuses[answer.Kind] == nil {
					statuses[answer.Kind] = map[string]int{}
				}
				statuses[answer.Kind][answer.Status]++
			}
		}
		for _, entry := range []struct {
			kind    string
			summary AnswerSummary
		}{{"send_direct", answers.SendDirect}, {"send_role", answers.SendRole}, {"publish", answers.Publish}, {"webhook", answers.Webhook}} {
			if !sameLatency(latencySummary(samples[entry.kind]), entry.summary.LatencySummary) || !maps.Equal(statuses[entry.kind], entry.summary.ByStatus) {
				t.Errorf("%s aggregate is not computed from its written observations: %+v", entry.kind, entry.summary)
			}
		}
		if len(lines) != answerBatchSize+9 || parts.Count != answerBatchSize+8 || answers.SendDirect.Count != 2 ||
			answers.SendRole.ByStatus["503"] != 1 || answers.Publish.ByStatus["transport_error"] != 1 ||
			got["preparing"].Window != "preparation" || got["ramping"].Window != "ramp" || got["settling"].Window != "settle" ||
			got["fast"].MS != 5 || got["slow"].MS != 40 || !got["fast"].At.Before(got["slow"].At) ||
			!got["slow"].StartedAt.Before(got["fast"].At) || *got["another-phase"].Phase != "previous" {
			t.Fatalf("individual identities, boundaries, failures or concurrent answer times were lost: %+v; answers=%+v count=%d/%d", got, answers, len(lines), parts.Count)
		}
		if sent := w.tracker.MeasureSteadyWindow(rampEnd, ended).RoleSendsPerS * ended.Sub(rampEnd).Seconds(); math.Abs(sent-1) > 1e-6 {
			t.Errorf("one role send was answered in the window and %g are counted as offered", sent)
		}
		if len(w.answers) != 0 || w.answerFile != nil {
			t.Fatal("raw observations remain after their parts were written")
		}
		w.phases = append(w.phases, PhaseRecord{PhaseMeasures: PhaseMeasures{Name: scope.phase, Step: &scope.step,
			StartedAt: started, RampEndAt: rampEnd, EndedAt: ended, Answers: &answers, RequestAnswers: &parts}})
		sections := w.sections(nil)
		_, ref, err := w.oc.Recorder.FinalizeAndPublish(ctx, FinalizeConfig{Failed: true, LoadOffered: true, Load: &sections,
			Failures: []FailureRecord{{Kind: "workload", Detail: "the test transport has no HTTP answer"}}})
		if err != nil {
			t.Fatal(err)
		}
		end := storedEnd(t, store, ref.Object)
		summary, err := SummarizeR3(end)
		if err != nil || end.Status != StatusFailed || len(end.EventParts) != len(parts.Parts) || len(summary.Phases) != 1 ||
			summary.Phases[0].RequestAnswers == nil || summary.Phases[0].RequestAnswers.Count != parts.Count ||
			!sameLatency(summary.Phases[0].Answers.SendDirect.LatencySummary, answers.SendDirect.LatencySummary) {
			t.Fatalf("the failed attempt did not retain its timing parts and aggregates: %+v, %v", end, err)
		}
	})
}

// The harness's own publishes reach the same bounded collector and part writer as its HTTP
// requests: each publish call is one row with its own measured time, its own transport's outcome
// and its own window, a refusal too, and none of them is given an HTTP status. R4's publish_ack
// keeps its population, the offered publishes JetStream acknowledged, at those operations' times.
func TestNativePublishesRetainTheirRealOutcomesAndTimes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, store := timingTestWorkload(t)
		refused := errors.New("the test stream refused the publish")
		w.js = &timingTestJetStream{sleep: time.Sleep, outcomes: map[string][]timingTestOutcome{
			"notifications.load.other.preparing": {{delay: 3 * time.Millisecond}},
			"notifications.load.other.ramping":   {{delay: 4 * time.Millisecond}},
			"notifications.load.drive.slow":      {{delay: 40 * time.Millisecond}},
			"notifications.load.other.fast":      {{delay: 5 * time.Millisecond}},
			"notifications.load.other.refused":   {{delay: 9 * time.Millisecond, err: refused}},
			"notifications.load.recovery":        {{2 * time.Millisecond, refused}, {3 * time.Millisecond, refused}, {6 * time.Millisecond, nil}},
			"notifications.load.other.settling":  {{delay: 19 * time.Millisecond}},
			"notifications.load.other.previous":  {{delay: 23 * time.Millisecond}},
			"notifications.load.other.unscoped":  {{delay: 29 * time.Millisecond}},
		}}
		w.oc.Run = &EffectiveRun{}
		hookSubject := bus.KeptRoleSubject("load-hook")
		scope := answerScope{"native-times", 1}
		ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
		payload := json.RawMessage(`{"source_session":"sender","payload":"must-not-be-recorded"}`)
		if err := w.publishOffered(ctx, "notifications.load.other.preparing", payload); err != nil {
			t.Fatal(err)
		}
		started := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(time.Nanosecond)
		if err := w.publishOffered(ctx, "notifications.load.other.ramping", payload); err != nil {
			t.Fatal(err)
		}
		rampEnd := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(time.Nanosecond)
		slow := make(chan error, 1)
		go func() {
			slow <- w.publishStored(ctx, "notifications.load.drive.slow", payload)
		}()
		synctest.Wait()
		if err := w.publishOffered(ctx, "notifications.load.other.fast", payload); err != nil {
			t.Fatal(err)
		}
		if err := w.publishOffered(ctx, "notifications.load.other.refused", payload); !errors.Is(err, refused) {
			t.Fatalf("the refused publish answered %v", err)
		}
		if _, err := (workloadNodes{w}).WaitStreamAccepts(ctx); err != nil {
			t.Fatal(err)
		}
		if err := w.publishFlushed(ctx, timingTestCore{sleep: time.Sleep, publishDelay: time.Millisecond, flushDelay: 10 * time.Millisecond}, "notifications.agent.load-flushed", payload); err != nil {
			t.Fatal(err)
		}
		if err := w.publishFlushed(ctx, timingTestCore{sleep: time.Sleep, flushDelay: 15 * time.Millisecond, flushErr: nats.ErrTimeout}, "notifications.agent.load-unflushed", payload); !errors.Is(err, nats.ErrTimeout) {
			t.Fatalf("the unflushed publish answered %v", err)
		}
		if err := w.publishFlushed(ctx, w.conn, hookSubject, payload); !errors.Is(err, nats.ErrInvalidConnection) {
			t.Fatalf("a core publish with no connection answered %v", err)
		}
		if err := timingTestRequest(t, w, timingTestTransport{sleep: time.Sleep}, ctx, "/v1/messages/publish?delay=17ms&status=503", `{"topic":"notifications.load.topic","source_session":"sender"}`); err != nil {
			t.Fatal(err)
		}
		if err := <-slow; err != nil {
			t.Fatal(err)
		}
		for range answerBatchSize {
			if err := w.publishOffered(ctx, "notifications.load.other.batch", payload); err != nil {
				t.Fatal(err)
			}
		}
		if len(w.answers) >= answerBatchSize || w.answerFile == nil {
			t.Fatalf("native observations did not spill in bounded batches: %d, %v", len(w.answers), w.answerFile)
		}
		ended := time.Now().UTC().Add(time.Nanosecond)
		time.Sleep(2 * time.Nanosecond)
		if err := w.publishOffered(ctx, "notifications.load.other.settling", payload); err != nil {
			t.Fatal(err)
		}
		other := context.WithValue(context.Background(), answerScopeKey{}, answerScope{"previous", 0})
		if err := w.publishStored(other, "notifications.load.other.previous", payload); err != nil {
			t.Fatal(err)
		}
		if err := w.publishStored(context.Background(), "notifications.load.other.unscoped", payload); err != nil {
			t.Fatal(err)
		}
		answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, rampEnd, ended})
		if err != nil {
			t.Fatal(err)
		}
		if len(w.answers) != 0 || w.answerFile != nil {
			t.Fatal("raw observations remain after their parts were written")
		}
		schema := resultsSchema(t, "#/$defs/event_part_line")
		lines := timingTestLines(t, store, parts.Parts)
		native := map[string][]workloadAnswer{}
		seen, sequences := map[uint64]bool{}, map[uint64]bool{}
		samples, statuses := map[string][]float64{}, map[string]map[string]int{}
		acknowledged := 0
		for _, line := range lines {
			var answer workloadAnswer
			if line.Kind != "request_answer" || json.Unmarshal(line.Value, &answer) != nil || answer.RequestID == 0 || seen[answer.RequestID] {
				t.Fatalf("an observation lost its identity or was written twice: %s", line.Value)
			}
			seen[answer.RequestID] = true
			if err := eventPartLineSchemaError(schema, line); err != nil {
				t.Fatalf("a written row violates event_part_line: %v", err)
			}
			if strings.Contains(string(line.Value), "must-not-be-recorded") || strings.Contains(string(line.Value), "recovery_probe") {
				t.Fatalf("a request's credentials or a publish's payload were retained: %s", line.Value)
			}
			if !line.At.Equal(answer.At) || math.Abs(float64(answer.At.Sub(answer.StartedAt))/float64(time.Millisecond)-answer.MS) > 0.001 || !answerOutcomeValid(answer) {
				t.Fatalf("a row has another observation's time or another transport's outcome: %s", line.Value)
			}
			switch answer.Transport {
			case answerHTTP:
				if answer.Kind != "publish" || answer.Status != "503" || answer.Subject != nil || answer.Topic == nil || *answer.Topic != "notifications.load.topic" || answer.MS != 17 {
					t.Fatalf("the HTTP topic publish lost its own answer: %s", line.Value)
				}
			case answerJetStream, answerCore:
				if _, err := strconv.Atoi(answer.Status); err == nil || answer.Status == "transport_error" {
					t.Fatalf("a native publish was given an HTTP outcome: %s", line.Value)
				}
				if answer.Status == answerPubAck {
					acknowledged++
					sequences[*answer.StreamSeq] = true
				}
				native[*answer.Subject] = append(native[*answer.Subject], answer)
			default:
				t.Fatalf("a row names no transport: %s", line.Value)
			}
			if want := map[bool]string{false: "sender"}[answer.Control]; answer.SourceSession != want {
				t.Fatalf("a row lost its sender: %s", line.Value)
			}
			if answer.Control != (answer.Subject != nil && *answer.Subject == "notifications.load.recovery") {
				t.Fatalf("a row does not say whether the harness sent it for control: %s", line.Value)
			}
			if answer.Window == "steady" && !answer.Control && answer.Phase != nil && *answer.Phase == scope.phase {
				samples[answer.Kind] = append(samples[answer.Kind], answer.MS)
				if statuses[answer.Kind] == nil {
					statuses[answer.Kind] = map[string]int{}
				}
				statuses[answer.Kind][answer.Status]++
			}
		}
		if len(lines) != answerBatchSize+15 || parts.Count != answerBatchSize+13 || len(sequences) != acknowledged || acknowledged != answerBatchSize+8 {
			t.Fatalf("native publishes were lost, repeated or share a PubAck: %d lines, count %d, %d PubAcks at %d sequences", len(lines), parts.Count, acknowledged, len(sequences))
		}
		one := func(subject string) workloadAnswer {
			if len(native[subject]) != 1 {
				t.Fatalf("%s has %d rows, want one", subject, len(native[subject]))
			}
			return native[subject][0]
		}
		for _, want := range []struct {
			subject, transport, status, window string
			ms                                 float64
		}{
			{"notifications.load.other.preparing", answerJetStream, answerPubAck, "preparation", 3},
			{"notifications.load.other.ramping", answerJetStream, answerPubAck, "ramp", 4},
			{"notifications.load.drive.slow", answerJetStream, answerPubAck, "steady", 40},
			{"notifications.load.other.fast", answerJetStream, answerPubAck, "steady", 5},
			{"notifications.load.other.refused", answerJetStream, answerPublishError, "steady", 9},
			{"notifications.agent.load-flushed", answerCore, answerFlushed, "steady", 11},
			{"notifications.agent.load-unflushed", answerCore, answerPublishError, "steady", 15},
			{hookSubject, answerCore, answerPublishError, "steady", 0},
			{"notifications.load.other.settling", answerJetStream, answerPubAck, "settle", 19},
		} {
			got := one(want.subject)
			if got.Transport != want.transport || got.Status != want.status || got.Window != want.window || got.MS != want.ms ||
				got.Phase == nil || *got.Phase != scope.phase || got.Step == nil || *got.Step != scope.step {
				t.Errorf("%s: %s %s in %s after %vms, want %s %s in %s after %vms", want.subject,
					got.Transport, got.Status, got.Window, got.MS, want.transport, want.status, want.window, want.ms)
			}
		}
		recovery := native["notifications.load.recovery"]
		if len(recovery) != 3 || recovery[0].Status != answerPublishError || recovery[0].MS != 2 ||
			recovery[1].Status != answerPublishError || recovery[1].MS != 3 || recovery[2].Status != answerPubAck || recovery[2].MS != 6 ||
			recovery[1].StartedAt.Sub(recovery[0].StartedAt) != 50*time.Millisecond || recovery[2].StartedAt.Sub(recovery[1].StartedAt) != 50*time.Millisecond {
			t.Fatalf("each recovery probe was not its own publish with its own outcome and time: %+v", recovery)
		}
		fast, slowest := one("notifications.load.other.fast"), one("notifications.load.drive.slow")
		if !fast.At.Before(slowest.At) || !slowest.StartedAt.Before(fast.At) {
			t.Fatalf("concurrent publishes did not keep their own times: fast %+v, slow %+v", fast, slowest)
		}
		if previous := one("notifications.load.other.previous"); previous.Phase == nil || *previous.Phase != "previous" || previous.MS != 23 {
			t.Fatalf("another step's publish became this step's: %+v", previous)
		}
		if unscoped := one("notifications.load.other.unscoped"); unscoped.Phase != nil || unscoped.Step != nil || unscoped.Window != "outside_phase" || unscoped.MS != 29 {
			t.Fatalf("an unscoped publish was assigned a phase: %+v", unscoped)
		}
		if batch := native["notifications.load.other.batch"]; len(batch) != answerBatchSize {
			t.Fatalf("the spilled publishes were not all written: %d", len(batch))
		}
		for _, entry := range []struct {
			kind    string
			summary AnswerSummary
		}{{"send_direct", answers.SendDirect}, {"send_role", answers.SendRole}, {"publish", answers.Publish}, {"webhook", answers.Webhook}} {
			if !sameLatency(latencySummary(samples[entry.kind]), entry.summary.LatencySummary) || !maps.Equal(statuses[entry.kind], entry.summary.ByStatus) {
				t.Errorf("%s aggregate is not computed from its written observations: %+v", entry.kind, entry.summary)
			}
		}
		wantPublish := map[string]int{answerPubAck: answerBatchSize + 2, answerPublishError: 3, answerFlushed: 1, "503": 1}
		if !maps.Equal(answers.Publish.ByStatus, wantPublish) || answers.Publish.Count != answerBatchSize+7 ||
			answers.Publish.MaxMS == nil || *answers.Publish.MaxMS != 40 || answers.SendDirect.Count != 0 {
			t.Fatalf("the publish aggregate does not keep each transport's own outcome: %+v", answers.Publish)
		}
		wantAcks := append([]time.Duration{5 * time.Millisecond}, make([]time.Duration, answerBatchSize)...)
		if got := w.publishAcks.within(rampEnd, ended); !slices.Equal(got, wantAcks) {
			t.Fatalf("R4's publish_ack population is not the steady window's acknowledged offers and their times: %v", got)
		}
	})
}

type timingTestEnvelope struct {
	envelope listenerwire.Envelope
	sleep    func(time.Duration)
	delay    time.Duration
}

func (e timingTestEnvelope) MarshalJSON() ([]byte, error) {
	e.sleep(e.delay)
	return json.Marshal(e.envelope)
}

func TestOfferedPublishTimingIncludesEnvelopeEncoding(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, store := timingTestWorkload(t)
		const offered, refused, stored = "notifications.load.other.encoded", "notifications.load.other.refused", "notifications.load.drive.stored"
		refusal := errors.New("the test stream refused the encoded publish")
		w.js = &timingTestJetStream{sleep: time.Sleep, outcomes: map[string][]timingTestOutcome{
			offered: {{delay: 7 * time.Millisecond}},
			refused: {{delay: 11 * time.Millisecond, err: refusal}},
			stored:  {{delay: 5 * time.Millisecond}},
		}}
		scope := answerScope{"encoding-times", 0}
		ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
		envelope := timingTestEnvelope{
			envelope: listenerwire.Envelope{EventID: "encoded", Topic: offered, PayloadSummary: "must-not-be-recorded"},
			sleep:    time.Sleep,
			delay:    13 * time.Millisecond,
		}
		started := time.Now()
		if err := w.publishOffered(ctx, offered, envelope); err != nil {
			t.Fatal(err)
		}
		if err := w.publishOffered(ctx, refused, envelope); !errors.Is(err, refusal) {
			t.Fatalf("the refused encoded publish answered %v", err)
		}
		if err := w.publishStored(ctx, stored, workloadRaw(envelope)); err != nil {
			t.Fatal(err)
		}
		answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started.UTC(), started.UTC(), time.Now().UTC().Add(time.Nanosecond)})
		if err != nil {
			t.Fatal(err)
		}
		lines := timingTestLines(t, store, parts.Parts)
		if len(lines) != 3 || parts.Count != 3 {
			t.Fatalf("encoded publishes lost their individual observations: %d lines, %+v", len(lines), parts)
		}
		samples := make([]float64, 0, len(lines))
		statuses := map[string]int{}
		for i, want := range []struct {
			subject, status string
			start, end      time.Duration
		}{
			{offered, answerPubAck, 0, 20 * time.Millisecond},
			{refused, answerPublishError, 20 * time.Millisecond, 44 * time.Millisecond},
			{stored, answerPubAck, 57 * time.Millisecond, 62 * time.Millisecond},
		} {
			var answer workloadAnswer
			if lines[i].Kind != "request_answer" || json.Unmarshal(lines[i].Value, &answer) != nil ||
				answer.Subject == nil || *answer.Subject != want.subject || answer.Status != want.status || !answerOutcomeValid(answer) ||
				!answer.StartedAt.Equal(started.Add(want.start)) || !answer.At.Equal(started.Add(want.end)) ||
				!lines[i].At.Equal(answer.At) || answer.MS != float64(want.end-want.start)/float64(time.Millisecond) || answer.Window != "steady" {
				t.Fatalf("encoding or publishing escaped its real timing boundary: %s", lines[i].Value)
			}
			if strings.Contains(string(lines[i].Value), "must-not-be-recorded") {
				t.Fatalf("an encoded payload was retained: %s", lines[i].Value)
			}
			samples = append(samples, answer.MS)
			statuses[answer.Status]++
		}
		if !sameLatency(answers.Publish.LatencySummary, latencySummary(samples)) || !maps.Equal(answers.Publish.ByStatus, statuses) {
			t.Fatalf("R3's publish aggregate is not computed from its written encoding-inclusive observations: %+v", answers.Publish)
		}
		if len(w.publishAcks) != 1 || w.publishAcks[0].took != 20*time.Millisecond {
			t.Fatalf("R4 lost encoding time or counted a refusal or non-offered publish: %v", w.publishAcks)
		}
	})
}

func TestOfferedPublishTimingExcludesCollectorSpill(t *testing.T) {
	t.Parallel()
	w, store := timingTestWorkload(t)
	w.js = &timingTestJetStream{}
	scope := answerScope{"spill-times", 0}
	ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
	started := time.Now().UTC()
	payload := json.RawMessage(`{"payload":"must-not-be-recorded"}`)
	for range answerBatchSize - 1 {
		if err := w.publishStored(ctx, "notifications.load.drive.batch", payload); err != nil {
			t.Fatal(err)
		}
	}
	w.answerFileMu.Lock()
	release := sync.OnceFunc(w.answerFileMu.Unlock)
	defer release()
	published := make(chan error, 1)
	const subject = "notifications.load.other.spilling"
	go func() { published <- w.publishOffered(ctx, subject, payload) }()
	testwait.Until(t, "the offered publish's observation to fill the collector's spill batch", func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.answers), len(w.answers) == 0
	})
	select {
	case err := <-published:
		t.Fatalf("the offered publish did not wait for the collector's held spill lock: %v", err)
	default:
	}
	releasedAt := time.Now().UTC()
	release()
	if err := testwait.Receive(t, "the offered publish to finish its real spill", published); err != nil {
		t.Fatal(err)
	}
	if w.answerFile == nil {
		t.Fatal("the real collector did not spill the full native batch")
	}
	answers, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, started, time.Now().UTC().Add(time.Nanosecond)})
	if err != nil {
		t.Fatal(err)
	}
	lines := timingTestLines(t, store, parts.Parts)
	if len(lines) != answerBatchSize || parts.Count != answerBatchSize {
		t.Fatalf("the held spill lost observations: %d lines, %+v", len(lines), parts)
	}
	var samples []float64
	offeredRows := 0
	for _, line := range lines {
		var answer workloadAnswer
		if line.Kind != "request_answer" || json.Unmarshal(line.Value, &answer) != nil || !answerOutcomeValid(answer) {
			t.Fatalf("the real spill lost a native observation: %s", line.Value)
		}
		samples = append(samples, answer.MS)
		if answer.Subject != nil && *answer.Subject == subject {
			offeredRows++
			if !answer.At.Before(releasedAt) || !line.At.Equal(answer.At) || len(w.publishAcks) != 1 ||
				answer.MS != float64(w.publishAcks[0].took)/float64(time.Millisecond) ||
				math.Abs(float64(answer.At.Sub(answer.StartedAt))/float64(time.Millisecond)-answer.MS) > 0.001 {
				t.Fatalf("recording or spilling extended the native row or R4 publish_ack: %s; released at %s, publish_ack %v",
					line.Value, releasedAt, w.publishAcks)
			}
		}
	}
	if !sameLatency(answers.Publish.LatencySummary, latencySummary(samples)) ||
		!maps.Equal(answers.Publish.ByStatus, map[string]int{answerPubAck: answerBatchSize}) || len(w.publishAcks) != 1 || offeredRows != 1 {
		t.Fatalf("the spilled observations do not determine R3 and R4's populations: %+v; publish_ack %v", answers.Publish, w.publishAcks)
	}
}

func TestFailedTimingSpillDoesNotLeakIntoAnotherStep(t *testing.T) {
	t.Parallel()
	w, store := timingTestWorkload(t)
	scope := answerScope{"failed-step", 0}
	ctx := context.WithValue(context.Background(), answerScopeKey{}, scope)
	started := time.Now().UTC().Add(-time.Second)
	for range answerBatchSize {
		if err := timingTestRequest(t, w, timingTestTransport{}, ctx, "/v1/messages/send", `{"target_session":"old-step"}`); err != nil {
			t.Fatal(err)
		}
	}
	if w.answerFile == nil {
		t.Fatal("the real collector did not spill its full batch")
	}
	path := w.answerFile.Name()
	if err := w.answerFile.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	w.answerFile = file
	if err := timingTestRequest(t, w, timingTestTransport{}, ctx, "/v1/messages/send", `{"target_session":"partial-old-step"}`); err != nil {
		t.Fatal(err)
	}
	_, parts, err := w.writeAnswers(ctx, &answerWindow{scope, started, started, time.Now().UTC().Add(time.Nanosecond)})
	if err == nil || len(parts.Parts) != 0 || parts.Count != 0 {
		t.Fatalf("the failed final spill was not propagated without claiming uploaded rows: %+v, %v", parts, err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the failed drain left its spill descriptor open: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the failed drain left its partial spill file: %v", err)
	}
	if w.answerFile != nil || len(w.answers) != 0 || w.answerErr != nil {
		t.Fatal("the failed drain left state attached to the next step")
	}
	next := answerScope{"next-step", 1}
	nextCtx := context.WithValue(context.Background(), answerScopeKey{}, next)
	started = time.Now().UTC().Add(-time.Second)
	if err := timingTestRequest(t, w, timingTestTransport{}, nextCtx, "/v1/messages/send?status=503", `{"target_session":"next-step-only"}`); err != nil {
		t.Fatal(err)
	}
	answers, parts, err := w.writeAnswers(nextCtx, &answerWindow{next, started, started, time.Now().UTC().Add(time.Nanosecond)})
	if err != nil {
		t.Fatal(err)
	}
	lines := timingTestLines(t, store, parts.Parts)
	if len(lines) != 1 || parts.Count != 1 || answers.SendDirect.Count != 1 || answers.SendDirect.ByStatus["503"] != 1 {
		t.Fatalf("the next step replayed stale rows or inherited the spill failure: %+v, %+v, %d lines", answers, parts, len(lines))
	}
	var answer workloadAnswer
	if err := json.Unmarshal(lines[0].Value, &answer); err != nil || answer.SessionID == nil || *answer.SessionID != "next-step-only" ||
		answer.Phase == nil || *answer.Phase != next.phase || answer.Step == nil || *answer.Step != next.step {
		t.Fatalf("the next step did not retain only its own observation: %s, %v", lines[0].Value, err)
	}
}

func TestReplayTimingSummariesUseTheWrittenDeliveryObservations(t *testing.T) {
	t.Parallel()
	for _, failSecondPart := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed second part=%t", failSecondPart), func(t *testing.T) {
			t.Parallel()
			w, store := timingTestWorkload(t)
			w.replay = &workloadReplay{Answers: AnswerSummary{ByStatus: map[string]int{}}}
			scope := answerScope{"replay-times", 0}
			started := time.Now().UTC()
			window := &answerWindow{scope, started, started.Add(time.Second), started.Add(3 * time.Second)}
			var deliveries []ReplayDeliveryRecord
			for i := range replayLinesPerPart + 1 {
				at, status := started.Add(2*time.Second), 202
				switch i {
				case 0:
					at = started.Add(-time.Second)
				case 1:
					at = started
				case 2:
					status = 0
				case 3:
					status = 503
				case 4:
					at = window.ended
				}
				deliveries = append(deliveries, ReplayDeliveryRecord{Route: "/webhook/github", Event: "issues",
					DeliveryID: fmt.Sprintf("delivery-%d", i), ScheduledAt: at.Add(-7 * time.Millisecond), SentAt: at, Status: status, LatencyMs: float64(i + 1)})
			}
			if failSecondPart {
				w.oc.Recorder.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
					if object == "events-1.jsonl" {
						return ObjectRef{}, errors.New("the second replay part cannot be stored")
					}
					return store.InsertOnce(ctx, object, contentType, data)
				})
			}
			err := w.recordReplay(context.Background(), ReplayResult{Sent: len(deliveries), Deliveries: deliveries}, window)
			if (err != nil) != failSecondPart {
				t.Fatalf("recordReplay failure=%t: %v", failSecondPart, err)
			}
			if w.answerFile != nil || len(w.answers) != 0 {
				t.Fatal("replay observations were copied into the request spill")
			}
			w.oc.Recorder.Store = store
			answers, parts, err := w.writeAnswers(context.Background(), window)
			if err != nil {
				t.Fatal(err)
			}
			var all, steady, scheduled []float64
			statuses := map[string]int{}
			for _, delivery := range deliveries {
				all = append(all, delivery.LatencyMs)
				if due := delivery.ScheduledAt; !due.Before(window.rampEnd) && due.Before(window.ended) {
					scheduled = append(scheduled, delivery.LatencyMs+7)
				}
				at := delivery.SentAt.Add(time.Duration(delivery.LatencyMs * float64(time.Millisecond)))
				if !at.Before(window.rampEnd) && at.Before(window.ended) {
					steady = append(steady, delivery.LatencyMs)
					status := strconv.Itoa(delivery.Status)
					if delivery.Status == 0 {
						status = "transport_error"
					}
					statuses[status]++
				}
			}
			if !sameLatency(w.replay.Answers.LatencySummary, latencySummary(all)) ||
				!sameLatency(answers.Webhook.LatencySummary, latencySummary(steady)) || !maps.Equal(answers.Webhook.ByStatus, statuses) ||
				answers.Webhook.FromSchedule == nil || !sameLatency(*answers.Webhook.FromSchedule, latencySummary(scheduled)) ||
				parts.Count != len(deliveries) {
				t.Fatalf("all-versus-steady replay timings changed: all=%+v steady=%+v refs=%+v", w.replay.Answers, answers.Webhook, parts)
			}
			lines := timingTestLines(t, store, parts.Parts)
			wantLines := len(deliveries)
			if failSecondPart {
				wantLines = replayLinesPerPart
			}
			if len(lines) != wantLines || len(parts.Parts) != (wantLines+replayLinesPerPart-1)/replayLinesPerPart {
				t.Fatalf("partial replay parts changed: %d lines, %+v", len(lines), parts)
			}
			seen := map[uint64]bool{}
			for _, line := range lines {
				var value struct {
					RequestID uint64 `json:"request_id"`
					Status    *int   `json:"status"`
					Index     int    `json:"index"`
				}
				if line.Kind != "webhook_delivery" || json.Unmarshal(line.Value, &value) != nil || value.RequestID == 0 || seen[value.RequestID] {
					t.Fatalf("a replay was duplicated or lost its identity: %+v", line)
				}
				seen[value.RequestID] = true
				if want := deliveries[value.Index].Status; want == 0 && value.Status != nil || want != 0 && (value.Status == nil || *value.Status != want) {
					t.Fatalf("a replay lost its HTTP or null status: %s", line.Value)
				}
			}
			next, refs, err := w.writeAnswers(context.Background(), nil)
			if err != nil || refs.Count != 0 || len(refs.Parts) != 0 || next.Webhook.Count != 0 {
				t.Fatalf("replay timing state leaked into another drain: %+v, %+v, %v", next, refs, err)
			}
		})
	}
}

func workloadTestServerReady(t testing.TB, server *natsserver.Server) bool {
	end, bounded := testwait.GiveUpAt(t)
	for !server.ReadyForConnections(time.Second) {
		if bounded && !time.Now().Before(end) {
			return false
		}
	}
	return true
}

func registerTestSessionIdentitySource(t *testing.T, name string, source SessionIdentitySource) {
	t.Helper()
	RegisterSessionIdentitySource(name, source)
	t.Cleanup(func() {
		sessionIdentitySources.Lock()
		defer sessionIdentitySources.Unlock()
		sessionIdentitySources.sources = slices.DeleteFunc(sessionIdentitySources.sources, func(s namedSessionIdentitySource) bool { return s.name == name })
	})
}

// A session identity source reads the run before its authorization is written, and each id it
// reserves, its prefix and its number from 1, has a NATS user before the servers start. The pool
// gives each id to one session start alone, and that session registers through real NATS as its own
// user and reconnects as the same user under the same id. An exhausted or undeclared prefix gets no
// id, an id no session took is never registered, and an id no source reserved has no user: the
// workload refuses its connect and NATS refuses its user.
//
//nolint:paralleltest // the source it registers is the process's, and every run prepared beside it would ask that source too.
func TestSessionIdentitySourcesProvisionBeforeNATSStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	w := newLoadWorkload(&ObserverContext{
		Run: run.effective, WorkDir: t.TempDir(),
		Recorder: startedRecorder(t, run.store, "session-identities", "pod-1", time.Now().UTC(), ExecutorLoad),
	}, run.options)
	w.secret = authTestPassword
	authDir := filepath.Join(w.oc.WorkDir, "nats", "auth")
	var asked []*EffectiveRun
	var authAtSource error
	registerTestSessionIdentitySource(t, "test-provision", func(r *EffectiveRun) (map[string]int, error) {
		asked = append(asked, r)
		_, authAtSource = os.Stat(authDir)
		return map[string]int{"reserved": 2, "unused": 1}, nil
	})
	start := w.opts.StartCluster
	w.opts.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		for _, id := range []string{"reserved-00000001", "reserved-00000002", "unused-00000001"} {
			if _, ok := auth.User("session-" + id); !ok {
				return fmt.Errorf("NATS started with no user for %s", id)
			}
		}
		return start(ctx, auth, configs)
	}
	_, err := w.prepareCluster(ctx)
	if w.conn != nil {
		t.Cleanup(w.conn.Close)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != run.effective || !errors.Is(authAtSource, os.ErrNotExist) {
		t.Fatalf("the source was asked %d times, of the run: %t, with the authorization's directory at %v; want once, of the run, before the directory was written",
			len(asked), len(asked) > 0 && asked[0] == run.effective, authAtSource)
	}
	listener := run.rig.listener(t)
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   w.connectSession,
		Listeners: map[string]*listenerclient.Client{"stub": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	spec := func(id string) SessionSpec {
		return SessionSpec{ID: id, Listener: "stub", Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}
	}
	for _, want := range []string{"reserved-00000001", "reserved-00000002"} {
		id, err := w.sessionIdentities.next("reserved")
		if err != nil || id != want {
			t.Fatalf("the pool gave %q (%v), want %s", id, err, want)
		}
		if err := driver.StartSession(ctx, spec(id)); err != nil {
			t.Fatalf("start session %s as its reserved user: %v", id, err)
		}
	}
	if err := driver.ReconnectSession(ctx, "reserved-00000001"); err != nil {
		t.Fatalf("reconnect session reserved-00000001 as its own user: %v", err)
	}
	connz, err := run.server.Connz(&natsserver.ConnzOptions{Username: true})
	if err != nil {
		t.Fatal(err)
	}
	reconnected := 0
	for _, connection := range connz.Conns {
		if connection.Name != sessionConnectionName("reserved-00000001") {
			continue
		}
		reconnected++
		if connection.AuthorizedUser != "session-reserved-00000001" {
			t.Errorf("session reserved-00000001's connection %d is user %q, want session-reserved-00000001", connection.Cid, connection.AuthorizedUser)
		}
	}
	if reconnected == 0 {
		t.Error("NATS holds no open connection of session reserved-00000001 after its reconnect")
	}
	if id, err := w.sessionIdentities.next("reserved"); err == nil || !strings.Contains(err.Error(), `"reserved"`) {
		t.Errorf("the pool gave %q (%v) past the 2 ids its source reserved, want an error naming the prefix", id, err)
	}
	if id, err := w.sessionIdentities.next("undeclared"); err == nil || !strings.Contains(err.Error(), `"undeclared"`) {
		t.Errorf("the pool gave %q (%v) of a prefix no source reserved, want an error naming the prefix", id, err)
	}
	if err := driver.StartSession(ctx, spec("reserved-00000003")); err == nil || !strings.Contains(err.Error(), "no authorization for session reserved-00000003") {
		t.Errorf("a session no source reserved started (%v), want its connect refused for want of a user", err)
	}
	if conn, err := authConnect(run.server.ClientURL(), "session-reserved-00000003"); err == nil {
		conn.Close()
		t.Error("NATS admitted a session user no source reserved")
	} else if !strings.Contains(strings.ToLower(err.Error()), "authorization") {
		t.Errorf("the unreserved user's connect failed with %v, want an authorization violation", err)
	}
	for id, want := range map[string]int{"reserved-00000001": 2, "reserved-00000002": 1, "unused-00000001": 0, "reserved-00000003": 0} {
		if got := len(run.rig.subscribeTimes(id)); got != want {
			t.Errorf("the listener took %d registrations of %s, want %d", got, id, want)
		}
	}
}

// A source's error, a prefix no session id can begin with, a count below 0, a prefix two sources
// reserve, and a reserved id the schedule, a register event or the probe already names are each
// refused, naming the source, before the run writes its authorization or starts NATS.
//
//nolint:paralleltest // the sources it registers are the process's, and a run prepared beside it would be refused for them.
func TestSessionIdentitySourcesRefuseConflictsBeforeWritingAuthorization(t *testing.T) {
	var first, second map[string]int
	var firstErr error
	registerTestSessionIdentitySource(t, "test-first", func(*EffectiveRun) (map[string]int, error) { return first, firstErr })
	registerTestSessionIdentitySource(t, "test-second", func(*EffectiveRun) (map[string]int, error) { return second, nil })
	for _, row := range []struct {
		name          string
		first, second map[string]int
		firstErr      error
		events        []ScheduledEvent
		probe         bool
		want          string
	}{
		{name: "a source's error", firstErr: errors.New("no run file to count"), want: "source test-first: no run file to count"},
		{name: "a prefix that is no single subject token", first: map[string]int{"two.tokens": 1}, want: `source test-first: prefix "two.tokens" cannot begin`},
		{name: "a prefix no session consumer is named after", first: map[string]int{"a/b": 1}, want: `source test-first: prefix "a/b" cannot begin`},
		{name: "an empty prefix", first: map[string]int{"": 1}, want: `source test-first: prefix "" cannot begin`},
		{name: "a count below 0", first: map[string]int{"reserved": -1}, want: `source test-first: prefix "reserved" has count -1`},
		{name: "a prefix two sources reserve", first: map[string]int{"reserved": 1}, second: map[string]int{"reserved": 1},
			want: `sources test-first and test-second both reserve prefix "reserved"`},
		{name: "the schedule's session", first: map[string]int{"load-session": 2}, want: "source test-first reserves load-session-00000001"},
		{name: "a register event's session", first: map[string]int{"load-event": 1},
			events: []ScheduledEvent{{Name: "register", Params: map[string]any{"sessions": 1}}}, want: "source test-first reserves load-event-00000001"},
		{name: "the probe's session", first: map[string]int{"probe": 1}, probe: true, want: "source test-first reserves probe-00000001"},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, second, firstErr = row.first, row.second, row.firstErr
			ctx := testwait.Context(t)
			run := newWorkloadTestRun(ctx, t, row.events)
			if row.probe {
				run.effective.Run.Programs = append(run.effective.Run.Programs, RunProgram{
					Program: programProbe, Generations: []RunGeneration{{InstanceID: "00000001", NATSUser: "probe-00000001"}},
				})
			}
			started := false
			run.options.StartCluster = func(context.Context, AuthClusterSpec, []string) error {
				started = true
				return errors.New("NATS started for a refused reservation")
			}
			dir := t.TempDir()
			w := newLoadWorkload(&ObserverContext{Run: run.effective, WorkDir: dir}, run.options)
			w.secret = authTestPassword
			_, err := w.prepareCluster(ctx)
			if err == nil || !strings.Contains(err.Error(), row.want) || started {
				t.Fatalf("preparation answered %v and started NATS: %t; want a refusal naming %q before NATS starts", err, started, row.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "nats", "auth")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused reservation wrote the authorization: %v", err)
			}
		})
	}
}

// A source registration with no name, no function or a name already registered panics and
// registers nothing.
//
//nolint:paralleltest // it registers a source in the process's registry and counts the sources that registry holds.
func TestASessionIdentitySourceWithNoNameOrATakenNameIsRefused(t *testing.T) {
	source := func(*EffectiveRun) (map[string]int, error) { return nil, nil }
	registerTestSessionIdentitySource(t, "test-taken", source)
	registered := func() int {
		sessionIdentitySources.RLock()
		defer sessionIdentitySources.RUnlock()
		return len(sessionIdentitySources.sources)
	}
	before := registered()
	for name, register := range map[string]func(){
		"no name":      func() { RegisterSessionIdentitySource("", source) },
		"no function":  func() { RegisterSessionIdentitySource("test-refused", nil) },
		"a taken name": func() { RegisterSessionIdentitySource("test-taken", source) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a registration with %s did not panic", name)
				}
			}()
			register()
		}()
	}
	if after := registered(); after != before {
		t.Errorf("the registry holds %d sources after the refused registrations, want %d", after, before)
	}
}

func startedProgramEnv(t *testing.T, program RunProgram, build BuildSpec, watched bool) map[string]string {
	t.Helper()
	observers := []string{ObserverCore}
	if watched {
		observers = append(observers, runTestObserver)
	}
	listener := RunProgram{Program: programListener, MachineID: "machine-0", Generations: []RunGeneration{
		{InstanceID: "listener-0", Address: "127.0.0.1:1", InboxPrefix: "_INBOX.listener-0", NATSUser: "listener-user"}}}
	eff := &EffectiveRun{Executor: ExecutorLoad, Observers: observers, Dispatch: true, Builds: []BuildSpec{build},
		Run: RunFile{ObserverServer: "nats-0", Programs: []RunProgram{listener, program}}}
	rec := startedRecorder(t, newMemoryStore(), "program-env", "pod-1", time.Now().UTC(), ExecutorLoad)
	var started *exec.Cmd
	w := newLoadWorkload(&ObserverContext{Run: eff, Recorder: rec, WorkDir: t.TempDir(), Driver: newLoadDriver(eff)}, WorkloadRuntimeOptions{
		Servers: []WorkloadServer{{Name: "nats-0", ClientPort: 14220}}, HTTP: &http.Client{Timeout: time.Second}, ReadyTimeout: 5 * time.Second,
		Command: func(context.Context, string, ...string) *exec.Cmd {
			started = exec.Command("/bin/sh", "-c", "exit 1")
			return started
		},
	})
	w.secret, w.apiToken, w.webhookSecret = "run-secret", "run-token", "run-webhook-secret"
	w.brokerURL, w.brokerFile, w.dsn = "http://127.0.0.1:2", "/run/broker-bearer", "postgres://run-database"
	generation := program.Generations[0]
	w.auth = AuthClusterSpec{Users: []AuthUserSpec{{Name: generation.NATSUser, MachineID: cmp.Or(program.MachineID, "dispatch")}}}
	if _, err := w.startProgram(t.Context(), program, generation); err == nil || !strings.Contains(err.Error(), "ended before readiness") {
		t.Fatalf("the stand-in for %s: %v, want it started and ended", program.Program, err)
	}
	env := map[string]string{}
	for _, entry := range started.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

// Whatever the driver puts in a program's environment, a run file may not: each setting that a
// started listener, edge listener or Dispatch gets from the driver is one the run-file check
// refuses, for either program, and a run that carries one all the same runs with the driver's value.
// So a value the driver begins to set is refused with no list to add it to.
func TestEverySettingTheDriverGivesAProgramIsItsOwn(t *testing.T) {
	t.Parallel()
	program := func(name, machine string, edge bool) RunProgram {
		return RunProgram{Program: name, MachineID: machine, Edge: edge, Generations: []RunGeneration{
			{InstanceID: name + "-a", Address: "127.0.0.1:1", InboxPrefix: "_INBOX." + name, NATSUser: name + "-user"}}}
	}
	for _, row := range []struct {
		name    string
		program RunProgram
		build   BuildSpec
		only    string
	}{
		{"a listener's observation build", program(programListener, "machine-1", false), BuildSpec{Program: programListener, Tags: []string{observationBuildTag}}, listenerObservationAddrSetting},
		{"a listener before the counters", program(programListener, "machine-1", false), BuildSpec{Program: programListener, BeforeCounters: true}, DefaultRelayLogSetting},
		{"an edge listener", program(programListener, "machine-1", true), BuildSpec{Program: programListener}, "ENVOY_EDGE_PROJECTS"},
		{"Dispatch", program(programDispatch, "", false), BuildSpec{Program: programDispatch}, "DATABASE_URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.build.Settings = map[string]string{"ENVOY_EXAMPLE": "on"}
			env := startedProgramEnv(t, row.program, row.build, true)
			if env["ENVOY_EXAMPLE"] != "on" {
				t.Errorf("the program runs without the build's own setting")
			}
			own := map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": "127.0.0.1:1"}
			for name, value := range env {
				if inherited, ok := os.LookupEnv(name); name == "ENVOY_EXAMPLE" || ok && inherited == value {
					continue
				}
				own[name] = "the run file's"
			}
			if own[row.only] == "" {
				t.Errorf("the driver gave the program %v, want %s among them", slices.Sorted(maps.Keys(own)), row.only)
			}
			for name := range own {
				for build := range 2 {
					rf := runTestFile(t, runTestLoadRun)
					rf.Builds[build].Settings = map[string]string{name: own[name]}
					if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), "setting "+name+" names a resource of the run") {
						t.Errorf("a run file that sets %s's %s: %v, want a refusal naming it", rf.Builds[build].Program, name, err)
					}
				}
			}
			row.build.Settings = maps.Clone(own)
			row.build.Settings["ENVOY_EXAMPLE"] = "on"
			again := startedProgramEnv(t, row.program, row.build, true)
			for name := range own {
				got, set := again[name]
				want, given := env[name]
				if strings.HasPrefix(want, "/") {
					got, want = filepath.Base(got), filepath.Base(want)
				}
				if got != want || set != given {
					t.Errorf("with %s in its settings the program runs with %q (%t), want the driver's %q (%t)", name, got, set, want, given)
				}
			}
		})
	}
}

// The bound of the attempt's end holds the stop of the listeners, which runs after the workload
// cut: two listeners that ignore SIGTERM are killed at the bound, and the end says so.
func TestTheStopOfTheListenersIsInsideTheEndsBound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.options.Build = func(_ context.Context, _ BuildSpec, out string) error {
		return testexec.WriteFile(out, []byte("#!/bin/sh\ntrap '' TERM\nprintf 'instance=%s\\n' \"$ENVOY_INSTANCE_ID\"\nexec sleep 15\n"), 0o755)
	}
	end := run.run(ctx, t, "stubborn-listeners")
	f := end.Finalization
	if took := f.CompletedAt.Sub(*f.WorkloadCutAt); took > 10*time.Second {
		t.Errorf("the end took %s from the workload cut, want its %gs bound and the kills after it", took, f.BoundS)
	}
	if end.Status != StatusIncomplete || !f.TimedOut || !slices.Contains(failureKinds(end.Failures), "finalization_timeout") {
		t.Errorf("status %s, timed out %t, failures %s; want an incomplete end that timed out", end.Status, f.TimedOut, workloadRaw(end.Failures))
	}
	if stored := storedEnd(t, run.store, resultsObject); stored.Status != StatusIncomplete {
		t.Errorf("the stored end reads %s", stored.Status)
	}
}

// Once the workload is cut, no event part waits on storage past the bound of the attempt's end; a
// part written before the cut has its own bound alone.
func TestAnEventPartAfterTheCutKeepsTheEndsDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		memory := newMemoryStore()
		rec := startedRecorder(t, memory, "part-deadline", "pod-1", time.Now().UTC(), ExecutorLoad)
		var deadline time.Time
		rec.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			deadline, _ = ctx.Deadline()
			return memory.InsertOnce(ctx, object, contentType, data)
		})
		w := newLoadWorkload(&ObserverContext{Recorder: rec, FinalizationBound: 20 * time.Second}, WorkloadRuntimeOptions{})
		write := func() time.Time {
			t.Helper()
			if err := w.emit(t.Context(), "progress", map[string]any{}); err != nil {
				t.Fatal(err)
			}
			return deadline
		}
		if got, want := write(), time.Now().Add(answerPartBound); !got.Equal(want) {
			t.Errorf("a part before the cut has the deadline %v, want %v", got, want)
		}
		end := w.cutAt(time.Now())
		if want := time.Now().Add(20 * time.Second); !end.Equal(want) {
			t.Errorf("the end's deadline is %v, want %v", end, want)
		}
		time.Sleep(5 * time.Second)
		if got := write(); !got.Equal(end) {
			t.Errorf("a part 5 s after the cut has the deadline %v, want the end's %v", got, end)
		}
	})
}

// A session whose listener relays nothing until its next registration is still owed its message when
// the load ends. During the settle it registers one plugin heartbeat after its last registration, so
// its message arrives late and not lost; a session whose message arrives by itself registers no
// sooner than it did, and a message that does not come even then is lost.
func TestASettleLetsASessionThatIsOwedAMessageRegisterAsThePluginDoes(t *testing.T) {
	t.Parallel()
	const id, topic, settle = "load-session-00000001", "notifications.agent.load-session-00000001", 2 * time.Minute
	for _, row := range []struct {
		name       string
		registered time.Duration
		arrives    time.Duration
		served     bool
		registers  time.Duration
		ends       time.Duration
		lost       int
	}{
		{name: "the registration brings the message", registered: 30 * time.Second, served: true, registers: 60 * time.Second, ends: 60 * time.Second},
		{name: "the heartbeat was due before the settle", registered: 100 * time.Second, served: true, registers: settleHeartbeatAfter, ends: settleHeartbeatAfter},
		{name: "the message comes by itself", registered: 100 * time.Second, arrives: 5 * time.Second, ends: 5 * time.Second},
		{name: "the message never comes", registered: 30 * time.Second, registers: 60 * time.Second, ends: settle, lost: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, _ := timingTestWorkload(t)
				w.oc.Run = &EffectiveRun{Settle: settle}
				w.lastEvent, w.ledger = &EventContext{}, NewRecipientLedger()
				began := time.Now()
				driver := &ListenerSessions{now: time.Now, sessions: map[string]*listenerSession{}, ledger: &sessionLedger{sessions: map[string]*LedgerSession{}, held: map[string]int{}}}
				arrive := func() {
					driver.mu.Lock()
					defer driver.mu.Unlock()
					driver.frames = append(driver.frames, FrameTranscript{SessionID: id, StreamSeq: 1, StoredAt: began, ReceivedAt: time.Now()})
				}
				answers := answerTransport(func(*http.Request) io.Reader {
					if row.served {
						arrive()
					}
					return strings.NewReader(`{}`)
				})
				sess := &listenerSession{id: id, listener: "machine-0-a", interval: 150 * time.Second, lastRegistered: began.Add(-row.registered), topics: []string{topic},
					client: &listenerclient.Client{URL: "http://listener.invalid", HTTP: &http.Client{Transport: answers}},
					done:   make(chan struct{}), wake: make(chan struct{}, 1), turn: make(chan struct{}, 1)}
				driver.sessions[id] = sess
				spec := SessionSpec{ID: id, Topics: []string{topic}, RegistrationInterval: 100 * time.Second}
				sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{id: spec}}
				w.ledger.PutSession(SessionRecord{SessionID: id, Topics: spec.Topics, State: SessionLive, ValidRow: true, AskedAt: began.Add(-time.Hour), Since: began.Add(-time.Hour)})
				if !w.tracker.recordStored(StoredMessage{StreamSeq: 1, Subject: topic, StoredAt: began}, nil, "") {
					t.Fatal("the tracker took no stored message")
				}
				ctx, stop := context.WithCancel(t.Context())
				go driver.registerEvery(ctx, sess)
				if row.arrives > 0 {
					time.AfterFunc(row.arrives, arrive)
				}

				if err := w.settleDeliveries(t.Context(), sessions, 0); err != nil {
					t.Fatal(err)
				}
				took := time.Since(began)
				synctest.Wait()
				counts := (DeliveryAccounting{}).CountStorageToReceipt(w.tracker.StoredAfter(0), w.ledger, driver.Transcripts())
				if took < row.ends || took > row.ends+200*time.Millisecond || counts.Lost != row.lost || counts.Delivered != 1-row.lost {
					t.Errorf("the settle ended after %s with %d delivered and %d lost, want %d lost after %s", took, counts.Delivered, counts.Lost, row.lost, row.ends)
				}
				var registered []time.Duration
				for _, registration := range driver.Registrations() {
					if !registration.KeepAlive || registration.Status != http.StatusOK {
						t.Errorf("the session registered as %+v, want an accepted keep-alive", registration)
					}
					registered = append(registered, registration.SentAt.Sub(began).Round(time.Second))
				}
				if want := slices.DeleteFunc([]time.Duration{row.registers}, func(d time.Duration) bool { return d == 0 }); !slices.Equal(registered, want) {
					t.Errorf("the session registered %v after the load, want %v", registered, want)
				}
				sess.mu.Lock()
				interval := sess.interval
				sess.mu.Unlock()
				if interval != 150*time.Second {
					t.Errorf("after the settle the session registers every %s, want its own 2m30s", interval)
				}
				stop()
				<-sess.done
			})
		})
	}
}

type answerTransport func(*http.Request) io.Reader

func (body answerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body(req)), Request: req}, nil
}

type lateReader func()

func (wait lateReader) Read([]byte) (int, error) {
	wait()
	return 0, io.EOF
}

// The time of an answer runs to its last byte, not to its header.
func TestAnAnswersTimeRunsToItsLastByte(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, store := timingTestWorkload(t)
		started := time.Now().UTC()
		scope := answerScope{"answers", 0}
		client := &http.Client{Transport: workloadTransport{work: w, base: answerTransport(func(*http.Request) io.Reader {
			return io.MultiReader(strings.NewReader(`{"a":1}`), lateReader(func() { time.Sleep(200 * time.Millisecond) }))
		})}}
		req, err := http.NewRequestWithContext(context.WithValue(t.Context(), answerScopeKey{}, scope), http.MethodPost,
			"http://listener.invalid/v1/messages/send", strings.NewReader(`{"target_session":"s"}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		_, parts, err := w.writeAnswers(t.Context(), &answerWindow{scope, started, started, time.Now().UTC().Add(time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		lines := timingTestLines(t, store, parts.Parts)
		if len(lines) != 1 {
			t.Fatalf("the phase wrote %d answers, want one", len(lines))
		}
		var row struct {
			MS float64 `json:"answer_ms"`
		}
		if err := json.Unmarshal(lines[0].Value, &row); err != nil || row.MS != 200 {
			t.Errorf("the answer took %g ms (%v), want the 200 until its last byte", row.MS, err)
		}
	})
}

// A send whose connection breaks after its 200 header and half its body has no answer: its row is a
// transport error, and its caller gets the error.
func TestARequestWhoseAnswerBreaksOffHasNoAnswer(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Length", "8")
		_, _ = io.WriteString(w, `{"a":`)
		_ = http.NewResponseController(w).Flush()
		if r.URL.Query().Has("broken") {
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, `1} `)
	}))
	defer server.Close()
	w, _ := timingTestWorkload(t)
	started := time.Now().UTC()
	scope := answerScope{"answers", 0}
	client := &http.Client{Transport: workloadTransport{base: server.Client().Transport, work: w}}
	for _, query := range []string{"", "?broken"} {
		req, err := http.NewRequestWithContext(context.WithValue(t.Context(), answerScopeKey{}, scope), http.MethodPost,
			server.URL+"/v1/messages/send"+query, strings.NewReader(`{"target_session":"s"}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(req)
		if broken := query != ""; broken != errors.Is(err, io.ErrUnexpectedEOF) || !broken && err != nil {
			t.Fatalf("the request %q ended with %v, want the break exactly for the broken one", query, err)
		}
		if err == nil {
			if body, err := io.ReadAll(response.Body); err != nil || string(body) != `{"a":1} ` {
				t.Errorf("the caller read %q (%v), want the whole answer", body, err)
			}
			_ = response.Body.Close()
		}
	}
	answers, _, err := w.writeAnswers(t.Context(), &answerWindow{scope, started, started, time.Now().UTC().Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"200": 1, "transport_error": 1}; !maps.Equal(answers.SendDirect.ByStatus, want) {
		t.Errorf("the phase's answers are %v, want %v", answers.SendDirect.ByStatus, want)
	}
}

// The driver offers the profile that the run's record names, as the run's validation resolved it, and
// resolves none again.
func TestTheRunOffersTheProfileThatItsRecordNames(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	recorded := &run.effective.Phases[0].Profiles[0]
	recorded.Axes.RoleSendsPerS.Value += 12.5
	var offered []ResolvedProfile
	schedule := run.options.Schedule
	run.options.Schedule = func(profile ResolvedProfile, seed int64, duration time.Duration) (Schedule, error) {
		offered = append(offered, profile)
		return schedule(profile, seed, duration)
	}
	if end := run.run(ctx, t, "load-recorded-profile"); end.Status != StatusComplete {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}
	if len(offered) != 1 || !reflect.DeepEqual(offered[0], *recorded) {
		t.Errorf("the run offered %s, want the recorded profile once, %s", workloadRaw(offered), workloadRaw(recorded))
	}
}
