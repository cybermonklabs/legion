package outbox

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const (
	onceProject = "TT"

	brokerAudience   = "https://secrets.example"
	exchangeAudience = "https://secrets.example/exchange"
	hubAudience      = "envoy-nats"
	listenerAudience = "https://listener.example"

	workerAccount      = "system:serviceaccount:example-ns:example-worker"
	daemonAccount      = "system:serviceaccount:example-ns:example-daemon"
	roleServiceAccount = "system:serviceaccount:example-ns:example-role-service"
	listenerAccount    = "system:serviceaccount:example-ns:example-listener"
	dispatchAccount    = "system:serviceaccount:example-ns:example-dispatch"

	listenerMachine = "example-hub"
	dispatchMachine = "example-dispatch"
)

// oncePrograms are the built auth service, role service and listener on one NATS server. They run until
// whole ends, also one that a row of it started again.
type oncePrograms struct {
	whole       *testing.T
	dir         string
	issuer      *oidctest.Issuer
	key         *oidctest.Key
	http        *http.Client
	hub         string
	stream      *envoybustest.Client
	broker      string
	roleService *cmdtest.Process
	listener    *listenertest.Listener

	sessions, databases, issues int
}

func startOncePrograms(t *testing.T) *oncePrograms {
	t.Helper()
	p := &oncePrograms{whole: t, dir: t.TempDir(), issuer: oidctest.New(t), http: &http.Client{Transport: &http.Transport{}}}
	t.Cleanup(p.http.CloseIdleConnections)
	p.key = p.issuer.PublishKey(t, "cluster-key")
	keys := testnats.NewCalloutKeys(t)
	seed, admin := testnats.User(t)
	p.hub = testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}})
	conn, err := testnats.ConnectSeed(t, p.hub, seed)
	noError(t, "connect the stream's administrator", err)
	defer conn.Close()
	noError(t, "make the stream", bustest.Provision(conn, 1))
	jetStream, err := conn.JetStream(testnats.MaxWait(t))
	noError(t, "open JetStream", err)
	noError(t, "make the private projects' bucket", bustest.ProvisionPrivateProjects(jetStream, 1))
	p.stream, err = envoybustest.Connect([]string{p.hub}, envoybustest.WithEnvironment(onlySetting(natscred.NkeySeedEnvVar, seed)))
	noError(t, "connect the stream's administrator as a client of it", err)
	t.Cleanup(func() { bustest.Close(t, p.stream) })
	p.startAuthService(t, keys)
	p.listPrivateProjects(t)
	p.startRoleService(t)
	p.startListener(t)
	return p
}

func noError(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func onceProgram(t *testing.T, name, directory string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Target: "../../../cmd/" + directory})
}

func showWhenFailed(t *testing.T, name string, process *cmdtest.Process) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s logged:\n%s", name, process.Output.String())
		}
	})
}

func (p *oncePrograms) startAuthService(t *testing.T, keys testnats.CalloutKeys) {
	t.Helper()
	noError(t, "write the auth service's seeds", keys.WriteSeeds(p.dir))
	secrets := filepath.Join(p.dir, "secrets.json")
	noError(t, "write the auth service's empty secrets", os.WriteFile(secrets, []byte(`{"secrets":[]}`), 0o600))
	command := exec.Command(onceProgram(t, "broker", "cipherd"))
	command.Env = []string{
		"BROKER_DATABASE_URL=" + testpg.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_DRAIN_SECONDS=0",
		"BROKER_SIGNIN=off",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_SECRETS_PREFIX=example/",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets,
		"BROKER_K8S_OIDC_ISSUER=" + p.issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + brokerAudience,
		"BROKER_API_ACCOUNTS=listener=" + listenerAccount,
		"BROKER_SERVICE_LOGINS=legion-daemon=" + daemonAccount,
		"BROKER_POD_REGISTRARS=" + daemonAccount + "=" + workerAccount,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS=" + strings.Join([]string{
			daemonAccount + "=" + onceProject + "=ada@example.com=legion-daemon:" + onceProject,
			workerAccount + "=" + onceProject + "=ada@example.com",
		}, " "),
		"BROKER_NATS_URLS=" + p.hub,
		"BROKER_NATS_K8S_AUDIENCE=" + hubAudience,
		"BROKER_NATS_SEED_FILE=" + filepath.Join(p.dir, "service.seed"),
		"BROKER_NATS_ISSUER_SEED_FILE=" + filepath.Join(p.dir, "issuer.seed"),
		"BROKER_NATS_XKEY_SEED_FILE=" + filepath.Join(p.dir, "xkey.seed"),
		"BROKER_NATS_SERVICES=" + strings.Join([]string{
			"role-service/-/*=" + roleServiceAccount,
			"listener/" + listenerMachine + "/*=" + listenerAccount,
			"dispatch/" + dispatchMachine + "/*=" + dispatchAccount,
		}, " "),
		"BROKER_NATS_LEGION_PROJECTS=" + onceProject,
		"BROKER_NATS_LISTENER_MACHINE_IDS=" + listenerMachine + " " + dispatchMachine,
	}
	process := cmdtest.Start(t, "the auth service", command)
	showWhenFailed(t, "the auth service", process)
	process.WaitForOutput(t, "broker listening", "broker: the NATS auth service is answering")
	for line := range strings.Lines(process.Output.Lines("broker listening")) {
		var record struct{ Message, Addr string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "broker listening" {
			p.broker = "http://" + record.Addr
		}
	}
	if p.broker == "" {
		t.Fatal("the auth service names no address")
	}
}

func (p *oncePrograms) startRoleService(t *testing.T) {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(1)
	noError(t, "find a port for the role service", err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	command := exec.Command(onceProgram(t, "envoy-role-service", "role-service"))
	command.Env = []string{
		"NATS_URLS=" + p.hub,
		natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, roleServiceAccount, hubAudience, ""),
		"ENVOY_ROLE_LISTEN_ADDR=" + address,
	}
	p.roleService = cmdtest.Start(p.whole, "the role service", command)
	showWhenFailed(p.whole, "the role service", p.roleService)
	p.awaitReady(t, "the role service", "http://"+address)
}

// withoutRoleService stops the role service, and starts one again when do has ended.
func (p *oncePrograms) withoutRoleService(t *testing.T, do func()) {
	t.Helper()
	p.roleService.Terminate(t)
	p.roleService.WaitExit(t, "SIGTERM")
	defer p.startRoleService(t)
	do()
}

func (p *oncePrograms) startListener(t *testing.T) {
	t.Helper()
	p.listener = listenertest.Start(t, listenertest.Options{
		Binary: onceProgram(t, "envoy-listener", "listener"), NATSURL: p.hub, MachineID: listenerMachine, PublicURL: true, Unprovisioned: true,
		Env: []string{
			natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, listenerAccount, hubAudience, ""),
			"ENVOY_AGENT_SECRETS_URL=" + p.broker,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + p.tokenFile(t, listenerAccount, brokerAudience, ""),
			"ENVOY_OIDC_ISSUER=" + p.issuer.URL(),
			"ENVOY_OIDC_AUDIENCE=" + listenerAudience,
			"ENVOY_OIDC_ACCOUNTS=" + dispatchAccount,
			"ENVOY_DISPATCH_PRINCIPAL=" + dispatchAccount,
		},
	})
	showWhenFailed(t, "the listener", p.listener.Process)
	p.listener.WaitForOutput(t, `"msg":"role pass subscribed"`)
	p.awaitReady(t, "the listener", p.listener.URL)
}

func (p *oncePrograms) awaitReady(t *testing.T, name, base string) {
	t.Helper()
	testwait.Until(t, name+" to be ready", func() (string, bool) {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/readyz", nil)
		noError(t, "ask whether "+name+" is ready", err)
		status, body, err := answerOf(p.http, request)
		return fmt.Sprintf("%d %s %v", status, body, err), status == http.StatusOK
	})
}

// listPrivateProjects writes the list that the listener reads before it says which session may see a
// role's message, as a Dispatch process does.
func (p *oncePrograms) listPrivateProjects(t *testing.T) {
	t.Helper()
	writer, err := bus.ConnectPrivateProjects([]string{p.hub}, bus.WithEnvironment(serviceEnvironment(p.tokenFile(t, dispatchAccount, hubAudience, ""))))
	noError(t, "connect the private projects' writer", err)
	defer writer.Close()
	_, err = writer.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: 1, NewestState: "committed"}}, nil
	})
	noError(t, "write the private projects", err)
}

// mint is an account's token. pod names the pod that the token is bound to, and is empty for none.
func (p *oncePrograms) mint(t *testing.T, account, audience, pod string) string {
	t.Helper()
	claims, now := p.issuer.Claims(account, audience), time.Now()
	claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(30*time.Minute).Unix()
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return p.issuer.Mint(t, p.key, claims)
}

func (p *oncePrograms) tokenFile(t *testing.T, account, audience, pod string) string {
	t.Helper()
	path := filepath.Join(p.dir, "token-"+id.New())
	noError(t, "write a token", os.WriteFile(path, []byte(p.mint(t, account, audience, pod)), 0o600))
	return path
}

func serviceEnvironment(tokenFile string) func(string) (string, bool) {
	return onlySetting(natscred.ServiceTokenFileEnvVar, tokenFile)
}

func onlySetting(set, value string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name != set {
			return "", false
		}
		return value, true
	}
}

func answerOf(client *http.Client, request *http.Request) (int, []byte, error) {
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

// onceSession is a session as its program is one: it signs in at the auth service, registers with the
// listener and is relayed its messages by it. known is each dedupe_key that it was sent.
type onceSession struct {
	id     string
	broker *cipherclient.Client
	http   *http.Client
	frames chan contracts.Envelope
	known  map[string]bool
}

func (p *oncePrograms) newSession(t *testing.T, capabilities ...string) *onceSession {
	t.Helper()
	p.sessions++
	sessionID := "ses_once_" + strconv.Itoa(p.sessions)
	pod := "pod-of-" + sessionID
	registration, err := json.Marshal(map[string]string{"pod_token": p.mint(t, workerAccount, brokerAudience, pod), "session": sessionID})
	noError(t, "encode the pod's registration", err)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, p.broker+"/v1/oauth/exchange/pod-sessions", bytes.NewReader(registration))
	noError(t, "make the pod's registration", err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.mint(t, daemonAccount, brokerAudience, ""))
	if status, body, err := answerOf(p.http, request); err != nil || status != http.StatusOK {
		t.Fatalf("register the pod of %s: %d %s %v", sessionID, status, body, err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	noError(t, "make the session's key", err)
	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(p.broker), Key: key, Session: sessionID, HTTP: p.http,
		Subject: cipherclient.NewProjectedToken(p.tokenFile(t, workerAccount, exchangeAudience, pod)),
	})
	noError(t, "make the session's client of the auth service", err)
	s := &onceSession{
		id: sessionID, broker: broker, frames: make(chan contracts.Envelope, 64), known: map[string]bool{},
		http: &http.Client{Transport: cipherclient.NewDPoPTransport(key, p.http.Transport)},
	}
	credential, _ := natscred.Session(broker)
	conn, err := natsgo.Connect(p.hub, credential, natsgo.NoReconnect(), natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
	noError(t, "connect "+sessionID, err)
	t.Cleanup(conn.Close)
	_, err = conn.Subscribe(bus.DeliverSubject(sessionID), func(message *natsgo.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "" {
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Errorf("%s was relayed %s: %v", sessionID, message.Data, err)
			}
			s.frames <- item
		}
		_ = message.Respond([]byte(bus.RelayReplyDone))
	})
	noError(t, "subscribe "+sessionID, err)
	noError(t, "flush the subscription of "+sessionID, conn.FlushWithContext(testwait.Context(t)))
	if len(capabilities) == 0 {
		capabilities = []string{"aside", "btw", "steer"}
	}
	p.post(t, s, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: sessionID, Topics: []string{}, Capabilities: capabilities, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	return s
}

// takeRole gives s the role, and returns once the listener has handed over what it kept for the role. The
// listener answers the claim before that, and writes to the lane's cursor how far it came.
func (p *oncePrograms) takeRole(t *testing.T, s *onceSession, role string) {
	t.Helper()
	p.post(t, s, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: s.id, Role: role})
	kept := keptLane(t, p.stream, role)
	if len(kept) == 0 {
		return
	}
	testwait.Until(t, "the listener to hand over what it kept for "+role, func() (envoybustest.KeptRoleCursor, bool) {
		stored, err := p.stream.ReadKeptRoleCursor(testwait.Context(t), role)
		noError(t, "read how far the listener came", err)
		return stored.Cursor, stored.Cursor.Kept >= kept[len(kept)-1].Sequence
	})
}

// leave ends s as its program's exit does, and with it each claim that s has on a role.
func (p *oncePrograms) leave(t *testing.T, s *onceSession) {
	t.Helper()
	p.call(t, s, http.MethodDelete, "/v1/sessions/"+s.id, nil)
}

func (p *oncePrograms) post(t *testing.T, s *onceSession, path string, body any) []byte {
	t.Helper()
	data, err := json.Marshal(body)
	noError(t, "encode a request to "+path, err)
	return p.call(t, s, http.MethodPost, path, data)
}

// call sends data to the listener as s, or as Dispatch where s is nil, and answers the 2xx's body.
func (p *oncePrograms) call(t *testing.T, s *onceSession, method, path string, data []byte) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.listener.URL+path, bytes.NewReader(data))
	noError(t, "make a request to "+path, err)
	request.Header.Set("Content-Type", "application/json")
	client, authorization := p.http, "Bearer "+p.mint(t, dispatchAccount, listenerAudience, "")
	if s != nil {
		token, err := s.broker.Token(testwait.Context(t))
		noError(t, "read the token of "+s.id, err)
		client, authorization = s.http, "DPoP "+token.AccessToken
	}
	request.Header.Set("Authorization", authorization)
	status, answer, err := answerOf(client, request)
	if err != nil || status/100 != 2 {
		t.Fatalf("%s %s: %d %s %v", method, path, status, answer, err)
	}
	return answer
}

// shown is each message that s has shown since the last call. A session's program drops a frame whose
// dedupe_key it knows, so shown does too. The last message is the test's own: s has been sent all that
// the stream held for it once that one arrives.
func (p *oncePrograms) shown(t *testing.T, s *onceSession) []contracts.Envelope {
	t.Helper()
	last := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "the last message"}, contracts.LegacyAgentSubject(s.id), "once."+id.New())
	noError(t, "store the last message for "+s.id, p.stream.PublishStoredAs(testwait.Context(t), last.Topic, last, last.DedupeKey))
	var items []contracts.Envelope
	for {
		item := testwait.Receive(t, s.id+" to be sent what the stream holds for it", s.frames)
		if item.EventID == last.EventID {
			return items
		}
		if !s.known[item.DedupeKey] {
			items = append(items, item)
		}
		s.known[item.DedupeKey] = true
	}
}

// store puts data on the stream as it is.
func (p *oncePrograms) store(t *testing.T, subject, msgID, data string) {
	t.Helper()
	message := natsgo.NewMsg(subject)
	message.Data = []byte(data)
	message.Header.Set(natsgo.MsgIdHdr, msgID)
	_, err := p.stream.JS().PublishMsg(message)
	noError(t, "store a message on "+subject, err)
}

// expire does what the listener does when the time of a kept message ends with no holder: it tells
// Dispatch, and moves the lane's cursor past the message, which no later holder then gets.
func (p *oncePrograms) expire(t *testing.T, role string, held envoybustest.StoredMessage) {
	t.Helper()
	expire(t, p.stream, role, held)
	p.store(t, envoybustest.KeptRoleCursorSubject(role), "once."+id.New(), fmt.Sprintf(`{"kept":%d}`, held.Sequence))
}
