package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	moveGroup     = "rest"
	moveRoles     = 2000
	movedHeader   = "Zz-Role"
	beatsBucket   = "zz_beats"
	readWait      = 250 * time.Millisecond
	holdersBucket = "envoy_roles"
	logCut        = "notifications.envoy.kept.cutoff." + moveGroup + "-"
)

var moveHolders, moveAwake int

type slowConn struct {
	net.Conn
	in   chan slowPart
	left []byte
	err  error
}

type slowPart struct {
	at   time.Time
	data []byte
	err  error
}

type slowDialer time.Duration

func (d slowDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.DialTimeout(network, address, 2*time.Second)
	if err != nil {
		return nil, err
	}
	s := &slowConn{Conn: conn, in: make(chan slowPart, 1<<16)}
	go func() {
		for {
			buffer := make([]byte, 64<<10)
			n, err := conn.Read(buffer)
			s.in <- slowPart{time.Now().Add(time.Duration(d)), buffer[:n], err}
			if err != nil {
				return
			}
		}
	}()
	return s, nil
}

func (s *slowConn) Read(into []byte) (int, error) {
	for len(s.left) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		next := <-s.in
		time.Sleep(time.Until(next.at))
		s.left, s.err = next.data, next.err
	}
	n := copy(into, s.left)
	s.left = s.left[n:]
	return n, nil
}

type side struct {
	conn *nats.Conn
	js   nats.JetStreamContext
}

func joined(urls []string, name string, delay time.Duration) (side, error) {
	options := []nats.Option{
		nats.Name(name), nats.Timeout(5 * time.Second), nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond),
		nats.ReconnectJitter(0, 0), nats.ReconnectBufSize(-1), nats.DontRandomize(),
	}
	if delay > 0 {
		options = append(options, nats.SetCustomDialer(slowDialer(delay)))
	}
	conn, err := nats.Connect(strings.Join(urls, ","), options...)
	if err != nil {
		return side{}, err
	}
	js, err := conn.JetStream(nats.MaxWait(20 * time.Second))
	return side{conn, js}, err
}

type written struct {
	seq    uint64
	resent int
	busy   int
}

func codeOf(err error) nats.ErrorCode {
	var api *nats.APIError
	if errors.As(err, &api) {
		return api.ErrorCode
	}
	return 0
}

func (s side) write(ctx context.Context, stream string, m *nats.Msg, answerIn time.Duration) (written, error) {
	w := written{}
	for {
		if err := ctx.Err(); err != nil {
			return w, err
		}
		ack, err := s.js.PublishMsg(m, nats.AckWait(answerIn), nats.RetryAttempts(0))
		if err == nil {
			w.seq = ack.Sequence
			return w, nil
		}
		switch codeOf(err) {
		case 10071, 10077, 10164:
			if w.resent > 0 || codeOf(err) == 10077 {
				last, lastErr := s.newest(stream, m.Subject)
				if lastErr == nil && bytes.Equal(last.Data, m.Data) {
					w.seq = last.Sequence
					return w, nil
				}
			}
			w.busy++
			if w.busy > 400 {
				return w, err
			}
			time.Sleep(time.Millisecond + rand.N(4*time.Millisecond))
		case 0:
			w.resent++
			time.Sleep(5 * time.Millisecond)
		default:
			w.resent++
			if w.resent > 400 {
				return w, err
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func (s side) newest(stream, subject string) (*nats.RawStreamMsg, error) {
	return s.js.GetLastMsg(stream, subject, nats.MaxWait(readWait))
}

func (s side) lastOn(ctx context.Context, stream, subject string) (uint64, error) {
	for {
		m, err := s.newest(stream, subject)
		switch {
		case err == nil:
			return m.Sequence, nil
		case errors.Is(err, nats.ErrMsgNotFound):
			return 0, nil
		case ctx.Err() != nil:
			return 0, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func on(subject, condition string, seq uint64, data []byte) *nats.Msg {
	m := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(seq, 10)}}}
	if condition != subject {
		m.Header["Nats-Expected-Last-Subject-Sequence-Subject"] = []string{condition}
	}
	return m
}

func (o options) cutoffOf(name string) int {
	return int(topology.RoleMailStreamOf(project, name)) % 4
}

func logLane(r *role) string {
	if r.Kind == "held" {
		return contracts.AgentTopicPrefix + r.Session
	}
	return contracts.KeptRoleSubject(project + "." + r.Name)
}

func movedRoles() []*role {
	var all []*role
	for i := range moveRoles {
		kind := "free"
		if i < moveHolders {
			kind = "held"
		}
		name := fmt.Sprintf("moved-role-%05d", i)
		all = append(all, &role{
			Name: name, Kind: kind, Session: fmt.Sprintf("ses_zzmove_%010d", i), Stream: int(topology.RoleMailStreamOf(project, name)), Epoch: 1,
		})
	}
	return all
}

type listenerRecord struct {
	Role      string `json:"role"`
	Session   string `json:"session_id"`
	Process   string `json:"client_instance_id"`
	Machine   string `json:"machine_id"`
	Host      string `json:"host"`
	Dir       string `json:"dir"`
	Epoch     uint64 `json:"epoch"`
	ClaimedAt int64  `json:"claimed_at"`
}

func listenerValue(r *role) []byte {
	raw, _ := json.Marshal(listenerRecord{
		Role: project + "." + r.Name, Session: r.Session, Process: "process-" + r.Session, Machine: "machine-0123456789", Host: "host-0123456789",
		Dir: "/legion/workspaces/owner/repository/issue", Epoch: r.Epoch, ClaimedAt: 1767312000000,
	})
	return raw
}

func (m *mover) leaseValue(r *role) ([]byte, error) {
	next, held := m.like, *m.like.Holder
	next.Role, next.Epoch, held.Session = rolelease.Role{Project: project, Name: r.Name}, r.Epoch, r.Session
	next.Holder = &held
	return rolelease.EncodeLease(next)
}

func keyOf(r *role) string { return rolelease.Role{Project: project, Name: r.Name}.Key() }

func moveSeed(o options) error {
	ctx, s, began := context.Background(), &state{}, time.Now()
	fresh, err := joined(o.urls, "zz-move-seed", 0)
	if err != nil {
		return err
	}
	if err := provision(fresh.js, s); err != nil {
		return err
	}
	for n := range topology.RoleMailStreams {
		info, err := fresh.js.StreamInfo(n.Name())
		if err != nil {
			return err
		}
		info.Config.AllowDirect = true
		if _, err := fresh.js.UpdateStream(&info.Config); err != nil {
			return err
		}
	}
	conn, _, stores, signals, err := opened(ctx, o.urls[0], "zz-move-claims", newTally())
	if err != nil {
		return err
	}
	first := &role{Name: "first-role", Session: "ses_zzmove_first_000000", Stream: int(topology.RoleMailStreamOf(project, "first-role"))}
	engine := engineOn(stores, signals, newTally())
	if err := claimAll(ctx, conn, engine, []*role{first}); err != nil {
		return err
	}
	ask, err := request(first, "message-first", 1200)
	if err != nil {
		return err
	}
	if answer, err := engine.Send(ctx, sender, ask); err != nil || answer.Result != rolelease.SendDelivered {
		return fmt.Errorf("the first send: %v %w", answer, err)
	}
	m := &mover{new: fresh}
	if err := m.models(first); err != nil {
		return err
	}

	old, err := joined(o.olds, "zz-move-seed", 0)
	if err != nil {
		return err
	}
	config := configs()[0]
	config.Storage, config.Replicas, config.AllowDirect, config.Discard = nats.FileStorage, 3, true, nats.DiscardNew
	if _, err := old.js.AddStream(&config); err != nil {
		return err
	}
	for _, bucket := range []string{holdersBucket, beatsBucket} {
		if _, err := old.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Replicas: 3, History: 1, Storage: nats.FileStorage}); err != nil {
			return err
		}
	}
	all := movedRoles()
	holders, err := newBulk(o.olds[0], "zz-move-holders")
	if err != nil {
		return err
	}
	leases, err := newBulk(o.urls[0], "zz-move-leases")
	if err != nil {
		return err
	}
	var sizes [2]int
	for _, r := range all {
		lease, err := m.leaseValue(r)
		if err != nil {
			return err
		}
		sizes = [2]int{len(listenerValue(r)), len(lease)}
		if err := errors.Join(
			holders.send(&nats.Msg{Subject: "$KV." + holdersBucket + "." + keyOf(r), Data: listenerValue(r)}),
			leases.send(&nats.Msg{Subject: "$KV." + bus.RoleLeasesBucket + "." + keyOf(r), Data: lease}),
		); err != nil {
			return err
		}
	}
	messages, err := newBulk(o.olds[0], "zz-move-log")
	if err != nil {
		return err
	}
	total, count := 0, o.messages
	for i := range count {
		of := all[rand.IntN(len(all))]
		made, err := build(of, fmt.Sprintf("log-%09d", i), rand.IntN(2400)+1)
		if err != nil {
			return err
		}
		next := &nats.Msg{Subject: contracts.AgentTopicPrefix + fmt.Sprintf("ses_zzother_%05d", i%3000), Data: made.msg.Data, Header: nats.Header{"Nats-Msg-Id": {fmt.Sprintf("log-%09d", i)}}}
		if i%12 == 0 {
			next.Subject, next.Header[movedHeader] = logLane(of), []string{of.Name}
		}
		total += stored(next)
		if err := messages.send(next); err != nil {
			return err
		}
	}
	if err := errors.Join(messages.done(), holders.done(), leases.done()); err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(24)
	for _, r := range all[:moveHolders] {
		group.Go(func() error {
			_, err := old.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
				Durable: "session_" + r.Session, FilterSubjects: []string{contracts.AgentTopicPrefix + r.Session, "notifications.envoy.kept.daemon.zz." + r.Session},
				DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second, MaxAckPending: 1000, MaxDeliver: -1, InactiveThreshold: 72 * time.Hour,
			})
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	log.Printf("move: %d messages in the log (one in 12 is a role message of the group), mean %d B; %d roles, %d with a holder; a holder record %d B, a lease %d B; %s",
		count, total/count, len(all), moveHolders, sizes[0], sizes[1], time.Since(began).Round(time.Second))
	return o.save(&state{Roles: []*role{first}, Identities: s.Identities})
}

func (m *mover) models(first *role) error {
	raw, err := m.new.newest("KV_"+bus.RoleLeasesBucket, "$KV."+bus.RoleLeasesBucket+"."+keyOf(first))
	if err != nil {
		return err
	}
	if m.like, err = rolelease.DecodeLease(rolelease.Role{Project: project, Name: first.Name}, raw.Data); err != nil {
		return err
	}
	made, err := build(first, "message-first", 1200)
	if err != nil {
		return err
	}
	if raw, err = m.new.newest("KV_"+bus.RoleOutcomesBucket, "$KV."+bus.RoleOutcomesBucket+"."+made.id); err != nil {
		return err
	}
	m.outcome = raw.Data
	return nil
}

type watched struct {
	from   side
	bucket string
	seen   uint64
	asked  int
	values map[string][]byte
}

func (s side) watch(bucket string) (*watched, error) {
	w := &watched{from: s, bucket: bucket, values: map[string][]byte{}}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return w, w.until(ctx, 0)
}

func (w *watched) until(ctx context.Context, seq uint64) error {
	prefix := "$KV." + w.bucket + "."
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("the records are read up to %d, not to %d: %w", w.seen, seq, err)
		}
		w.asked++
		var said struct {
			Error   *nats.APIError `json:"error"`
			Message *struct {
				Subject string `json:"subject"`
				Seq     uint64 `json:"seq"`
				Data    []byte `json:"data"`
			} `json:"message"`
		}
		reply, err := w.from.conn.Request("$JS.API.STREAM.MSG.GET.KV_"+w.bucket, fmt.Appendf(nil, `{"seq":%d,"next_by_subj":"%s>"}`, w.seen+1, prefix), readWait)
		if err == nil {
			err = json.Unmarshal(reply.Data, &said)
		}
		switch {
		case err == nil && said.Message != nil:
			w.seen = said.Message.Seq
			w.values[strings.TrimPrefix(said.Message.Subject, prefix)] = said.Message.Data
			continue
		case err == nil && said.Error != nil && said.Error.ErrorCode == nats.JSErrCodeMessageNotFound && w.seen >= seq:
			return nil
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (w *watched) get(key string) []byte { return w.values[key] }

type mover struct {
	o        options
	old, new side
	like     rolelease.Lease
	outcome  []byte
	roles    []*role
	holders  *watched
	leases   *watched
	number   uint64
	notes    [2]uint64
	mu       sync.Mutex
	cuts     map[string]uint64
	back     atomic.Bool
	answerIn time.Duration
	serial   atomic.Int64
	run      string

	refused, sent, lost atomic.Int64
}

func (m *mover) cutAt(condition string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cuts[condition]
}

func (m *mover) setCut(condition string, seq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cuts[condition] = seq
}

type cutoff struct {
	of             side
	stream         string
	condition      string
	subject        func(uint64) string
	writes         int
	removesTheLast bool
}

func (m *mover) cutoffs(service bool) []cutoff {
	var all []cutoff
	same := func(of side, stream, subject string, writes int) cutoff {
		return cutoff{of: of, stream: stream, condition: subject, subject: func(uint64) string { return subject }, writes: writes}
	}
	for k := range 4 {
		if !service {
			all = append(all, same(m.old, bus.Stream, logCut+strconv.Itoa(k), 1))
			all = append(all, same(m.old, "KV_"+holdersBucket, fmt.Sprintf("$KV.%s.cutoff.%s-%d", holdersBucket, moveGroup, k), 1))
			continue
		}
		all = append(all, same(m.new, "KV_"+bus.RoleLeasesBucket, fmt.Sprintf("$KV.%s.cutoff.%s-%d", bus.RoleLeasesBucket, moveGroup, k), 3))
		base := mailCut(k, k)
		all = append(all, cutoff{
			of: m.new, stream: topology.RoleMailStream(k).Name(), condition: base + "*", writes: 1, removesTheLast: true,
			subject: func(n uint64) string { return base + strconv.FormatUint(n, 10) },
		})
	}
	return all
}

func mailCut(stream, k int) string {
	return topology.RoleMailStream(stream).Prefix() + fmt.Sprintf("cutoff.%s-%d.n.", moveGroup, k)
}

func (m *mover) cut(ctx context.Context, service bool, number uint64) error {
	group, ctx := errgroup.WithContext(ctx)
	value := []byte(fmt.Sprintf(`{"v":1,"number":%d}`, number))
	for _, c := range m.cutoffs(service) {
		group.Go(func() error {
			before := m.cutAt(c.condition)
			seq := before
			for range c.writes {
				w, err := c.of.write(ctx, c.stream, on(c.subject(number), c.condition, seq, value), m.answerIn)
				if err != nil {
					return fmt.Errorf("cutoff %s: %w", c.condition, err)
				}
				seq = w.seq
			}
			m.setCut(c.condition, seq)
			if c.removesTheLast && before > 0 {
				if err := c.of.js.DeleteMsg(c.stream, before, nats.MaxWait(m.answerIn)); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
					m.lost.Add(1)
				}
			}
			return nil
		})
	}
	return group.Wait()
}

func (m *mover) writeNote(ctx context.Context, side string) error {
	value := []byte(fmt.Sprintf(`{"v":1,"side":%q,"number":%d,"started":1767312000000,"goal":"service","place":{"sequence":60000,"at":1767312000000},"filler":%q}`, side, m.number, strings.Repeat("n", 200)))
	for i, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		subject := "$KV." + bucket + "." + moveGroup + "-zz"
		w, err := m.new.write(ctx, "KV_"+bucket, on(subject, subject, m.notes[i], value), m.answerIn)
		if err != nil {
			return fmt.Errorf("note %s: %w", bucket, err)
		}
		m.notes[i] = w.seq
	}
	return nil
}

func (m *mover) settle(ctx context.Context) error {
	for _, service := range []bool{false, true} {
		for _, c := range m.cutoffs(service) {
			seq, err := c.of.lastOn(ctx, c.stream, c.condition)
			if err != nil {
				return err
			}
			m.setCut(c.condition, seq)
		}
	}
	for i, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		seq, err := m.new.lastOn(ctx, "KV_"+bucket, "$KV."+bucket+"."+moveGroup+"-zz")
		if err != nil {
			return err
		}
		m.notes[i] = seq
	}
	streams := map[string]side{bus.Stream: m.old, "KV_" + holdersBucket: m.old, "KV_" + bus.RoleLeasesBucket: m.new, "KV_" + bus.RoleOutcomesBucket: m.new}
	for n := range topology.RoleMailStreams {
		streams[n.Name()] = m.new
	}
	for stream, of := range streams {
		for {
			_, err := of.js.StreamInfo(stream, nats.MaxWait(readWait))
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return fmt.Errorf("%s has no leader: %w", stream, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return nil
}

type moved struct {
	id   string
	role *role
	msg  *nats.Msg
}

func (m *mover) message(r *role, service bool) (moved, *nats.Msg, error) {
	n := m.serial.Add(1)
	made, err := build(r, fmt.Sprintf("new-%s-%09d", m.run, n), rand.IntN(2400)+1)
	if err != nil {
		return moved{}, nil, err
	}
	k := m.o.cutoffOf(r.Name)
	next := on(made.msg.Subject, mailCut(r.Stream, k)+"*", 0, made.msg.Data)
	if !service {
		next = on(logLane(r), logCut+strconv.Itoa(k), 0, made.msg.Data)
		next.Header["Nats-Msg-Id"] = []string{made.id}
	}
	next.Header[movedHeader] = []string{r.Name}
	next.Header["Zz-Id"] = []string{made.id}
	outcome := &nats.Msg{Subject: "$KV." + bus.RoleOutcomesBucket + "." + made.id, Data: m.outcome}
	return moved{made.id, r, next}, outcome, nil
}

func streamOf(r *role, service bool) string {
	if service {
		return topology.RoleMailStream(r.Stream).Name()
	}
	return bus.Stream
}

func (m *mover) store(ctx context.Context, of side, mine map[string]uint64, r *role, service bool) error {
	next, outcome, err := m.message(r, service)
	if err != nil {
		return err
	}
	if service {
		if _, err := of.write(ctx, "KV_"+bus.RoleOutcomesBucket, outcome, 5*time.Second); err != nil {
			return err
		}
	}
	condition := next.msg.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject")
	stream := streamOf(r, service)
	for {
		m.mu.Lock()
		seq, known := mine[condition]
		m.mu.Unlock()
		if !known {
			if seq, err = of.lastOn(ctx, stream, condition); err != nil {
				return err
			}
			m.mu.Lock()
			mine[condition] = seq
			m.mu.Unlock()
		}
		next.msg.Header[nats.ExpectedLastSubjSeqHdr] = []string{strconv.FormatUint(seq, 10)}
		_, err := of.js.PublishMsg(next.msg, nats.AckWait(5*time.Second), nats.RetryAttempts(0))
		if err == nil || codeOf(err) == 10077 {
			m.sent.Add(1)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		m.refused.Add(1)
		m.mu.Lock()
		if mine[condition] == seq {
			delete(mine, condition)
		}
		m.mu.Unlock()
		time.Sleep(time.Millisecond + rand.N(4*time.Millisecond))
	}
}

func (m *mover) writers(ctx context.Context) error {
	every := func(rate float64, act func(side, side), olds, news side) {
		go func() {
			tick := time.NewTicker(time.Duration(float64(time.Second) / rate))
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					go act(olds, news)
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	for i := range 2 {
		name := fmt.Sprintf("zz-writer-%d", i)
		olds, err := joined(m.o.olds, name, 0)
		if err != nil {
			return err
		}
		news, err := joined(m.o.urls, name, 0)
		if err != nil {
			return err
		}
		mine := map[string]uint64{}
		every(10, func(olds, news side) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			r := m.roles[moveAwake+rand.IntN(len(m.roles)-moveAwake)]
			if m.back.Load() {
				_ = m.store(ctx, news, mine, r, true)
				return
			}
			_ = m.store(ctx, olds, mine, r, false)
		}, olds, news)
		other, err := joined(m.o.olds, name+"-other", 0)
		if err != nil {
			return err
		}
		body := bytes.Repeat([]byte("o"), 2700)
		every(25, func(olds, _ side) {
			_, _ = olds.js.PublishMsg(&nats.Msg{Subject: contracts.AgentTopicPrefix + fmt.Sprintf("ses_zzother_%05d", rand.IntN(3000)), Data: body}, nats.AckWait(5*time.Second))
		}, other, news)
		beats, err := joined(m.o.olds, name+"-beats", 0)
		if err != nil {
			return err
		}
		every(float64(moveHolders)/15/2, func(olds, _ side) {
			_, _ = olds.js.PublishMsg(&nats.Msg{Subject: fmt.Sprintf("$KV.%s.s%05d", beatsBucket, rand.IntN(moveHolders)), Data: body[:900]}, nats.AckWait(5*time.Second))
		}, beats, news)
	}
	return nil
}

func (m *mover) awake(ctx context.Context) error {
	conn, err := joined(m.o.olds, "zz-awake", 0)
	if err != nil {
		return err
	}
	for _, r := range m.roles[:moveAwake] {
		from, err := conn.js.PullSubscribe("", "", nats.Bind(bus.Stream, "session_"+r.Session))
		if err != nil {
			return err
		}
		go func() {
			for ctx.Err() == nil {
				got, _ := from.Fetch(50, nats.MaxWait(30*time.Second))
				for _, one := range got {
					_ = one.Ack()
				}
				if len(got) == 0 {
					time.Sleep(50 * time.Millisecond)
				}
			}
		}()
	}
	return nil
}

type found struct {
	seq    uint64
	header nats.Header
	data   []byte
}

func (s side) tail(ctx context.Context, how, stream string, from, to uint64) ([]found, error) {
	if to < from {
		return nil, nil
	}
	all := make([]found, to-from+1)
	if how == "many" {
		return s.many(ctx, stream, from, to)
	}
	one := func(seq uint64) error {
		for {
			got, err := s.js.GetMsg(stream, seq, nats.MaxWait(readWait))
			if err == nil {
				all[seq-from] = found{seq, got.Header, got.Data}
				return nil
			}
			if errors.Is(err, nats.ErrMsgNotFound) {
				return nil
			}
			if ctx.Err() != nil {
				return err
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	var group errgroup.Group
	group.SetLimit(atOnce(how))
	for seq := from; seq <= to; seq++ {
		group.Go(func() error { return one(seq) })
	}
	err := group.Wait()
	return slices.DeleteFunc(all, func(f found) bool { return f.seq == 0 }), err
}

func atOnce(how string) int {
	if how == "one" {
		return 1
	}
	return 16
}

func (s side) many(ctx context.Context, stream string, from, to uint64) ([]found, error) {
	inbox := s.conn.NewRespInbox()
	answers, err := s.conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	_ = answers.SetPendingLimits(-1, -1)
	var all []found
	for from <= to {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ask := fmt.Sprintf(`{"seq":%d,"batch":%d,"next_by_subj":">"}`, from, min(to-from+1, 1000))
		if err := s.conn.PublishRequest("$JS.API.DIRECT.GET."+stream, inbox, []byte(ask)); err != nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		for {
			got, err := answers.NextMsg(readWait)
			if err != nil {
				break
			}
			if status := got.Header.Get("Status"); status != "" {
				if status != "204" {
					time.Sleep(2 * time.Millisecond)
				}
				break
			}
			seq, err := strconv.ParseUint(got.Header.Get("Nats-Sequence"), 10, 64)
			if err != nil {
				return nil, err
			}
			if seq >= from && seq <= to {
				all, from = append(all, found{seq, got.Header, got.Data}), seq+1
			}
			if seq > to {
				from = seq
			}
		}
	}
	return all, nil
}

type try struct {
	parts   map[string]time.Duration
	whole   time.Duration
	copied  int
	longest int
	resent  int64
	err     error
}

var partNames = []string{"moving", "cutoffs", "read", "watch", "confirmations", "outcomes", "holders", "copies", "check", "open"}

func (m *mover) once(back bool, how string, count, changed int) (t try) {
	t.parts = map[string]time.Duration{}
	prepare, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	leaving, receiving := m.old, m.new
	if back {
		leaving, receiving = m.new, m.old
	}
	m.back.Store(back)
	if t.err = m.settle(prepare); t.err != nil {
		return t
	}
	m.number++
	if t.err = m.cut(prepare, !back, m.number); t.err != nil {
		return t
	}
	streams := []string{bus.Stream}
	if back {
		streams = nil
		for n := range topology.RoleMailStreams {
			streams = append(streams, n.Name())
		}
	}
	from := map[string]uint64{}
	for _, stream := range streams {
		info, err := leaving.js.StreamInfo(stream)
		if err != nil {
			t.err = err
			return t
		}
		from[stream] = info.State.LastSeq + 1
	}
	waits := m.roles[moveAwake:moveHolders]
	mine, group := map[string]uint64{}, errgroup.Group{}
	group.SetLimit(16)
	for i := range count {
		r := waits[i%len(waits)]
		if i%2 == 1 {
			r = m.roles[moveHolders+rand.IntN(moveRoles-moveHolders)]
		}
		group.Go(func() error { return m.store(prepare, leaving, mine, r, back) })
	}
	if t.err = group.Wait(); t.err != nil {
		return t
	}
	differs := map[*role]bool{}
	for len(differs) < changed {
		differs[m.roles[rand.IntN(moveHolders)]] = true
	}
	for r := range differs {
		r.Epoch++
		subject, value := "$KV."+holdersBucket+"."+keyOf(r), listenerValue(r)
		if back {
			subject = "$KV." + bus.RoleLeasesBucket + "." + keyOf(r)
			if value, t.err = m.leaseValue(r); t.err != nil {
				return t
			}
		}
		if _, t.err = leaving.write(prepare, "KV_"+strings.Split(subject, ".")[1], &nats.Msg{Subject: subject, Data: value}, m.answerIn); t.err != nil {
			return t
		}
	}

	if t.err = errors.Join(m.holders.until(prepare, 0), m.leases.until(prepare, 0)); t.err != nil {
		return t
	}
	ctx, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	lost := m.lost.Load()
	began := time.Now()
	last := began
	part := func(name string, err error) bool {
		now := time.Now()
		t.parts[name] = now.Sub(last)
		last = now
		if err != nil {
			t.err = fmt.Errorf("%s: %w", name, err)
		}
		t.whole = now.Sub(began)
		return err == nil
	}
	m.number++
	if !part("moving", m.writeNote(ctx, "moving")) {
		return t
	}
	if !part("cutoffs", m.cut(ctx, back, m.number)) {
		return t
	}
	ends := map[string]uint64{}
	var watchTo uint64
	for _, c := range m.cutoffs(back) {
		if strings.HasPrefix(c.stream, "KV_") {
			watchTo = max(watchTo, m.cutAt(c.condition))
			continue
		}
		ends[c.stream] = max(ends[c.stream], m.cutAt(c.condition))
	}
	var fresh []moved
	var read errgroup.Group
	if how == "one" {
		read.SetLimit(1)
	}
	byName, parts := map[string]*role{}, make([][]found, len(streams))
	for _, r := range m.roles {
		byName[r.Name] = r
	}
	for i, stream := range streams {
		read.Go(func() (err error) {
			parts[i], err = leaving.tail(ctx, how, stream, from[stream], ends[stream])
			return err
		})
	}
	err := read.Wait()
	for _, each := range parts {
		for _, f := range each {
			if r := byName[f.header.Get(movedHeader)]; r != nil {
				fresh = append(fresh, moved{id: f.header.Get("Zz-Id"), role: r, msg: &nats.Msg{Data: f.data}})
			}
		}
	}
	if err == nil && len(fresh) < count {
		err = fmt.Errorf("read %d of %d", len(fresh), count)
	}
	if !part("read", err) {
		return t
	}
	t.copied = len(fresh)
	leavingHolders, receivingHolders := m.holders, m.leases
	if back {
		leavingHolders, receivingHolders = m.leases, m.holders
	}
	if !part("watch", leavingHolders.until(ctx, watchTo)) {
		return t
	}
	if back {
		var ask errgroup.Group
		ask.SetLimit(atOnce(how))
		for _, f := range fresh {
			ask.Go(func() error {
				raw, err := leaving.newest("KV_"+bus.RoleOutcomesBucket, "$KV."+bus.RoleOutcomesBucket+"."+f.id)
				if err == nil {
					_, err = rolelease.DecodeOutcome(raw.Data)
				}
				return err
			})
		}
		if !part("outcomes", ask.Wait()) {
			return t
		}
	} else {
		sessions := map[string]bool{}
		for _, f := range fresh {
			if f.role.Kind == "held" {
				sessions[f.role.Session] = true
			}
		}
		for i := 0; len(sessions) < min(count, len(waits)); i++ {
			sessions[waits[i].Session] = true
		}
		var ask errgroup.Group
		ask.SetLimit(atOnce(how))
		for session := range sessions {
			ask.Go(func() error {
				for {
					_, err := leaving.js.ConsumerInfo(bus.Stream, "session_"+session, nats.MaxWait(readWait))
					if err == nil || ctx.Err() != nil {
						return err
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
		}
		if !part("confirmations", ask.Wait()) {
			return t
		}
	}

	compare := func() ([]*role, error) {
		var differ []*role
		for _, r := range m.roles[:moveHolders] {
			var record listenerRecord
			if err := json.Unmarshal(m.holders.get(keyOf(r)), &record); err != nil {
				return nil, err
			}
			lease, err := rolelease.DecodeLease(rolelease.Role{Project: project, Name: r.Name}, m.leases.get(keyOf(r)))
			if err != nil {
				return nil, err
			}
			if lease.Epoch != record.Epoch || lease.Holder == nil || lease.Holder.Session != record.Session {
				differ = append(differ, r)
			}
		}
		return differ, nil
	}
	differ, err := compare()
	if err == nil && len(differ) < changed {
		err = fmt.Errorf("%d holders differ, not %d", len(differ), changed)
	}
	var wrote atomic.Uint64
	if err == nil {
		err = m.lanes(differ, func(r *role) error {
			k := m.o.cutoffOf(r.Name)
			bucket, value := holdersBucket, listenerValue(r)
			if !back {
				lease, err := m.leaseValue(r)
				if err != nil {
					return err
				}
				bucket, value = bus.RoleLeasesBucket, lease
			}
			condition := fmt.Sprintf("$KV.%s.cutoff.%s-%d", bucket, moveGroup, k)
			w, err := receiving.write(ctx, "KV_"+bucket, on("$KV."+bucket+"."+keyOf(r), condition, m.cutAt(condition), value), m.answerIn)
			t := wrote.Load()
			for w.seq > t && !wrote.CompareAndSwap(t, w.seq) {
				t = wrote.Load()
			}
			m.lost.Add(int64(w.resent))
			return err
		})
	}
	if !part("holders", err) {
		return t
	}
	lanes := map[int][]moved{}
	for _, f := range fresh {
		k := m.o.cutoffOf(f.role.Name)
		lanes[k] = append(lanes[k], f)
	}
	var copies errgroup.Group
	for k, lane := range lanes {
		t.longest = max(t.longest, len(lane))
		copies.Go(func() error {
			for _, f := range lane {
				stream := streamOf(f.role, !back)
				var next *nats.Msg
				if back {
					condition := logCut + strconv.Itoa(k)
					next = on(contracts.KeptRoleSubject(project+"."+f.role.Name), condition, m.cutAt(condition), f.msg.Data)
					next.Header["Nats-Msg-Id"] = []string{fmt.Sprintf("%s-%d", f.id, m.number)}
				} else {
					condition := mailCut(f.role.Stream, k) + "*"
					next = on(topology.RoleMailStream(f.role.Stream).Prefix()+project+"."+f.role.Name+"."+fmt.Sprintf("%s-%d", f.id, m.number), condition, m.cutAt(condition), f.msg.Data)
				}
				w, err := receiving.write(ctx, stream, next, m.answerIn)
				m.lost.Add(int64(w.resent))
				if err != nil {
					return err
				}
			}
			return nil
		})
	}
	if !part("copies", copies.Wait()) {
		return t
	}
	err = receivingHolders.until(ctx, wrote.Load())
	if err == nil {
		differ, err = compare()
	}
	if err == nil && len(differ) > 0 {
		err = fmt.Errorf("%d holders still differ", len(differ))
	}
	if err == nil {
		var asked errgroup.Group
		for _, stream := range streams {
			filters := []string{"notifications.envoy.kept.role.>", contracts.AgentTopicPrefix + "ses_zzmove_*"}
			if back {
				filters = []string{"notifications.envoy.mailbox.role.*." + project + ".>"}
			}
			for _, filter := range filters {
				asked.Go(func() error {
					for {
						_, err := leaving.js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.MaxWait(readWait))
						if err == nil || ctx.Err() != nil {
							return err
						}
						time.Sleep(5 * time.Millisecond)
					}
				})
			}
		}
		err = asked.Wait()
	}
	if !part("check", err) {
		return t
	}
	m.number++
	part("open", m.writeNote(ctx, "service"))
	t.resent = m.lost.Load() - lost
	return t
}

func (m *mover) lanes(all []*role, act func(*role) error) error {
	lanes := map[int][]*role{}
	for _, r := range all {
		k := m.o.cutoffOf(r.Name)
		lanes[k] = append(lanes[k], r)
	}
	var group errgroup.Group
	for _, lane := range lanes {
		group.Go(func() error {
			for _, r := range lane {
				if err := act(r); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return group.Wait()
}

func (m *mover) clear() {
	for n := range topology.RoleMailStreams {
		_ = m.new.js.PurgeStream(n.Name(), &nats.StreamPurgeRequest{Subject: n.Prefix() + project + ".>"}, nats.MaxWait(5*time.Second))
	}
}

func middle(of []time.Duration) (time.Duration, time.Duration) {
	if len(of) == 0 {
		return 0, 0
	}
	slices.Sort(of)
	return of[len(of)/2], of[len(of)-1]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }

func move(o options) error {
	s, err := o.load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &mover{o: o, roles: movedRoles(), cuts: map[string]uint64{}, answerIn: o.answerIn, run: strconv.FormatInt(time.Now().UnixNano(), 36)}
	m.number = uint64(time.Now().Unix())
	if m.old, err = joined(o.olds, "zz-mover", o.delay); err != nil {
		return err
	}
	if m.new, err = joined(o.urls, "zz-mover", o.delay); err != nil {
		return err
	}
	if err := m.models(s.Roles[0]); err != nil {
		return err
	}
	if m.holders, err = m.old.watch(holdersBucket); err != nil {
		return err
	}
	if m.leases, err = m.new.watch(bus.RoleLeasesBucket); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	for _, r := range m.roles[:moveHolders] {
		var record listenerRecord
		if err := json.Unmarshal(m.holders.get(keyOf(r)), &record); err != nil {
			return fmt.Errorf("holder %s: %w", r.Name, err)
		}
		lease, err := rolelease.DecodeLease(rolelease.Role{Project: project, Name: r.Name}, m.leases.get(keyOf(r)))
		if err != nil {
			return err
		}
		if r.Epoch = max(record.Epoch, lease.Epoch); record.Epoch != lease.Epoch {
			value, err := m.leaseValue(r)
			if err != nil {
				return err
			}
			if _, err = m.new.js.Publish("$KV."+bus.RoleLeasesBucket+"."+keyOf(r), value); err != nil {
				return err
			}
			if _, err = m.old.js.Publish("$KV."+holdersBucket+"."+keyOf(r), listenerValue(r)); err != nil {
				return err
			}
		}
	}
	if err := m.awake(ctx); err != nil {
		return err
	}
	if err := m.writers(ctx); err != nil {
		return err
	}
	time.Sleep(5 * time.Second)
	if o.label == "base" {
		o.label = "steady"
	}
	fmt.Printf("MOVE | run | way | reads | new | tries | copied | longest lane | whole | %s | sent again | over 700 ms | over 1 s | failed |\n", strings.Join(partNames, " | "))
	for _, back := range []bool{false, true} {
		way := "to the service"
		if back {
			way = "back"
		}
		for _, how := range strings.Split(o.hows, ",") {
			for _, size := range strings.Split(o.sizes, ",") {
				count, err := strconv.Atoi(size)
				if err != nil {
					return err
				}
				m.series(way, back, how, count)
			}
		}
	}
	fmt.Printf("MOVE-WRITERS | %s | role messages stored %d | refused and sent again %d |\n", o.label, m.sent.Load(), m.refused.Load())
	return nil
}

func (m *mover) series(way string, back bool, how string, count int) {
	var whole []time.Duration
	parts := map[string][]time.Duration{}
	copied, longest, over, late, failed := 0, 0, 0, 0, 0
	var resent int64
	for i := range m.o.tries + 1 {
		t := m.once(back, how, count, 5)
		m.clear()
		if i == 0 && t.err == nil {
			continue
		}
		if m.o.pace > 0 {
			time.Sleep(rand.N(m.o.pace))
		}
		if t.err != nil {
			failed++
			fmt.Printf("MOVE-FAILED | %s | %s | %s | %d | after %s ms | %v |\n", m.o.label, way, how, count, ms(t.whole), t.err)
			continue
		}
		whole = append(whole, t.whole)
		for name, took := range t.parts {
			parts[name] = append(parts[name], took)
		}
		copied, longest, resent = copied+t.copied, max(longest, t.longest), resent+t.resent
		if t.whole > time.Second {
			late++
		}
		if t.whole > 700*time.Millisecond {
			over++
			var each []string
			for _, name := range partNames {
				each = append(each, name+" "+ms(t.parts[name]))
			}
			fmt.Printf("MOVE-SLOW | %s | %s | %s | %d | %s ms | sent again %d | %s |\n", m.o.label, way, how, count, ms(t.whole), t.resent, strings.Join(each, ", "))
		}
	}
	row := []string{}
	cell := func(of []time.Duration) {
		half, most := middle(of)
		row = append(row, ms(half)+"/"+ms(most))
	}
	cell(whole)
	for _, name := range partNames {
		if len(parts[name]) == 0 {
			row = append(row, "-")
			continue
		}
		cell(parts[name])
	}
	fmt.Printf("MOVE | %s | %s | %s | %d | %d | %.0f | %d | %s | %d | %d | %d | %d |\n",
		m.o.label, way, how, count, len(whole), float64(copied)/float64(max(len(whole), 1)), longest, strings.Join(row, " | "), resent, over, late, failed)
}
