package rolescenarios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var reviewer = rolelease.Role{Project: "ACME", Name: "reviewer"}

type rig struct {
	t                *testing.T
	cluster          *testnats.Cluster
	admin            *nats.Conn
	clock            *movingClock
	replicas         []*replica
	daemon, dispatch *caller
	operator         *caller
	catchup          *nats.Conn
	options          []nats.Option
}

type replica struct {
	r       *rig
	series  *metrics.Registry
	signals *roleservice.Signals
	seen    *rolestore.Seen
	change  []func(roleservice.Stores) roleservice.Stores
	engine  *roleservice.Engine
	stores  *nats.Conn
	pushes  *nats.Conn
	end     func()
	calls   *nats.Conn
	down    atomic.Bool
}

func newRig(t *testing.T, change ...func(roleservice.Stores) roleservice.Stores) *rig {
	t.Helper()
	r := &rig{t: t, cluster: testnats.StartCluster(t, 3), clock: &movingClock{}}
	r.admin = testnats.Connect(t, r.cluster.URL())
	rolestoretest.Provision(t, r.cluster, r.admin)
	rolestoretest.Private(t, r.admin)
	rolestoretest.WriterBack(t, r.admin, time.Hour)
	r.serve(groupOf(service), groupOf(service))
	for range 2 {
		p := r.replica(change...)
		p.start()
		r.replicas = append(r.replicas, p)
	}
	r.programs()
	return r
}

func (r *rig) programs() {
	r.t.Helper()
	under := func(kind string) *caller {
		return r.caller(kind, "acme", native.CanonicalScope{
			Scope: native.RoleScopeNamed, Projects: []string{"ACME"}, OnBehalfOf: native.RoleServiceOnBehalfOf(kind, "acme"),
		})
	}
	r.daemon, r.operator = under(native.RoleCallerDaemon), under(native.RoleCallerOperator)
	dispatch, err := native.RoleServiceDispatchScope("dispatch-a")
	if err != nil {
		r.t.Fatal(err)
	}
	r.dispatch = r.caller(native.RoleCallerDispatch, "dispatch-a", dispatch)
	replies, err := native.RoleChainReplyPrefix(native.RoleChainCallerCatchup, "catchup-a")
	if err != nil {
		r.t.Fatal(err)
	}
	r.catchup = r.connect(replies + "." + native.RoleReplyToken)
}

func (r *rig) connect(replies string) *nats.Conn {
	r.t.Helper()
	return testnats.Connect(r.t, r.cluster.URL(), append([]nats.Option{nats.CustomInboxPrefix(replies)}, r.options...)...)
}

func (r *rig) replica(change ...func(roleservice.Stores) roleservice.Stores) *replica {
	r.t.Helper()
	series := metrics.New()
	p := &replica{r: r, series: series, signals: roleservice.NewSignals(series), seen: rolestore.NewSeen(r.clock.Now), change: change}
	p.opens(r.cluster.URL())
	return p
}

func (p *replica) opens(url string) {
	t := p.r.t
	t.Helper()
	conn, pushes, logger := testnats.Connect(t, url), testnats.Connect(t, url), slog.New(slog.DiscardHandler)
	stores, end, err := rolestore.Open(testwait.Context(t), conn, pushes, p.seen, p.signals, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	stores = p.r.clock.on(stores)
	for _, c := range p.change {
		stores = c(stores)
	}
	p.stores, p.pushes, p.end = conn, pushes, end
	p.engine = roleservice.New(stores, roleservice.Options{Now: p.r.clock.Now, Logger: logger, Signals: p.signals})
}

func (p *replica) start() {
	t := p.r.t
	t.Helper()
	p.calls = testnats.Connect(t, p.r.cluster.URL())
	logger, sends := slog.New(slog.DiscardHandler), server.NewSends(metrics.New())
	engine := func() *roleservice.Engine { return p.engine }
	pass := server.NewPass(p.calls, logger, sends)
	own := server.Own{Engine: engine, Next: pass, Sends: sends, Logger: logger}
	endpoint, err := server.Serve(p.calls, own, trusted(t), sends, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(endpoint.AnswerCalls(engine, pass), p.calls.FlushWithContext(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	p.down.Store(false)
}

func (p *replica) dies() {
	p.down.Store(true)
	p.calls.Close()
}

func (r *rig) onlyThrough(p *replica, do func()) {
	r.t.Helper()
	for _, other := range r.replicas {
		other.dies()
	}
	p.start()
	do()
	p.dies()
	for _, other := range r.replicas {
		other.start()
	}
}

func trusted(t *testing.T) server.TrustedScopes {
	t.Helper()
	row := func(kind string) string {
		return `{"kind":"` + kind + `","identity":"acme","scope":{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":0}}`
	}
	values, err := server.ReadSettings([]string{
		"NATS_URLS=nats://127.0.0.1:4222", "NATS_SERVICE_TOKEN_FILE=/dev/null",
		`ENVOY_ROLE_TRUSTED_SCOPES=[` + row(native.RoleCallerDaemon) + "," + row(native.RoleCallerOperator) + `]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	return values.Trusted
}

const (
	service  = roles.GroupService
	listener = roles.GroupListener
)

func groupOf(side roles.GroupSide, names ...string) roles.Group {
	return roles.Group{Side: side, Roles: names}
}

func (r *rig) serve(small, rest roles.Group) {
	r.t.Helper()
	rolestoretest.Serve(r.t, r.admin, small, rest)
}

func (r *rig) dropSmallGroup() {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		record := &nats.StreamPurgeRequest{Subject: "$KV." + bucket + "." + bus.RoleGroupSmall}
		if err := js.PurgeStream("KV_"+bucket, record); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) privateProjects(projects ...string) {
	r.t.Helper()
	rolestoretest.Private(r.t, r.admin, projects...)
	r.forgetProjects()
}

func (r *rig) forgetProjects() {
	r.t.Helper()
	testwait.Span(r.t, 2100*time.Millisecond, "a replica keeps its answer about a project for two seconds")
}

func (r *rig) lose(stream string) {
	r.t.Helper()
	rolestoretest.Lose(r.t, r.cluster, r.admin, stream)
}

func (r *rig) awaitWholePass() {
	r.t.Helper()
	for _, p := range r.replicas {
		testwait.Until(r.t, "a whole pass", func() (error, bool) {
			err := p.engine.Pass(testwait.Context(r.t))
			return err, err == nil
		})
	}
}

func (r *rig) pass() {
	r.t.Helper()
	for _, p := range r.replicas {
		if p.down.Load() {
			continue
		}
		if err := p.engine.Pass(testwait.Context(r.t)); err != nil {
			r.t.Errorf("a pass: %v", err)
		}
	}
}

func answered[T any](t *testing.T, call func() T, unavailable func(T) bool) T {
	t.Helper()
	return testwait.Until(t, "an answer other than unavailable", func() (T, bool) {
		got := call()
		return got, !unavailable(got)
	})
}

const answerWait = 2 * time.Second

func (r *rig) ask(conn *nats.Conn, subject string, header nats.Header, request []byte) *nats.Msg {
	r.t.Helper()
	return testwait.Until(r.t, "an answer on "+subject, func() (*nats.Msg, bool) {
		ctx, done := context.WithTimeout(testwait.Context(r.t), answerWait)
		defer done()
		answer, err := conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Header: header, Data: request})
		return answer, err == nil
	})
}

type caller struct {
	kind, identity, context string
	scope                   native.CanonicalScope
	conn                    *nats.Conn
}

func (r *rig) caller(kind, identity string, scope native.CanonicalScope) *caller {
	r.t.Helper()
	c := &caller{kind: kind, identity: identity, scope: scope}
	var err error
	switch kind {
	case native.RoleCallerSession:
		c.context, err = scope.ContextID(identity)
	case native.RoleCallerListener:
		c.context, err = native.ListenerContextID(identity, scope)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(kind, identity, c.context)
	if err != nil {
		r.t.Fatal(err)
	}
	c.conn = r.connect(replies)
	return c
}

type agent struct {
	r       *rig
	by      *caller
	process string
	modes   []string
	role    rolelease.Role
	epoch   uint64
	gapAt   uint64
}

const lovelace = "person:lovelace@example.com"

func (r *rig) agent(session string, projects ...string) *agent {
	r.t.Helper()
	return r.agentOf(lovelace, session, projects...)
}

func (r *rig) agentOf(person, session string, projects ...string) *agent {
	r.t.Helper()
	if projects == nil {
		projects = []string{reviewer.Project}
	}
	return r.agentOfMember(native.TokenMemberFull, person, session, projects...)
}

func (r *rig) agentOfMember(member, person, session string, projects ...string) *agent {
	r.t.Helper()
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: projects, Owner: "owner-1", OnBehalfOf: person, Member: member}
	return &agent{r: r, process: "p1", role: reviewer, by: r.caller(native.RoleCallerSession, session, scope)}
}

func callOf[Q, A any](a *agent, verb string, ask Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	a.r.t.Helper()
	request, err := encode(ask)
	if err != nil {
		a.r.t.Fatal(err)
	}
	subject, err := native.RoleCallSubject(verb, a.by.identity, a.by.context)
	if err != nil {
		a.r.t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &a.by.scope})
	if err != nil {
		a.r.t.Fatal(err)
	}
	answer := a.r.ask(a.by.conn, subject, nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, request)
	decoded, err := decode(answer.Data)
	if err != nil {
		a.r.t.Fatalf("%s hears %q on %s: %v", a.by.identity, answer.Data, subject, err)
	}
	return decoded
}

func (a *agent) triesToClaim(mode string, change ...func(*native.RoleClaimRequest)) native.RoleClaimAnswer {
	a.r.t.Helper()
	ask := native.RoleClaimRequest{Role: a.role.Name, Project: a.role.Project, ClientInstanceID: a.process, Mode: mode}
	for _, c := range change {
		c(&ask)
	}
	return callOf(a, native.RoleCallVerbClaim, ask, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
}

func (a *agent) triesToRead(after uint64) native.RoleCatchupAnswer {
	a.r.t.Helper()
	return callOf(a, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: a.held(), After: after}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
}

func (a *agent) triesToConfirm(c native.RoleMailCopy) native.RoleEndAnswer {
	a.r.t.Helper()
	ask := native.RoleReceiptRequest{HeldRole: a.held(), Copy: c.Copy, Seq: c.Seq}
	return callOf(a, native.RoleCallVerbReceipt, ask, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
}

func (a *agent) triesToRefuse(c native.RoleMailCopy) native.RoleEndAnswer {
	a.r.t.Helper()
	ask := native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: a.held(), Copy: c.Copy, Seq: c.Seq},
		Reason:             native.DeadLetterReason{Kind: "agent_input_refused", Case: "malformed"},
	}
	return callOf(a, native.RoleCallVerbRefuse, ask, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer)
}

func (a *agent) triesToRelease(mode string) native.RoleEndAnswer {
	a.r.t.Helper()
	ask := native.RoleReleaseRequest{HeldRole: a.held(), Mode: mode}
	return callOf(a, native.RoleCallVerbRelease, ask, native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
}

func (a *agent) triesToAsk() native.RoleLeaseRead {
	a.r.t.Helper()
	return callOf(a, native.RoleCallVerbRead, native.RoleLeaseReadRequest{Role: a.role.Name, Project: a.role.Project}, native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
}

func (a *agent) beat() {
	a.r.t.Helper()
	record := native.Presence{SessionID: a.by.identity, ClientInstanceID: a.process, Plugin: "scenario", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent", Capabilities: a.modes}
	if _, err := presence.Write(testwait.Context(a.r.t), a.r.admin, a.by.identity, record); err != nil {
		a.r.t.Fatal(err)
	}
}

func (a *agent) beatsUnreadably() {
	a.r.t.Helper()
	subject, err := native.PresenceKeySubject(a.by.identity, a.process)
	if err != nil {
		a.r.t.Fatal(err)
	}
	if _, err := a.r.admin.Request(subject, []byte("{}"), testwait.UntilGiveUp(a.r.t)); err != nil {
		a.r.t.Fatal(err)
	}
}

func (a *agent) held() native.HeldRole {
	return native.HeldRole{Role: a.role.Name, Project: a.role.Project, HolderEpoch: a.epoch}
}

func (a *agent) claim(mode string, change ...func(*native.RoleClaimRequest)) native.RoleClaimAnswer {
	a.r.t.Helper()
	got := answered(a.r.t, func() native.RoleClaimAnswer { return a.triesToClaim(mode, change...) },
		func(got native.RoleClaimAnswer) bool { return got.Result == native.RoleClaimResultUnavailable })
	if got.Result == native.RoleClaimResultHeld {
		a.epoch = got.HolderEpoch
	}
	return got
}

func (a *agent) holds() *agent {
	a.r.t.Helper()
	a.beat()
	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
		a.r.t.Fatalf("%s claims the role and hears %+v", a.by.identity, got)
	}
	return a
}

func (a *agent) page(after uint64) native.RoleCatchupAnswer {
	a.r.t.Helper()
	return answered(a.r.t, func() native.RoleCatchupAnswer { return a.triesToRead(after) },
		func(got native.RoleCatchupAnswer) bool { return got.Result == native.RoleCatchupResultUnavailable })
}

func (a *agent) reads() []native.RoleMailCopy {
	a.r.t.Helper()
	return a.readsAfter(0)
}

func (a *agent) readsAfter(after uint64) []native.RoleMailCopy {
	a.r.t.Helper()
	var copies []native.RoleMailCopy
	for {
		page := a.page(after)
		if page.Result != native.RoleCatchupResultPage {
			a.r.t.Fatalf("%s reads its mail and hears %+v", a.by.identity, page)
		}
		copies, a.gapAt = append(copies, page.Copies...), page.GapAt
		if !page.More {
			return copies
		}
		after = page.Next
	}
}

func (a *agent) receipt(c native.RoleMailCopy) string {
	a.r.t.Helper()
	return a.ended(func() native.RoleEndAnswer { return a.triesToConfirm(c) })
}

func (a *agent) refuses(c native.RoleMailCopy) string {
	a.r.t.Helper()
	return a.ended(func() native.RoleEndAnswer { return a.triesToRefuse(c) })
}

func (a *agent) release(mode string) string {
	a.r.t.Helper()
	return a.ended(func() native.RoleEndAnswer { return a.triesToRelease(mode) })
}

func (a *agent) ended(call func() native.RoleEndAnswer) string {
	a.r.t.Helper()
	return answered(a.r.t, call, func(got native.RoleEndAnswer) bool { return got.Result == native.RoleEndResultUnavailable }).Result
}

func (a *agent) asks() native.RoleLeaseRead {
	a.r.t.Helper()
	return answered(a.r.t, a.triesToAsk, func(got native.RoleLeaseRead) bool { return got.Result == native.LeaseResultUnavailable })
}

func (a *agent) handles() []string {
	a.r.t.Helper()
	var texts []string
	for _, c := range a.reads() {
		if got := a.receipt(c); got != native.RoleEndResultDone {
			a.r.t.Fatalf("%s confirms a copy and hears %s", a.by.identity, got)
		}
		texts = append(texts, textOf(a.r.t, c.Body))
	}
	return texts
}

func textOf(t testing.TB, body string) string {
	t.Helper()
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("a copy holds %q: %v", body, err)
	}
	return envelope.Payload
}

func (r *rig) request(by *caller, to rolelease.Role, id, text string, change ...func(*native.RoleSendRequest)) native.RoleSendRequest {
	r.t.Helper()
	item := contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id, TraceID: id, IssuedAt: r.clock.Now().UnixMilli(),
		Topic: contracts.RoleTopicPrefix + to.Key(), DedupeKey: id, PayloadSummary: id, Payload: text,
	}
	switch by.kind {
	case native.RoleCallerDispatch:
		item.Source, item.SourceEventID, item.PayloadSummary = "dispatch", "41", "issue.updated"
	case native.RoleCallerSession:
		item.SourceSession = by.identity
	}
	envelope, err := json.Marshal(item)
	if err != nil {
		r.t.Fatal(err)
	}
	ask := native.RoleSendRequest{
		PublicationID: id, Role: to.Name, Project: to.Project, Projects: []string{to.Project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &by.scope},
	}
	for _, c := range change {
		c(&ask)
	}
	return ask
}

func (r *rig) asksToSend(by *caller, ask native.RoleSendRequest) *nats.Msg {
	r.t.Helper()
	request, err := native.EncodeRoleSendRequest(ask)
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleSendSubject(by.kind, by.identity, by.context)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.ask(by.conn, subject, nil, request)
}

func (r *rig) triesToSend(by *caller, ask native.RoleSendRequest) native.RoleSendAnswer {
	r.t.Helper()
	answer := r.asksToSend(by, ask)
	got, err := native.DecodeRoleSendAnswer(answer.Data)
	if err != nil {
		r.t.Fatalf("the send of %s hears %q %v: %v", ask.PublicationID, answer.Data, answer.Header, err)
	}
	return got
}

func (r *rig) send(by *caller, to rolelease.Role, id, text string, change ...func(*native.RoleSendRequest)) native.RoleSendAnswer {
	r.t.Helper()
	ask := r.request(by, to, id, text, change...)
	return answered(r.t, func() native.RoleSendAnswer { return r.triesToSend(by, ask) },
		func(got native.RoleSendAnswer) bool { return got.Outcome == rolelease.SendUnavailable })
}

func (r *rig) sent(by *caller, id string, change ...func(*native.RoleSendRequest)) {
	r.t.Helper()
	if got := r.send(by, reviewer, id, id, change...); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
		r.t.Fatalf("the sender of %s hears %+v", id, got)
	}
}

func (r *rig) stored(filter string) []*nats.Msg {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		r.t.Fatal(err)
	}
	sub, err := js.SubscribeSync(filter, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.DeliverAll())
	if err != nil {
		r.t.Fatal(err)
	}
	defer sub.Unsubscribe()
	var found []*nats.Msg
	for _, messages := range info.State.Subjects {
		for range messages {
			m, err := sub.NextMsgWithContext(testwait.Context(r.t))
			if err != nil {
				r.t.Fatal(err)
			}
			found = append(found, m)
		}
	}
	return found
}

func (r *rig) wakes(of rolelease.Role) (n int) {
	r.t.Helper()
	for _, m := range r.stored(bus.LegionWakeTopic) {
		if strings.Contains(string(m.Data), of.Key()) {
			n++
		}
	}
	return n
}

func (r *rig) headerBlock(m *nats.Msg) []byte {
	r.t.Helper()
	at, err := m.Metadata()
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := r.admin.RequestWithContext(testwait.Context(r.t), "$JS.API.STREAM.MSG.GET."+bus.Stream, fmt.Appendf(nil, `{"seq":%d}`, at.Sequence.Stream))
	if err != nil {
		r.t.Fatal(err)
	}
	var read struct {
		Message struct {
			Block []byte `json:"hdrs"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &read); err != nil {
		r.t.Fatal(err)
	}
	return read.Message.Block
}

func (r *rig) noticesFor(session, id string) []string {
	r.t.Helper()
	var texts []string
	for _, m := range r.stored("notifications.envoy.notice.*." + session) {
		if why := copyrules.LaneMessageRefusal(m.Subject, r.headerBlock(m)); why != "" {
			r.t.Errorf("a listener refuses the notice on %s: %s", m.Subject, why)
		}
		if text := textOf(r.t, string(m.Data)); strings.Contains(text, id) {
			texts = append(texts, text)
		}
	}
	return texts
}

func (r *rig) inMailbox() int {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	copies := 0
	for n := range topology.RoleMailStreams {
		info, err := js.StreamInfo(n.Name())
		if err != nil {
			r.t.Fatal(err)
		}
		copies += int(info.State.Msgs)
	}
	return copies
}

func (a *agent) liveSubject() string {
	a.r.t.Helper()
	subject, err := native.SessionLiveSubject(a.by.identity, a.by.context)
	if err != nil {
		a.r.t.Fatal(err)
	}
	return subject
}

func (r *rig) pushesTo(a *agent) <-chan *nats.Msg {
	r.t.Helper()
	pushed := make(chan *nats.Msg, 100)
	if _, err := r.admin.ChanSubscribe(a.liveSubject(), pushed); err != nil {
		r.t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
	return pushed
}

func (a *agent) takes(pushed <-chan *nats.Msg) (n int) {
	a.r.t.Helper()
	const last = "last"
	for _, p := range a.r.replicas {
		if err := p.pushes.Publish(a.liveSubject(), []byte(last)); err != nil {
			a.r.t.Fatal(err)
		}
	}
	for range a.r.replicas {
		for string(testwait.Receive(a.r.t, "the last message of a replica", pushed).Data) != last {
			n++
		}
	}
	return n
}
