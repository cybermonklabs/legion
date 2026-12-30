package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func inMemory(url string, side roleservice.Side) *Shifts {
	dial := func() (*nats.Conn, error) { return nats.Connect(url, nats.NoReconnect(), nats.ReconnectBufSize(-1)) }
	world := storetest.NewWorldOn(time.Now)
	world.Serve(roleservice.Groups{Small: roleservice.Group{Side: side}, Rest: roleservice.Group{Side: side}})
	return &Shifts{
		Calls: dial, Stores: dial, Left: leaves(time.Hour),
		Open: func(context.Context, *nats.Conn, *nats.Conn, *rolestore.Seen, marks.Owners, *roleservice.Signals, *slog.Logger) (roleservice.Stores, func(), error) {
			return world.Stores(), func() {}, nil
		},
	}
}

func leaves(left time.Duration) func(context.Context, *nats.Conn) (time.Duration, error) {
	return func(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
		_, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
		return left, err
	}
}

type service struct {
	url   string
	admin *nats.Conn
	base  string
	logs  *logtest.Buffer
	dials chan *nats.Conn
}

type loginSeeds struct{ calls, stores string }

func granted(t *testing.T) (loginSeeds, string) {
	t.Helper()
	successors, err := native.RoleChainReplyPrefix(native.RoleChainCallerListener, "listener-a")
	require.NoError(t, err)
	service := natsgrant.RoleService()
	service.Publish = append(service.Publish, successors+".>")
	calls, callsKey := testnats.User(t)
	stores, storesKey := testnats.User(t)
	_, others := testnats.User(t)
	quoted := func(subjects []string) string {
		var lines strings.Builder
		for _, subject := range subjects {
			fmt.Fprintf(&lines, "%q\n", subject)
		}
		return "[\n" + lines.String() + "]"
	}
	user := func(key string, grant natsgrant.Permissions) string {
		return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: %s, deny: %s }, subscribe: { allow: %s } } }",
			key, quoted(grant.Publish), quoted(grant.PublishDeny), quoted(grant.Subscribe))
	}
	return loginSeeds{calls, stores}, fmt.Sprintf("\nauthorization { users = [\n%s\n%s\n{ nkey: %q }\n] }\nno_auth_user: %q\n",
		user(callsKey, service), user(storesKey, natsgrant.RoleStorage()), others, others)
}

func startService(t *testing.T, trusted TrustedScopes, left func(context.Context, *nats.Conn) (time.Duration, error)) *service {
	t.Helper()
	return startChangedService(t, Values{Trusted: trusted}, left, func(*service, *Shifts) {})
}

func startChangedService(t *testing.T, values Values, left func(context.Context, *nats.Conn) (time.Duration, error), change func(*service, *Shifts)) *service {
	t.Helper()
	seeds, config := granted(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	s := &service{url: cluster.Servers[0].URL(), logs: &logtest.Buffer{}, dials: make(chan *nats.Conn, 64)}
	s.admin = testnats.Connect(t, s.url, nats.ReconnectBufSize(-1))
	rolestoretest.Provision(t, cluster, s.admin)
	rolestoretest.Private(t, s.admin)
	rolestoretest.Serve(t, s.admin, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})
	address, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s.base = "http://" + address.Addr().String()
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ended := make(chan error, 1)
	logger := slog.New(slog.NewJSONHandler(s.logs, nil))
	shifts := newShifts(values, logger)
	shifts.Left = left
	shifts.Calls = func() (*nats.Conn, error) {
		return nats.Connect(s.url, testnats.SeedOption(t, seeds.calls), nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.NoReconnect())
	}
	shifts.Stores = func() (*nats.Conn, error) {
		conn, err := nats.Connect(cluster.URL(), testnats.SeedOption(t, seeds.stores), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox), nats.NoReconnect(), nats.ReconnectBufSize(-1))
		if err == nil {
			s.dials <- conn
		}
		return conn, err
	}
	change(s, shifts)
	go func() { ended <- runOn(ctx, address, shifts, logger) }()
	t.Cleanup(func() {
		stop()
		require.NoError(t, testwait.Receive(t, "the service to stop", ended), s.logs.String())
	})
	awaitReady(t, s.base, http.StatusOK)
	return s
}

const askAgainAfter = 5 * time.Second

func (s *service) ask(t *testing.T, subject, replies string, scope *native.CanonicalScope, request []byte) []byte {
	t.Helper()
	message := &nats.Msg{Subject: subject, Data: request, Header: nats.Header{}}
	if scope != nil {
		authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: scope})
		require.NoError(t, err)
		message.Header.Set(rolecaller.AuthorityHeader, string(authority))
	}
	conn := testnats.Connect(t, s.url, nats.CustomInboxPrefix(replies))
	defer conn.Close()
	whole := testwait.Context(t)
	for {
		try, done := context.WithTimeout(whole, askAgainAfter)
		answer, err := conn.RequestMsgWithContext(try, message)
		done()
		if errors.Is(err, context.DeadlineExceeded) && whole.Err() == nil {
			continue
		}
		require.NoError(t, err, s.logs.String())
		return answer.Data
	}
}

func (s *service) call(t *testing.T, verb, session string, inSubject native.CanonicalScope, stated *native.CanonicalScope, request []byte) []byte {
	t.Helper()
	contextID := sessionContext(t, session, inSubject)
	subject, err := native.RoleCallSubject(verb, session, contextID)
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, session, contextID)
	require.NoError(t, err)
	return s.ask(t, subject, replies, stated, request)
}

func (s *service) claim(t *testing.T, session string, inSubject native.CanonicalScope, stated *native.CanonicalScope) native.RoleClaimAnswer {
	t.Helper()
	request, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft})
	require.NoError(t, err)
	answer, err := native.DecodeRoleClaimAnswer(s.call(t, native.RoleCallVerbClaim, session, inSubject, stated, request))
	require.NoError(t, err)
	return answer
}

func (s *service) holds(t *testing.T, session string) uint64 {
	t.Helper()
	return s.holdsUnder(t, session, "")
}

func (s *service) holdsUnder(t *testing.T, session, owner string) uint64 {
	t.Helper()
	acme := named("ACME")
	acme.Owner = owner
	_, err := presence.Write(testwait.Context(t), s.admin, session, native.Presence{
		SessionID: session, ClientInstanceID: "p1", Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
	})
	require.NoError(t, err)
	return testwait.Until(t, "the role", func() (native.RoleClaimAnswer, bool) {
		answer := s.claim(t, session, acme, &acme)
		return answer, answer.Result == native.RoleClaimResultHeld
	}).HolderEpoch
}

func (s *service) pushesTo(t *testing.T, session string, scope native.CanonicalScope) <-chan *nats.Msg {
	t.Helper()
	live, err := native.SessionLiveSubject(session, sessionContext(t, session, scope))
	require.NoError(t, err)
	pushes := make(chan *nats.Msg, 100)
	_, err = s.admin.ChanSubscribe(live, pushes)
	require.NoError(t, err)
	require.NoError(t, s.admin.FlushWithContext(testwait.Context(t)))
	return pushes
}

// TestTheProgramServesARole takes one message from its sender to its receipt over the wire.
func TestTheProgramServesARole(t *testing.T) {
	t.Parallel()
	s := startService(t, nil, leaves(time.Hour))
	acme, holder := named("ACME"), "ses_holder"
	held := native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.holds(t, holder)}
	pushes := s.pushesTo(t, holder, acme)

	send := sendOf(t, "publish.one", acme, map[string]any{"topic": "notifications.role.ACME.reviewer"})
	send.Project, send.Projects = "ACME", []string{"ACME"}
	require.Equal(t, native.RoleSendOutcomeDelivered, newSession(t, s.url, sender, acme).send(t, send).Outcome, s.logs.String())
	testwait.Receive(t, "the push that says that mail waits", pushes)

	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held})
	require.NoError(t, err)
	page, err := native.DecodeRoleCatchupAnswer(s.call(t, native.RoleCallVerbCatchup, holder, acme, &acme, request))
	require.NoError(t, err)
	require.Equal(t, native.RoleCatchupResultPage, page.Result)
	require.Len(t, page.Copies, 1)
	require.Contains(t, page.Copies[0].Body, "read this")

	request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq})
	require.NoError(t, err)
	done, err := native.DecodeRoleEndAnswer(s.call(t, native.RoleCallVerbReceipt, holder, acme, &acme, request))
	require.NoError(t, err)
	require.Equal(t, native.RoleEndResultDone, done.Result)

	subject, err := native.RoleHoldersSubject("dispatch-a")
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerDispatch, "dispatch-a", "")
	require.NoError(t, err)
	request, err = native.EncodeRoleHoldersRequest(native.RoleHoldersRequest{})
	require.NoError(t, err)
	all := behind("dispatch:dispatch-a", everyProject())
	holders, err := native.DecodeRoleHoldersAnswer(s.ask(t, subject, replies, &all, request))
	require.NoError(t, err)
	require.Len(t, holders.Holders, 1, "%+v", holders)
	require.Equal(t, holder, holders.Holders[0].Session)
}

// TestTheProgramCountsTheRolesThatAnOwnerHoldsBack has two owners that have not put their marks right, and
// a role that a session of one of them holds.
func TestTheProgramCountsTheRolesThatAnOwnerHoldsBack(t *testing.T) {
	t.Parallel()
	owners := marks.Owners{"owner-1": {}, "owner-2": {}}
	s := startChangedService(t, Values{Owners: owners}, leaves(time.Hour), func(_ *service, shifts *Shifts) {
		shifts.Options.PassEvery = 200 * time.Millisecond
	})
	s.holdsUnder(t, "ses_holder", "owner-1")
	testwait.Eventually(t, "the role that owner-1 holds back", func() bool {
		return strings.Contains(scrape(t, s.base), heldBack("owner-1", 1))
	})
	require.Contains(t, scrape(t, s.base), heldBack("owner-2", 0))
}

// TestWhatACallerHears holds each fault of a call to its answer. The service's login may answer a listener
// that reads successors here, which natsgrant.RoleService leaves out.
func TestWhatACallerHears(t *testing.T) {
	t.Parallel()
	infra := native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "infra"}
	own := func(project string) native.CanonicalScope { return behind("daemon:infra", named(project)) }
	s := startService(t, TrustedScopes{{infra.Kind, infra.Identity}: own("INFRA")}, leaves(time.Hour))
	s.holds(t, "ses_holder")
	acme, core := named("ACME"), named("CORE")

	for what, stated := range map[string]*native.CanonicalScope{"no scope": nil, "the scope of another context": &core} {
		got := s.claim(t, "ses_other", acme, stated)
		require.Equal(t, native.RoleClaimResultUnavailable, got.Result, what)
		require.EqualValues(t, unreadableMs, got.RetryAfterMs, what)
	}
	garbled, err := native.DecodeRoleClaimAnswer(s.call(t, native.RoleCallVerbClaim, "ses_other", acme, &acme, []byte(`{"protocol":1}`)))
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: unreadableMs}, garbled)

	read := func(kind, identity, project string, stated native.CanonicalScope) native.LeaseResult {
		subject, err := native.RoleServiceSubject(native.RoleCallVerbRead, kind, identity, "")
		require.NoError(t, err)
		replies, err := native.RoleServiceReplyPrefix(kind, identity, "")
		require.NoError(t, err)
		request, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: project})
		require.NoError(t, err)
		answer, err := native.DecodeRoleLeaseRead(s.ask(t, subject, replies, &stated, request))
		require.NoError(t, err)
		return answer.Result
	}
	require.Equal(t, native.LeaseResultLease, read(native.RoleCallerDispatch, "dispatch-a", "ACME", behind("dispatch:dispatch-a", everyProject())))
	require.Equal(t, native.LeaseResultNotAllowed, read(native.RoleCallerDispatch, "dispatch-a", "ACME", behind("dispatch:dispatch-a", named("ACME"))), "less than a Dispatch's one scope")
	require.Equal(t, native.LeaseResultNotAllowed, read(infra.Kind, infra.Identity, "INFRA", own("ACME")), "another scope than its row")
	require.Contains(t, s.logs.String(), "role call refused for its scope")
	require.Equal(t, native.LeaseResultNotAllowed, read(infra.Kind, infra.Identity, "ACME", own("INFRA")), "another project than its own")

	subject, err := native.RoleChainSubject(native.RoleChainCallerListener, "listener-a")
	require.NoError(t, err)
	replies, err := native.RoleChainReplyPrefix(native.RoleChainCallerListener, "listener-a")
	require.NoError(t, err)
	ask := native.RoleChainRequest{Kind: "chain", Session: "ses_holder"}
	request, err := native.EncodeRoleChainRequest(ask)
	require.NoError(t, err)
	chain, err := native.DecodeRoleChainAnswer(s.ask(t, subject, replies, nil, request), ask)
	require.NoError(t, err)
	require.Equal(t, native.RoleChainOutcomePage, chain.Outcome)
	refused, err := native.DecodeRoleChainAnswer(s.ask(t, subject, replies, nil, []byte(`{"protocol":2}`)), ask)
	require.NoError(t, err)
	require.Equal(t, native.RoleChainRefusalUnknownProtocol, refused.Reason)
}

func TestTheRecordsOfASessionNameNoPerson(t *testing.T) {
	t.Parallel()
	principal := func(session string, scope native.CanonicalScope) string {
		scope.Owner = "owner-1"
		caller := callerOf(native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: session, Session: session, Scope: scope}, "context-1")
		require.Equal(t, rolelease.Caller{
			Kind: rolelease.CallerSession, Principal: caller.Principal, Session: session, Context: "context-1", Owner: "owner-1", Projects: scope.Projects,
		}, caller)
		return caller.Principal
	}
	readOnly := named("ACME")
	readOnly.ReadOnly = true
	one := principal("ses_a", named("ACME"))
	require.Regexp(t, "^[0-9a-f]{64}$", one)
	require.Equal(t, one, principal("ses_b", named("ACME")), "two sessions of one person")
	for what, other := range map[string]native.CanonicalScope{
		"another person": behind("person:hopper@example.com", named("ACME")), "other projects": named("ACME", "CORE"), "a read-only sign-in": readOnly,
	} {
		require.NotEqual(t, one, principal("ses_a", other), what)
	}
}

// TestAForeignInboxGetsNoAnswer sends a call whose answer would go to somebody else, and the question of
// Dispatch alone, who holds every role, from a session.
func TestAForeignInboxGetsNoAnswer(t *testing.T) {
	t.Parallel()
	s := startService(t, nil, leaves(time.Hour))
	s.holds(t, "ses_holder")
	acme := named("ACME")
	contextID := sessionContext(t, "ses_other", acme)
	subject, err := native.RoleCallSubject(native.RoleCallVerbClaim, "ses_other", contextID)
	require.NoError(t, err)
	victim, err := s.admin.SubscribeSync("_INBOX_envoy.session.ses_victim.>")
	require.NoError(t, err)
	require.NoError(t, s.admin.PublishRequest(subject, "_INBOX_envoy.session.ses_victim.x", []byte("{}")))
	ofDispatch := native.RoleServicePrefix + native.RoleHoldersVerb + ".session.ses_victim." + contextID
	require.NoError(t, s.admin.PublishRequest(ofDispatch, "_INBOX_envoy.session.ses_victim."+contextID+".x", []byte("{}")))
	testwait.Until(t, "both refusals in the log", func() (string, bool) {
		logs := s.logs.String()
		return logs, strings.Count(logs, "role call not answered") == 2
	})
	pending, _, err := victim.Pending()
	require.NoError(t, err)
	require.Zero(t, pending)
}

// TestTheProgramGoesOnWithNewStores ends the connection to the stores, as the hub does after a login.
func TestTheProgramGoesOnWithNewStores(t *testing.T) {
	t.Parallel()
	s := startService(t, nil, leaves(time.Hour))
	epoch := s.holds(t, "ses_holder")
	first := testwait.Receive(t, "the first connection", s.dials)
	first.Close()
	testwait.Receive(t, "the next connection", s.dials)
	require.Equal(t, epoch, s.holds(t, "ses_holder"), "the same session keeps its epoch")
}

// TestNoCallIsLostWhileOneShiftFollowsAnother sends claims without a pause through three changes of the shift.
func TestNoCallIsLostWhileOneShiftFollowsAnother(t *testing.T) {
	t.Parallel()
	const life, late = 4 * time.Second, 2 * time.Second
	s := startService(t, nil, leaves(life))
	epoch, acme := s.holds(t, "ses_holder"), named("ACME")
	first := testwait.Receive(t, "the first connection to the stores", s.dials)
	var over atomic.Bool
	var callers sync.WaitGroup
	calls := make([]int, 4)
	for i := range calls {
		callers.Go(func() {
			for ; !over.Load() && !t.Failed(); calls[i]++ {
				began := time.Now()
				answer := s.claim(t, "ses_holder", acme, &acme)
				if took := time.Since(began); answer.Result != native.RoleClaimResultHeld || answer.HolderEpoch != epoch || took > late {
					t.Errorf("a claim hears %+v after %v", answer, took)
				}
			}
		})
	}
	for range 3 {
		testwait.Receive(t, "the next connection to the stores", s.dials)
	}
	testwait.Eventually(t, "the end of the first shift", first.IsClosed)
	over.Store(true)
	callers.Wait()
	require.NotContains(t, calls, 0, "a caller made no call")
}

func fill(t *testing.T, s *service, role string, messages int) {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	signals := roleservice.NewSignals(metrics.New())
	stores, end, err := rolestore.Open(testwait.Context(t), s.admin, s.admin, rolestore.NewSeen(time.Now), nil, signals, logger)
	require.NoError(t, err)
	defer end()
	engine := roleservice.New(stores, roleservice.Options{Now: time.Now, Logger: logger, Signals: signals})
	by := rolelease.Caller{Kind: rolelease.CallerSession, Session: sender, Projects: []string{"ACME"}}
	ctx := testwait.Context(t)
	var sends errgroup.Group
	sends.SetLimit(32)
	for i := range messages {
		id, topic := fmt.Sprintf("waits.%d", i), "notifications.role.ACME."+role
		body := envelope(t, id, map[string]any{"topic": topic})
		sends.Go(func() error {
			for {
				answer, err := engine.Send(ctx, by, roleservice.SendRequest{
					Role: role, Project: "ACME", ID: id, Origin: topic, Mode: native.RoleDeliveryOrdinary, Envelope: body,
				})
				if err != nil || answer.Result == native.RoleSendOutcomeStored {
					return err
				}
				if answer.Result != native.RoleSendOutcomeUnavailable {
					return fmt.Errorf("the send of %s hears %+v", id, answer)
				}
				select {
				case <-time.After(time.Duration(answer.RetryAfterMs) * time.Millisecond):
				case <-ctx.Done():
					return fmt.Errorf("the send of %s hears %+v: %w", id, answer, ctx.Err())
				}
			}
		})
	}
	require.NoError(t, sends.Wait())
}

const (
	waitingMessages = 300
	freeReads       = 100
)

type heldPass struct {
	*service
	epoch uint64
	first *nats.Conn
	calls *nats.Conn
	ends  time.Time
	cut   chan time.Time
	open  chan struct{}

	mu    sync.Mutex
	asked int
	read  map[string]int
}

type heldMail struct {
	rolemailbox.Store
	pass *heldPass
}

func (m heldMail) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	if !m.pass.free() {
		cut, _ := ctx.Deadline()
		select {
		case m.pass.cut <- cut:
		default:
		}
		select {
		case <-m.pass.open:
		case <-ctx.Done():
			return rolemailbox.Copy{}, ctx.Err()
		}
	}
	m.pass.mu.Lock()
	m.pass.read[subject]++
	m.pass.mu.Unlock()
	return m.Store.Read(ctx, subject)
}

func startHeldPass(t *testing.T, life time.Duration) *heldPass {
	t.Helper()
	p := &heldPass{cut: make(chan time.Time, 1), open: make(chan struct{}), read: map[string]int{}}
	p.service = startChangedService(t, Values{}, leaves(life), func(s *service, shifts *Shifts) {
		fill(t, s, "tester", waitingMessages)
		shifts.Options.PassEvery = time.Second
		calls := shifts.Calls
		shifts.Calls = func() (*nats.Conn, error) {
			conn, err := calls()
			if p.calls == nil {
				p.calls = conn
			}
			return conn, err
		}
		left := shifts.Left
		shifts.Left = func(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
			if p.ends.IsZero() {
				p.ends = time.Now().Add(life)
			}
			return left(ctx, conn)
		}
		open, opened := shifts.Open, false
		shifts.Open = func(ctx context.Context, conn, calls *nats.Conn, seen *rolestore.Seen, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
			stores, end, err := open(ctx, conn, calls, seen, owners, signals, logger)
			if opened {
				stores.Mail = heldMail{stores.Mail, p}
			}
			opened = true
			return stores, end, err
		}
	})
	p.epoch = p.holds(t, "ses_holder")
	p.first = testwait.Receive(t, "the first connection to the stores", p.dials)
	return p
}

func (p *heldPass) free() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	return p.asked <= freeReads
}

func (p *heldPass) readTwice() (twice int, whole bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, reads := range p.read {
		if reads > 1 {
			twice++
		}
	}
	return twice, len(p.read) >= waitingMessages
}

func TestAShiftFollowsAlsoWhenItsFirstPassIsLong(t *testing.T) {
	t.Parallel()
	p, acme := startHeldPass(t, 12*time.Second), named("ACME")
	send := sendOf(t, "publish.one", acme, map[string]any{"topic": "notifications.role.ACME.reviewer"})
	send.Project, send.Projects = "ACME", []string{"ACME"}
	require.Equal(t, native.RoleSendOutcomeDelivered, newSession(t, p.url, sender, acme).send(t, send).Outcome, p.logs.String())

	cut := testwait.Receive(t, "the first pass of the next shift", p.cut)
	require.WithinRange(t, cut, p.ends.Add(-12*time.Second), p.ends, "the pass is not cut before the hub ends the last login")
	pushes := p.pushesTo(t, "ses_holder", acme)
	testwait.Receive(t, "a push for the message whose first push nobody heard, before the pass of the next shift is whole", pushes)

	testwait.Eventually(t, "the end of the first shift, before the pass of the next one is whole", p.first.IsClosed)
	close(p.open)
	require.Equal(t, p.epoch, p.claim(t, "ses_holder", acme, &acme).HolderEpoch, p.logs.String())
}

var loseOne = map[string]func(p *heldPass){
	"the calls":  func(p *heldPass) { p.calls.Close() },
	"the stores": func(p *heldPass) { p.first.Close() },
}

func TestAFirstPassEndsWithTheConnectionsThatServedBeside(t *testing.T) {
	t.Parallel()
	for name, lose := range loseOne {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := startHeldPass(t, 16*time.Second)
			testwait.Receive(t, "the first pass of the next shift", p.cut)
			lose(p)
			testwait.Eventually(t, "the end of the pass", func() bool {
				return strings.Contains(p.logs.String(), "the first pass on a new connection was not whole")
			})
			require.Contains(t, p.logs.String(), context.Canceled.Error())
			require.NotContains(t, p.logs.String(), context.DeadlineExceeded.Error())
			close(p.open)
			awaitReady(t, p.base, http.StatusOK)
			require.Equal(t, p.epoch, p.holds(t, "ses_holder"), p.logs.String())
			twice := testwait.Until(t, "a read of every message", p.readTwice)
			require.Less(t, twice, freeReads/2, "what the pass had read before it was cut was read again")
		})
	}
}

func TestNobodyWaitsForAPassAfterAConnectionWasLost(t *testing.T) {
	t.Parallel()
	for name, lose := range loseOne {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := startHeldPass(t, time.Hour)
			lost := time.Now()
			lose(p)
			awaitReady(t, p.base, http.StatusOK)
			require.Equal(t, p.epoch, p.holds(t, "ses_holder"), p.logs.String())
			require.Less(t, time.Since(lost), firstPass/2, "the callers waited until the pass of the next shift was cut")
			close(p.open)
		})
	}
}

func TestANextShiftWhoseStoresCloseAtOnceEndsNothing(t *testing.T) {
	t.Parallel()
	opened := make(chan struct{}, 64)
	s := startChangedService(t, Values{}, leaves(8*time.Second), func(_ *service, shifts *Shifts) {
		open, opens := shifts.Open, 0
		shifts.Open = func(ctx context.Context, conn, calls *nats.Conn, seen *rolestore.Seen, owners marks.Owners, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
			stores, end, err := open(ctx, conn, calls, seen, owners, signals, logger)
			if opens++; opens == 2 {
				conn.Close()
			}
			opened <- struct{}{}
			return stores, end, err
		}
	})
	epoch := s.holds(t, "ses_holder")
	for _, shift := range []string{"first", "second", "third"} {
		testwait.Receive(t, "the stores of the "+shift+" shift", opened)
	}
	require.Equal(t, epoch, s.holds(t, "ses_holder"), s.logs.String())
}

func TestCallsAreAnsweredWhereTheNextShiftHasNoStores(t *testing.T) {
	t.Parallel()
	var first *nats.Conn
	s := startChangedService(t, Values{}, leaves(time.Hour), func(_ *service, shifts *Shifts) {
		calls := shifts.Calls
		shifts.Calls = func() (*nats.Conn, error) {
			conn, err := calls()
			if first == nil {
				first = conn
				return conn, err
			}
			shifts.Stores = func() (*nats.Conn, error) { return nil, errors.New("no stores any more") }
			return conn, err
		}
	})
	listener := newStandIn(t, s.url, accepted())
	s.holds(t, "ses_holder")
	first.Close()
	awaitReady(t, s.base, http.StatusOK)
	acme := named("ACME")
	require.Equal(t, native.RoleClaimResultUnavailable, s.claim(t, "ses_holder", acme, &acme).Result, s.logs.String())
	request := sendOf(t, "publish.a", acme, map[string]any{"topic": "notifications.role.ACME.reviewer"})
	request.Project, request.Projects = "ACME", acme.Projects
	if got := newSession(t, s.url, sender, acme).send(t, request); got.Outcome != native.RoleSendOutcomeUnavailable || listener.count.Load() != 0 {
		t.Errorf("a send hears %+v, and a listener got %d messages that the holder never reads", got, listener.count.Load())
	}
}

// TestAServiceWithoutItsStoresTakesNoRequest has another replica beside the service. Both are on one server of
// the hub, since NATS gives a request to a taker on the caller's own server first.
func TestAServiceWithoutItsStoresTakesNoRequest(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	url := cluster.Servers[0].URL()
	mailboxes := topology.RoleMailStreamOf("INFRA", "reviewer").Name()
	admin := testnats.Connect(t, url)
	rolestoretest.Provision(t, cluster, admin)
	rolestoretest.Private(t, admin)
	rolestoretest.Serve(t, admin, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})
	rolestoretest.Delete(t, admin, mailboxes)
	rolestoretest.Delete(t, admin, "KV_"+native.MarksBucket)

	beside, stopBeside, besideEnded := runShifts(t, inMemory(url, roleservice.SideService))
	awaitReady(t, beside, http.StatusOK)
	shifts := inMemory(url, roleservice.SideService)
	shifts.Open = rolestore.Open
	base, _, _ := runShifts(t, shifts)
	session := newSession(t, url, sender, named("INFRA"))
	takesNothing := func(why string) {
		t.Helper()
		said := testwait.Until(t, "/readyz to say "+why, func() (string, bool) {
			code, body := health(t, base, "/readyz")
			return body.Error, code == http.StatusOK || strings.Contains(body.Error, why)
		})
		for range 20 {
			if got := session.send(t, sendOf(t, "publish."+id.New(), named("INFRA"), nil)); got.Outcome != native.RoleSendOutcomeStored {
				t.Fatalf("beside a service that says %q, a send hears %+v", said, got)
			}
		}
		if said == "" {
			t.Fatal("the service is ready without its stores")
		}
	}
	takesNothing(mailboxes)
	spoiled := rolestoretest.Configs()[mailboxes]
	spoiled.MaxAge = time.Hour
	rolestoretest.Make(t, cluster, admin, spoiled)
	takesNothing(mailboxes + " drops an unread message after 1h0m0s")

	rolestoretest.Lose(t, cluster, admin, mailboxes)
	takesNothing(native.MarksBucket)
	rolestoretest.Make(t, cluster, admin, rolestoretest.Configs()["KV_"+native.MarksBucket])
	awaitReady(t, base, http.StatusOK)
	stopBeside()
	require.NoError(t, testwait.Receive(t, "the other replica to stop", besideEnded))
	require.Equal(t, native.RoleSendOutcomeStored, session.send(t, sendOf(t, "publish.after", named("INFRA"), nil)).Outcome)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	mail, err := js.StreamInfo(mailboxes)
	require.NoError(t, err)
	require.EqualValues(t, 1, mail.State.Msgs, "the send is in the store that was made right")
}

type storesAll struct{}

func (storesAll) Send(_ context.Context, _ Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: "event-1"}, nil
}

// TestAStopAnswersEveryRequestThatHasCome stops an endpoint while requests wait on its connection. A
// request that is turned away then would tell its caller to wait for a replica that is there.
func TestAStopAnswersEveryRequestThatHasCome(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	session := newSession(t, url, sender, named("INFRA"))
	answers, err := session.conn.SubscribeSync(session.replies + ".>")
	require.NoError(t, err)
	for round := range 20 {
		endpoint, err := Serve(testnats.Connect(t, url), storesAll{}, nil, NewSends(metrics.New()), slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		require.NoError(t, endpoint.conn.Flush())
		for i := range maxSends {
			request := encoded(t, sendOf(t, fmt.Sprintf("publish.%d", i), named("INFRA"), nil))
			require.NoError(t, session.conn.PublishRequest(session.subject, fmt.Sprintf("%s.%d-%d", session.replies, round, i), request))
		}
		require.NoError(t, session.conn.Flush())
		require.NoError(t, endpoint.conn.Flush())
		require.NoError(t, endpoint.Stop(testwait.Context(t)))
		require.NoError(t, endpoint.conn.Flush())
		for range maxSends {
			message, err := answers.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			answer, err := native.DecodeRoleSendAnswer(message.Data)
			require.NoError(t, err)
			require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome, "round %d: %+v", round, answer)
		}
	}
}

func TestTheProgramLimitsTheSendsOfASession(t *testing.T) {
	t.Parallel()
	s := startChangedService(t, Values{Limit: ratelimit.Limit{Every: time.Hour, Burst: 1}}, leaves(time.Hour), func(*service, *Shifts) {})
	acme := named("ACME")
	session, send := newSession(t, s.url, sender, acme), sendOf(t, "publish.one", acme, map[string]any{"topic": "notifications.role.ACME.reviewer"})
	send.Project, send.Projects = "ACME", []string{"ACME"}
	require.Equal(t, native.RoleSendOutcomeStored, session.send(t, send).Outcome, s.logs.String())
	require.Equal(t, native.RoleUnavailableSenderRateLimited, session.send(t, send).Reason, s.logs.String())
}

func TestTheLimitCountsTheSendsOfOneSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		require.Nil(t, chargeOf(ratelimit.Limit{}))
		charge := chargeOf(ratelimit.Limit{Every: 30 * time.Second, Burst: 2})
		waits := []time.Duration{charge("ses_a"), charge("ses_a"), charge("ses_a"), charge("ses_b")}
		time.Sleep(20 * time.Second)
		waits = append(waits, charge("ses_a"))
		time.Sleep(10 * time.Second)
		require.Equal(t, []time.Duration{0, 0, 30 * time.Second, 0, 10 * time.Second, 0}, append(waits, charge("ses_a")))
	})
}
