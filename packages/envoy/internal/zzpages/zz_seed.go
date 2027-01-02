package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	mailLimit     = 5_197_500_000
	leasesLimit   = 2_060 << 20
	outcomesLimit = 2_801 << 20
	linksLimit    = 1_184 << 20
	smallLimit    = 64 << 20
	pageCopies    = 100
	process       = "p"
)

func configs() []nats.StreamConfig {
	all := []nats.StreamConfig{{
		Name: bus.Stream, Subjects: append(bus.StreamCarriedSubjects(), bus.RoleNoticeSubjects),
		MaxAge: 72 * time.Hour, Duplicates: 72 * time.Hour, MaxBytes: 1 << 30,
	}}
	for n := range topology.RoleMailStreams {
		all = append(all, nats.StreamConfig{
			Name: n.Name(), Subjects: []string{n.Prefix() + ">"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, DiscardNewPerSubject: true,
			Metadata: n.Metadata(), MaxBytes: mailLimit,
		})
	}
	for bucket, limit := range map[string]int64{
		bus.RoleLeasesBucket: leasesLimit, bus.RoleSuccessionBucket: linksLimit, bus.RoleOutcomesBucket: outcomesLimit,
		bus.RoleGroupsBucket: smallLimit, bus.RoleGroupsCopyBucket: smallLimit, native.PresenceBucket: smallLimit, bus.PrivateProjectsBucket: smallLimit,
	} {
		config := nats.StreamConfig{
			Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, AllowDirect: true, MaxBytes: limit,
		}
		switch bucket {
		case bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket:
			config.MaxMsgsPerSubject = rolestore.KeptValues
		case bus.RoleOutcomesBucket:
			config.MaxAge = rolelease.CopyAge
		case bus.PrivateProjectsBucket:
			config.AllowRollup = true
		}
		all = append(all, config)
	}
	for i := range all {
		all[i].Storage, all[i].Replicas = nats.FileStorage, 3
		metadata := maps.Clone(all[i].Metadata)
		if metadata == nil {
			metadata = map[string]string{}
		}
		metadata[bus.StreamIDMetadataKey] = id.New()
		all[i].Metadata = metadata
	}
	return all
}

func put(js nats.JetStreamContext, subject string, value []byte) error {
	_, err := js.PublishMsg(&nats.Msg{Subject: subject, Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}}})
	if err != nil {
		return fmt.Errorf("write %s: %w", subject, err)
	}
	return nil
}

func provision(js nats.JetStreamContext, s *state) error {
	for _, config := range configs() {
		if _, err := js.AddStream(&config); err != nil {
			return fmt.Errorf("make %s: %w", config.Name, err)
		}
		for n := range topology.RoleMailStreams {
			if n.Name() == config.Name {
				s.Identities[n] = config.Metadata[bus.StreamIDMetadataKey]
			}
		}
	}
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		value, err := roles.EncodeGroup(key, roles.Group{Side: roles.GroupService, Number: 1})
		if err != nil {
			return err
		}
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			if err := put(js, "$KV."+bucket+"."+key, value); err != nil {
				return err
			}
		}
	}
	writer, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
	if err != nil {
		return err
	}
	if err := put(js, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, writer); err != nil {
		return err
	}
	_, err = js.Publish("$KV."+bus.PrivateProjectsBucket+"."+bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	return err
}

func connect(url, name string) (*nats.Conn, error) {
	return nats.Connect(url, nats.Name(name), nats.NoReconnect(), nats.Timeout(20*time.Second), nats.PingInterval(time.Minute), nats.MaxPingsOutstanding(10))
}

func holder(session string) rolelease.Caller {
	return rolelease.Caller{
		Kind: rolelease.CallerSession, Principal: "person-1", Session: session, Context: strings.Repeat("c", 64), Projects: []string{project},
	}
}

var sender = holder("ses_zzpages_sender_0000000000")

const words = "the holder of this role reads what the other one wrote about the change and then answers with the next step that it takes "

func public(string) rolelease.Answer { return rolelease.Yes }

func request(to *role, message string, text int) (roleservice.SendRequest, error) {
	long := strings.Repeat(words, text/len(words)+1)[:max(text, 1)]
	raw, err := json.Marshal(contracts.Envelope{
		EventID: "event-1", Source: "agent", SourceEventID: "source-1", Topic: "notifications.role." + project + "." + to.Name, DedupeKey: message,
		IssuedAt: 1, PayloadSummary: "please look at this", Payload: long, TraceID: "trace-1",
	})
	return roleservice.SendRequest{
		Role: to.Name, Project: project, ID: message, Origin: "envoy.roles.v1.send.session." + sender.Session + "." + sender.Context, Mode: rolelease.ModeOrdinary,
		Envelope: raw,
	}, err
}

type copied struct {
	id, event, words string
	msg              *nats.Msg
}

func build(to *role, message string, text int) (copied, error) {
	ask, err := request(to, message, text)
	if err != nil {
		return copied{}, err
	}
	c, err := roleservice.CopyOf(sender, ask, public)
	if err != nil {
		return copied{}, err
	}
	var item contracts.Envelope
	if err := json.Unmarshal(c.Body, &item); err != nil {
		return copied{}, err
	}
	header := nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}}
	for name, value := range c.Meta {
		header[name] = []string{value}
	}
	return copied{
		id: string(c.ID), event: item.EventID, words: rolelease.WordsOf(rolelease.Role{Project: project, Name: to.Name}, item.PayloadSummary, item.Payload),
		msg: &nats.Msg{Subject: topology.RoleMailStream(to.Stream).Prefix() + project + "." + to.Name + "." + string(c.ID), Header: header, Data: c.Body},
	}, nil
}

func stored(m *nats.Msg) int {
	header := len("NATS/1.0\r\n\r\n")
	for name, values := range m.Header {
		for _, value := range values {
			header += len(name) + len(value) + 4
		}
	}
	return 34 + len(m.Subject) + header + len(m.Data)
}

func newRoles(n int) []*role {
	var all []*role
	for _, kind := range []string{"quiet", "busy", "probe"} {
		count := n
		if kind == "probe" {
			count = 64
		}
		for i := range count {
			name := fmt.Sprintf("%s-role-%05d", kind, i)
			all = append(all, &role{
				Name: name, Kind: kind, Session: fmt.Sprintf("ses_zzpages_%s_%010d", kind, i), Stream: int(topology.RoleMailStreamOf(project, name)),
			})
		}
	}
	return all
}

func size(o options) error {
	to := newRoles(1)[0]
	for _, text := range []int{1, 500, 1000, 2000, 4000} {
		c, err := build(to, "message-0-000000001", text)
		if err != nil {
			return err
		}
		fmt.Printf("text %d: stored record %d B, body %d B, subject %s\n", text, stored(c.msg), len(c.msg.Data), c.msg.Subject)
	}
	began := time.Now()
	for i := range 20000 {
		if _, err := build(to, fmt.Sprintf("message-0-%09d", i), 1200); err != nil {
			return err
		}
	}
	fmt.Printf("one copy takes %s to build\n", time.Since(began)/20000)
	return nil
}

func opened(ctx context.Context, url, name string, handler slog.Handler) (*nats.Conn, *nats.Conn, roleservice.Stores, *roleservice.Signals, error) {
	conn, err := connect(url, name)
	if err != nil {
		return nil, nil, roleservice.Stores{}, nil, err
	}
	calls, err := connect(url, name+"-calls")
	if err != nil {
		return nil, nil, roleservice.Stores{}, nil, err
	}
	signals := roleservice.NewSignals(metrics.New())
	var stores roleservice.Stores
	for range 30 {
		stores, _, err = rolestore.Open(ctx, conn, calls, rolestore.NewSeen(time.Now), signals, slog.New(handler))
		if err == nil {
			return conn, calls, stores, signals, nil
		}
		time.Sleep(time.Second)
	}
	return nil, nil, roleservice.Stores{}, nil, err
}

func engineOn(stores roleservice.Stores, signals *roleservice.Signals, handler slog.Handler) *roleservice.Engine {
	return roleservice.New(stores, roleservice.Options{Now: time.Now, Logger: slog.New(handler), Signals: signals})
}

func claimAll(ctx context.Context, conn *nats.Conn, engine *roleservice.Engine, all []*role) error {
	var group errgroup.Group
	group.SetLimit(48)
	for _, r := range all {
		group.Go(func() error {
			record := native.Presence{
				SessionID: r.Session, ClientInstanceID: process, Plugin: "zzpages", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
			}
			if _, err := presence.Write(ctx, conn, r.Session, record); err != nil {
				return err
			}
			for range 20 {
				answer := engine.Claim(ctx, holder(r.Session), native.RoleClaimRequest{
					Role: r.Name, Project: project, ClientInstanceID: process, Mode: native.RoleClaimModeSoft,
				})
				if answer.Result == native.RoleClaimResultHeld {
					r.Epoch = answer.HolderEpoch
					return nil
				}
				time.Sleep(250 * time.Millisecond)
			}
			return fmt.Errorf("no claim of %s", r.Name)
		})
	}
	return group.Wait()
}

type bulk struct {
	js      nats.JetStreamContext
	failed  atomic.Int64
	first   atomic.Pointer[string]
	written atomic.Int64
}

func newBulk(url, name string) (*bulk, error) {
	conn, err := connect(url, name)
	if err != nil {
		return nil, err
	}
	b := &bulk{}
	b.js, err = conn.JetStream(nats.PublishAsyncMaxPending(3000), nats.PublishAsyncTimeout(2*time.Minute), nats.PublishAsyncErrHandler(func(_ nats.JetStream, m *nats.Msg, err error) {
		b.failed.Add(1)
		text := m.Subject + ": " + err.Error()
		b.first.CompareAndSwap(nil, &text)
	}))
	return b, err
}

func (b *bulk) send(m *nats.Msg) error {
	_, err := b.js.PublishMsgAsync(m, nats.StallWait(2*time.Minute))
	b.written.Add(1)
	return err
}

func (b *bulk) done() error {
	select {
	case <-b.js.PublishAsyncComplete():
	case <-time.After(5 * time.Minute):
		return errors.New("the bulk write did not end")
	}
	if n := b.failed.Load(); n > 0 {
		return fmt.Errorf("%d bulk writes failed, the first one: %s", n, *b.first.Load())
	}
	return nil
}

func seedLeases(ctx context.Context, o options, stores roleservice.Stores, like *role) error {
	record, err := stores.Leases.Read(ctx, rolelease.Role{Project: project, Name: like.Name}.Key())
	if err != nil {
		return err
	}
	lease, err := rolelease.DecodeLease(rolelease.Role{Project: project, Name: like.Name}, record.Value)
	if err != nil {
		return err
	}
	out, err := newBulk(o.urls[2], "zz-leases")
	if err != nil {
		return err
	}
	for i := range o.leases {
		next, held := lease, *lease.Holder
		next.Role, held.Session = rolelease.Role{Project: project, Name: leaseName(i)}, fmt.Sprintf("ses_zzpages_lease_%010d", i)
		next.Holder = &held
		value, err := rolelease.EncodeLease(next)
		if err != nil {
			return err
		}
		if err := out.send(&nats.Msg{
			Subject: "$KV." + bus.RoleLeasesBucket + "." + next.Role.Key(), Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}},
		}); err != nil {
			return err
		}
	}
	return out.done()
}

func leaseName(i int) string { return fmt.Sprintf("other-role-%06d", i) }

func plan(all []*role, stream, count int, random *rand.Rand) ([]int32, []bool) {
	order, page := make([]int32, count), make([]bool, count)
	for i := range order {
		order[i] = -1
	}
	var busy []int32
	for at, r := range all {
		if r.Stream != stream {
			continue
		}
		switch r.Kind {
		case "busy":
			busy = append(busy, int32(at))
		case "quiet":
			for j := range pageCopies {
				from, to := j*count/pageCopies, (j+1)*count/pageCopies
				for {
					if p := from + random.IntN(to-from); order[p] < 0 {
						order[p], page[p] = int32(at), true
						break
					}
				}
			}
		}
	}
	seen := make([]int, len(all))
	for i := range order {
		if order[i] < 0 {
			order[i] = busy[random.IntN(len(busy))]
			seen[order[i]]++
			page[i] = seen[order[i]] <= pageCopies+20
		}
	}
	return order, page
}

type chunk struct {
	mail, outcomes []*nats.Msg
	err            error
}

const chunkSize = 500

func seed(o options) error {
	ctx := context.Background()
	s := &state{Roles: newRoles(o.roles), Leases: o.leases}
	conn, err := connect(o.urls[0], "zz-provision")
	if err != nil {
		return err
	}
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		return err
	}
	if err := provision(js, s); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	if err := lead(o); err != nil {
		return err
	}
	tally := newTally()
	_, _, stores, signals, err := opened(ctx, o.urls[2], "zz-seed-engine", tally)
	if err != nil {
		return err
	}
	engine := engineOn(stores, signals, tally)
	began := time.Now()
	if err := claimAll(ctx, conn, engine, s.Roles); err != nil {
		return err
	}
	log.Printf("seed: %d roles claimed in %s", len(s.Roles), time.Since(began).Round(time.Millisecond))
	probe := s.Roles[len(s.Roles)-1]
	if err := seedLeases(ctx, o, stores, probe); err != nil {
		return err
	}
	ask, err := request(probe, "message-of-the-seed", 1200)
	if err != nil {
		return err
	}
	answer, err := engine.Send(ctx, sender, ask)
	if err != nil {
		return err
	}
	sent, err := build(probe, "message-of-the-seed", 1200)
	if err != nil {
		return err
	}
	record, err := stores.Outcomes.Read(ctx, sent.id)
	if err != nil || !record.Found {
		return fmt.Errorf("the outcome of a real send: found %t, %w", record.Found, err)
	}
	like, err := rolelease.DecodeOutcome(record.Value)
	if err != nil {
		return err
	}
	outcomeBytes := 34 + len("$KV."+bus.RoleOutcomesBucket+".") + len(sent.id) + len(record.Value) + len("NATS/1.0\r\n\r\n") + len(nats.ExpectedLastSubjSeqHdr) + 5
	log.Printf("seed: a real send is answered %q, its outcome takes %d B, its copy %d B", answer.Result, outcomeBytes, stored(sent.msg))

	small, err := build(s.Roles[0], fmt.Sprintf("message-0-%09d", 0), 1)
	if err != nil {
		return err
	}
	fixed := stored(small.msg) - 1
	s.PerStream = int(o.fill * mailLimit / float64(o.meanBytes))
	room := o.fill * outcomesLimit / float64(outcomeBytes)
	sure := float64(2 * o.roles * (pageCopies + 20))
	share := min(1, max(0, (room-sure)/(4*float64(s.PerStream)-sure)))
	log.Printf("seed: %d copies in each of 4 streams, mean %d B; an outcome for each copy of a first page and for %.0f%% of the others", s.PerStream, o.meanBytes, 100*share)

	began = time.Now()
	workers := make(chan struct{}, max(4, runtime.NumCPU()-8))
	if n := runtime.GOMAXPROCS(0); n < runtime.NumCPU() {
		workers = make(chan struct{}, max(4, n-2))
	}
	var group errgroup.Group
	var progress sync.WaitGroup
	stop := make(chan struct{})
	outs := make([]*bulk, 0, 8)
	for stream := range 4 {
		mail, err := newBulk(o.urls[leaderOf(topology.RoleMailStream(stream).Name())], fmt.Sprintf("zz-bulk-%d", stream))
		if err != nil {
			return err
		}
		outcomes, err := newBulk(o.urls[leaderOf("KV_"+bus.RoleOutcomesBucket)], fmt.Sprintf("zz-bulk-outcomes-%d", stream))
		if err != nil {
			return err
		}
		outs = append(outs, mail, outcomes)
		random := rand.New(rand.NewPCG(8535, uint64(stream)))
		order, page := plan(s.Roles, stream, s.PerStream, random)
		made := make(chan chan chunk, 64)
		go func() {
			defer close(made)
			for from := 0; from < len(order); from += chunkSize {
				to, done, own := min(from+chunkSize, len(order)), make(chan chunk, 1), rand.New(rand.NewPCG(uint64(from), uint64(stream)))
				made <- done
				workers <- struct{}{}
				go func() {
					defer func() { <-workers }()
					done <- makeChunk(s, like, stream, from, order[from:to], page[from:to], fixed, o.meanBytes, share, own)
				}()
			}
		}()
		group.Go(func() error {
			for next := range made {
				c := <-next
				if c.err != nil {
					return c.err
				}
				for _, m := range c.mail {
					if err := mail.send(m); err != nil {
						return err
					}
				}
				for _, m := range c.outcomes {
					if err := outcomes.send(m); err != nil {
						return err
					}
				}
			}
			return errors.Join(mail.done(), outcomes.done())
		})
	}
	progress.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Second):
				var n int64
				for _, b := range outs {
					n += b.written.Load()
				}
				log.Printf("seed: %d messages written after %s", n, time.Since(began).Round(time.Second))
			}
		}
	})
	err = group.Wait()
	close(stop)
	progress.Wait()
	if err != nil {
		return err
	}
	log.Printf("seed: done in %s", time.Since(began).Round(time.Second))
	return o.save(s)
}

func makeChunk(s *state, like rolelease.Outcome, stream, from int, order []int32, page []bool, fixed, mean int, share float64, random *rand.Rand) chunk {
	c := chunk{mail: make([]*nats.Msg, 0, len(order))}
	for i, at := range order {
		target := mean/2 + random.IntN(mean+1)
		made, err := build(s.Roles[at], fmt.Sprintf("message-%d-%09d", stream, from+i), target-fixed)
		if err != nil {
			c.err = err
			return c
		}
		c.mail = append(c.mail, made.msg)
		if !page[i] && random.Float64() >= share {
			continue
		}
		next := like
		next.Mailbox, next.Words, next.Answer.EventID = s.Identities[stream], made.words, made.event
		value, err := rolelease.EncodeOutcome(next)
		if err != nil {
			c.err = err
			return c
		}
		c.outcomes = append(c.outcomes, &nats.Msg{
			Subject: "$KV." + bus.RoleOutcomesBucket + "." + made.id, Data: value, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}},
		})
	}
	return c
}

func byKind(all []*role, kind string) []*role {
	return slices.DeleteFunc(slices.Clone(all), func(r *role) bool { return r.Kind != kind })
}

func mailbox(r *role) rolemailbox.Name {
	return rolemailbox.Name(rolelease.Role{Project: project, Name: r.Name}.Mailbox())
}
