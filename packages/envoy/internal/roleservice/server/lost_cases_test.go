package server_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	signInDomain   = "example.com"
	signInAudience = "example-device-client.apps.googleusercontent.example"
	boxAudience    = "https://secrets.example/box"
	boxAccount     = "example-fleet@example-project.iam.gserviceaccount.com"
	projectOwner   = "owner@example.com"

	lostProjectLimit = 10 * time.Minute
	clockAllowance   = 20 * time.Second

	tokenLife    = 12 * time.Second
	tokenRenewal = time.Second
	hubRounding  = 2 * time.Second

	serviceLogin = 20 * time.Second
)

func TestALostProjectEndsWithinTenMinutes(t *testing.T) {
	t.Parallel()
	secrets := filepath.Join(t.TempDir(), "secrets.json")
	require.NoError(t, os.WriteFile(secrets, []byte(`{"secrets":[]}`), 0o600))
	settings := map[string]string{
		"BROKER_DATABASE_URL":        "postgres://database.example/broker",
		"BROKER_PUBLIC_URL":          brokerAudience,
		"BROKER_SIGNIN":              "off",
		"BROKER_SECRETS_STORE":       "memory",
		"BROKER_SECRETS_PREFIX":      "example/",
		"BROKER_MEMORY_SECRETS_FILE": secrets,
	}
	loaded, err := config.Load(func(name string) string { return settings[name] })
	require.NoError(t, err)
	life := time.Duration(loaded.AccessTokenSeconds) * time.Second
	require.LessOrEqual(t, projectaccess.CacheTTL+wire.OAuthDeadline+life+clockAllowance, lostProjectLimit,
		"the age of Dispatch's answer, the longest trade, the life of a token of %s and clocks that differ", life)
}

type dispatchAnswers struct {
	*projectaccesstest.Server
	address string
	silent  sync.Map
}

func startDispatchAnswers(t *testing.T, seen map[string][]string) *dispatchAnswers {
	t.Helper()
	rows, people := map[string]projectaccesstest.Row{}, map[string]string{}
	for project, persons := range seen {
		rows[project] = privateTo(persons...)
		for _, person := range persons {
			people[person] = projectaccess.MemberFull
		}
	}
	d := &dispatchAnswers{Server: projectaccesstest.NewServer(t, rows, people)}
	answers, err := url.Parse(d.URL)
	require.NoError(t, err)
	relay := httputil.NewSingleHostReverseProxy(answers)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, silent := d.silent.Load(r.URL.Query().Get("person")); silent {
			<-r.Context().Done()
			return
		}
		relay.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	d.address = server.URL
	return d
}

func privateTo(persons ...string) projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: "private", Owner: projectOwner, Listed: persons}
}

type proofOfIdentity struct{ token, kind string }

func (p proofOfIdentity) Token(context.Context) (token, kind string, err error) {
	return p.token, p.kind, nil
}

func (p proofOfIdentity) Describe() string { return p.kind }

type signIns struct {
	*programs
	google    *oidctest.Issuer
	googleKey *oidctest.Key
}

func (s *signIns) settings(t *testing.T, dispatch *dispatchAnswers) []string {
	t.Helper()
	file := func(name, text string) string {
		path := filepath.Join(s.dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	return []string{
		"BROKER_ACCESS_TOKEN_SECONDS=" + strconv.Itoa(int(tokenLife/time.Second)),
		"BROKER_PROJECT_ACCESS_URL=" + dispatch.address,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + file("dispatch-token", dispatch.Token),
		"BROKER_SIGNIN=",
		"BROKER_SIGNIN_ISSUER=" + s.google.URL(),
		"BROKER_SIGNIN_CLIENT_ID=example-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + file("sign-in-secret", "example-client-secret"),
		"BROKER_SIGNIN_DOMAIN=" + signInDomain,
		"BROKER_SIGNIN_DEVICE_AUDIENCE=" + signInAudience,
		"BROKER_GOOGLE_OIDC_ISSUER=" + s.google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + boxAudience,
		"BROKER_VM_SERVICES=example-fleet=" + boxAccount,
	}
}

func (s *signIns) identity(t *testing.T, email, audience, kind string) proofOfIdentity {
	t.Helper()
	claims := s.google.Claims("subject-of-"+email, audience)
	claims["email"], claims["email_verified"] = email, true
	if kind == oauthwire.SubjectTokenTypePerson {
		claims["hd"] = signInDomain
	}
	return proofOfIdentity{s.google.Mint(t, s.googleKey, claims), kind}
}

type losing struct {
	name, person, session string
	project               string
	silent                bool

	key            *ecdsa.PrivateKey
	lost, kept     string
	lostAt, keptAt uint64
}

func (s *signIns) signIn(t *testing.T, l *losing, projects ...string) (*session, error) {
	t.Helper()
	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(s.broker), Key: l.key, Session: l.session, Projects: projects, HTTP: s.http,
		Subject: s.identity(t, l.person, signInAudience, oauthwire.SubjectTokenTypePerson),
		Actor:   s.identity(t, boxAccount, boxAudience, oauthwire.ActorTokenTypeMachine),
	})
	require.NoError(t, err)
	return s.sessionOf(t, broker, l.session)
}

func (s *session) call(t *testing.T, verb string, question []byte) ([]byte, error) {
	t.Helper()
	contextID, err := s.scope.ContextID(s.identity)
	require.NoError(t, err)
	subject, err := native.RoleCallSubject(verb, s.identity, contextID)
	require.NoError(t, err)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	require.NoError(t, err)
	message, err := s.ask(t, &nats.Msg{Subject: subject, Data: question, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}})
	if err != nil {
		return nil, err
	}
	return message.Data, nil
}

func (s *session) tryClaim(t *testing.T, role string) (native.RoleClaimAnswer, error) {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	require.NoError(t, err)
	question, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{
		Role: name.Role, Project: name.Project, ClientInstanceID: "process-1", Mode: native.RoleClaimModeHard,
	})
	require.NoError(t, err)
	data, err := s.call(t, native.RoleCallVerbClaim, question)
	if err != nil {
		return native.RoleClaimAnswer{}, err
	}
	answer, err := native.DecodeRoleClaimAnswer(data)
	require.NoError(t, err, "%s", data)
	return answer, nil
}

func (s *session) claim(t *testing.T, role string) uint64 {
	t.Helper()
	answer, err := s.tryClaim(t, role)
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimResultHeld, answer.Result, "%s: %+v", role, answer)
	return answer.HolderEpoch
}

func (s *session) tryRead(t *testing.T, role string, epoch uint64) (native.RoleCatchupAnswer, error) {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	require.NoError(t, err)
	question, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
		HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: epoch},
	})
	require.NoError(t, err)
	data, err := s.call(t, native.RoleCallVerbCatchup, question)
	if err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	answer, err := native.DecodeRoleCatchupAnswer(data)
	require.NoError(t, err, "%s", data)
	return answer, nil
}

func (s *session) requireWaiting(t *testing.T, role string, epoch uint64, items ...contracts.Envelope) {
	t.Helper()
	page, err := s.tryRead(t, role, epoch)
	require.NoError(t, err)
	require.Equal(t, native.RoleCatchupResultPage, page.Result, "%s: %+v", role, page)
	require.Len(t, page.Copies, len(items), "the mail that waits for %s", role)
	for i, item := range items {
		require.Contains(t, page.Copies[i].Body, item.PayloadSummary)
	}
}

func requireStored(t *testing.T, from sender, item contracts.Envelope) string {
	t.Helper()
	answer := from.send(t, item)
	require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "%+v", answer)
	return answer.EventID
}

func requireRefusedFor(t *testing.T, err error, project string) {
	t.Helper()
	var refused *cipherclient.RefusedError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, http.StatusBadRequest, refused.Status)
	require.Contains(t, refused.Description, "its person cannot see: "+project)
}

func requireNoAnswerOfDispatch(t *testing.T, err error) {
	t.Helper()
	var unavailable *cipherclient.UnavailableError
	require.ErrorAs(t, err, &unavailable)
	require.Equal(t, "temporarily_unavailable", unavailable.OAuthError)
}

func TestALostProjectEndsWithItsLastToken(t *testing.T) {
	t.Parallel()
	cases := []*losing{
		{name: "dispatch-refuses-it", person: "ada@example.com", session: "ses_ada", project: "CORE"},
		{name: "dispatch-refuses-it-and-then-gives-no-answer", person: "grace@example.com", session: "ses_grace", project: "DOCS", silent: true},
	}
	seen, private := map[string][]string{}, []string{privateProject}
	for _, l := range cases {
		seen[l.project], seen[privateProject] = []string{l.person}, append(seen[privateProject], l.person)
		private = append(private, l.project)
	}
	dispatch := startDispatchAnswers(t, seen)
	s := &signIns{programs: startHub(t, roles.GroupService), google: oidctest.New(t)}
	s.googleKey = s.google.PublishKey(t, "google-key")
	s.startAuthService(t, testpg.URL(t), s.settings(t, dispatch)...)
	for _, l := range cases {
		var err error
		l.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		l.lost, l.kept = s.role(l.project), s.role(privateProject)
		_, err = s.signIn(t, l, l.project, privateProject)
		require.NoError(t, err)
	}
	s.listPrivateProjects(t, private...)
	s.dispatch = s.newDispatch(t)
	s.startRoleService(t, s.tokenFile(t, roleServiceAccount, hubAudience, ""))
	for _, l := range cases {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			s.losesAProject(t, dispatch, l)
		})
	}
}

func (s *signIns) losesAProject(t *testing.T, dispatch *dispatchAnswers, l *losing) {
	on, err := s.signIn(t, l, l.project, privateProject)
	require.NoError(t, err)
	l.lostAt, l.keptAt = on.claim(t, l.lost), on.claim(t, l.kept)
	lostMail, keptMail := comment(t, l.lost), comment(t, l.kept)
	requireStored(t, s.dispatch, lostMail)
	requireStored(t, s.dispatch, keptMail)
	own := messageOf(on)(t, l.lost)
	requireStored(t, on.sender, own)
	on.requireWaiting(t, l.lost, l.lostAt, lostMail, own)
	on.requireWaiting(t, l.kept, l.keptAt, keptMail)

	if l.silent {
		dispatch.silent.Store(l.person, true)
	}
	dispatch.SetRow(l.project, privateTo())
	refused := time.Now()
	for {
		begun := time.Now()
		next, err := s.signIn(t, l, l.project, privateProject)
		if err != nil {
			t.Logf("%s after Dispatch refused %s, the auth service gives no token: %v", time.Since(refused), l.project, err)
			if l.silent {
				requireNoAnswerOfDispatch(t, err)
			} else {
				requireRefusedFor(t, err, l.project)
			}
			break
		}
		require.Less(t, begun.Sub(refused), projectaccess.CacheTTL, "Dispatch refused %s, and the auth service still gives a token that names it", l.project)
		on.conn.Close()
		on = next
		testwait.Pause(tokenRenewal)
	}
	on.requireWaiting(t, l.kept, l.keptAt, keptMail)

	limit := refused.Add(projectaccess.CacheTTL + tokenLife + hubRounding)
	testwait.Holds(time.Until(limit), 50*time.Millisecond, on.conn.IsClosed)
	page, err := on.tryRead(t, l.lost, l.lostAt)
	require.ErrorIs(t, err, nats.ErrConnectionClosed, "a read of %s, %s after Dispatch refused its project, heard %q", l.lost, time.Since(refused), page.Result)
	_, err = on.trySend(t, messageOf(on)(t, l.lost))
	require.ErrorIs(t, err, nats.ErrConnectionClosed, "a send to %s, %s after Dispatch refused its project", l.lost, time.Since(refused))
	_, err = on.tryClaim(t, l.lost)
	require.ErrorIs(t, err, nats.ErrConnectionClosed, "a claim of %s, %s after Dispatch refused its project", l.lost, time.Since(refused))
	t.Logf("%s after Dispatch refused %s, the last token that names it has ended", time.Since(refused), l.project)

	if l.silent {
		_, err = s.signIn(t, l, privateProject)
		requireNoAnswerOfDispatch(t, err)
		dispatch.silent.Delete(l.person)
	}
	_, err = s.signIn(t, l, l.project, privateProject)
	requireRefusedFor(t, err, l.project)
	now, err := s.signIn(t, l, privateProject)
	require.NoError(t, err)
	require.Equal(t, []string{privateProject}, now.scope.Projects)

	page, err = now.tryRead(t, l.lost, l.lostAt)
	require.NoError(t, err)
	require.Equal(t, native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}, page)
	item := messageOf(now)(t, l.lost)
	require.Equal(t, native.RoleSendAnswer{
		PublicationID: item.DedupeKey, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalTopicNotInProject,
	}, now.send(t, item))
	claimed, err := now.tryClaim(t, l.lost)
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}, claimed)
	require.NotEqual(t, on.subject, now.subject)
	former := s.connect(t, now.credential)
	require.NoError(t, former.Publish(on.subject, nil))
	require.NoError(t, former.FlushWithContext(testnats.Context(t)))
	require.ErrorContains(t, former.LastError(), fmt.Sprintf("Permissions Violation for Publish to %q", on.subject))

	now.requireWaiting(t, l.kept, l.keptAt, keptMail)
	require.Equal(t, l.keptAt, now.claim(t, l.kept), "the epoch of a role that the session kept")
	later := comment(t, l.kept)
	requireStored(t, s.dispatch, later)
	now.requireWaiting(t, l.kept, l.keptAt, keptMail, later)
}

func TestAMachineWithAPersonsKeySeesWhatThatPersonSees(t *testing.T) {
	t.Parallel()
	const fullMember, limitedMember = "ada@example.com", "eve@elsewhere.example"
	dispatch := startDispatchAnswers(t, map[string][]string{privateProject: {fullMember}})
	s := &signIns{programs: startHub(t, roles.GroupService), google: oidctest.New(t)}
	s.googleKey = s.google.PublishKey(t, "google-key")
	database := testpg.URL(t)
	s.startAuthService(t, database, s.settings(t, dispatch)...)
	s.listPrivateProjects(t, privateProject)
	s.dispatch = s.newDispatch(t)
	s.startRoleService(t, s.tokenFile(t, roleServiceAccount, hubAudience, ""))
	public, private := s.role(openProject), s.role(privateProject)

	full := s.machineWithTheKeyOf(t, database, fullMember, "ses_full")
	require.Empty(t, full.scope.Projects)
	own := s.role("DOCS")
	epoch := full.claim(t, own)
	requireStored(t, full.sender, messageOf(full)(t, public))
	item := issueEvent(t, s.role("CORE"))
	item.Topic = contracts.RoleTopicPrefix + own
	requireStored(t, s.dispatch, item)
	full.requireWaiting(t, own, epoch, item)

	limited := s.machineWithTheKeyOf(t, database, limitedMember, "ses_limited")
	for _, outside := range []struct {
		from *session
		role string
	}{{full, private}, {limited, public}, {limited, private}} {
		require.Equal(t, native.RoleSendRefusalTopicNotInProject, outside.from.send(t, messageOf(outside.from)(t, outside.role)).Reason, "%s writes to %s", outside.from.identity, outside.role)
		claimed, err := outside.from.tryClaim(t, outside.role)
		require.NoError(t, err)
		require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}, claimed, "%s claims %s", outside.from.identity, outside.role)
	}
}

func (s *signIns) machineWithTheKeyOf(t *testing.T, database, person, sessionID string) *session {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, database)
	require.NoError(t, err)
	defer pool.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	require.NoError(t, err)
	credential := enroll.Credential{ID: uuid.New(), Operator: &person, Host: "example-host"}
	_, err = pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, $2, $3, $4, '{}'::jsonb, now() + interval '1 hour')`, credential.ID, person, credential.Host, "of-"+sessionID)
	require.NoError(t, err)
	launcher, err := enroll.New(&enroll.Service{Store: &store.Store{Pool: pool}, Lease: time.Hour, Sessions: oauthstore.New(pool)}, requests.PendingEnder{})
	require.NoError(t, err)
	_, err = launcher.Create(ctx, credential, enroll.Enrollment{Kind: "session", RuntimeID: "runtime-of-" + sessionID, Thumbprint: thumbprint, SessionID: &sessionID})
	require.NoError(t, err)

	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(s.broker), Key: key, Session: sessionID, HTTP: s.http, NoLauncherCredential: true,
		Paths:   []string{string(sessionpath.Legacy), string(sessionpath.Native)},
		Subject: s.identity(t, boxAccount, boxAudience, oauthwire.SubjectTokenTypeGoogle),
	})
	require.NoError(t, err)
	machine, err := s.sessionOf(t, broker, sessionID)
	require.NoError(t, err)
	return machine
}

func TestTheRoleServiceServesAgainOnceTheLoginDatabaseIsBack(t *testing.T) {
	t.Parallel()
	p := startHub(t, roles.GroupService)
	database := testpg.URL(t)
	relay := testnats.StartProxy(t, database)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	p.startAuthService(t, relay.URL(),
		"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+base64.RawURLEncoding.EncodeToString(public))
	admitServices(t, database, private)
	p.open = p.newSession(t, "ses_open", openWorkerAccount, daemonAccount)
	holder := p.newSession(t, "ses_holder", openWorkerAccount, daemonAccount)
	p.listPrivateProjects(t, privateProject)
	tokenFile := p.tokenFile(t, roleServiceAccount, hubAudience, "")
	writeToken := func(life time.Duration) {
		require.NoError(t, os.WriteFile(tokenFile, []byte(p.mintFor(t, life, roleServiceAccount, hubAudience, "")), 0o600))
	}
	writeToken(serviceLogin)
	begun := time.Now()
	p.startRoleService(t, tokenFile)
	process := p.service.Cmd.Process.Pid

	role := p.role(openProject)
	epoch := holder.claim(t, role)
	message := messageOf(p.open)
	before, during, after := message(t, role), message(t, role), message(t, role)
	requireStored(t, p.open.sender, before)

	relay.Cut()
	writeToken(natsgrant.MailLoginLife)
	requireStored(t, p.open.sender, during)
	t.Logf("%s after the token was written, a send is stored while the database is away", time.Since(begun))
	reason := p.awaitReadyz(t, "the role service's login to end", p.serviceURL, http.StatusServiceUnavailable)
	t.Logf("%s after the token was written, the role service is not ready: %s", time.Since(begun), reason)
	require.Contains(t, reason, "Authorization Violation")
	require.Greater(t, time.Since(begun), serviceLogin-hubRounding, "the role service serves until its login ends")
	_, err = p.open.trySend(t, after)
	require.ErrorIs(t, err, nats.ErrNoResponders)

	relay.Restore()
	back := time.Now()
	p.awaitReady(t, "the role service", p.serviceURL)
	t.Logf("%s after the database came back, the role service is ready", time.Since(back))
	select {
	case <-p.service.Exited:
		t.Fatalf("the process %d of the role service ended", process)
	default:
	}
	holder.requireWaiting(t, role, epoch, before, during)
	require.Equal(t, requireStored(t, p.open.sender, after), requireStored(t, p.open.sender, after))
	holder.requireWaiting(t, role, epoch, before, during, after)
}

func admitServices(t *testing.T, database string, key ed25519.PrivateKey) {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, database)
	require.NoError(t, err)
	defer pool.Close()
	row := natshold.Row{Gen: 1, Phase: string(natsgrant.OperatorPhaseReleased), Reason: "a new hub", UpdatedBy: operatorAccount, SignedAt: time.Now().UTC().Truncate(time.Microsecond)}
	row.Sig, err = signedrecord.Sign(key, signedrecord.HoldRow(row.Gen, row.Phase, row.HoldID, row.SignedAt))
	require.NoError(t, err)
	_, err = natshold.Store{Pool: pool, Schema: "public"}.Restore(ctx, row, natshold.RestoreJudge{
		Trust: func(*natshold.LogEntry) error { return nil },
		Admit: func([]natshold.LogEntry, []natshold.Record, natshold.Row) error { return nil },
	})
	require.NoError(t, err)
}
