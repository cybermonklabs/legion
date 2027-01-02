//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const mailboxStreamMaxBytes = 1 << 20

type mailWire struct {
	t        *testing.T
	server   *testnats.Granted
	hub      *nats.Conn
	js       nats.JetStreamContext
	users    map[string]*mailUser
	programs []*mailProgram
	kept     []*nats.RawStreamMsg

	mine, renewed, theirs *mailUser

	mu      sync.Mutex
	refused []error
}

type mailUser struct {
	svc    *readService
	rights nativeclient.Rights
	number int
}

type mailProgram struct {
	*mailRig
	w     *mailWire
	proxy *testnats.Proxy
	name  string
	drops nativeclient.NATSDrops
	late  uint64
	calls atomic.Uint64

	arriving sync.Mutex
	came     []nats.Header
}

type mailConnectionThatCounts struct {
	nativeclient.Connection
	calls *atomic.Uint64
}

func (c mailConnectionThatCounts) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.calls.Add(1)
	return c.Connection.Send(subject, header, body, id)
}

func newMailWire(t *testing.T) *mailWire {
	t.Helper()
	w := &mailWire{t: t, users: map[string]*mailUser{}}
	mine, theirs := newReadService(t, newService(t)), newReadService(t, newService(t))
	theirs.session = otherSession
	var granted []testnats.GrantedUser
	user := func(svc *readService, number int) *mailUser {
		_, answer := signIn(t, "agent-7", number)
		seed, public := testnats.User(t)
		rights, err := nativeclient.NewRights(svc.session, answer, testnats.SeedOption(t, seed), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.refused = append(w.refused, err)
		}))
		if err != nil {
			t.Fatal(err)
		}
		granted = append(granted, testnats.GrantedUser{Public: public, Grant: mailGrant(t, svc.session, rights.Context)})
		u := &mailUser{svc: svc, rights: rights, number: number}
		w.users[rights.Context] = u
		return u
	}
	w.mine, w.renewed, w.theirs = user(mine, 1), user(mine, 2), user(theirs, 1)
	w.server = testnats.StartGranted(t, granted...)
	hub, err := testnats.ConnectSeed(t, w.server.AdminURL, "", nats.NoEcho())
	if err != nil {
		t.Fatalf("connect the services' side: %v", err)
	}
	t.Cleanup(hub.Close)
	w.hub = hub
	if w.js, err = hub.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	createsMailboxStream(t, hub)
	w.serve()
	return w
}

func declaredMailboxStream(t *testing.T) json.RawMessage {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Stream != nil && row.Stream.Name == native.MailboxStream {
			raw, err := json.Marshal(row.Stream)
			if err != nil {
				t.Fatalf("write the row of the mailbox stream: %v", err)
			}
			return raw
		}
	}
	var file struct {
		Config json.RawMessage `json:"config"`
	}
	raw, err := os.ReadFile("testdata/mailbox-stream.json")
	if err = errors.Join(err, json.Unmarshal(raw, &file)); err != nil {
		t.Fatalf("read the declaration of the mailbox stream: %v", err)
	}
	return file.Config
}

func createsMailboxStream(t *testing.T, hub *nats.Conn) {
	t.Helper()
	declared := declaredMailboxStream(t)
	var held struct {
		Config json.RawMessage `json:"config"`
	}
	var config nats.StreamConfig
	if err := json.Unmarshal(declared, &config); err != nil {
		t.Fatalf("read the declaration of the mailbox stream: %v", err)
	}
	config.Replicas, config.MaxBytes = 1, mailboxStreamMaxBytes
	testnats.CreateStreamOn(t, hub, config)
	answer, err := hub.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+config.Name, nil)
	if err != nil {
		t.Fatalf("read the stream %s: %v", config.Name, err)
	}
	if err := json.Unmarshal(answer.Data, &held); err != nil {
		t.Fatalf("read the stream %s: %v: %s", config.Name, err, answer.Data)
	}
	want, got := streamSettings(t, declared), streamSettings(t, held.Config)
	want["num_replicas"], want["max_bytes"] = float64(1), float64(mailboxStreamMaxBytes)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the server holds the mailbox stream with %v, and its declaration says %v", got, want)
	}
}

func streamSettings(t *testing.T, config []byte) (set map[string]any) {
	t.Helper()
	if err := json.Unmarshal(config, &set); err != nil {
		t.Fatalf("read the settings %s: %v", config, err)
	}
	if metadata, has := set["metadata"].(map[string]any); has {
		maps.DeleteFunc(metadata, func(name string, _ any) bool { return strings.HasPrefix(name, "_nats.") })
	}
	maps.DeleteFunc(set, func(_ string, value any) bool {
		number, isNumber := value.(float64)
		object, isObject := value.(map[string]any)
		return value == false || isNumber && (number == 0 || number == -1) || isObject && len(object) == 0
	})
	return set
}

func (w *mailWire) serve() {
	w.t.Helper()
	if _, err := w.hub.Subscribe(native.CatchupPrefix+">", func(m *nats.Msg) {
		parts := strings.Split(m.Subject, ".")
		verb, u := parts[3], w.users[parts[len(parts)-1]]
		if u == nil {
			w.t.Errorf("a %s goes out on %s, which names no rights of a session", verb, m.Subject)
			return
		}
		if want, err := native.SessionServiceSubject(verb, u.svc.session, u.rights.Context); err != nil || m.Subject != want || m.Reply != "" {
			w.t.Errorf("a %s goes out on %s and asks for its answer on %q, want %s and no address (%v)", verb, m.Subject, m.Reply, want, err)
		}
		header := nats.Header{native.RoleAuthorityHeader: {u.rights.Authority}}
		if verb == native.HeartbeatVerb {
			header = nil
		}
		if !maps.EqualFunc(m.Header, header, slices.Equal) {
			w.t.Errorf("a %s goes out with the header %v, want %v", verb, m.Header, header)
		}
		q := u.svc.read(verb, m.Data)
		q.Conn = u.number
		u.svc.arrives(q)
		u.svc.mu.Lock()
		raw := u.svc.serve(q, u.rights)
		u.svc.mu.Unlock()
		w.answers(u, q.id, raw)
	}); err != nil {
		w.t.Fatalf("serve: %v", err)
	}
	if err := w.hub.FlushWithContext(testnats.Context(w.t)); err != nil {
		w.t.Fatalf("serve: %v", err)
	}
}

func (w *mailWire) answers(u *mailUser, id string, raw []byte) {
	replies, err := native.SessionServiceReplyPrefix(u.svc.session, u.rights.Context)
	if err == nil {
		err = w.hub.Publish(replies+"."+id, raw)
	}
	if err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
		w.t.Errorf("answer %s: %v", id, err)
	}
}

func (w *mailWire) stores(u *mailUser, text string) {
	w.t.Helper()
	u.svc.mu.Lock()
	defer u.svc.mu.Unlock()
	seq := uint64(len(w.kept) + 1)
	subject, err := native.SessionMailboxSubject(u.svc.session, u.rights.Context)
	if err != nil {
		w.t.Fatal(err)
	}
	c := u.svc.writes(text, seq)
	header, err := native.CopyHeader{
		MailboxID: u.svc.store, MailboxBefore: c.Before, LogSeq: c.LogSeq, LogID: c.LogID, ListSeq: c.ListSeq, MessageID: c.MessageID, Kind: c.Kind, LogTime: time.Now().UnixNano(),
	}.Encode()
	if err != nil {
		w.t.Fatal(err)
	}
	data, err := native.CopyBody{
		FirstAt: c.FirstAt, PublicationDigest: c.PublicationDigest, Publisher: c.Publisher, MentionDedupeKeys: c.MentionDedupeKeys,
		OriginSubject: c.OriginSubject, OriginProject: c.OriginProject, Body: c.Body,
	}.Encode(c.Kind)
	if err != nil {
		w.t.Fatal(err)
	}
	ack, err := w.js.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: data})
	if err != nil || ack.Stream != native.MailboxStream || ack.Sequence != seq {
		w.t.Fatalf("store %q: the server says %+v, want number %d (%v)", text, ack, seq, err)
	}
	kept, err := w.js.GetMsg(native.MailboxStream, seq)
	if err != nil {
		w.t.Fatalf("read %q back: %v", text, err)
	}
	w.kept = append(w.kept, kept)
	header = maps.Clone(kept.Header)
	header[native.HeaderNatsSequence] = []string{native.FormatSequence(kept.Sequence)}
	stored, err := native.DecodeSessionLiveCopy(u.svc.session, header, kept.Data)
	if err != nil || stored.Fault != "" {
		w.t.Fatalf("read %q back: %v %s", text, err, stored.Fault)
	}
	u.svc.keeps(stored.SessionMailCopy)
}

func (w *mailWire) republished(kept *nats.RawStreamMsg) nats.Header {
	w.t.Helper()
	at, err := native.FormatNatsTimeStamp(kept.Time)
	if err != nil {
		w.t.Fatal(err)
	}
	last := uint64(0)
	for _, before := range w.kept[:kept.Sequence-1] {
		if before.Subject == kept.Subject {
			last = before.Sequence
		}
	}
	header := maps.Clone(kept.Header)
	for name, value := range map[string]string{
		native.HeaderNatsStream: native.MailboxStream, native.HeaderNatsSubject: kept.Subject, native.HeaderNatsSequence: native.FormatSequence(kept.Sequence),
		native.HeaderNatsTimeStamp: at, native.HeaderNatsLastSequence: native.FormatSequence(last),
	} {
		header[name] = []string{value}
	}
	return header
}

func (w *mailWire) awaits(what string, holds func() bool) {
	w.t.Helper()
	testwait.Eventually(w.t, what, func() bool {
		w.judge()
		if w.t.Failed() {
			w.t.FailNow()
		}
		return holds()
	})
}

func (w *mailWire) refusesNothing() {
	w.t.Helper()
	w.mu.Lock()
	if len(w.refused) != 0 {
		w.t.Errorf("the server refused the session: %v", w.refused)
	}
	w.mu.Unlock()
	for line := range strings.Lines(w.server.Log()) {
		if strings.Contains(line, " Violation - ") {
			w.t.Errorf("the server refuses a session: %s", strings.TrimSpace(line))
		}
	}
}

func (w *mailWire) judge() {
	w.t.Helper()
	w.refusesNothing()
	for _, p := range w.programs {
		dropped, others := p.drops.Answers(), p.late
		for _, other := range w.programs {
			if other != p && other.svc == p.svc {
				others += other.calls.Load()
			}
		}
		if dropped > others {
			w.t.Errorf("%s has dropped %d answers, and at most %d of them were for no call of its own", p.name, dropped, others)
		}
	}
}

func (w *mailWire) ends() {
	w.t.Helper()
	w.refusesNothing()
	info, err := w.js.StreamInfo(native.MailboxStream)
	if err != nil {
		w.t.Fatalf("read the stream: %v", err)
	}
	if stored := uint64(len(w.kept)); info.State.Msgs != stored || info.State.LastSeq != stored {
		w.t.Errorf("the stream holds %d messages up to number %d, and fan-out has stored %d", info.State.Msgs, info.State.LastSeq, stored)
	}
}

func (w *mailWire) program(u *mailUser, name string) *mailProgram {
	w.t.Helper()
	p := &mailProgram{mailRig: newMailRig(w.t), w: w, proxy: testnats.StartProxy(w.t, w.server.URL()), name: name + " of " + w.t.Name()}
	w.t.Cleanup(func() {
		if w.t.Failed() {
			w.t.Logf("the library of %s logged:\n%s", p.name, p.logs)
		}
	})
	p.svc, p.config.Session, p.config.Rights = u.svc, u.svc.session, u.rights
	p.starts = 10 * len(w.programs)
	p.config.Times = nativeclient.Times{Repeat: time.Minute, RepeatList: time.Minute, RepeatMost: time.Minute, End: 5 * time.Second, Farewell: 5 * time.Second}
	dial := nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{p.proxy.URL()}, Session: p.config.Session, Name: p.name, Drops: &p.drops})
	p.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		live := events.Live
		events.Live = func(header nats.Header, body []byte) {
			p.arriving.Lock()
			p.came = append(p.came, header)
			p.arriving.Unlock()
			live(header, body)
		}
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		return mailConnectionThatCounts{c, &p.calls}, nil
	}
	w.programs = append(w.programs, p)
	return p
}

func (p *mailProgram) holdsLive(u *mailUser, text string) *testnats.Withheld {
	p.t.Helper()
	subject, err := native.SessionLiveSubject(p.config.Session, u.rights.Context)
	if err != nil {
		p.t.Fatal(err)
	}
	return p.proxy.WithholdDelivery(subject, text)
}

func (p *mailProgram) gets(want ...string) {
	p.t.Helper()
	p.w.awaits("the host gets its next message", func() bool { return len(p.host.texts()) >= len(want) })
	p.host.got(want...)
}

func (p *mailProgram) placeReaches(seq uint64) {
	p.t.Helper()
	p.w.awaits("the place reaches the newest message, and the session has heard it", func() bool {
		p.svc.mu.Lock()
		place := p.svc.place.Seq
		p.svc.mu.Unlock()
		return place == seq && p.mailbox().Answered == seq
	})
}

func (p *mailProgram) wantReads(want int) {
	p.t.Helper()
	if n := len(p.svc.sent(native.SessionCallVerbMail)); n != want {
		p.t.Errorf("%d reads went out, want %d", n, want)
	}
}

func (p *mailProgram) wantLive(want ...uint64) {
	p.t.Helper()
	p.arriving.Lock()
	defer p.arriving.Unlock()
	var got []uint64
	for _, header := range p.came {
		seq, ok := native.ParseSequence(header.Get(native.HeaderNatsSequence))
		if !ok || seq == 0 || seq > uint64(len(p.w.kept)) {
			p.t.Errorf("a live text comes with the headers %v, which name no stored message", header)
			continue
		}
		got = append(got, seq)
		if text := p.w.republished(p.w.kept[seq-1]); !maps.EqualFunc(header, text, slices.Equal) {
			p.t.Errorf("a live text comes with the headers %v, want %v, as the server makes them", header, text)
		}
	}
	if !slices.Equal(got, want) {
		p.t.Errorf("the live texts %d reach %s, want %d", got, p.name, want)
	}
}

func (p *mailProgram) wantSubscriptions(u *mailUser) {
	p.t.Helper()
	want := wireSubscriptions(u.rights)
	for i, subject := range want {
		want[i] = strings.ReplaceAll(subject, mySession, p.config.Session)
	}
	p.w.awaits("the server lists one connection of the program, with the subscriptions of its present rights alone", func() bool {
		var own [][]string
		names, subscriptions := liveConnections(p.w.t, p.w.server.Server)
		for i, name := range names {
			if name == p.name {
				own = append(own, subscriptions[i])
			}
		}
		return len(own) == 1 && slices.Equal(own[0], want)
	})
}

func (p *mailProgram) endsForGood() {
	p.t.Helper()
	p.w.judge()
	if err := p.End(context.Background()); err != nil {
		p.t.Errorf("end the session: %v", err)
	}
}
