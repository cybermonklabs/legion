package rolescenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

var reviewer = rolelease.Role{Project: "ACME", Name: "reviewer"}

// rig is the role service with two replicas on three real servers. Each replica has a connection of its
// own, and every one of them and every agent is on the clock of the scenario.
type rig struct {
	t        *testing.T
	cluster  *testnats.Cluster
	admin    *nats.Conn
	clock    *movingClock
	replicas []*replica
	next     atomic.Uint64
}

type replica struct {
	engine *roleservice.Engine
	client *bus.Client
	close  func()
	down   atomic.Bool
}

func newRig(t *testing.T, change ...func(roleservice.Stores) roleservice.Stores) *rig {
	t.Helper()
	r := &rig{t: t, cluster: testnats.StartCluster(t, 3), clock: &movingClock{}}
	r.admin = bustest.Client(t, r.cluster.URL(), bustest.AnsweredOnTheWallClock(t)...).Connection()
	rolestoretest.Provision(t, r.cluster, r.admin)
	rolestoretest.Private(t, r.admin)
	r.serve(groupOf(service), groupOf(service))
	for range 2 {
		r.replicas = append(r.replicas, r.replica(change...))
	}
	return r
}

// replica starts one more engine on a connection of its own.
func (r *rig) replica(change ...func(roleservice.Stores) roleservice.Stores) *replica {
	r.t.Helper()
	p := &replica{client: bustest.Client(r.t, r.cluster.URL(), bustest.AnsweredOnTheWallClock(r.t)...)}
	stores, end, err := rolestore.Open(testwait.Context(r.t), p.client, unlimited{}, slog.New(slog.DiscardHandler))
	if err != nil {
		r.t.Fatal(err)
	}
	stores = r.clock.on(stores)
	for _, c := range change {
		stores = c(stores)
	}
	p.engine = roleservice.New(stores, roleservice.Options{Now: r.clock.Now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New())})
	p.close = sync.OnceFunc(end)
	r.t.Cleanup(p.close)
	return p
}

const (
	service  = roles.GroupService
	listener = roles.GroupListener
)

// groupOf is the record of a group on this side. Only the small group's names its roles.
func groupOf(side roles.GroupSide, names ...string) roles.Group {
	return roles.Group{Side: side, Roles: names}
}

func (r *rig) serve(small, rest roles.Group) {
	r.t.Helper()
	rolestoretest.Serve(r.t, r.admin, small, rest)
}

func (r *rig) dropSmallGroup() {
	r.t.Helper()
	rolestoretest.Drop(r.t, r.admin, bus.RoleClaimBucket, bus.RoleGroupSmall)
}

// privateProjects are those that Dispatch lists, and no others.
func (r *rig) privateProjects(projects ...string) {
	r.t.Helper()
	rolestoretest.Private(r.t, r.admin, projects...)
	r.forgetProjects()
}

func (r *rig) forgetProjects() {
	r.t.Helper()
	testwait.Span(r.t, 2100*time.Millisecond, "a replica keeps its answer about a project for two seconds")
}

// lose makes a store again, empty, and starts both replicas again on it if they have to be. A replica that
// ran before goes on with what it has.
func (r *rig) lose(stream string) {
	r.t.Helper()
	rolestoretest.Lose(r.t, r.cluster, r.admin, stream)
}

type unlimited struct{}

func (unlimited) Take(context.Context, string) (time.Duration, error) { return 0, nil }

// engine is one of the replicas that run, each in turn, as a NATS queue group gives them out.
func (r *rig) engine() *roleservice.Engine {
	for {
		if p := r.replicas[r.next.Add(1)%uint64(len(r.replicas))]; !p.down.Load() {
			return p.engine
		}
	}
}

// awaitWholePass runs passes until each replica has done a whole one. A replica whose leases were made
// again under it finds that out when its watch falls silent.
func (r *rig) awaitWholePass() {
	r.t.Helper()
	for _, p := range r.replicas {
		testwait.Until(r.t, "a whole pass", func() (error, bool) {
			err := p.engine.Pass(testwait.Context(r.t))
			return err, err == nil
		})
	}
}

// pass runs one minute pass on each replica that runs.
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

// answered repeats a call while it is unavailable, as a client library does.
func answered[T any](t *testing.T, call func() T, unavailable func(T) bool) T {
	t.Helper()
	return testwait.Until(t, "an answer other than unavailable", func() (T, bool) {
		got := call()
		return got, !unavailable(got)
	})
}

// agent is a session that behaves with one role as the client libraries do.
type agent struct {
	r       *rig
	by      rolelease.Caller
	process string
	role    rolelease.Role
	epoch   uint64
	gapAt   uint64
}

func (r *rig) agent(session string, projects ...string) *agent {
	if projects == nil {
		projects = []string{reviewer.Project}
	}
	context := fmt.Sprintf("%064x", session)
	return &agent{r: r, process: "p1", role: reviewer, by: rolelease.Caller{
		Kind: rolelease.CallerSession, Principal: "person-1", Session: session, Context: context[len(context)-64:], Projects: projects,
	}}
}

// beat writes the presence of the agent's process.
func (a *agent) beat() {
	a.r.t.Helper()
	record := native.Presence{SessionID: a.by.Session, ClientInstanceID: a.process, Plugin: "scenario", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent"}
	if _, err := presence.Write(testwait.Context(a.r.t), a.r.admin, a.by.Session, record); err != nil {
		a.r.t.Fatal(err)
	}
}

func (a *agent) held() native.HeldRole {
	return native.HeldRole{Role: a.role.Name, Project: a.role.Project, HolderEpoch: a.epoch}
}

func (a *agent) claim(mode string, change ...func(*native.RoleClaimRequest)) native.RoleClaimAnswer {
	a.r.t.Helper()
	ask := native.RoleClaimRequest{Role: a.role.Name, Project: a.role.Project, ClientInstanceID: a.process, Mode: mode}
	for _, c := range change {
		c(&ask)
	}
	got := answered(a.r.t, func() native.RoleClaimAnswer { return a.r.engine().Claim(testwait.Context(a.r.t), a.by, ask) },
		func(got native.RoleClaimAnswer) bool { return got.Result == native.RoleClaimResultUnavailable })
	if got.Result == native.RoleClaimResultHeld {
		a.epoch = got.HolderEpoch
	}
	return got
}

// holds claims the role and wants to get it.
func (a *agent) holds() *agent {
	a.r.t.Helper()
	a.beat()
	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
		a.r.t.Fatalf("%s claims the role and hears %+v", a.by.Session, got)
	}
	return a
}

func (a *agent) page(after uint64) native.RoleCatchupAnswer {
	a.r.t.Helper()
	ask := native.RoleCatchupRequest{HeldRole: a.held(), After: after}
	return answered(a.r.t, func() native.RoleCatchupAnswer { return a.r.engine().Page(testwait.Context(a.r.t), a.by, ask) },
		func(got native.RoleCatchupAnswer) bool { return got.Result == native.RoleCatchupResultUnavailable })
}

// reads gives every copy of the mailbox that the agent may see, in order.
func (a *agent) reads() []native.RoleMailCopy {
	a.r.t.Helper()
	var copies []native.RoleMailCopy
	for after := uint64(0); ; {
		page := a.page(after)
		if page.Result != native.RoleCatchupResultPage {
			a.r.t.Fatalf("%s reads its mail and hears %+v", a.by.Session, page)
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
	ask := native.RoleReceiptRequest{HeldRole: a.held(), Copy: c.Copy, Seq: c.Seq}
	return a.ended(func() native.RoleEndAnswer { return a.r.engine().Receipt(testwait.Context(a.r.t), a.by, ask) })
}

func (a *agent) refuses(c native.RoleMailCopy) string {
	a.r.t.Helper()
	ask := native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: a.held(), Copy: c.Copy, Seq: c.Seq},
		Reason:             native.DeadLetterReason{Kind: "agent_input_refused", Case: "unreadable"},
	}
	return a.ended(func() native.RoleEndAnswer { return a.r.engine().Refuse(testwait.Context(a.r.t), a.by, ask) })
}

func (a *agent) release(mode string) string {
	a.r.t.Helper()
	ask := native.RoleReleaseRequest{HeldRole: a.held(), Mode: mode}
	return a.ended(func() native.RoleEndAnswer { return a.r.engine().Release(testwait.Context(a.r.t), a.by, ask) })
}

func (a *agent) ended(call func() native.RoleEndAnswer) string {
	a.r.t.Helper()
	return answered(a.r.t, call, func(got native.RoleEndAnswer) bool { return got.Result == native.RoleEndResultUnavailable }).Result
}

// asks who holds the role.
func (a *agent) asks() native.RoleLeaseRead {
	a.r.t.Helper()
	return answered(a.r.t, func() native.RoleLeaseRead {
		got, err := a.r.engine().ReadHolder(testwait.Context(a.r.t), a.by, native.RoleLeaseReadRequest{Role: a.role.Name, Project: a.role.Project})
		if err != nil {
			a.r.t.Fatal(err)
		}
		return got
	}, func(got native.RoleLeaseRead) bool { return got.Result == native.LeaseResultUnavailable })
}

// handles reads every copy and confirms it, and gives the texts in the order in which it did.
func (a *agent) handles() []string {
	a.r.t.Helper()
	var texts []string
	for _, c := range a.reads() {
		if got := a.receipt(c); got != native.RoleEndResultDone {
			a.r.t.Fatalf("%s confirms a copy and hears %s", a.by.Session, got)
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

// request is the send of a message from this caller to a role.
func (r *rig) request(by rolelease.Caller, to rolelease.Role, id, text string, change ...func(*roleservice.SendRequest)) roleservice.SendRequest {
	r.t.Helper()
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "agent", "source_event_id": id, "trace_id": id, "issued_at": r.clock.Now().UnixMilli(), "source_session": by.Session, "topic": "notifications.role." + to.Key(), "dedupe_key": id, "payload_summary": text, "payload": text,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	origin := "envoy.roles.v1.send." + string(by.Kind) + "." + by.Principal
	if by.Kind == rolelease.CallerSession {
		origin = "envoy.roles.v1.send.session." + by.Session + "." + by.Context
	}
	ask := roleservice.SendRequest{Role: to.Name, Project: to.Project, ID: id, Origin: origin, Mode: rolelease.ModeOrdinary, Envelope: envelope}
	for _, c := range change {
		c(&ask)
	}
	return ask
}

func (r *rig) send(by rolelease.Caller, to rolelease.Role, id, text string, change ...func(*roleservice.SendRequest)) roleservice.SendAnswer {
	r.t.Helper()
	ask := r.request(by, to, id, text, change...)
	return answered(r.t, func() roleservice.SendAnswer {
		got, err := r.engine().Send(testwait.Context(r.t), by, ask)
		if err != nil {
			r.t.Fatal(err)
		}
		return got
	}, func(got roleservice.SendAnswer) bool { return got.Result == rolelease.SendUnavailable })
}

// sent stores a message and wants it taken.
func (r *rig) sent(by rolelease.Caller, id string, change ...func(*roleservice.SendRequest)) {
	r.t.Helper()
	if got := r.send(by, reviewer, id, id, change...); got.Result != rolelease.SendDelivered && got.Result != rolelease.SendStored {
		r.t.Fatalf("the sender of %s hears %+v", id, got)
	}
}

// stored gives what stands in ENVOY_NOTIFICATIONS on this subject, in order.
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

// noticesFor are the notices that name this message, to a session that sent it.
func (r *rig) noticesFor(session, id string) []string {
	r.t.Helper()
	var texts []string
	for _, m := range r.stored("notifications.envoy.notice.*." + session) {
		if text := textOf(r.t, string(m.Data)); strings.Contains(text, id) {
			texts = append(texts, text)
		}
	}
	return texts
}

// inMailbox counts the copies that the stream of the role mail holds.
func (r *rig) inMailbox() int {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := js.StreamInfo(rolestore.MailStream)
	if err != nil {
		r.t.Fatal(err)
	}
	return int(info.State.Msgs)
}

// pushesTo gives the pushes that reach an agent from now on.
func (r *rig) pushesTo(a *agent) <-chan *nats.Msg {
	r.t.Helper()
	subject, err := native.SessionLiveSubject(a.by.Session, a.by.Context)
	if err != nil {
		r.t.Fatal(err)
	}
	pushed := make(chan *nats.Msg, 100)
	if _, err := r.admin.ChanSubscribe(subject, pushed); err != nil {
		r.t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
	return pushed
}
