package rolescenarios

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	// As long as Dispatch waits. The service takes up to five seconds to find that a write has no answer, so
	// a sender that gives up before then never hears what the service made of it.
	sendWait       = native.RolePassWait + time.Second
	receiptsAtOnce = 16
)

// processRig is a rig whose NATS servers are processes, so that one can die without a shutdown. Its replicas
// run the service's own loop, which opens new connections after a loss.
type processRig struct {
	*rig
	hub *processhub.Hub
}

type threeCopies struct{ nats.JetStreamContext }

func (js threeCopies) AddStream(config *nats.StreamConfig, options ...nats.JSOpt) (*nats.StreamInfo, error) {
	config.Replicas = 3
	return js.JetStreamContext.AddStream(config, options...)
}

func newProcessRig(t *testing.T) *processRig {
	t.Helper()
	seed, anybody := testnats.User(t)
	p := &processRig{rig: &rig{t: t, clock: &movingClock{}}}
	p.hub = processhub.Start(t, processhub.Config{
		Binaries: processhub.Binaries{Server: cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "nats-server", Dir: "..", Target: "github.com/nats-io/nats-server/v2",
		})},
		Name: "rolescenarios", Keys: testnats.NewCalloutKeys(t), AdminSeed: seed,
		Authorization: fmt.Sprintf("no_auth_user: %[1]q\nauthorization {\n  timeout: 60\n  users = [ { nkey: %[1]q } ]\n}\n", anybody),
	})
	p.admin = p.connects(0)
	js, err := p.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := rolestoretest.ProvisionOn(threeCopies{js}); err != nil {
		t.Fatal(err)
	}
	for stream := range rolestoretest.Configs() {
		testnats.AwaitStreamCopies(t, js, stream, 3)
	}
	rolestoretest.Private(t, p.admin)
	rolestoretest.WriterBack(t, p.admin, time.Hour)
	p.serve(groupOf(service), groupOf(service))
	return p
}

func (p *processRig) from(first int) string {
	return strings.Join(slices.Concat(p.hub.URLs[first:], p.hub.URLs[:first]), ",")
}

func (p *processRig) connects(first int, options ...nats.Option) *nats.Conn {
	p.t.Helper()
	return testnats.Connect(p.t, p.from(first), append(options,
		func(o *nats.Options) error { o.AllowReconnect = true; return nil },
		nats.DontRandomize(), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))...)
}

func (p *processRig) agentAt(first int, session string) *agent {
	t := p.t
	t.Helper()
	by := &caller{kind: native.RoleCallerSession, identity: session, scope: native.CanonicalScope{
		Scope: native.RoleScopeNamed, Projects: []string{reviewer.Project}, Owner: "owner-1", OnBehalfOf: lovelace, Member: native.TokenMemberFull,
	}}
	var err error
	if by.context, err = by.scope.ContextID(session); err != nil {
		t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(by.kind, session, by.context)
	if err != nil {
		t.Fatal(err)
	}
	by.conn = p.connects(first, nats.CustomInboxPrefix(replies))
	return &agent{r: p.rig, process: "p1", role: reviewer, by: by}
}

func (p *processRig) replicaAt(first int) {
	t := p.t
	t.Helper()
	registry, logs, seen := metrics.New(), &logtest.Buffer{}, rolestore.NewSeen(p.clock.Now)
	dial := func() (*nats.Conn, error) {
		return nats.Connect(p.from(first), nats.NoReconnect(), nats.DontRandomize())
	}
	shifts := &server.Shifts{
		Trusted: trusted(t), Sends: server.NewSends(registry), Calls: dial, Stores: dial,
		Hub:  func(context.Context, *nats.Conn) error { return nil },
		Left: func(context.Context, *nats.Conn) (time.Duration, error) { return time.Hour, nil },
		Open: func(ctx context.Context, conn, calls *nats.Conn, _ *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
			stores, end, err := rolestore.Open(ctx, conn, calls, seen, signals, logger)
			if err != nil {
				return roleservice.Stores{}, nil, err
			}
			return p.clock.on(stores), end, nil
		},
		Options: roleservice.Options{Now: p.clock.Now, Logger: slog.New(slog.NewJSONHandler(logs, nil)), Signals: roleservice.NewSignals(registry)},
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	var runs sync.WaitGroup
	runs.Go(func() { shifts.Run(ctx) })
	t.Cleanup(func() {
		stop()
		runs.Wait()
		if t.Failed() {
			t.Logf("the log of the replica that began at server n%d:\n%s", first+1, logs)
		}
	})
	testwait.Until(t, "a replica to serve", func() (string, bool) {
		why := shifts.NotReady()
		return why, why == ""
	})
}

// leads asks each of these servers who leads the stream, and returns the one that all of them name, with the
// moment since when it says that it does.
func (p *processRig) leads(stream string, servers ...int) (leader int, since time.Time, err error) {
	names := map[string]bool{}
	for _, i := range servers {
		var said natsserver.JSInfo
		if err := p.hub.Monitor(i, "/jsz?streams=true", &said); err != nil {
			return 0, time.Time{}, err
		}
		for _, account := range said.AccountDetails {
			for _, held := range account.Streams {
				if held.Name != stream || held.Cluster == nil {
					continue
				}
				names[held.Cluster.Leader] = true
				if held.Cluster.Leader == fmt.Sprintf("n%d", i+1) && held.Cluster.LeaderSince != nil {
					leader, since = i, *held.Cluster.LeaderSince
				}
			}
		}
	}
	if len(names) != 1 || since.IsZero() {
		return 0, time.Time{}, fmt.Errorf("the servers %v name %q as the leader of %s, and the one that leads says so since %v", servers, slices.Collect(maps.Keys(names)), stream, since)
	}
	return leader, since, nil
}

// killsTheLeaderOf kills the server that leads the stream. The next leader leads since a moment after the
// kill, so the killed one still led when it died: it had handed nothing over.
func (p *processRig) killsTheLeaderOf(stream string) {
	t := p.t
	t.Helper()
	led, since, err := p.leads(stream, 0, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	killed, at := p.hub.Members[led], time.Now()
	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	killed.WaitExit(t, "SIGKILL")
	if status, ok := killed.Cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
		t.Fatalf("n%d ended with %s, not by SIGKILL", led+1, killed.Cmd.ProcessState)
	}
	var next int
	var nextSince time.Time
	testwait.Until(t, "the two other servers to name one new leader of "+stream, func() (error, bool) {
		next, nextSince, err = p.leads(stream, (led+1)%3, (led+2)%3)
		return err, err == nil
	})
	if !nextSince.After(at) {
		t.Fatalf("n%d leads %s since %v, before the kill of n%d at %v", next+1, stream, nextSince, led+1, at)
	}
	t.Logf("all three servers named n%d, the leader of %s since %s; it was killed (%s) at %s; n%d leads since %s, %s later", led+1, stream,
		since.Format(time.StampMicro), killed.Cmd.ProcessState, at.Format(time.StampMicro), next+1, nextSince.Format(time.StampMicro), nextSince.Sub(at))
}

type flow struct {
	*processRig
	mu                 sync.Mutex
	accepted           map[string]bool
	refused            map[string]native.RoleSendAnswer
	unanswered, unsure int
}

func (f *flow) note(what func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	what()
}

// sends repeats a send under its id until the service takes or refuses it, as a sender has to that heard
// nothing, or that the message may be stored.
func (f *flow) sends(by *caller, id string) {
	t := f.t
	t.Helper()
	request, err := native.EncodeRoleSendRequest(f.request(by, reviewer, id, id))
	if err != nil {
		t.Error(err)
		return
	}
	subject, err := native.RoleSendSubject(by.kind, by.identity, by.context)
	if err != nil {
		t.Error(err)
		return
	}
	testwait.Until(t, "the service to take "+id, func() (string, bool) {
		ctx, done := context.WithTimeout(testwait.Context(t), sendWait)
		defer done()
		reply, err := by.conn.RequestWithContext(ctx, subject, request)
		if err != nil {
			f.note(func() { f.unanswered++ })
			return err.Error(), false
		}
		answer, err := native.DecodeRoleSendAnswer(reply.Data)
		switch {
		case err != nil:
			t.Errorf("the send of %s hears %q: %v", id, reply.Data, err)
		case answer.Outcome == rolelease.SendDelivered, answer.Outcome == rolelease.SendStored:
			f.note(func() { f.accepted[id] = true })
		case answer.Outcome == rolelease.SendUnavailable:
			if answer.Reason == native.RoleUnavailableMaybeStored {
				f.note(func() { f.unsure++ })
			}
			testwait.Span(t, time.Duration(answer.RetryAfterMS)*time.Millisecond, "the service says how long a sender waits before it tries again")
			return answer.Outcome, false
		default:
			f.note(func() { f.refused[id] = answer })
		}
		return answer.Outcome, true
	})
}

// The server that leads the role's mail is killed while 32 sends are under way. One replica, the holder and a
// third of the senders lose their connections with it. Later the holder dies with mail that it has read and
// not confirmed, and another session takes the role.
func TestTheServerThatLeadsTheMailIsKilled(t *testing.T) {
	t.Parallel()
	const messages, atWork, atOnce = 1000, 600, 32
	p := newProcessRig(t)
	stream := topology.RoleMailStreamOf(reviewer.Project, reviewer.Name).Name()
	led, _, err := p.leads(stream, 0, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	p.replicaAt(led)
	p.replicaAt((led + 1) % 3)
	a := p.agentAt(led, "ses_a").holds()
	var senders []*caller
	for i := range 3 {
		senders = append(senders, p.agentAt(i, fmt.Sprintf("ses_sender_%d", i)).by)
	}

	var order []uint64
	given, handled := map[string]bool{}, map[string]bool{}
	takes := func(copies []native.RoleMailCopy) {
		for _, c := range copies {
			text := textOf(t, c.Body)
			if given[text] && !c.Repeat {
				t.Errorf("%s comes a second time without the mark of a possible repeat: %+v", text, c)
			}
			given[text] = true
		}
	}
	confirms := func(by *agent, copies []native.RoleMailCopy) {
		for some := range slices.Chunk(copies, receiptsAtOnce) {
			var receipts sync.WaitGroup
			for _, c := range some {
				receipts.Go(func() {
					if got := by.receipt(c); got != native.RoleEndResultDone {
						t.Errorf("%s confirms %+v and hears %s", by.by.identity, c, got)
					}
				})
			}
			receipts.Wait()
		}
		for _, c := range copies {
			handled[textOf(t, c.Body)], order = true, append(order, c.Seq)
		}
	}

	f := &flow{processRig: p, accepted: map[string]bool{}, refused: map[string]native.RoleSendAnswer{}}
	half, sent, worked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sent)
		var sending sync.WaitGroup
		for first := range atOnce {
			sending.Go(func() {
				for i := first; i < messages; i += atOnce {
					if i == messages/2 {
						close(half)
					}
					f.sends(senders[first%len(senders)], fmt.Sprintf("message-%04d", i))
				}
			})
		}
		sending.Wait()
	}()
	go func() {
		defer close(worked)
		var last uint64
		testwait.Until(t, "the holder to do its work", func() (int, bool) {
			copies := a.readsAfter(last)
			copies = copies[:min(len(copies), atWork-len(order))]
			takes(copies)
			confirms(a, copies)
			if len(copies) > 0 {
				last = copies[len(copies)-1].Seq
			}
			return len(order), len(order) == atWork
		})
	}()
	testwait.Receive(t, "half of the sends", half)
	p.killsTheLeaderOf(stream)
	testwait.Receive(t, "the holder's work", worked)
	testwait.Receive(t, "the end of the sends", sent)
	takes(a.reads())
	a.by.conn.Close()

	b := p.agentAt((led+2)%3, "ses_b")
	rolestoretest.WriterBack(t, p.admin, time.Hour)
	p.clock.Pass(301 * time.Second)
	left := b.holds().reads()
	takes(left)
	confirms(b, left)

	t.Logf("%d messages are accepted and %d refused; %d tries heard nothing, and %d that the message may be stored", len(f.accepted), len(f.refused), f.unanswered, f.unsure)
	if f.unanswered+f.unsure == 0 {
		t.Error("no send was under way when the leader died")
	}
	maps.DeleteFunc(f.accepted, func(text string, _ bool) bool { return handled[text] })
	if len(f.accepted) > 0 {
		t.Errorf("%d messages are accepted, and no holder gets them: %q", len(f.accepted), slices.Sorted(maps.Keys(f.accepted)))
	}
	if !slices.IsSorted(order) {
		t.Errorf("the messages are not handled in the order in which they were stored: %d", order)
	}
	if n := p.inMailbox(); n != 0 {
		t.Errorf("%d copies are left", n)
	}
}
