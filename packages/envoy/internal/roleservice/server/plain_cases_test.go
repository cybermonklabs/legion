package server_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	brokerAudience   = "https://secrets.example"
	exchangeAudience = "https://secrets.example/exchange"
	hubAudience      = "envoy-nats"
	listenerAudience = "https://listener.example"

	openProject    = "INFRA"
	privateProject = "PRIV"

	launcherAccount      = "system:serviceaccount:example-ns:example-launcher"
	openWorkerAccount    = "system:serviceaccount:example-ns:example-open-worker"
	privateWorkerAccount = "system:serviceaccount:example-ns:example-private-worker"
	escapedWorkerAccount = "system:serviceaccount:example-ns:example-escaped-worker"
	roleServiceAccount   = "system:serviceaccount:example-ns:example-role-service"
	listenerAccount      = "system:serviceaccount:example-ns:example-listener"
	secondAccount        = "system:serviceaccount:example-ns:example-second-listener"
	dispatchAccount      = "system:serviceaccount:example-ns:example-dispatch"
	operatorAccount      = "system:serviceaccount:example-ns:example-operator"
	roleMoveAccount      = "system:serviceaccount:example-ns:example-role-move"
	besideAccount        = "system:serviceaccount:example-ns:example-dispatch-listener"
	daemonAccount        = "system:serviceaccount:example-ns:example-daemon"

	listenerMachine  = "example-hub"
	secondMachine    = "example-hub-2"
	dispatchIdentity = "example-dispatch"
	daemonIdentity   = "infra"

	commentID = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"

	servedRole = "legion-infra-infra-9000-reviewer"
)

type programs struct {
	dir        string
	cluster    *testnats.Cluster
	all        rolestoretest.Servers
	issuer     *oidctest.Issuer
	key        *oidctest.Key
	http       *http.Client
	hub        string
	hubKeys    testnats.CalloutKeys
	servers    []*testnats.Server
	admin      *nats.Conn
	adminSeed  string
	copies     int
	stream     nats.JetStreamContext
	broker     string
	service    *cmdtest.Process
	serviceURL string
	listener   *listenertest.Listener
	roles      int
	port       int
	canStop    bool
	reconnects bool
	secondHub  string

	open, private    *session
	dispatch, daemon sender
}

const hubServers = 3

func startPrograms(t *testing.T) *programs {
	t.Helper()
	return startProgramsOn(t, 1, firstServer)
}

// startProgramsOn starts the programs on a hub whose stores have that many copies. hub makes the addresses that
// each program gets out of those of the servers.
func startProgramsOn(t *testing.T, copies int, hub func(servers []string) string) *programs {
	t.Helper()
	p := startHubOn(t, roles.GroupListener, hubServers, copies, hub)
	p.startAll(t)
	return p
}

func (p *programs) startAll(t *testing.T) {
	t.Helper()
	p.startAuthService(t, testpg.URL(t))
	p.open = p.newSession(t, "ses_open", openWorkerAccount, daemonAccount)
	p.private = p.newSession(t, "ses_private", privateWorkerAccount, launcherAccount)
	p.dispatch = p.newDispatch(t)
	inOpenProject := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{openProject}, OnBehalfOf: "daemon:" + daemonIdentity}
	p.daemon = p.newSender(t, native.RoleCallerDaemon, daemonIdentity, "", inOpenProject, p.serviceCredential(t, daemonAccount))
	p.listPrivateProjects(t, privateProject)
	p.startRoleService(t, p.tokenFile(t, roleServiceAccount, hubAudience, ""))
	p.startListener(t)
}

func firstServer(servers []string) string { return servers[0] }

func everyServer(servers []string) string { return strings.Join(servers, ",") }

func startHub(t *testing.T, side roles.GroupSide) *programs {
	t.Helper()
	return startHubOn(t, side, hubServers, 1, firstServer)
}

func startSingleHub(t *testing.T) *programs {
	t.Helper()
	return startHubOn(t, roles.GroupListener, 1, 1, firstServer)
}

func startServers(t *testing.T, count int, keys testnats.CalloutKeys, static testnats.StaticUser) *testnats.Cluster {
	t.Helper()
	if count > 1 {
		return testnats.StartClusterWithCallout(t, count, keys, static)
	}
	server, _ := testnats.StartWithCalloutServer(t, keys, static)
	return &testnats.Cluster{Servers: []*testnats.Server{server}}
}

func startHubOn(t *testing.T, side roles.GroupSide, count, copies int, hub func(servers []string) string) *programs {
	t.Helper()
	p, admin := newPrograms(t)
	cluster := startServers(t, count, p.hubKeys, admin)
	p.cluster, p.servers, p.all = cluster, cluster.Servers, cluster
	p.provisions(t, side, copies, cluster.URLs(), hub)
	return p
}

func startHubOfProcesses(t *testing.T) (*programs, testnats.HubProcesses) {
	t.Helper()
	p, admin := newPrograms(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../testnats/cmd/hubprocess"})
	servers := testnats.StartCalloutHubProcesses(t, binary, p.hubKeys, func(_, address string) string { return address }, admin)
	urls := make([]string, len(servers))
	for i, server := range servers {
		urls[i] = server.URL()
	}
	p.all = servers
	p.awaitPlaceForEveryCopy(t, urls[0])
	p.provisions(t, roles.GroupListener, len(servers), urls, everyServer)
	return p, servers
}

func (p *programs) awaitPlaceForEveryCopy(t *testing.T, server string) {
	t.Helper()
	admin, err := testnats.ConnectSeed(t, server, p.adminSeed)
	require.NoError(t, err)
	defer admin.Close()
	stream, err := admin.JetStream()
	require.NoError(t, err)
	const place = "PLACE_FOR_EVERY_COPY"
	testwait.Eventually(t, "the servers to take a stream with a copy on each", func() bool {
		_, err := stream.AddStream(&nats.StreamConfig{Name: place, Subjects: []string{"place.for.every.copy"}, Replicas: p.all.Size()})
		return err == nil
	})
	testwait.Eventually(t, "that stream to be gone", func() bool {
		err := stream.DeleteStream(place)
		return err == nil || errors.Is(err, nats.ErrStreamNotFound)
	})
}

func newPrograms(t *testing.T) (*programs, testnats.StaticUser) {
	t.Helper()
	p := &programs{dir: t.TempDir(), issuer: oidctest.New(t), http: &http.Client{Transport: &http.Transport{}}}
	t.Cleanup(p.http.CloseIdleConnections)
	p.key = p.issuer.PublishKey(t, "cluster-key")
	p.hubKeys = testnats.NewCalloutKeys(t)
	seed, key := testnats.User(t)
	p.adminSeed = seed
	return p, testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}}
}

func (p *programs) provisions(t *testing.T, side roles.GroupSide, copies int, servers []string, hub func(servers []string) string) {
	t.Helper()
	p.hub, p.copies = hub(servers), copies
	admin, err := testnats.ConnectSeed(t, servers[0], p.adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	require.NoError(t, bustest.Provision(admin, copies))
	p.admin = admin
	p.stream, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(p.stream, copies))
	_, err = p.stream.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.LastSeenBucket, Storage: nats.FileStorage, Replicas: copies})
	require.NoError(t, err)
	rolestoretest.ProvisionMissing(t, p.all, admin)
	served, err := contracts.RoleClaimOf(servedRole)
	require.NoError(t, err)
	rolestoretest.Serve(t, admin, roles.Group{Side: roles.GroupService, Roles: []string{served.Key}}, roles.Group{Side: side})
}

func program(t *testing.T, name, directory string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Target: "../../../cmd/" + directory})
}

func showWhenFailed(t *testing.T, name string, process *cmdtest.Process) {
	t.Cleanup(func() {
		if !t.Skipped() {
			t.Logf("%s logged:\n%s", name, process.Output.String())
		}
	})
}

func (p *programs) startAuthService(t *testing.T, database string, settings ...string) {
	t.Helper()
	require.NoError(t, p.hubKeys.WriteSeeds(p.dir))
	secrets := filepath.Join(p.dir, "secrets.json")
	require.NoError(t, os.WriteFile(secrets, []byte(`{"secrets":[]}`), 0o600))
	command := exec.Command(program(t, "broker", "cipherd"))
	command.Env = append([]string{
		"BROKER_DATABASE_URL=" + database,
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
		"BROKER_SERVICE_LOGINS=legion-daemon=" + daemonAccount + " example-launcher=" + launcherAccount,
		"BROKER_POD_REGISTRARS=" + strings.Join([]string{
			daemonAccount + "=" + openWorkerAccount, daemonAccount + "=" + escapedWorkerAccount, launcherAccount + "=" + privateWorkerAccount,
		}, " "),
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS=" + strings.Join([]string{
			daemonAccount + "=" + openProject + "=ada@example.com=legion-daemon:" + openProject,
			openWorkerAccount + "=" + openProject + "=ada@example.com",
			privateWorkerAccount + "=" + privateProject + "=grace@example.com",
			escapedWorkerAccount + "=" + openProject + "=a&b<c>d@example.com",
		}, " "),
		"BROKER_NATS_URLS=" + p.hub,
		"BROKER_NATS_K8S_AUDIENCE=" + hubAudience,
		"BROKER_NATS_SEED_FILE=" + filepath.Join(p.dir, "service.seed"),
		"BROKER_NATS_ISSUER_SEED_FILE=" + filepath.Join(p.dir, "issuer.seed"),
		"BROKER_NATS_XKEY_SEED_FILE=" + filepath.Join(p.dir, "xkey.seed"),
		"BROKER_NATS_SERVICES=" + strings.Join([]string{
			"role-service/-/*=" + roleServiceAccount,
			"role-storage/-/*=" + roleServiceAccount,
			"role-move/-/*=" + roleMoveAccount,
			"listener/" + listenerMachine + "/*=" + listenerAccount,
			"listener/" + secondMachine + "/*=" + secondAccount,
			"dispatch/" + dispatchIdentity + "/*=" + dispatchAccount,
			"dispatch-listener/" + dispatchIdentity + "/*=" + besideAccount,
			"daemon/-/-=" + daemonAccount,
			"operator/-/*=" + operatorAccount,
		}, " "),
		"BROKER_NATS_LEGION_PROJECTS=" + openProject + " " + privateProject,
		"BROKER_NATS_LISTENER_MACHINE_IDS=" + listenerMachine + " " + secondMachine + " " + dispatchIdentity,
	}, settings...)
	process := cmdtest.Start(t, "the auth service", command)
	showWhenFailed(t, "the auth service", process)
	process.WaitForOutput(t, "broker listening", "broker: the NATS auth service is answering")
	for line := range strings.Lines(process.Output.Lines("broker listening")) {
		var record struct{ Message, Addr string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "broker listening" {
			p.broker = "http://" + record.Addr
		}
	}
	require.NotEmpty(t, p.broker, "the auth service's address")
}

func (p *programs) startRoleService(t *testing.T, tokenFile string) {
	t.Helper()
	daemon := fmt.Sprintf(`{"kind":"daemon","identity":%q,"scope":{"scope":"named","read_only":false,"approve_only":false,"projects":[%q],"binding_generation":0}}`,
		daemonIdentity, openProject)
	host, ports, err := testport.LoopbackPorts(1)
	require.NoError(t, err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	command := exec.Command(program(t, "envoy-role-service", "role-service"))
	command.Env = []string{
		"NATS_URLS=" + p.hub,
		natscred.ServiceTokenFileEnvVar + "=" + tokenFile,
		"ENVOY_ROLE_LISTEN_ADDR=" + address,
		"ENVOY_ROLE_TRUSTED_SCOPES=[" + daemon + "]",
	}
	p.service, p.serviceURL = cmdtest.Start(t, "the role service", command), "http://"+address
	showWhenFailed(t, "the role service", p.service)
	p.awaitReady(t, "the role service", p.serviceURL)
}

func (p *programs) startListener(t *testing.T, settings ...string) {
	t.Helper()
	p.listener = listenertest.Start(t, listenertest.Options{
		Binary: program(t, "envoy-listener", "listener"), NATSURL: p.hub, MachineID: listenerMachine, PublicURL: true, Unprovisioned: true, Port: p.port,
		Env: append([]string{
			natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, listenerAccount, hubAudience, ""),
			"ENVOY_AGENT_SECRETS_URL=" + p.broker,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + p.tokenFile(t, listenerAccount, brokerAudience, ""),
			"ENVOY_OIDC_ISSUER=" + p.issuer.URL(),
			bus.ReplicasEnvVar + "=" + strconv.Itoa(p.copies),
			"ENVOY_OIDC_AUDIENCE=" + listenerAudience,
			"ENVOY_OIDC_ACCOUNTS=" + dispatchAccount,
			"ENVOY_DISPATCH_PRINCIPAL=" + dispatchAccount,
		}, settings...),
	})
	showWhenFailed(t, "the listener", p.listener.Process)
	p.listener.WaitForOutput(t, `"msg":"role pass subscribed"`)
	p.all.AwaitInterest(t, native.RolePassSubject)
	p.awaitReady(t, "the listener", p.listener.URL)
}

func (p *programs) stopListener(t *testing.T) {
	t.Helper()
	select {
	case <-p.listener.Exited:
	default:
		p.listener.Terminate(t)
		p.listener.WaitExit(t, "SIGTERM")
	}
	testwait.Until(t, "the hub to route no send to the stopped listener", func() (error, bool) {
		_, err := p.admin.Request(native.RolePassSubject, nil, time.Second)
		return err, errors.Is(err, nats.ErrNoResponders)
	})
}

func (p *programs) awaitReady(t *testing.T, name, base string) {
	t.Helper()
	p.awaitReadyz(t, name+" to be ready", base, http.StatusOK)
}

func (p *programs) awaitReadyz(t *testing.T, what, base string, status int) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/readyz", nil)
		require.NoError(t, err)
		got, body, err := answerOf(p.http, request)
		return fmt.Sprintf("%d %s %v", got, body, err), got == status
	})
}

func (p *programs) listPrivateProjects(t *testing.T, projects ...string) {
	t.Helper()
	writer, err := bus.ConnectPrivateProjects(strings.Split(p.hub, ","), bus.WithEnvironment(p.environment(t, dispatchAccount)))
	require.NoError(t, err)
	defer writer.Close()
	_, err = writer.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		private := map[string]bus.ProjectPrivacy{}
		for _, project := range projects {
			private[project] = bus.ProjectPrivacy{Explained: true, Newest: 1, NewestState: "committed"}
		}
		return private, nil
	})
	require.NoError(t, err)
}

func (p *programs) mint(t *testing.T, account, audience, pod string) string {
	t.Helper()
	return p.mintFor(t, 30*time.Minute, account, audience, pod)
}

func (p *programs) mintFor(t *testing.T, life time.Duration, account, audience, pod string) string {
	t.Helper()
	claims, now := p.issuer.Claims(account, audience), time.Now()
	claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(life).Unix()
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return p.issuer.Mint(t, p.key, claims)
}

func (p *programs) tokenFile(t *testing.T, account, audience, pod string) string {
	t.Helper()
	path := filepath.Join(p.dir, "token-"+id.New())
	require.NoError(t, os.WriteFile(path, []byte(p.mint(t, account, audience, pod)), 0o600))
	return path
}

func (p *programs) environment(t *testing.T, account string) func(string) (string, bool) {
	t.Helper()
	file := p.tokenFile(t, account, hubAudience, "")
	return func(name string) (string, bool) {
		if name == natscred.ServiceTokenFileEnvVar {
			return file, true
		}
		return "", false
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

type sender struct {
	kind, identity   string
	scope            native.CanonicalScope
	subject, replies string
	credential       nats.Option
	conn             *nats.Conn
}

func roleSubjects(t *testing.T, kind, identity, contextID string) (send, replies string) {
	t.Helper()
	send, err := native.RoleSendSubject(kind, identity, contextID)
	require.NoError(t, err)
	replies, err = native.RoleServiceReplyPrefix(kind, identity, contextID)
	require.NoError(t, err)
	return send, replies
}

func (p *programs) newSender(t *testing.T, kind, identity, contextID string, scope native.CanonicalScope, credential nats.Option) sender {
	t.Helper()
	subject, replies := roleSubjects(t, kind, identity, contextID)
	return sender{kind: kind, identity: identity, scope: scope, subject: subject, replies: replies, credential: credential, conn: p.connect(t, credential)}
}

func (p *programs) newDispatch(t *testing.T) sender {
	t.Helper()
	everywhere, err := native.RoleServiceDispatchScope(dispatchIdentity)
	require.NoError(t, err)
	return p.newSender(t, native.RoleCallerDispatch, dispatchIdentity, "", everywhere, p.serviceCredential(t, dispatchAccount))
}

func (p *programs) connect(t *testing.T, credential nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(p.hub, credential, func(options *nats.Options) error {
		if p.reconnects {
			return keepsTrying(options)
		}
		return nats.NoReconnect()(options)
	}, nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func (p *programs) serviceCredential(t *testing.T, account string) nats.Option {
	t.Helper()
	credential, _, err := natscred.EnvironmentCredential(p.environment(t, account)).Option()
	require.NoError(t, err)
	return credential
}

func (s sender) send(t *testing.T, item contracts.Envelope) native.RoleSendAnswer {
	t.Helper()
	answer, err := s.trySend(t, item)
	require.NoError(t, err, "a send of %s %s", s.kind, s.identity)
	return answer
}

func (s sender) trySend(t *testing.T, item contracts.Envelope) (native.RoleSendAnswer, error) {
	t.Helper()
	role, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	require.NoError(t, err)
	envelope, err := json.Marshal(item)
	require.NoError(t, err)
	body, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: role.Role, Project: role.Project, Projects: []string{role.Project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &s.scope},
	})
	require.NoError(t, err)
	message, err := s.ask(t, &nats.Msg{Subject: s.subject, Data: body})
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	require.Empty(t, message.Header.Get(micro.ErrorHeader))
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err, "%s", message.Data)
	require.Equal(t, item.DedupeKey, answer.PublicationID)
	return answer, nil
}

func (s sender) ask(t *testing.T, question *nats.Msg) (*nats.Msg, error) {
	t.Helper()
	ctx := testwait.Context(t)
	question.Reply = s.replies + "." + id.New()
	answers, err := s.conn.SubscribeSync(question.Reply)
	if err != nil {
		return nil, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := errors.Join(s.conn.PublishMsg(question), s.conn.FlushWithContext(testnats.Context(t)), s.conn.LastError()); err != nil {
		return nil, err
	}
	return answers.NextMsgWithContext(ctx)
}

type relayed struct {
	sequence string
	item     contracts.Envelope
	storedAt string
	cameAt   time.Time
}

type session struct {
	sender
	broker  *cipherclient.Client
	http    *http.Client
	frames  chan relayed
	epoch   uint64
	process string
	modes   []string
}

func (p *programs) newSession(t *testing.T, sessionID, account, registrar string) *session {
	t.Helper()
	pod := "pod-of-" + sessionID
	registration, err := json.Marshal(map[string]string{"pod_token": p.mint(t, account, brokerAudience, pod), "session": sessionID})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, p.broker+"/v1/oauth/exchange/pod-sessions", bytes.NewReader(registration))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.mint(t, registrar, brokerAudience, ""))
	status, body, err := answerOf(p.http, request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "%s", body)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(p.broker), Key: key, Session: sessionID, HTTP: p.http,
		Subject: cipherclient.NewProjectedToken(p.tokenFile(t, account, exchangeAudience, pod)),
	})
	require.NoError(t, err)
	s, err := p.sessionOf(t, broker, sessionID)
	require.NoError(t, err)
	return s
}

func (p *programs) sessionOf(t *testing.T, broker *cipherclient.Client, sessionID string) (*session, error) {
	t.Helper()
	token, err := broker.Token(testwait.Context(t))
	if err != nil {
		return nil, err
	}
	scope, err := token.Authority()
	require.NoError(t, err)
	contextID, err := scope.ContextID(sessionID)
	require.NoError(t, err)
	credential, _ := natscred.Session(broker)
	s := &session{broker: broker, http: &http.Client{Transport: cipherclient.NewDPoPTransport(broker.Key(), p.http.Transport)}, frames: make(chan relayed, 64)}
	s.sender = p.newSender(t, native.RoleCallerSession, sessionID, contextID, scope, credential)
	return s, nil
}

func (p *programs) post(t *testing.T, s *session, path string, body any) (int, []byte) {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	return p.call(t, s, http.MethodPost, path, data)
}

func (p *programs) call(t *testing.T, s *session, method, path string, data []byte) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.listener.URL+path, bytes.NewReader(data))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	client, authorization := p.http, "Bearer "+p.mint(t, dispatchAccount, listenerAudience, "")
	if s != nil {
		token, err := s.broker.Token(testwait.Context(t))
		require.NoError(t, err)
		client, authorization = s.http, "DPoP "+token.AccessToken
	}
	request.Header.Set("Authorization", authorization)
	status, answer, err := answerOf(client, request)
	if err != nil && p.canStop {
		return nobodyAnswered, []byte(err.Error())
	}
	require.NoError(t, err)
	return status, answer
}

func (p *programs) publish(t *testing.T, s *session, item contracts.Envelope) (int, []byte) {
	t.Helper()
	request := listenerwire.PublishRequest{Topic: item.Topic, MessageBody: listenerwire.MessageBody{
		Source: item.Source, SourceSession: item.SourceSession, Message: item.PayloadSummary, IdempotencyKey: strings.TrimPrefix(item.DedupeKey, bus.PublishDedupePrefix),
	}}
	if item.Payload != "" {
		request.Payload = &item.Payload
	}
	if s == nil {
		post, ok := bus.ParseDispatchPostEventID(item.SourceEventID)
		require.True(t, ok, item.SourceEventID)
		request.DispatchPost = &post
	}
	return p.post(t, s, "/v1/messages/publish", request)
}

func (p *programs) hold(t *testing.T, role string) *session {
	t.Helper()
	s := p.register(t, "epoch-1")
	s.epoch = p.claim(t, s, s.identity, role)
	return s
}

func (p *programs) register(t *testing.T, epoch string) *session {
	t.Helper()
	return p.registerAs(t, epoch, "aside", "btw", "steer")
}

func (p *programs) registerAs(t *testing.T, epoch string, modes ...string) *session {
	t.Helper()
	p.roles++
	s := p.newSession(t, "ses_holder_"+strconv.Itoa(p.roles), openWorkerAccount, daemonAccount)
	_, err := s.conn.Subscribe(bus.DeliverSubject(s.identity), func(message *nats.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "" {
			frame := relayed{sequence: message.Header.Get(bus.RelayHeaderStreamSeq)}
			if err := json.Unmarshal(message.Data, &frame.item); err != nil {
				t.Errorf("%s was sent %s: %v", s.identity, message.Data, err)
			}
			s.frames <- frame
		}
		_ = message.Respond([]byte(bus.RelayReplyDone))
	})
	require.NoError(t, err)
	require.NoError(t, s.conn.FlushWithContext(testnats.Context(t)))
	s.process, s.modes = epoch, modes
	status, body := p.post(t, s, "/v1/interests/subscribe", registration(s))
	require.Equal(t, http.StatusOK, status, "%s", body)
	return s
}

func registration(s *session) listenerwire.SubscribeRequest {
	return listenerwire.SubscribeRequest{
		SessionID: s.identity, Topics: []string{}, Capabilities: s.modes, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: s.process}, ClientInstanceID: s.process,
	}
}

func (p *programs) claim(t *testing.T, caller *session, holder, role string) (epoch uint64) {
	t.Helper()
	status, body := p.post(t, caller, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: holder, Role: role})
	require.Equal(t, http.StatusOK, status, "%s", body)
	var claim struct {
		HolderEpoch uint64 `json:"holder_epoch"`
	}
	require.NoError(t, json.Unmarshal(body, &claim))
	require.NotZero(t, claim.HolderEpoch, "%s", body)
	return claim.HolderEpoch
}

func (p *programs) silence(t *testing.T, holder *session, role string, age time.Duration, state string) {
	t.Helper()
	bustest.AgeRegistration(t, p.stream, holder.identity, age)
	testwait.Until(t, "the listener to read "+holder.identity+" as "+state, func() (string, bool) {
		status, body := p.call(t, p.open, http.MethodGet, "/v1/roles/"+role, nil)
		var refusal listenerwire.RoleRefusal
		return string(body), status == http.StatusNotFound && json.Unmarshal(body, &refusal) == nil && string(refusal.HolderState) == state
	})
}

func (p *programs) receivesOnce(t *testing.T, s *session, words string) contracts.Envelope {
	t.Helper()
	testwait.Eventually(t, "the stream to hold the message for "+s.identity, func() bool {
		return len(p.stored(t, words, "."+s.identity)) > 0
	})
	fence := envelope("", "agent", "", "fence-"+id.New())
	fence.Topic = contracts.LegacyAgentSubject(s.identity)
	data, err := json.Marshal(fence)
	require.NoError(t, err)
	_, err = p.stream.Publish(fence.Topic, data)
	require.NoError(t, err)
	copies := map[string]contracts.Envelope{}
	var last contracts.Envelope
	for last.EventID != fence.EventID {
		frame := testwait.Receive(t, s.identity+" to be sent what the stream holds for it", s.frames)
		last = frame.item
		if last.PayloadSummary == words {
			copies[frame.sequence] = last
		}
	}
	require.Len(t, copies, 1, "the messages that %s was sent for one send", s.identity)
	for _, item := range copies {
		last = item
	}
	return last
}

func (p *programs) lastSequence(t *testing.T) uint64 {
	t.Helper()
	info, err := p.stream.StreamInfo(bus.Stream)
	require.NoError(t, err)
	return info.State.LastSeq
}

func (p *programs) storedAfter(t *testing.T, sequence uint64) []*nats.RawStreamMsg {
	t.Helper()
	var messages []*nats.RawStreamMsg
	for last := p.lastSequence(t); sequence < last; {
		sequence++
		message, err := p.stream.GetMsg(bus.Stream, sequence)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		messages = append(messages, message)
	}
	return messages
}

func (p *programs) stored(t *testing.T, words, lane string) []contracts.Envelope {
	t.Helper()
	var items []contracts.Envelope
	for _, message := range p.storedAfter(t, 0) {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.PayloadSummary == words && strings.HasSuffix(message.Subject, lane) {
			items = append(items, item)
		}
	}
	return items
}

func (p *programs) storedOnce(t *testing.T, words string) contracts.Envelope {
	t.Helper()
	items := p.stored(t, words, "")
	require.Len(t, items, 1, "the messages that the stream holds for one send")
	return items[0]
}

func (p *programs) role(project string) string {
	p.roles++
	project = strings.ToLower(project)
	return fmt.Sprintf("legion-%s-%s-%d-reviewer", project, project, p.roles)
}

func envelope(role, source, sourceSession, key string) contracts.Envelope {
	return contracts.MessageEnvelope(contracts.Message{Source: source, SourceSession: sourceSession, Text: "words " + id.New()}, contracts.RoleTopicPrefix+role, key)
}

func messageOf(s *session) func(t *testing.T, role string) contracts.Envelope {
	return func(_ *testing.T, role string) contracts.Envelope {
		return envelope(role, "agent", s.identity, bus.PublishDedupePrefix+id.New())
	}
}

func notice(_ *testing.T, role string) contracts.Envelope {
	return envelope(role, "agent", "", "legion-notice:"+id.New())
}

func comment(t *testing.T, role string) contracts.Envelope {
	t.Helper()
	item := envelope(role, "dispatch", "", bus.PublishDedupePrefix+id.New())
	item.SourceEventID = bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: commentID})
	return withPayload(t, item, map[string]any{
		"event":    commentCreated(t, role, item.PayloadSummary),
		"delivery": map[string]any{"attempt": 1, "mode": "btw", "comment_id": commentID, "target": "role:" + role},
	})
}

func issueEvent(t *testing.T, role string) contracts.Envelope {
	t.Helper()
	item := envelope(role, "dispatch", "", "dispatch.event."+id.New())
	event := commentCreated(t, role, item.PayloadSummary)
	event["quiet"] = false
	item.SourceEventID = fmt.Sprint(event["id"])
	return withPayload(t, item, event)
}

func dispatchEvent(t *testing.T, name string) (event, payload map[string]any) {
	t.Helper()
	data, err := os.ReadFile("../../../cmd/listener/testdata/dispatch-frames.json")
	require.NoError(t, err)
	var written struct {
		Events map[string]string `json:"events"`
	}
	require.NoError(t, json.Unmarshal(data, &written))
	require.Contains(t, written.Events, name)
	require.NoError(t, json.Unmarshal([]byte(written.Events[name]), &event))
	return event, event["payload"].(map[string]any)
}

func commentCreated(t *testing.T, role, words string) map[string]any {
	t.Helper()
	event, post := dispatchEvent(t, "edge: PUB's issue comment event")
	project := contracts.RoleProject(role)
	event["project"], event["issue_key"], post["issue_key"] = project, project+"-1", project+"-1"
	post["id"], post["body"] = commentID, words
	return event
}

func messageCreated(t *testing.T, message, session, words string) map[string]any {
	t.Helper()
	event, sent := dispatchEvent(t, "a person's direct message, as the API's frame carries it")
	sent["id"], sent["body"], sent["target"] = message, words, "session:"+session
	return event
}

func withPayload(t *testing.T, item contracts.Envelope, payload any) contracts.Envelope {
	t.Helper()
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	item.Payload = string(data)
	return item
}

type sending struct {
	name string
	from sender
	item func(t *testing.T, role string) contracts.Envelope
}

func (p *programs) keptSendings() []sending {
	return []sending{
		{"session", p.open.sender, messageOf(p.open)},
		{"dispatch-comment", p.dispatch, comment},
		{"dispatch-event", p.dispatch, issueEvent},
	}
}

func TestTheBuiltProgramsPassARoleSendOn(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	t.Run("sign-in-answer", p.signInAnswer)
	t.Run("live-holder", p.liveHolder)
	t.Run("no-holder", p.noHolder)
	t.Run("holder-of-a-role-that-the-service-serves", p.holderOfAServedRole)
	t.Run("who-holds-a-role", p.whoHoldsARole)
	t.Run("same-id", p.sameID)
	t.Run("both-routes", p.bothRoutes)
	t.Run("private-project", p.privateProject)
	t.Run("forged-hand-over", p.forgedHandOver)
	t.Run("beside-dispatch", p.besideDispatch)
	t.Run("daemon-without-a-live-holder", p.daemonWithoutALiveHolder)
	t.Run("standby", p.standby)
	t.Run("no-listener", p.noListener)
}

func (p *programs) signInAnswer(t *testing.T) {
	for _, row := range []struct {
		name           string
		from           *session
		owner, project string
	}{
		{"a-legion-role-in-a-pod", p.open, "legion-infra", openProject},
		{"a-pod-under-no-daemon", p.private, "", privateProject},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.owner, row.from.scope.Owner)
			answer := row.from.send(t, messageOf(row.from)(t, p.role(row.project)))
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
		})
	}
	t.Run("a-person-whose-name-a-json-writer-escapes", func(t *testing.T) {
		s := p.newSession(t, "ses_escaped", escapedWorkerAccount, daemonAccount)
		require.Equal(t, "person:a&b<c>d@example.com", s.scope.OnBehalfOf)
		answer := s.send(t, messageOf(s)(t, p.role(openProject)))
		require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
	})
	t.Run("on-behalf-of-another-sessions-person", func(t *testing.T) {
		forger := p.open.sender
		forger.scope.OnBehalfOf = p.private.scope.OnBehalfOf
		contextID, err := forger.scope.ContextID(forger.identity)
		require.NoError(t, err)
		subject, _ := roleSubjects(t, forger.kind, forger.identity, contextID)
		conn := p.connect(t, forger.credential)
		require.NoError(t, conn.Publish(subject, nil))
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		require.ErrorContains(t, conn.LastError(), fmt.Sprintf("Permissions Violation for Publish to %q", subject))

		handedOver, err := p.admin.SubscribeSync(native.RolePassSubject)
		require.NoError(t, err)
		defer func() { _ = handedOver.Unsubscribe() }()
		require.NoError(t, p.admin.FlushWithContext(testnats.Context(t)))
		forged := messageOf(p.open)(t, p.role(openProject))
		require.Equal(t, native.RoleSendAnswer{
			PublicationID: forged.DedupeKey, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalForbiddenCaller,
		}, forger.send(t, forged))
		own := messageOf(p.open)(t, p.role(openProject))
		require.Equal(t, native.RoleSendOutcomeStored, p.open.send(t, own).Outcome)
		message, err := handedOver.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		first, err := native.DecodeRolePassRequest(message.Data)
		require.NoError(t, err)
		require.Equal(t, own.DedupeKey, first.PublicationID, "the first send that a listener was asked for")
	})
}

func (p *programs) liveHolder(t *testing.T) {
	for _, row := range []sending{
		{"session", p.open.sender, messageOf(p.open)},
		{"dispatch", p.dispatch, comment},
		{"daemon", p.daemon, notice},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := p.role(openProject)
			holder := p.hold(t, role)
			item := row.item(t, role)
			answer := row.from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%+v", answer)
			require.NotNil(t, answer.Holder)
			require.Equal(t, holder.identity, answer.Holder.Session)
			require.Equal(t, p.receivesOnce(t, holder, item.PayloadSummary).EventID, answer.EventID)
		})
	}
}

func callTheService[Q, A any](t *testing.T, p *programs, verb string, holder *session, ask Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	t.Helper()
	ceiling, err := natsgrant.RoleListenerScope(listenerMachine, true, nil)
	require.NoError(t, err)
	contextID, err := native.ListenerContextID(listenerMachine, ceiling)
	require.NoError(t, err)
	subject, err := native.RoleServiceSubject(verb, native.RoleCallerListener, listenerMachine, contextID)
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerListener, listenerMachine, contextID)
	require.NoError(t, err)
	by := native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: holder.identity, Session: holder.identity, Process: holder.process, Scope: holder.scope}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &by})
	require.NoError(t, err)
	body, err := encode(ask)
	require.NoError(t, err)
	conn := p.connect(t, p.serviceCredential(t, listenerAccount))
	replied, err := conn.SubscribeSync(replies + "." + id.New())
	require.NoError(t, err)
	require.NoError(t, conn.PublishMsg(&nats.Msg{Subject: subject, Reply: replied.Subject, Data: body, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}}))
	message, err := replied.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	answer, err := decode(message.Data)
	require.NoError(t, err, "%s %v", message.Data, message.Header)
	return answer
}

func (p *programs) holderOfAServedRole(t *testing.T) {
	served, err := contracts.RoleClaimOf(servedRole)
	require.NoError(t, err)
	takes := func(holder *session) native.HeldRole {
		claim := callTheService(t, p, native.RoleCallVerbClaim, holder,
			native.RoleClaimRequest{Role: served.Role, Project: served.Project, ClientInstanceID: holder.process, Mode: native.RoleClaimModeHard},
			native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
		require.Equal(t, native.RoleClaimResultHeld, claim.Result, "%+v", claim)
		return native.HeldRole{Role: served.Role, Project: served.Project, HolderEpoch: claim.HolderEpoch}
	}
	awaitTaken := func(holder *session, held native.HeldRole) {
		testwait.Until(t, "the role's mailbox to be empty", func() (string, bool) {
			page := callTheService(t, p, native.RoleCallVerbCatchup, holder, native.RoleCatchupRequest{HeldRole: held}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
			return fmt.Sprintf("%s with %d copies", page.Result, len(page.Copies)), page.Result == native.RoleCatchupResultPage && len(page.Copies) == 0
		})
	}

	sends := func(from sender, item contracts.Envelope, outcome string) {
		answer := from.send(t, item)
		require.Equal(t, outcome, answer.Outcome, "%+v", answer)
	}

	refused, taken := comment(t, servedRole), notice(t, servedRole)
	sends(p.dispatch, refused, native.RoleSendOutcomeStored)
	holder := p.registerAs(t, "epoch-1")
	held := takes(holder)
	sends(p.daemon, taken, native.RoleSendOutcomeDelivered)
	p.receivesOnce(t, holder, taken.PayloadSummary)
	awaitTaken(holder, held)
	require.Empty(t, p.stored(t, refused.PayloadSummary, "."+holder.identity), "a session was given a mode that it does not take")

	waiting := notice(t, servedRole)
	next := p.register(t, "epoch-1")
	heldNext := takes(next)
	sends(p.daemon, waiting, native.RoleSendOutcomeDelivered)
	p.receivesOnce(t, next, waiting.PayloadSummary)
	awaitTaken(next, heldNext)
	require.Empty(t, p.stored(t, waiting.PayloadSummary, "."+holder.identity), "a session that lost the role was given its message")
}

func (p *programs) noHolder(t *testing.T) {
	for _, row := range p.keptSendings() {
		t.Run(row.name, func(t *testing.T) {
			role := p.role(openProject)
			item := row.item(t, role)
			answer := row.from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
			require.Equal(t, answer.EventID, p.storedOnce(t, item.PayloadSummary).EventID)
			require.Equal(t, answer.EventID, p.receivesOnce(t, p.hold(t, role), item.PayloadSummary).EventID)
		})
	}
}

func (p *programs) sameID(t *testing.T) {
	for _, row := range p.keptSendings() {
		for _, state := range []struct{ holder, outcome string }{
			{"without-a-holder", native.RoleSendOutcomeStored}, {"with-a-live-holder", native.RoleSendOutcomeDelivered},
		} {
			t.Run(row.name+"/"+state.holder, func(t *testing.T) {
				role := p.role(openProject)
				if state.outcome == native.RoleSendOutcomeDelivered {
					p.hold(t, role)
				}
				item := row.item(t, role)
				first := row.from.send(t, item)
				require.Equal(t, state.outcome, first.Outcome, "%+v", first)
				again := row.from.send(t, item)
				require.Equal(t, state.outcome, again.Outcome, "%+v", again)
				require.Equal(t, first.EventID, again.EventID)
				require.Equal(t, first.EventID, p.storedOnce(t, item.PayloadSummary).EventID)
			})
		}
	}
}

func (p *programs) bothRoutes(t *testing.T) {
	throughTheService := func(from sender) func(*testing.T, contracts.Envelope) string {
		return func(t *testing.T, item contracts.Envelope) string {
			answer := from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
			return answer.EventID
		}
	}
	onTheListenersRoute := func(as *session) func(*testing.T, contracts.Envelope) string {
		return func(t *testing.T, item contracts.Envelope) string {
			status, body := p.publish(t, as, item)
			require.Equal(t, http.StatusAccepted, status, "%s", body)
			var answer listenerwire.PublishResponse
			require.NoError(t, json.Unmarshal(body, &answer))
			// The route names a stored message's source to its source session alone, and Dispatch has none.
			if as != nil {
				require.Equal(t, item.Source, answer.Source, "the route knows the session's own message: %s", body)
			}
			return answer.EventID
		}
	}
	dispatch, err := bus.Connect([]string{p.hub}, bus.WithEnvironment(p.environment(t, dispatchAccount)))
	require.NoError(t, err)
	t.Cleanup(dispatch.Close)
	intoTheStream := func(t *testing.T, item contracts.Envelope) string {
		role, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
		require.NoError(t, err)
		require.NoError(t, dispatch.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role.Key), item, bus.KeptAttemptMsgID(item.DedupeKey, role.Key, 1)))
		return item.EventID
	}
	for _, row := range []struct {
		name          string
		item          func(t *testing.T, role string) contracts.Envelope
		first, second func(*testing.T, contracts.Envelope) string
	}{
		{"session/service-first", messageOf(p.open), throughTheService(p.open.sender), onTheListenersRoute(p.open)},
		{"session/route-first", messageOf(p.open), onTheListenersRoute(p.open), throughTheService(p.open.sender)},
		{"dispatch-comment/service-first", comment, throughTheService(p.dispatch), onTheListenersRoute(nil)},
		{"dispatch-comment/route-first", comment, onTheListenersRoute(nil), throughTheService(p.dispatch)},
		{"dispatch-event/stream-first", issueEvent, intoTheStream, throughTheService(p.dispatch)},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := row.item(t, p.role(openProject))
			first := row.first(t, item)
			require.Equal(t, first, p.storedOnce(t, item.PayloadSummary).EventID)
			require.Equal(t, first, row.second(t, item))
			p.storedOnce(t, item.PayloadSummary)
		})
	}
}

func (p *programs) privateProject(t *testing.T) {
	t.Run("a-session-that-does-not-name-it", func(t *testing.T) {
		item := messageOf(p.open)(t, p.role(privateProject))
		status, body := p.publish(t, p.open, item)
		var refusal listenerwire.RoleRefusal
		require.NoError(t, json.Unmarshal(body, &refusal))
		require.Equal(t, http.StatusForbidden, status, "%s", body)
		require.EqualValues(t, native.RoleSendRefusalTopicNotInProject, refusal.Reason, "%s", body)
		answer := p.open.send(t, item)
		require.Equal(t, native.RoleSendOutcomeRefused, answer.Outcome, "%+v", answer)
		require.EqualValues(t, refusal.Reason, answer.Reason, "the service gives the word of the listener's own route")
		require.Empty(t, p.stored(t, item.PayloadSummary, ""))
	})
	for _, row := range []sending{
		{"a-session-that-names-it", p.private.sender, messageOf(p.private)},
		{"dispatch-comment", p.dispatch, comment},
		{"dispatch-event", p.dispatch, issueEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := row.item(t, p.role(privateProject))
			answer := row.from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
			require.Equal(t, answer.EventID, p.storedOnce(t, item.PayloadSummary).EventID)
		})
	}
}

func (p *programs) forgedHandOver(t *testing.T) {
	refused := func(t *testing.T, conn *nats.Conn, what string) {
		t.Helper()
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		require.ErrorContains(t, conn.LastError(), fmt.Sprintf("Permissions Violation for %s to %q", what, native.RolePassSubject))
	}
	for _, row := range []struct {
		name       string
		credential nats.Option
	}{
		{"session", p.open.credential}, {"listener", p.serviceCredential(t, listenerAccount)}, {"dispatch", p.dispatch.credential},
	} {
		conn := p.connect(t, row.credential)
		t.Run(row.name+"-publishes-one", func(t *testing.T) {
			item := comment(t, p.role(openProject))
			data, err := json.Marshal(item)
			require.NoError(t, err)
			forged, err := native.EncodeRolePassRequest(native.RolePassRequest{
				PublicationID: item.DedupeKey, Envelope: data, DeliveryMode: native.RoleDeliveryOrdinary,
				Caller: native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: dispatchIdentity, Scope: p.dispatch.scope},
			})
			require.NoError(t, err)
			require.NoError(t, conn.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+".forged", forged))
			refused(t, conn, "Publish")
			require.Empty(t, p.stored(t, item.PayloadSummary, ""))
		})
		if row.name == "listener" {
			continue
		}
		t.Run(row.name+"-receives-one", func(t *testing.T) {
			_, err := conn.QueueSubscribeSync(native.RolePassSubject, native.RolePassQueue)
			require.NoError(t, err)
			refused(t, conn, "Subscription")
		})
	}
}

func (p *programs) daemonWithoutALiveHolder(t *testing.T) {
	for _, listener := range []struct {
		name     string
		settings []string
	}{
		{"on-a-listener-as-it-starts", nil},
		{"on-a-listener-that-keeps-sends-without-a-source-session", []string{"ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1"}},
	} {
		if listener.settings != nil {
			p.stopListener(t)
			p.startListener(t, listener.settings...)
		}
		for _, holder := range []struct {
			state  string
			silent time.Duration
		}{
			{"unclaimed", 0},
			{string(native.HolderGone), 90 * time.Minute},
			{string(native.HolderUnresponsive), 2 * contracts.SessionLiveWindow},
		} {
			t.Run(listener.name+"/"+holder.state, func(t *testing.T) {
				role := p.role(openProject)
				item := notice(t, role)
				want := native.RoleSendAnswer{PublicationID: item.DedupeKey, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalUnclaimed}
				if holder.silent > 0 {
					s := p.hold(t, role)
					p.silence(t, s, role, holder.silent, holder.state)
					want.Reason = native.RoleSendRefusalHolderLapsed
					want.Holder = &native.RoleSendHolder{Session: s.identity, HolderEpoch: s.epoch, HolderState: holder.state}
				}
				before := p.lastSequence(t)
				answer := p.daemon.send(t, item)
				for _, message := range p.storedAfter(t, before) {
					// The listener asks for the role's pod to be woken on each refusal, in the same stream.
					require.True(t, bus.IsLegionWakeSubject(message.Subject), "a refused send stored a message on %s, and its answer was %+v", message.Subject, answer)
				}
				require.Equal(t, want, answer)
			})
		}
	}
}

// Two listeners of one machine run, and only one of them holds the machine's delivery lease. The hub gives each
// send to either, so the standby answers some as it is, and all of them once the other has stopped.
func (p *programs) standby(t *testing.T) {
	becomes := func(listener *listenertest.Listener, role string) {
		t.Helper()
		testwait.Until(t, "a listener to be "+role, func() (string, bool) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, listener.URL+"/healthz", nil)
			require.NoError(t, err)
			_, body, err := answerOf(p.http, request)
			require.NoError(t, err)
			var health listenerwire.Health
			require.NoError(t, json.Unmarshal(body, &health), "%s", body)
			return string(body), health.Role == role
		})
	}
	p.stopListener(t)
	p.startListener(t, "ENVOY_INSTANCE_ID=example-first-pod")
	active := p.listener
	becomes(active, listenerwire.RoleActive)
	p.startListener(t, "ENVOY_INSTANCE_ID=example-second-pod")
	second := p.listener
	becomes(second, listenerwire.RoleStandby)
	stored := func() string {
		item := messageOf(p.open)(t, p.role(openProject))
		answer := p.open.send(t, item)
		require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
		require.Equal(t, answer.EventID, p.storedOnce(t, item.PayloadSummary).EventID)
		return item.DedupeKey
	}
	testwait.Eventually(t, "the hub to give a send to the standby", func() bool {
		return second.Output.Lines(stored()) != ""
	})
	becomes(second, listenerwire.RoleStandby)

	active.Terminate(t)
	active.WaitExit(t, "SIGTERM")
	stored()
}

func (s sender) asks(t *testing.T, role string) native.RoleLeaseRead {
	t.Helper()
	contextID := ""
	if s.kind == native.RoleCallerSession {
		var err error
		contextID, err = s.scope.ContextID(s.identity)
		require.NoError(t, err)
	}
	subject, err := native.RoleServiceSubject(native.RoleCallVerbRead, s.kind, s.identity, contextID)
	require.NoError(t, err)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	require.NoError(t, err)
	question, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: role, Project: openProject})
	require.NoError(t, err)
	reply := s.replies + "." + id.New()
	answers, err := s.conn.SubscribeSync(reply)
	require.NoError(t, err)
	defer func() { _ = answers.Unsubscribe() }()
	require.NoError(t, s.conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: question, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}}))
	require.NoError(t, s.conn.FlushWithContext(testnats.Context(t)))
	require.NoError(t, s.conn.LastError(), "the hub's grant for a question of %s %s", s.kind, s.identity)
	message, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	answer, err := native.DecodeRoleLeaseRead(message.Data)
	require.NoError(t, err, "%s", message.Data)
	return answer
}

func (p *programs) whoHoldsARole(t *testing.T) {
	for _, from := range []sender{p.open.sender, p.dispatch, p.daemon} {
		t.Run(from.kind, func(t *testing.T) {
			role := p.role(openProject)
			require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}, from.asks(t, role))
			holder := p.hold(t, role)
			answer := from.asks(t, role)
			require.Equal(t, native.LeaseResultLease, answer.Result, "%+v", answer)
			require.Equal(t, holder.epoch, answer.HolderEpoch)
			require.Equal(t, holder.identity, answer.Holder.Session)
			require.Equal(t, native.HolderLive, answer.Holder.HolderState)
			p.silence(t, holder, role, 2*contracts.SessionLiveWindow, string(native.HolderUnresponsive))
			silent := from.asks(t, role)
			require.Equal(t, native.LeaseResultLease, silent.Result, "%+v", silent)
			require.Equal(t, []any{holder.identity, holder.epoch, native.HolderUnresponsive}, []any{silent.Holder.Session, silent.HolderEpoch, silent.Holder.HolderState})
		})
	}
}

// besideDispatch starts a listener with the settings that gcp:Dispatch gives its own (infra/gcp,
// dispatchListenerEnv) and has Dispatch send through it. Sessions register at the stack's other listener,
// as this one's grant holds no call on a session's consumer. Its two reapers run all the while, so that
// a call of theirs that the hub refuses fails the test too.
func (p *programs) besideDispatch(t *testing.T) {
	beside := *p
	beside.listener = listenertest.Start(t, listenertest.Options{
		Binary: program(t, "envoy-listener", "listener"), NATSURL: p.hub, MachineID: dispatchIdentity, Unprovisioned: true,
		Env: []string{
			natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, besideAccount, hubAudience, ""),
			bus.NoSessionConsumerGrantEnvVar + "=true",
			"ENVOY_OIDC_ISSUER=" + p.issuer.URL(),
			"ENVOY_OIDC_AUDIENCE=" + listenerAudience,
			"ENVOY_OIDC_ACCOUNTS=" + dispatchAccount,
			"ENVOY_DISPATCH_PRINCIPAL=" + dispatchAccount,
			"ENVOY_SESSION_REAP_INTERVAL=100ms",
			"ENVOY_ROLE_CLAIM_REAP_INTERVAL=100ms",
			"ENVOY_DISPATCH_ENDPOINTS=on",
		},
	})
	showWhenFailed(t, "the listener beside Dispatch", beside.listener.Process)
	p.awaitReady(t, "the listener beside Dispatch", beside.listener.URL)
	receipts := bus.FirstHandlingEpochPrefix + uuid.NewString() + "." + uuid.NewString()

	t.Run("a-post-to-a-role", func(t *testing.T) {
		role := p.role(openProject)
		holder := p.hold(t, role)
		post := comment(t, role)
		status, body := beside.publish(t, nil, post)
		require.Equal(t, http.StatusOK, status, "%s", body)
		p.receivesOnce(t, holder, post.PayloadSummary)
	})
	t.Run("a-message-to-an-agent", func(t *testing.T) {
		agent, message, words := p.register(t, receipts), uuid.NewString(), "words "+id.New()
		payload := withPayload(t, contracts.Envelope{}, map[string]any{
			"event":    messageCreated(t, message, agent.identity, words),
			"delivery": map[string]any{"attempt": 1, "mode": "steer"},
		}).Payload
		status, body := beside.post(t, nil, "/v1/messages/send", listenerwire.SendRequest{
			MessageBody:   listenerwire.MessageBody{Source: "dispatch", Message: words, Payload: &payload, IdempotencyKey: id.New()},
			TargetSession: agent.identity, DirectSend: &listenerwire.DirectSend{MessageID: message, Attempt: 1},
		})
		require.Equal(t, http.StatusOK, status, "%s", body)
		p.receivesOnce(t, agent, words)
		_, err := p.stream.GetLastMsg(bus.Stream, "envoy.private.direct_send.origin."+agent.identity+"."+message+".1")
		require.NoError(t, err, "the origin of Dispatch's direct send")
	})
	t.Run("a-post-that-waits-for-a-holder", func(t *testing.T) {
		role := p.role(openProject)
		post := comment(t, role)
		status, body := beside.publish(t, nil, post)
		require.Equal(t, http.StatusAccepted, status, "%s", body)
		require.Len(t, p.stored(t, post.PayloadSummary, role), 1, "the messages kept for the role")
		holder := p.register(t, "epoch-1")
		beside.claim(t, nil, holder.identity, role)
		p.receivesOnce(t, holder, post.PayloadSummary)
	})
	t.Run("each-request-of-dispatch", func(t *testing.T) {
		agent, topic := p.register(t, receipts), "notifications.team.deploy"
		direct := contracts.AgentSendEnvelope(agent.identity, "", contracts.Message{Source: "dispatch", Text: "the words of this message"})
		conn, err := nats.Connect(p.hub, p.serviceCredential(t, dispatchAccount), nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(dispatchIdentity)), nats.NoReconnect())
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		for endpoint, row := range map[string]struct {
			fields  map[string]any
			outcome string
		}{
			native.DispatchEndpointInterestsList:     {map[string]any{"subject": topic}, listenerwire.DispatchOutcomeInterests},
			native.DispatchEndpointInterestsUnfollow: {map[string]any{"session_id": agent.identity, "topics": []string{topic}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}, listenerwire.DispatchOutcomeRemoved},
			native.DispatchEndpointSendsResolve: {map[string]any{
				"read_only": false, "session_id": agent.identity, "subject": direct.Topic, "envelope": direct,
				"project": nil, "handoff": true, "connected_only": false, "direct_send": nil,
			}, listenerwire.DispatchOutcomeConnected},
			native.DispatchEndpointSessionsSuccessors: {map[string]any{"session_id": agent.identity}, listenerwire.DispatchOutcomeSuccessors},
			native.DispatchEndpointSessionsRoles:      {nil, listenerwire.DispatchOutcomeRoles},
		} {
			request := map[string]any{"request_id": id.New()}
			maps.Copy(request, row.fields)
			body, err := json.Marshal(request)
			require.NoError(t, err)
			subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(dispatchIdentity))
			require.NoError(t, err)
			answer, err := conn.RequestWithContext(testwait.Context(t), subject, body)
			require.NoError(t, err, "Dispatch asks %s", subject)
			var got struct {
				RequestID string `json:"request_id"`
				Outcome   string `json:"outcome"`
			}
			require.NoError(t, json.Unmarshal(answer.Data, &got), "%s", answer.Data)
			require.Equal(t, []any{request["request_id"], row.outcome}, []any{got.RequestID, got.Outcome}, "%s: %s", endpoint, answer.Data)
		}
	})
	t.Run("no-publish-on-another-programs-lane", func(t *testing.T) {
		for _, topic := range []string{"notifications.dispatch.issue.INFRA-1.comment", "notifications.github.acme.widgets.ci.repair", "notifications.ci.acme.widgets"} {
			status, body := beside.post(t, nil, "/v1/messages/publish", listenerwire.PublishRequest{Topic: topic, MessageBody: listenerwire.MessageBody{Message: "words"}})
			require.Equal(t, http.StatusBadRequest, status, "%s", body)
			require.Contains(t, string(body), "this route takes no caller's message for it", topic)
		}
	})
	beside.listener.Terminate(t)
	beside.listener.WaitExit(t, "SIGTERM")
	refused := slices.DeleteFunc(strings.Split(beside.listener.Output.String(), "\n"), func(line string) bool {
		return !strings.Contains(strings.ToLower(line), "permissions violation")
	})
	require.Empty(t, refused, "the calls that the hub refused the listener")
}

func (p *programs) noListener(t *testing.T) {
	p.stopListener(t)
	sendings := p.keptSendings()
	items := make([]contracts.Envelope, len(sendings))
	for i, row := range sendings {
		items[i] = row.item(t, p.role(openProject))
		begun := time.Now()
		answer := row.from.send(t, items[i])
		took := time.Since(begun)
		require.Equal(t, native.RoleSendOutcomeUnavailable, answer.Outcome, "%s: %+v", row.name, answer)
		require.Empty(t, answer.Reason, "%s: %+v", row.name, answer)
		require.Less(t, took, native.RolePassWait/2, "%s: the answer came after a wait for a listener", row.name)
		require.Empty(t, p.stored(t, items[i].PayloadSummary, ""), row.name)
	}
	p.startListener(t)
	for i, row := range sendings {
		answer := row.from.send(t, items[i])
		require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%s: %+v", row.name, answer)
		require.Equal(t, answer.EventID, p.storedOnce(t, items[i].PayloadSummary).EventID, row.name)
	}
}
