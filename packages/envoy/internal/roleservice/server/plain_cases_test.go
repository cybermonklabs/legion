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
	"github.com/sjawhar/envoy/internal/kvpublish"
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
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/testnatsstream"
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
	dispatchAccount      = "system:serviceaccount:example-ns:example-dispatch"
	operatorAccount      = "system:serviceaccount:example-ns:example-operator"
	besideAccount        = "system:serviceaccount:example-ns:example-dispatch-listener"
	daemonAccount        = "system:serviceaccount:example-ns:example-daemon"

	listenerMachine  = "example-hub"
	dispatchIdentity = "example-dispatch"
	daemonIdentity   = "infra"

	everyMailbox = "notifications.envoy.mailbox.role.>"
	instance     = "p1"
)

type programs struct {
	dir        string
	cluster    *testnats.Cluster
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
	named      int

	open, private    *session
	dispatch, daemon sender
}

const hubServers = 3

func startPrograms(t *testing.T) *programs {
	t.Helper()
	p := startProgramsOn(t, 1, firstServer, privateProject)
	p.private = p.newSession(t, "ses_private", privateWorkerAccount, launcherAccount)
	p.dispatch = p.newDispatch(t)
	inOpenProject := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{openProject}, OnBehalfOf: "daemon:" + daemonIdentity}
	p.daemon = p.newSender(t, native.RoleCallerDaemon, daemonIdentity, "", inOpenProject, p.serviceCredential(t, daemonAccount))
	return p
}

func startProgramsOn(t *testing.T, copies int, hub func(servers []string) string, private ...string) *programs {
	t.Helper()
	p := startHubOn(t, copies, hub)
	p.startAuthService(t, testpg.URL(t))
	p.open = p.newSession(t, "ses_open", openWorkerAccount, daemonAccount)
	p.listPrivateProjects(t, private...)
	p.startRoleService(t, p.tokenFile(t, roleServiceAccount, hubAudience, ""))
	p.startListener(t)
	return p
}

func firstServer(servers []string) string { return servers[0] }

func startHub(t *testing.T) *programs {
	t.Helper()
	return startHubOn(t, 1, firstServer)
}

func startHubOn(t *testing.T, copies int, hub func(servers []string) string) *programs {
	t.Helper()
	p := &programs{dir: t.TempDir(), issuer: oidctest.New(t), http: &http.Client{Transport: &http.Transport{}}}
	t.Cleanup(p.http.CloseIdleConnections)
	p.key = p.issuer.PublishKey(t, "cluster-key")
	p.hubKeys = testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := testnats.StartClusterWithCallout(t, hubServers, p.hubKeys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	servers := make([]string, hubServers)
	for i, server := range cluster.Servers {
		servers[i] = server.URL()
	}
	p.cluster, p.servers, p.hub, p.adminSeed, p.copies = cluster, cluster.Servers, hub(servers), adminSeed, copies
	admin, err := testnats.ConnectSeed(t, servers[0], adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	require.NoError(t, bustest.Provision(admin, copies))
	p.admin = admin
	p.stream, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(p.stream, copies))
	log := bustest.ProvisionStream(t, servers, testnatsstream.Settings{Replicas: copies, Environment: testnats.SeedOnly(adminSeed)})
	bustest.SetStreamSubjects(t, p.stream, append(log.Subjects, native.SessionListPrefix+">"))
	rolestoretest.ProvisionMissing(t, cluster, admin)
	rolestoretest.Serve(t, admin, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})
	return p
}

func program(t *testing.T, name, directory string) string {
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
			"listener/" + listenerMachine + "/*=" + listenerAccount,
			"dispatch/" + dispatchIdentity + "/*=" + dispatchAccount,
			"dispatch-listener/" + dispatchIdentity + "/*=" + besideAccount,
			"daemon/-/-=" + daemonAccount,
			"operator/-/*=" + operatorAccount,
		}, " "),
		"BROKER_NATS_LEGION_PROJECTS=" + openProject + " " + privateProject,
		"BROKER_NATS_LISTENER_MACHINE_IDS=" + listenerMachine + " " + dispatchIdentity,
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
	p.cluster.AwaitInterest(t, native.RoleServicePrefix+native.RoleCallVerbClaim+".x")
}

func (p *programs) startListener(t *testing.T) {
	t.Helper()
	p.listener = listenertest.Start(t, listenertest.Options{
		Binary: program(t, "envoy-listener", "listener"), NATSURL: p.hub, MachineID: listenerMachine, PublicURL: true, Unprovisioned: true,
		Env: []string{
			natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, listenerAccount, hubAudience, ""),
			"ENVOY_AGENT_SECRETS_URL=" + p.broker,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + p.tokenFile(t, listenerAccount, brokerAudience, ""),
			"ENVOY_OIDC_ISSUER=" + p.issuer.URL(),
			bus.ReplicasEnvVar + "=" + strconv.Itoa(p.copies),
			"ENVOY_OIDC_AUDIENCE=" + listenerAudience,
			"ENVOY_OIDC_ACCOUNTS=" + dispatchAccount,
			"ENVOY_DISPATCH_PRINCIPAL=" + dispatchAccount,
		},
	})
	showWhenFailed(t, "the listener", p.listener.Process)
	p.awaitReady(t, "the listener", p.listener.URL)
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
	kind, identity, contextID string
	scope                     native.CanonicalScope
	subject, replies          string
	credential                nats.Option
	conn                      *nats.Conn
}

func (p *programs) newSender(t *testing.T, kind, identity, contextID string, scope native.CanonicalScope, credential nats.Option) sender {
	t.Helper()
	subject, err := native.RoleSendSubject(kind, identity, contextID)
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(kind, identity, contextID)
	require.NoError(t, err)
	return sender{
		kind: kind, identity: identity, contextID: contextID, scope: scope, subject: subject, replies: replies, credential: credential,
		conn: connect(t, p.hub, credential),
	}
}

func (p *programs) newDispatch(t *testing.T) sender {
	t.Helper()
	everywhere, err := native.RoleServiceDispatchScope(dispatchIdentity)
	require.NoError(t, err)
	return p.newSender(t, native.RoleCallerDispatch, dispatchIdentity, "", everywhere, p.serviceCredential(t, dispatchAccount))
}

func connect(t *testing.T, url string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, append(options, nats.NoReconnect(), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))...)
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
	answer, err := ask(testwait.Context(t), s, native.RoleSendVerb, native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: role.Role, Project: role.Project, Projects: []string{role.Project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &s.scope},
	}, native.EncodeRoleSendRequest, native.DecodeRoleSendAnswer)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	require.Equal(t, item.DedupeKey, answer.PublicationID)
	return answer, nil
}

func (s sender) request(ctx context.Context, question *nats.Msg) (*nats.Msg, error) {
	question.Reply = s.replies + "." + id.New()
	answers, err := s.conn.SubscribeSync(question.Reply)
	if err != nil {
		return nil, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := errors.Join(s.conn.PublishMsg(question), s.conn.FlushWithContext(ctx), s.conn.LastError()); err != nil {
		return nil, err
	}
	return answers.NextMsgWithContext(ctx)
}

func (s sender) reads(t *testing.T, role string) native.RoleLeaseRead {
	t.Helper()
	answer, err := ask(testwait.Context(t), s, native.RoleCallVerbRead, native.RoleLeaseReadRequest{Role: role, Project: openProject},
		native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
	require.NoError(t, err)
	return answer
}

func (s sender) claim(ctx context.Context, role string) (native.RoleClaimAnswer, error) {
	return ask(ctx, s, native.RoleCallVerbClaim, native.RoleClaimRequest{
		Role: role, Project: contracts.RoleProject(role), ClientInstanceID: instance, Mode: native.RoleClaimModeSoft,
	}, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
}

func ask[Q, A any](ctx context.Context, s sender, verb string, question Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) (A, error) {
	var none A
	subject, err := native.RoleServiceSubject(verb, s.kind, s.identity, s.contextID)
	if err != nil {
		return none, err
	}
	body, err := encode(question)
	if err != nil {
		return none, err
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	if err != nil {
		return none, err
	}
	message := &nats.Msg{Subject: subject, Data: body}
	if verb != native.RoleSendVerb {
		message.Header = nats.Header{rolecaller.AuthorityHeader: {string(authority)}}
	}
	answer, err := s.request(ctx, message)
	if err != nil {
		return none, errors.Join(err, s.conn.LastError())
	}
	if fault := answer.Header.Get(micro.ErrorHeader); fault != "" {
		return none, errors.New(fault)
	}
	return decode(answer.Data)
}

type session struct {
	sender
	broker *cipherclient.Client
	http   *http.Client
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
	s := &session{broker: broker, http: &http.Client{Transport: cipherclient.NewDPoPTransport(broker.Key(), p.http.Transport)}}
	s.sender = p.newSender(t, native.RoleCallerSession, sessionID, contextID, scope, credential)
	return s, nil
}

func (p *programs) holds(t *testing.T, role string) (*session, uint64) {
	t.Helper()
	s := p.runs(t)
	return s, s.takes(t, role)
}

func (p *programs) runs(t *testing.T) *session {
	t.Helper()
	p.named++
	s := p.newSession(t, "ses_holder_"+strconv.Itoa(p.named), openWorkerAccount, daemonAccount)
	_, err := presence.Write(testwait.Context(t), p.admin, s.identity, native.Presence{
		SessionID: s.identity, ClientInstanceID: instance, Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
	})
	require.NoError(t, err)
	return s
}

func (s sender) takes(t *testing.T, role string) uint64 {
	t.Helper()
	answer, err := s.claim(testwait.Context(t), role)
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimResultHeld, answer.Result, "%+v", answer)
	return answer.HolderEpoch
}

func (p *programs) call(t *testing.T, s *session, method, path string, body any) (int, []byte) {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		require.NoError(t, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.listener.URL+path, bytes.NewReader(data))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	client, authorization := p.http, "Bearer "+p.mint(t, dispatchAccount, listenerAudience, "")
	if s != nil {
		token, err := s.broker.Token(testwait.Context(t))
		require.NoError(t, err)
		client, authorization = s.http, "DPoP "+token.AccessToken
	}
	request.Header.Set("Authorization", authorization)
	status, answer, err := answerOf(client, request)
	require.NoError(t, err)
	return status, answer
}

func (p *programs) publish(t *testing.T, s *session, item contracts.Envelope) (int, []byte) {
	t.Helper()
	return p.call(t, s, http.MethodPost, "/v1/messages/publish", listenerwire.PublishRequest{Topic: item.Topic, MessageBody: listenerwire.MessageBody{
		Source: item.Source, SourceSession: item.SourceSession, Message: item.PayloadSummary, IdempotencyKey: strings.TrimPrefix(item.DedupeKey, bus.PublishDedupePrefix),
	}})
}

func (p *programs) mailboxes(t *testing.T) *nats.Subscription {
	t.Helper()
	mail, err := p.admin.SubscribeSync(everyMailbox)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mail.Unsubscribe() })
	require.NoError(t, p.admin.FlushWithContext(testnats.Context(t)))
	return mail
}

func requireMail(t *testing.T, mail *nats.Subscription, item contracts.Envelope) {
	t.Helper()
	stored, err := mail.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Contains(t, string(stored.Data), item.PayloadSummary)
}

func (p *programs) role(project string) string {
	p.named++
	project = strings.ToLower(project)
	return fmt.Sprintf("legion-%s-%s-%d-reviewer", project, project, p.named)
}

func (s sender) message(role string) contracts.Envelope {
	message := contracts.Message{Source: "agent", Text: "words " + id.New()}
	switch s.kind {
	case native.RoleCallerDispatch:
		project := contracts.RoleProject(role)
		event := fmt.Sprintf(`{"id":1,"type":"comment.created","project":%q,"issue_key":"%s-1","actor":{"kind":"user","id":"alice"},"payload":{}}`, project, project)
		message.Source, message.Payload = "dispatch", &event
	case native.RoleCallerSession:
		message.SourceSession = s.identity
	}
	return contracts.MessageEnvelope(message, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+id.New())
}

func TestTheBuiltProgramsServeARole(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	t.Run("sign-in-answer", p.signInAnswer)
	t.Run("live-holder", p.liveHolder)
	t.Run("who-holds-a-role", p.whoHoldsARole)
	t.Run("private-project", p.privateProject)
	t.Run("beside-dispatch", p.besideDispatch)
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
			answer := row.from.send(t, row.from.message(p.role(row.project)))
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
		})
	}
	t.Run("a-person-whose-name-a-json-writer-escapes", func(t *testing.T) {
		s := p.newSession(t, "ses_escaped", escapedWorkerAccount, daemonAccount)
		require.Equal(t, "person:a&b<c>d@example.com", s.scope.OnBehalfOf)
		answer := s.send(t, s.message(p.role(openProject)))
		require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
	})
	t.Run("on-behalf-of-another-sessions-person", func(t *testing.T) {
		forger := p.open.sender
		forger.scope.OnBehalfOf = p.private.scope.OnBehalfOf
		contextID, err := forger.scope.ContextID(forger.identity)
		require.NoError(t, err)
		subject, err := native.RoleSendSubject(forger.kind, forger.identity, contextID)
		require.NoError(t, err)
		conn := connect(t, p.hub, forger.credential)
		require.NoError(t, conn.Publish(subject, nil))
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		require.ErrorContains(t, conn.LastError(), fmt.Sprintf("Permissions Violation for Publish to %q", subject))

		forged := forger.message(p.role(openProject))
		require.Equal(t, native.RoleSendAnswer{
			PublicationID: forged.DedupeKey, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalForbiddenCaller,
		}, forger.send(t, forged))
	})
}

func (p *programs) liveHolder(t *testing.T) {
	for _, from := range []sender{p.open.sender, p.dispatch, p.daemon} {
		t.Run(from.kind, func(t *testing.T) {
			role := p.role(openProject)
			holder, epoch := p.holds(t, role)
			mail, item := p.mailboxes(t), from.message(role)
			answer := from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%+v", answer)
			require.Equal(t, &native.RoleSendHolder{Session: holder.identity, Process: instance, HolderEpoch: epoch, HolderState: string(native.HolderLive)}, answer.Holder)
			requireMail(t, mail, item)
		})
	}
}

func (p *programs) whoHoldsARole(t *testing.T) {
	for _, from := range []sender{p.open.sender, p.dispatch, p.daemon} {
		t.Run(from.kind, func(t *testing.T) {
			role := p.role(openProject)
			require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}, from.reads(t, role))
			holder, epoch := p.holds(t, role)
			answer := from.reads(t, role)
			require.Equal(t, native.LeaseResultLease, answer.Result, "%+v", answer)
			require.Equal(t, epoch, answer.HolderEpoch)
			require.Equal(t, holder.identity, answer.Holder.Session)
			require.Equal(t, native.HolderLive, answer.Holder.HolderState)
		})
	}
}

func (p *programs) privateProject(t *testing.T) {
	t.Run("a-session-that-does-not-name-it", func(t *testing.T) {
		item := p.open.message(p.role(privateProject))
		var body []byte
		status := testwait.Until(t, "the listener to know the private projects", func() (int, bool) {
			var status int
			status, body = p.publish(t, p.open, item)
			return status, status != http.StatusServiceUnavailable
		})
		require.Equal(t, http.StatusForbidden, status, "%s", body)
		var refusal listenerwire.EdgeRefusal
		require.NoError(t, json.Unmarshal(body, &refusal))
		require.Equal(t, native.RoleSendRefusalTopicNotInProject, refusal.Reason, "%s", body)
		answer := p.open.send(t, item)
		require.Equal(t, native.RoleSendOutcomeRefused, answer.Outcome, "%+v", answer)
		require.Equal(t, refusal.Reason, answer.Reason, "the service gives the word of the listener's own route")
	})
	for name, from := range map[string]sender{"a-session-that-names-it": p.private.sender, "dispatch": p.dispatch} {
		t.Run(name, func(t *testing.T) {
			answer := from.send(t, from.message(p.role(privateProject)))
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
		})
	}
}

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
		},
	})
	showWhenFailed(t, "the listener beside Dispatch", beside.listener.Process)
	p.awaitReady(t, "the listener beside Dispatch", beside.listener.URL)
	running := p.runs(t)
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now})
	require.NoError(t, err)
	_, err = kvpublish.Put(testwait.Context(t), p.admin, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	require.NoError(t, err)
	listed := testwait.Until(t, "the listener to list the sessions for Dispatch", func() (string, bool) {
		status, body := beside.call(t, nil, http.MethodGet, "/v1/sessions", nil)
		return string(body), status != http.StatusServiceUnavailable
	})
	require.Contains(t, listed, running.identity)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "words"}, "notifications.team.deploy", bus.PublishDedupePrefix+id.New())
	status, body := beside.publish(t, nil, item)
	require.Equal(t, http.StatusOK, status, "%s", body)
	beside.listener.Terminate(t)
	beside.listener.WaitExit(t, "SIGTERM")
	refused := slices.DeleteFunc(strings.Split(beside.listener.Output.String(), "\n"), func(line string) bool {
		return !strings.Contains(strings.ToLower(line), "permissions violation")
	})
	require.Empty(t, refused, "the calls that the hub refused the listener")
}
