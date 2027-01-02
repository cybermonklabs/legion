package live_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/sessionmove/sessionmovetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(casesAtOnce)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Main(m))
}

const (
	casesAtOnce = 64
	noSweep     = "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=24h"
	clientToken = "the-token-of-the-clients"
	refusedHere = "notifications.team.a..b"
	refusals    = `envoy_registrations_refused_total{cause="path_elsewhere"}`
)

const recordSubject = "$KV." + native.TransfersBucket + "."

type stand struct {
	hub      *livetest.Hub
	names    consumernames.Mode
	listener *listenertest.Listener
	signIn   string
	token    string
	log      string

	mu      sync.Mutex
	movers  map[string]*mover
	records map[string][]written
	deleted map[string]time.Time
	created map[string][]time.Time
}

type written struct {
	native.Transfer
	at time.Time
}

func newStand(t *testing.T, names consumernames.Mode, way func(url string) string) *stand {
	t.Helper()
	_, url := testnats.StartConfig(t, "jetstream {}\n"+livetest.Config(t, ""), []string{"-js"}, true)
	return newStandAt(t, url, names, way)
}

func newStandAt(t *testing.T, url string, names consumernames.Mode, way func(url string) string, env ...string) *stand {
	t.Helper()
	s := &stand{hub: livetest.Open(t, url), names: names, movers: map[string]*mover{}, records: map[string][]written{}, deleted: map[string]time.Time{}, created: map[string][]time.Time{}}
	env = append(env, consumernames.ModeEnvVar+"="+string(names), noSweep)
	listenertest.Provision(t, url, env)
	if names == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), s.hub.Admin, bustest.ConnRequester{Conn: s.hub.Admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if way != nil {
		url = way(url)
	}
	s.listener = listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: livetest.Machine, Token: clientToken, Env: env, Unprovisioned: true})
	awaitHealthy(t, s.listener)
	log, err := s.hub.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	s.log = log.Config.Metadata[bus.StreamIDMetadataKey]
	s.follow(t)

	service := httptest.NewServer(http.HandlerFunc(s.serveSignIn))
	t.Cleanup(service.Close)
	s.signIn, s.token = service.URL, filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(s.token, []byte(livetest.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func awaitHealthy(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	testwait.Until(t, "the listener to serve, with its own consumer", func() (string, bool) {
		answer, err := http.Get(listener.URL + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		defer answer.Body.Close()
		var health listenerwire.Health
		if err := json.NewDecoder(answer.Body).Decode(&health); err != nil {
			return err.Error(), false
		}
		return answer.Status + ", " + health.Role, answer.StatusCode == http.StatusOK && health.Role == listenerwire.RoleActive
	})
}

func (s *stand) follow(t *testing.T) {
	t.Helper()
	if _, err := s.hub.JS.AddStream(&nats.StreamConfig{
		Name: "KV_" + native.TransfersBucket, Subjects: []string{recordSubject + ">"}, Storage: nats.MemoryStorage, Replicas: s.copies(t),
		MaxMsgsPerSubject: nats.KeyValueMaxHistory, Metadata: map[string]string{bus.StreamIDMetadataKey: "the-one"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.hub.JS.Subscribe(recordSubject+">", func(m *nats.Msg) {
		if string(m.Data) == livetest.Words {
			return
		}
		record, err := native.DecodeTransfer(m.Data)
		meta, metaErr := m.Metadata()
		if err != nil || metaErr != nil {
			t.Errorf("a record that the command wrote is not readable: %v, %v", err, metaErr)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.records[record.SessionID] = append(s.records[record.SessionID], written{record, meta.Timestamp})
	}, nats.BindStream("KV_"+native.TransfersBucket), nats.OrderedConsumer()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.hub.Admin.Subscribe("$JS.EVENT.ADVISORY.CONSUMER.*."+bus.Stream+".*", func(m *nats.Msg) {
		var advisory struct {
			Consumer string    `json:"consumer"`
			Action   string    `json:"action"`
			Time     time.Time `json:"timestamp"`
		}
		if json.Unmarshal(m.Data, &advisory) != nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		switch advisory.Action {
		case "create":
			s.created[advisory.Consumer] = append(s.created[advisory.Consumer], advisory.Time)
		case "delete":
			s.deleted[advisory.Consumer] = advisory.Time
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.hub.Admin.Flush(); err != nil {
		t.Fatal(err)
	}
}

func (s *stand) copies(t *testing.T) int {
	t.Helper()
	info, err := s.hub.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.Config.Replicas
}

func (s *stand) serveSignIn(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	m := s.movers[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/nats/sessions/"), "/path")]
	s.mu.Unlock()
	if m == nil {
		http.NotFound(w, r)
		return
	}
	m.serveSignIn(w, r)
}

func (s *stand) lastNumber(t *testing.T) (first, last uint64) {
	t.Helper()
	info, err := s.hub.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.FirstSeq, info.State.LastSeq
}

func (s *stand) count(t *testing.T, series string) int {
	t.Helper()
	answer, err := http.Get(s.listener.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		if value, is := strings.CutPrefix(strings.TrimSpace(line), series+" "); is {
			number, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			return int(number)
		}
	}
	return 0
}

type mover struct {
	*livetest.Hub
	*stand
	service *sessionmovetest.SignIn
	servers string
	client  *listenertest.StandIn

	first    sync.Once
	atFirst  func()
	requests int
	cutAt    int
	cutAfter bool
	late     *http.Request
	running  chan *exec.Cmd
}

func (s *stand) mover(t *testing.T, name string) *mover {
	t.Helper()
	m := &mover{
		Hub: s.hub.Of("ses_" + strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return '_'
		}, name)),
		stand: s, servers: s.hub.URL, service: sessionmovetest.NewSignIn(time.Now, 0), running: make(chan *exec.Cmd, 1),
	}
	m.service.Session, m.service.Token, m.service.Words = m.ID, livetest.Token, livetest.Words
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.movers[m.ID] != nil {
		t.Fatalf("two cases have the session %s", m.ID)
	}
	s.movers[m.ID] = m
	return m
}

func (m *mover) serveSignIn(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		m.service.ServeHTTP(w, r)
		return
	}
	m.first.Do(func() {
		if m.atFirst != nil {
			m.atFirst()
		}
	})
	m.service.Lock()
	m.requests++
	isCut, after := m.requests == m.cutAt, m.cutAfter
	m.service.Unlock()
	if !isCut {
		m.service.ServeHTTP(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	m.late = r.Clone(context.Background())
	m.late.Body = io.NopCloser(bytes.NewReader(body))
	if after {
		m.comesLate()
	}
	m.kill()
	panic(http.ErrAbortHandler)
}

func (m *mover) comesLate() *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	m.service.ServeHTTP(answer, m.late)
	return answer
}

func (m *mover) atSignIn(change func()) {
	m.service.Lock()
	defer m.service.Unlock()
	change()
}

func (m *mover) signedInPath() (path string) {
	m.atSignIn(func() { path = m.service.Path })
	return path
}

func (m *mover) kill() {
	_ = (<-m.running).Process.Kill()
}

func (m *mover) stores(t *testing.T, topics ...string) {
	t.Helper()
	m.Put(t, bus.InterestBucket, store.Interest{SessionID: m.ID, MachineID: livetest.Machine, UpdatedAt: 1, Topics: topics})
}

type registered struct {
	status int
	body   string
	listenerwire.SubscribeResponse
}

func (m *mover) registers(t testing.TB, topics ...string) registered {
	t.Helper()
	return m.posts(t, "/v1/interests/subscribe", map[string]any{
		"session_id": m.ID, "self_subscribed": true, "topics": append([]string{}, topics...), "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
}

func (m *mover) unfollows(t testing.TB, topic string) registered {
	t.Helper()
	return m.posts(t, "/v1/interests/unsubscribe", map[string]any{"session_id": m.ID, "topics": []string{topic}})
}

func (m *mover) posts(t testing.TB, path string, body map[string]any) (answered registered) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, m.listener.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+clientToken)
	request.Header.Set("Content-Type", "application/json")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	answered.status, answered.body = answer.StatusCode, string(text)
	if answered.status == http.StatusOK && path == "/v1/interests/subscribe" {
		if err := json.Unmarshal(text, &answered.SubscribeResponse); err != nil {
			t.Fatal(err)
		}
	}
	return answered
}

func (m *mover) isServed(t testing.TB, rule listenertest.Rule, topics ...string) {
	t.Helper()
	m.client = listenertest.StartStandIn(t, m.Admin, m.ID, rule)
	if answer := m.registers(t, topics...); answer.status != http.StatusOK {
		t.Fatalf("the registration of %s answered %d %s", m.ID, answer.status, answer.body)
	}
}

func (r registered) elsewhere() bool {
	return r.status == http.StatusServiceUnavailable && strings.Contains(r.body, `"path_elsewhere"`)
}

func (m *mover) awaitRefused(t testing.TB, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		answer := m.registers(t, m.Follows)
		return answer.body, answer.elsewhere()
	})
}

func (m *mover) isRefused(t testing.TB, when string) {
	t.Helper()
	if answer := m.registers(t, m.Follows); !answer.elsewhere() {
		t.Errorf("%s the registration of %s answered %d %s, want 503 path_elsewhere", when, m.ID, answer.status, answer.body)
	}
}

func (m *mover) hasTheListenerAsk(t testing.TB) {
	t.Helper()
	if answer := m.registers(t, m.Follows, m.Follows+".too"); !answer.elsewhere() {
		t.Errorf("the registration that has the listener ask who serves %s answered %d %s, want 503 path_elsewhere", m.ID, answer.status, answer.body)
	}
}

func (m *mover) mail(t testing.TB, topic, text string) uint64 {
	t.Helper()
	eventID := "evt-" + id.New()
	raw, err := json.Marshal(contracts.Envelope{
		EventID: eventID, Source: "example", SourceEventID: eventID, Topic: topic, DedupeKey: eventID, IssuedAt: contracts.NowMillis(),
		PayloadSummary: text, Payload: livetest.Words + " " + text, TraceID: eventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := m.JS.Publish(topic, raw)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Sequence
}

func (m *mover) hears(t testing.TB, text string) {
	t.Helper()
	for !strings.Contains(string(m.client.Next(t).Msg.Data), text) {
	}
}

func (m *mover) consumer(t testing.TB) *nats.ConsumerInfo {
	t.Helper()
	var found *nats.ConsumerInfo
	for info := range m.JS.Consumers(bus.Stream, nats.Context(testwait.Context(t))) {
		if info.Config.Durable != "" && slices.Contains(info.Config.FilterSubjects, m.Follows) {
			if found != nil && found.Name != info.Name {
				t.Errorf("%s has two consumers, %s and %s", m.ID, found.Name, info.Name)
			}
			found = info
		}
	}
	return found
}

func (m *mover) awaitConfirmed(t testing.TB, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to have confirmed message %d", m.ID, seq), func() (string, bool) {
		info := m.consumer(t)
		if info == nil {
			return "it has no consumer", false
		}
		return fmt.Sprintf("confirmed %d, %d wait", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= seq
	})
}

func (m *mover) writes() []written {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records[m.ID])
}

func (m *mover) awaitClosed(t testing.TB) []written {
	t.Helper()
	return testwait.Until(t, "the write that closes the move to be heard", func() ([]written, bool) {
		writes := m.writes()
		return writes, len(writes) > 0 && writes[len(writes)-1].State == native.TransferClosed
	})
}

func (m *mover) awaitPermission(t testing.TB) {
	t.Helper()
	testwait.Until(t, "the command to permit the delete", func() (int, bool) {
		writes := m.writes()
		return len(writes), len(writes) > 0 && writes[len(writes)-1].Delete
	})
}

func (m *mover) record(t testing.TB) (native.Transfer, uint64) {
	t.Helper()
	atItsLeader, err := m.JS.GetLastMsg("KV_"+native.TransfersBucket, recordSubject+m.ID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := native.DecodeTransfer(atItsLeader.Data)
	if err != nil {
		t.Fatal(err)
	}
	return record, atItsLeader.Sequence
}

type moveRun struct {
	mover       *mover
	command     *exec.Cmd
	out, errout bytes.Buffer
}

func (m *mover) start(t testing.TB, args ...string) *moveRun {
	t.Helper()
	return m.starts(t, "move", append([]string{"--to", "native"}, args...)...)
}

func (m *mover) starts(t testing.TB, action string, args ...string) *moveRun {
	t.Helper()
	r := &moveRun{mover: m, command: exec.CommandContext(testwait.Context(t), cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../../../cmd/envoy-admin"}), append([]string{
		"session", action, m.ID, "--servers", m.servers, "--sign-in-url", m.stand.signIn, "--token-file", m.token,
	}, args...)...)}
	r.command.Stdout, r.command.Stderr = &r.out, &r.errout
	r.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := r.command.Start(); err != nil {
		t.Fatal(err)
	}
	m.running <- r.command
	return r
}

var (
	anID  = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	aTime = regexp.MustCompile(`\b(\d{4}-\d\d-\d\dT)?\d\d:\d\d:\d\dZ`)
)

func (r *moveRun) end(t testing.TB) (result string, code int) {
	t.Helper()
	_ = r.command.Wait()
	select {
	case <-r.mover.running:
	default:
	}
	if both := r.out.String() + r.errout.String(); strings.Contains(both, livetest.Words) {
		t.Errorf("the output holds the text of a message:\n%s", both)
	}
	return aTime.ReplaceAllString(anID.ReplaceAllString(r.out.String(), "ID"), "TIME"), r.command.ProcessState.ExitCode()
}

func (m *mover) moves(t testing.TB, args ...string) string {
	t.Helper()
	r := m.start(t, args...)
	result, code := r.end(t)
	if code != sessionmove.ExitDone || !strings.HasPrefix(result, "handed over: native serves "+m.ID+" ") {
		t.Fatalf("the move ended with %d and\n%s\nstderr:\n%s", code, result, r.errout.String())
	}
	return r.errout.String()
}
