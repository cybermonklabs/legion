//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	acmeTopic = "notifications.dispatch.issue.ACME.>"
	opsTopic  = "notifications.dispatch.issue.OPS.>"

	storeLoss = "0123456789abcdef0123456789abcdef"
	logName   = "log-a." + storeLoss
	mailName  = "mail-a." + storeLoss
	recordsID = "records-a"
)

type realMail struct {
	stopsTheService func()
	stopsOnPurpose  atomic.Bool
	noFanout        atomic.Bool
	t               *testing.T
	urls            []string
	admin           *nats.Conn
	adminSeed       string
	js              nats.JetStreamContext
	fanout          anyFanout
	service         *logs
	stopped         chan error

	mine, narrow, next *realMailUser

	mu      sync.Mutex
	refused []error
}

type realMailUser struct {
	session string
	rights  nativeclient.Rights
}

func startRealMail(t *testing.T) *realMail {
	t.Helper()
	m := &realMail{t: t, service: &logs{}, stopped: make(chan error, 1)}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, admin := testnats.User(t)
	users := []testnats.StaticUser{{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}}}
	user := func(session string, projects ...string) *realMailUser {
		seed, public := testnats.User(t)
		rights, err := nativeclient.NewRights(session, realScope(projects...), testnats.SeedOption(t, seed), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.refused = append(m.refused, err)
		}))
		if err != nil {
			t.Fatal(err)
		}
		rights.PathChange = new(uint64)
		grant := mailGrant(t, session, rights.Context)
		users = append(users, testnats.StaticUser{NKey: public, Publish: grant.Publish.Allow, Subscribe: grant.Subscribe.Allow})
		return &realMailUser{session: session, rights: rights}
	}
	m.mine, m.narrow, m.next = user(mySession, "ACME", "OPS"), user(mySession, "ACME"), user(nextSession, "ACME", "OPS")
	cluster := testnats.StartClusterWithCallout(t, 3, keys, users...)
	m.urls, m.adminSeed = cluster.URLs(), adminSeed
	var err error
	if m.admin, err = testnats.ConnectSeed(t, cluster.URL(), adminSeed); err != nil {
		t.Fatalf("connect the test's own side: %v", err)
	}
	t.Cleanup(m.admin.Close)
	if m.js, err = m.admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	m.createsStores()
	m.fanout = fanoutFor(m)
	admitsTheService(t, cluster.URL(), keys)
	m.startsTheService()
	return m
}

func (m *realMail) createsStores() {
	m.t.Helper()
	var mailboxes nats.StreamConfig
	if err := json.Unmarshal(declaredMailboxStream(m.t), &mailboxes); err != nil {
		m.t.Fatalf("read the declaration of the mailbox stream: %v", err)
	}
	all := map[string]nats.StreamConfig{
		"mail-a": mailboxes,
		"log-a": {
			Name: bus.Stream, Subjects: slices.Concat(bus.StreamSubjects(), []string{native.SessionListPrefix + ">", native.DeadLetterPrefix + ">"}),
			Storage: nats.FileStorage, Discard: nats.DiscardNew, DenyDelete: true, DenyPurge: true,
		},
		"transfers-a": topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}.Config(),
	}
	declared := map[string]string{
		"KV_" + topology.SessionRecordsBucket: recordsID, "KV_" + native.FanoutBucket: "fanout-a",
		"KV_" + topology.PrivateProjectsBucket: "private-a", "KV_" + topology.PresenceBucket: "presence-a",
	}
	for _, store := range topology.Declared() {
		if id := declared[store.Name()]; id != "" {
			all[id] = store.Config()
		}
	}
	if len(all) != 7 {
		m.t.Fatalf("the topology declares %q, want each of %v", slices.Sorted(maps.Keys(all)), declared)
	}
	for id, config := range all {
		config.Replicas, config.MaxBytes = 3, 64<<20
		config.Metadata = maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[bus.StreamIDMetadataKey] = id
		testnats.CreateStreamOn(m.t, m.admin, config)
	}
	now := time.Now()
	m.puts(native.PresenceBucket, native.ReadServiceKey, must(native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})))
	m.puts(topology.PrivateProjectsBucket, "OPS", []byte("123 committed"))
	m.puts(topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"))
	done, err := stores.EncodeCompared(stores.Compared{LogID: logName, RecordsID: recordsID})
	if err != nil {
		m.t.Fatal(err)
	}
	m.puts(topology.SessionRecordsBucket, "duty.lists", must(stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})))
	for store, id := range map[string]string{native.FanoutLossStoreLog: "log-a", native.FanoutLossStoreMailboxes: "mail-a"} {
		key, err := native.FanoutLossKey(store)
		if err != nil {
			m.t.Fatal(err)
		}
		m.puts(native.FanoutBucket, key, must(native.FanoutLoss{Value: storeLoss, At: 1, StreamID: id}.Encode()))
	}
}

func (m *realMail) puts(bucket, key string, value []byte) {
	m.t.Helper()
	if _, err := kvpublish.Update(testnats.Context(m.t), m.admin, "$KV."+bucket+"."+key, value, 0); err != nil {
		m.t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

func admitsTheService(t *testing.T, url string, keys testnats.CalloutKeys) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		t.Fatal(err)
	}
	curve, err := nkeys.FromCurveSeed([]byte(keys.XKeySeed))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.ConnectSeed(t, url, keys.ServiceSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	grants := map[string]natsgrant.Permissions{natscred.ServiceUser: natsgrant.SessionMove(), natsgrant.KindCatchupAnswer: natsgrant.CatchupAnswer(), natsgrant.KindCatchupStore: natsgrant.CatchupStore()}
	admit := func(m *nats.Msg) error {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			return err
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			return err
		}
		name := claims.ConnectOptions.Username
		grant, known := grants[name]
		if !known {
			return fmt.Errorf("nobody here is called %q", name)
		}
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience, user.Name, user.Expires = "$G", name, time.Now().Add(natsgrant.MailLoginLife).Unix()
		user.Pub.Allow, user.Pub.Deny, user.Sub.Allow = grant.Publish, grant.PublishDeny, grant.Subscribe
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return err
		}
		token, err := response.Encode(issuer)
		if err != nil {
			return err
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil {
			return err
		}
		return m.Respond(sealed)
	}
	if _, err = conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *nats.Msg) {
		if err := admit(m); err != nil {
			t.Errorf("admit a login: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err = conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (m *realMail) startsTheService() {
	m.t.Helper()
	token := filepath.Join(m.t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("a-service-token"), 0o600); err != nil {
		m.t.Fatal(err)
	}
	service := catchup.New(catchup.Values{NATSURLs: m.urls, TokenFile: token}, slog.New(slog.NewJSONHandler(m.service, nil)), clock.Real())
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		err := service.Run(ctx)
		if !m.stopsOnPurpose.Load() {
			m.stopped <- err
		}
	}()
	m.stopsTheService = func() {
		m.stopsOnPurpose.Store(true)
		cancel()
		<-over
		m.stopsOnPurpose.Store(false)
	}
	m.t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(m.t, "the read service to stop", over)
		if m.t.Failed() {
			m.t.Logf("the read service logged:\n%s", m.service)
		}
	})
	m.awaits("the read service is ready", func() bool {
		answer := httptest.NewRecorder()
		service.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return answer.Code == http.StatusOK
	})
}

func (m *realMail) awaits(what string, holds func() bool) {
	m.t.Helper()
	testwait.Eventually(m.t, what, func() bool {
		m.judge()
		return holds()
	})
}

func (m *realMail) judge() {
	m.t.Helper()
	select {
	case err := <-m.stopped:
		m.t.Fatalf("the read service has stopped: %v", err)
	default:
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.refused) != 0 {
		m.t.Fatalf("the server refused a session: %v", m.refused)
	}
	if err := m.fanout.failed(); err != nil {
		m.t.Fatalf("fan-out has stopped: %v", err)
	}
}

type realListRights struct {
	scope   native.CanonicalScope
	context string
}

func (r realListRights) Context() string { return r.context }

func (r realListRights) Projects() []string { return r.scope.Projects }

type realFanout struct {
	m      *realMail
	routes *route.State
	writer *copywrite.Writer
	entry  *route.ListEntry

	mu      sync.Mutex
	rows    map[string]native.FanoutRow
	passed  uint64
	changed chan struct{}
	err     error
}

func startRealFanout(m *realMail) *realFanout {
	m.t.Helper()
	js, err := jetstream.New(m.admin)
	if err != nil {
		m.t.Fatal(err)
	}
	f := &realFanout{m: m, writer: copywrite.New(js, copywrite.Config{MailboxID: mailName}), rows: map[string]native.FanoutRow{}, changed: make(chan struct{})}
	private := func() visible.PrivateList {
		return visible.PrivateList{State: visible.ListWhole, Projects: []string{"OPS"}}
	}
	f.routes = route.New(f, route.NewVisibility(private, func(session string, rights route.Rights) visible.Reader {
		return visible.ReaderOf(session, rights.(realListRights).scope)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	if err := f.places(ctx, 0, 0); err != nil {
		m.t.Fatalf("put fan-out's first places: %v", err)
	}
	reader, err := logread.Open(testnats.Context(m.t), js, bus.Stream, 1)
	if err != nil {
		m.t.Fatalf("read the log: %v", err)
	}
	over := make(chan struct{})
	go func() {
		defer close(over)
		for ctx.Err() == nil {
			message, err := reader.Next(ctx)
			if err == nil {
				err = f.takes(ctx, message)
			}
			if err != nil && ctx.Err() == nil {
				f.tells(func() { f.err = err })
				return
			}
		}
	}()
	m.t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(m.t, "fan-out to stop", over)
		if err := errors.Join(reader.Close(), f.writer.Close(context.Background())); err != nil {
			m.t.Logf("close fan-out: %v", err)
		}
	})
	return f
}

func (f *realFanout) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	stored, err := listentry.Decode(header, body)
	if err != nil {
		return route.ListEntry{}, err
	}
	rights := realListRights{context: stored.List.ContextID}
	if err := json.Unmarshal(stored.List.Scope, &rights.scope); err != nil {
		return route.ListEntry{}, err
	}
	entry := route.ListEntry{
		Session: strings.TrimPrefix(subject, native.SessionListPrefix), Topics: stored.List.Topics, Rights: rights, WriteID: stored.Write, WriteBefore: stored.WriteBefore,
		Kind: map[listentry.Kind]string{
			listentry.OwnList: route.EntryList, listentry.OwnEnd: route.EntryOwnEnd, listentry.MoveEnd: route.EntryMoveBackEnd, listentry.Handover: route.EntryHandover,
		}[stored.Kind()],
	}
	if stored.List.FirstSeq != nil {
		entry.FirstSeq = *stored.List.FirstSeq
	}
	if stored.List.CameBy != nil {
		entry.Change = *stored.List.CameBy
	}
	if stored.List.Handover != nil {
		entry.Successor = stored.List.Handover.To
	}
	f.entry = &entry
	return entry, nil
}

func (f *realFanout) takes(ctx context.Context, message route.Message) error {
	message.LogID, f.entry = logName, nil
	message.First, _ = bus.FirstSubject(message.Subject, message.Header)
	verdict, err := f.routes.Apply(message)
	if err != nil {
		return err
	}
	isOfTheService := strings.HasPrefix(message.Subject, native.DeadLetterPrefix) || strings.HasPrefix(message.Subject, native.NoticePrefix)
	if !isOfTheService && (verdict.Forged != "" || len(verdict.Behind)+len(verdict.BeforeList)+len(verdict.Dropped) != 0) {
		f.m.t.Logf("fan-out: the message %d on %s goes to nobody: %+v", message.Seq, message.Subject, verdict)
	}
	if e := f.entry; e != nil {
		if e.FirstSeq == 0 {
			e.FirstSeq = message.Seq
		}
		if err := f.writes(ctx, e.Session, func(row *native.FanoutRow) {
			state.ApplyList(row, native.FanoutListEntry{
				LogSeq: message.Seq, WriteID: e.WriteID, FirstSeq: e.FirstSeq, WriteBefore: e.WriteBefore, StoredAt: message.StoredAt, LogID: logName, RecordsID: recordsID,
			})
		}); err != nil {
			return err
		}
	}
	for _, c := range verdict.Copies {
		stored := make(chan copywrite.Result, 1)
		f.writer.Send(c, message, func(r copywrite.Result) { stored <- r })
		select {
		case r := <-stored:
			if r.Answer.Outcome != copywrite.Stored {
				return fmt.Errorf("the copy of the message %d for %s is not stored: %+v", message.Seq, c.Session, r)
			}
			if err := f.writes(ctx, c.Session, func(row *native.FanoutRow) {
				state.ApplyEntry(row, state.MailboxEntry{Seq: r.Answer.Seq, Before: r.Before, At: r.At, Header: r.Header, Gap: r.Gap})
			}); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := f.places(ctx, message.Seq, message.StoredAt); err != nil {
		return err
	}
	f.tells(func() { f.passed = message.Seq })
	return nil
}

func (f *realFanout) writes(ctx context.Context, session string, change func(*native.FanoutRow)) error {
	f.mu.Lock()
	row := f.rows[session]
	f.mu.Unlock()
	change(&row)
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	if err != nil {
		return err
	}
	body, err := row.Encode()
	if err != nil {
		return err
	}
	if _, err = kvpublish.Put(ctx, f.m.admin, "$KV."+native.FanoutBucket+"."+key, body); err != nil {
		return err
	}
	f.tells(func() { f.rows[session] = row })
	return nil
}

func (f *realFanout) places(ctx context.Context, seq uint64, at int64) error {
	place := native.FanoutPlace{LogID: logName, LogSeq: seq, Began: &native.FanoutBegan{LogID: logName}, MailboxID: mailName}
	if seq != 0 {
		place.LogAt, place.LookSeq, place.LookAt, place.LookSum = at, seq, at, signkey.Sum(0).String()
	}
	body, err := place.Encode()
	if err != nil {
		return err
	}
	var written sync.WaitGroup
	failed := make([]error, native.FanoutSlices)
	for slice := range native.FanoutSlices {
		written.Go(func() {
			key, err := native.FanoutPlaceKey(slice)
			if err == nil {
				_, err = kvpublish.Put(ctx, f.m.admin, "$KV."+native.FanoutBucket+"."+key, body)
			}
			failed[slice] = err
		})
	}
	written.Wait()
	return errors.Join(failed...)
}

func (f *realFanout) tells(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *realFanout) failed() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *realFanout) hasPassed(seq uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passed >= seq
}

func (f *realFanout) names(ctx context.Context, session string, seq uint64) bool {
	for {
		f.mu.Lock()
		isNamed, changed := f.rows[session].Copy >= seq, f.changed
		f.mu.Unlock()
		if isNamed {
			return true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

func (m *realMail) publishes(subject, source, text, payload string) {
	m.t.Helper()
	envelope := must(json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": source, "source_event_id": "s-" + text, "topic": subject, "dedupe_key": "d-" + text, "trace_id": "t-" + text,
		"issued_at": 1798387100000, "payload_summary": text, "payload": payload, "sender": map[string]string{"session_id": otherSession, "title": "the sender"},
	}))
	ack, err := m.js.Publish(subject, envelope)
	if err != nil {
		m.t.Fatalf("publish %q: %v", text, err)
	}
	if m.noFanout.Load() {
		return
	}
	m.awaits("fan-out passes "+text, func() bool { return m.fanout.hasPassed(ack.Sequence) })
}

func (m *realMail) comments(project, text string) {
	m.t.Helper()
	event := fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":"%[1]s-4","project":"%[1]s","actor":{"kind":"user","id":"ada"},"payload":{}}`, project)
	m.publishes(contracts.DispatchIssueSubject(project, project+"-4", "comment.created"), "dispatch", text, event)
}

func (m *realMail) writesTo(session, text string) {
	m.t.Helper()
	m.publishes(contracts.LegacyAgentSubject(session), "agent", text, "the text of "+text)
}

func (m *realMail) record(session string) (record stores.Session, numbers mailrules.MailboxNumbers) {
	m.t.Helper()
	kept, err := m.js.GetLastMsg("KV_"+topology.SessionRecordsBucket, "$KV."+topology.SessionRecordsBucket+".session."+session)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return record, numbers
	}
	if err == nil {
		record, err = stores.DecodeSession(kept.Data)
	}
	if err == nil {
		numbers, err = forms.Numbers(session, record)
	}
	if err != nil {
		m.t.Fatalf("read the service's record of %s: %v", session, err)
	}
	return record, numbers
}

func (m *realMail) list(session string) listentry.List {
	m.t.Helper()
	kept, err := m.js.GetLastMsg("KV_"+topology.SessionRecordsBucket, "$KV."+topology.SessionRecordsBucket+".list."+session)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return listentry.List{}
	}
	var list listentry.List
	if err == nil {
		var held stores.ListCopy
		if held, err = stores.DecodeListCopy(kept.Data); err == nil && held.Newest != nil {
			list, err = listentry.DecodeList(held.Newest.List)
		}
	}
	if err != nil {
		m.t.Fatalf("read the service's list of %s: %v", session, err)
	}
	return list
}

func (m *realMail) copies(session string) (all []native.SessionMailCopy) {
	m.t.Helper()
	stored, err := testnats.StoredMessages(m.js, native.MailboxStream)
	if err != nil {
		m.t.Fatalf("read the mailboxes: %v", err)
	}
	for _, kept := range stored {
		if !strings.HasPrefix(kept.Subject, native.SessionMailboxPrefix+session+".") {
			continue
		}
		header := maps.Clone(kept.Header)
		header[native.HeaderNatsSequence] = []string{native.FormatSequence(kept.Sequence)}
		c, err := native.DecodeSessionLiveCopy(session, header, kept.Data)
		if err != nil || c.Fault != "" || c.MailboxID != mailName {
			m.t.Fatalf("the copy %d of %s is read as %+v (%v)", kept.Sequence, session, c, err)
		}
		all = append(all, c.SessionMailCopy)
	}
	return all
}

type realMailProgram struct {
	*mailRig
	m     *realMail
	ctx   context.Context
	drops nativeclient.NATSDrops
}

func (m *realMail) program(u *realMailUser) *realMailProgram {
	m.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m.t.Cleanup(cancel)
	p := &realMailProgram{mailRig: newMailRig(m.t), m: m, ctx: ctx}
	p.config.Session, p.config.Rights = u.session, u.rights
	p.config.Times = nativeclient.Times{Heartbeat: 300 * time.Millisecond, End: 5 * time.Second, Farewell: 5 * time.Second}
	p.config.Dial = nativeclient.NATS(nativeclient.NATSConfig{Servers: m.urls, Session: u.session, Name: "the host of " + u.session, Drops: &p.drops})
	p.answers(func(string) *nativeclient.Answer { return &nativeclient.Handled })
	m.t.Cleanup(func() {
		if m.t.Failed() {
			m.t.Logf("the library of %s logged:\n%s", u.session, p.logs)
		}
	})
	return p
}

func (p *realMailProgram) answers(how func(text string) *nativeclient.Answer) {
	p.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		if a := how(g.Text); a != nil {
			go p.gives(g, *a)
		}
		return nil
	})
}

func (p *realMailProgram) gives(g *mailItem, a nativeclient.Answer) {
	if item := g.Item.Mail.Message; item != nil && !p.m.fanout.names(p.ctx, item.Mail.Session, item.Mail.Seq) {
		return
	}
	if a != nativeclient.NotNow {
		p.host.mu.Lock()
		p.host.said[g.Text] = a
		p.host.mu.Unlock()
	}
	g.answer(a)
}

func (p *realMailProgram) startsNew(topics ...string) {
	p.t.Helper()
	p.host.disk.IsNew = true
	for _, topic := range topics {
		p.wishesBeforeTheStart(topic, false)
	}
	p.start()
	p.follows(topics...)
}

func (p *realMailProgram) follows(topics ...string) {
	p.t.Helper()
	p.m.awaits(fmt.Sprintf("the host and the service both hold the topics %q, and no mail is missing", topics), func() bool {
		disk, _ := p.host.stored()
		return !p.MailStatus().NothingMissingAt[p.config.Session].IsZero() && len(disk.Changes) == 0 && disk.List != nil && slices.Equal(disk.List.Topics, topics) && slices.Equal(p.m.list(p.config.Session).Topics, topics)
	})
}

func (p *realMailProgram) gets(want ...string) {
	p.t.Helper()
	p.m.awaits(fmt.Sprintf("the host gets %d items", len(want)), func() bool { return len(p.host.texts()) >= len(want) })
	p.host.got(want...)
}

func (p *realMailProgram) item(text string) *mailItem {
	p.t.Helper()
	p.host.mu.Lock()
	defer p.host.mu.Unlock()
	for _, g := range p.host.items {
		if g.Text == text {
			return g
		}
	}
	p.t.Fatalf("the host never got %q", text)
	return nil
}

func (p *realMailProgram) gotAsStored(text string) native.SessionMailCopy {
	p.t.Helper()
	got := p.item(text).Item.Mail.Message.Mail
	copies := p.m.copies(got.Session)
	at := slices.IndexFunc(copies, func(c native.SessionMailCopy) bool { return c.Seq == got.Seq })
	if at < 0 {
		p.t.Fatalf("the host got %q under the number %d, and the mailbox of %s has no such copy", text, got.Seq, got.Session)
	}
	want := copies[at]
	want.HandledElsewhere = got.HandledElsewhere
	if !reflect.DeepEqual(got, want) {
		p.t.Errorf("the host got %q as %+v, want it as it is stored: %+v", text, got, want)
	}
	return got
}

func (p *realMailProgram) confirms(c native.SessionMailCopy) {
	p.t.Helper()
	want := mailrules.Position{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}
	p.m.awaits(fmt.Sprintf("the service holds the place %+v, and the library has heard it", want), func() bool {
		_, numbers := p.m.record(p.config.Session)
		return numbers.Place == want && p.MailStatus().Mailboxes[p.config.Session].Answered == c.Seq
	})
}

func TestRealMailService_ConfirmsAMessageThatCameLiveAndOneByAPage(t *testing.T) {
	t.Parallel()
	m := startRealMail(t)
	p := m.program(m.mine)
	p.startsNew(acmeTopic)
	if l := m.list(mySession); l.ContextID != m.mine.rights.Context || !l.SignIn || l.Ended != "" || l.Handover != nil {
		t.Errorf("the service holds the list %+v, want it from a sign-in under the context %s", l, m.mine.rights.Context)
	}

	m.comments("ACME", "live")
	p.gets("live")
	live := p.gotAsStored("live")
	p.confirms(live)
	if b := p.mailbox(); live.HandledElsewhere != "" || b.CameLive != 1 || b.CameByPage != 0 {
		t.Errorf("the host got %+v, and the mailbox stands as %+v, want its one message live", live, b)
	}

	p.Stop(testnats.Context(t))
	m.comments("ACME", "stored meanwhile")
	p.start()
	p.gets("live", "stored meanwhile")
	paged := p.gotAsStored("stored meanwhile")
	p.confirms(paged)
	if b := p.mailbox(); paged.HandledElsewhere != "no" || b.CameLive != 0 || b.CameByPage != 1 {
		t.Errorf("after the restart the host got %+v, and the mailbox stands as %+v, want its one message by a page", paged, b)
	}
	if record, numbers := m.record(mySession); record.MailboxID != mailName || len(numbers.Gaps)+len(numbers.Refused) != 0 {
		t.Errorf("the service holds the record %+v, want it for %s without a gap and a refusal", record, mailName)
	}
	p.follows(acmeTopic)
	p.host.got("live", "stored meanwhile")
}

func (m *realMail) logged(prefix string) (all []*nats.RawStreamMsg) {
	m.t.Helper()
	stored, err := testnats.StoredMessages(m.js, bus.Stream)
	if err != nil {
		m.t.Fatalf("read the log: %v", err)
	}
	for _, kept := range stored {
		if strings.HasPrefix(kept.Subject, prefix) {
			all = append(all, kept)
		}
	}
	return all
}

func TestRealMailService_PassesARefusedMessageAndTellsItsSender(t *testing.T) {
	t.Parallel()
	m := startRealMail(t)
	p := m.program(m.mine)
	p.answers(func(text string) *nativeclient.Answer {
		switch text {
		case "open":
			return nil
		case "refused":
			return &nativeclient.Never
		}
		return &nativeclient.Handled
	})
	p.startsNew(acmeTopic)
	for _, text := range []string{"open", "refused", "behind it"} {
		m.writesTo(mySession, text)
	}
	p.gets("open", "refused", "behind it")
	refused := p.gotAsStored("refused")
	m.awaits("the service holds the refusal as told", func() bool {
		_, numbers := m.record(mySession)
		return len(numbers.Refused) == 1 && numbers.Refused[0].Seq == refused.Seq && numbers.Refused[0].Told
	})
	if _, numbers := m.record(mySession); numbers.Place.Seq != 0 {
		t.Errorf("the service holds the place %+v, want none while the first message is open", numbers.Place)
	}
	letters, notices := m.logged(native.DeadLetterPrefix), m.logged(native.NoticePrefix)
	if len(letters) != 1 || len(notices) != 1 {
		t.Fatalf("the log holds %d dead letters and %d notices, want one of each", len(letters), len(notices))
	}
	letter, err := native.DecodeDeadLetter(letters[0].Data)
	if err != nil || letter.Form != native.DeadLetterFormSession || letter.Identity.MailboxSeq != refused.Seq || letter.MailboxStreamID != "mail-a" ||
		letter.Recipient != (native.DeadLetterRecipient{SessionID: mySession, Context: m.mine.rights.Context}) {
		t.Errorf("the dead letter says %+v (%v), want the copy %d of %s", letter, err, refused.Seq, mySession)
	}
	if want, err := native.NoticeSubject(contracts.NoProject, otherSession); err != nil || notices[0].Subject != want {
		t.Errorf("the notice goes to %s, want %s (%v)", notices[0].Subject, want, err)
	}

	p.gives(p.item("open"), nativeclient.Handled)
	p.confirms(p.gotAsStored("behind it"))
	p.host.got("open", "refused", "behind it")
}

func TestRealMailService_GivesANewSessionTheRestOfTheOldOnesMail(t *testing.T) {
	t.Parallel()
	m := startRealMail(t)
	old := m.program(m.mine)
	old.answers(func(text string) *nativeclient.Answer {
		if text == "open" {
			return nil
		}
		return &nativeclient.Handled
	})
	old.startsNew(acmeTopic)
	m.comments("ACME", "confirmed")
	old.gets("confirmed")
	old.confirms(old.gotAsStored("confirmed"))
	m.comments("ACME", "open")
	m.comments("ACME", "handled")
	old.gets("confirmed", "open", "handled")
	m.awaits("the old session holds the last message as handled", func() bool { return old.mailbox().HandledAbove == 1 })

	next := m.program(m.next)
	handledBefore := make(chan []string, 1)
	next.host.disk.IsNew, next.host.disk.HandledBefore = true, handledBefore
	next.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: mySession}}
	next.wishesBeforeTheStart(acmeTopic, false)
	next.start()
	old.gives(old.item("open"), nativeclient.NotNow)
	handled, err := old.HandOver(testnats.Context(t))
	last := old.gotAsStored("handled")
	if err != nil || !slices.Equal(handled, []string{last.MessageID}) {
		t.Fatalf("the handover says %q and %v, want the id of the one message that no receipt covers, %s", handled, err, last.MessageID)
	}
	handledBefore <- handled

	next.gets("open")
	if c := next.gotAsStored("open"); c.Session != mySession || c.HandledElsewhere != "no" {
		t.Errorf("the new session got the open message as %+v, want it out of the mailbox of %s and as nowhere handled", c, mySession)
	}
	next.follows(acmeTopic)
	if disk, _ := next.host.stored(); !slices.Equal(disk.Replaced, []nativeclient.ReplacedSession{{Session: mySession, Answer: nativeclient.ReplacedTaken}}) {
		t.Errorf("the host holds the replaced sessions %+v, want %s as taken", disk.Replaced, mySession)
	}
	if l := m.list(mySession); l.Handover == nil || l.Handover.To != nextSession || !l.Handover.OwnEnd {
		t.Errorf("the service holds the old session's list as %+v, want its own end and a handover to %s", l, nextSession)
	}
	m.awaits("the service holds the old session's mail as confirmed by the new one", func() bool {
		_, numbers := m.record(mySession)
		return numbers.OthersPlace == mailrules.Position{Seq: last.Seq, LogID: last.LogID, LogSeq: last.LogSeq}
	})

	m.writesTo(mySession, "under the old name")
	next.gets("open", "under the old name")
	c := next.gotAsStored("under the old name")
	if c.Session != nextSession {
		t.Errorf("mail under the old name lies in the mailbox of %s, want %s", c.Session, nextSession)
	}
	next.confirms(c)
	old.host.got("confirmed", "open", "handled")
}

func TestRealMailService_TakesAProjectAwayAndBringsItsMailAgain(t *testing.T) {
	t.Parallel()
	m := startRealMail(t)
	p := m.program(m.mine)
	p.host.renews = func() { go p.SetRights(m.narrow.rights) }
	p.answers(func(text string) *nativeclient.Answer {
		if text == "open" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.startsNew(acmeTopic, opsTopic)
	m.comments("OPS", "before")
	p.gets("before")
	p.confirms(p.gotAsStored("before"))
	m.comments("OPS", "open")
	p.gets("before", "open")
	open := p.gotAsStored("open")

	p.SetRights(m.narrow.rights)
	m.awaits("the host hears that the project is gone", func() bool {
		gone, missing := p.hearsOfProjects()
		return len(gone) == 1 && len(missing) == 1 && len(p.host.hears(nativeclient.WordRightsWanted)) == 1
	})
	m.awaits("the service hides the project's open message and takes its topic off", func() bool {
		_, numbers := m.record(mySession)
		return slices.Equal(numbers.Withheld, []mailrules.NumberRange{{From: open.Seq, To: open.Seq}}) && slices.Equal(m.list(mySession).Topics, []string{acmeTopic})
	})
	p.follows(acmeTopic)
	p.gives(p.item("open"), nativeclient.NotNow)
	gone, missing := p.hearsOfProjects()
	if !slices.Equal(gone, []string{"OPS"}) || missing[0].Project != "OPS" || missing[0].Since.IsZero() || !missing[0].Until.IsZero() {
		t.Errorf("the host hears that %q are gone and saves %+v, want OPS alone, lost from some time on", gone, missing)
	}
	if l := m.list(mySession); l.ContextID != m.narrow.rights.Context {
		t.Errorf("the service holds the list %+v, want it under the context %s", l, m.narrow.rights.Context)
	}
	m.comments("ACME", "of the other project")
	p.gets("before", "open", "of the other project")
	p.confirms(p.gotAsStored("of the other project"))
	if _, numbers := m.record(mySession); numbers.PassedUnseen == nil || *numbers.PassedUnseen != (mailrules.UnseenCopy{Seq: open.Seq}) {
		t.Errorf("the service holds %+v as the message that the session's place has passed unseen, want the number %d", numbers.PassedUnseen, open.Seq)
	}

	p.SetRights(m.mine.rights)
	m.awaits("the host hears that the project is back", func() bool { _, missing := p.hearsOfProjects(); return len(missing) == 2 })
	if _, missing = p.hearsOfProjects(); missing[1].Project != "OPS" || !missing[1].Since.Equal(missing[0].Since) || missing[1].Until.IsZero() {
		t.Errorf("the host saves %+v, want the return of OPS with the time of its loss", missing)
	}
	p.wishes(opsTopic, false)
	p.follows(acmeTopic, opsTopic)
	m.comments("OPS", "after")
	p.gets("before", "open", "of the other project", "after")
	p.confirms(p.gotAsStored("after"))
}

func (m *realMail) givesAllAgain(session string) sessionmail.Given {
	m.t.Helper()
	conn, err := testnats.ConnectSeed(m.t, m.urls[0], m.adminSeed, nats.CustomInboxPrefix(natsgrant.CatchupOperatorInbox))
	if err != nil {
		m.t.Fatalf("connect the operator: %v", err)
	}
	m.t.Cleanup(conn.Close)
	operator := sessionmail.NewClient(func(ctx context.Context, subject string, request []byte) ([]byte, error) {
		answer, err := conn.RequestWithContext(ctx, subject, request)
		if err != nil {
			return nil, err
		}
		return answer.Data, nil
	})
	given, err := operator.GiveAgain(testnats.Context(m.t), sessionmail.GiveRequest{RequestID: id.New(), Session: session, Since: 1})
	if err != nil || given.Mark.Status != "marked" {
		m.t.Fatalf("the operator's call to give all mail again is answered with %+v (%v), want it marked", given.Mark, err)
	}
	return given.Mark
}

func TestRealMailService_ShowsMailThatIsGivenAgainWithItsTime(t *testing.T) {
	t.Parallel()
	m := startRealMail(t)
	p := m.program(m.mine)
	p.startsNew(acmeTopic)
	m.comments("ACME", "one")
	m.comments("ACME", "two")
	p.gets("one", "two")
	newest := p.gotAsStored("two")
	p.confirms(newest)

	marked := m.givesAllAgain(mySession)
	again := func(text string) string { return fmt.Sprint(text, " at ", *marked.GivenAt) }
	p.gets("one", "two", again("one"), again("two"))
	for _, text := range []string{"one", "two"} {
		first, second := p.gotAsStored(text), p.gotAsStored(again(text))
		if first.Seq != second.Seq || second.HandledElsewhere != "no" {
			t.Errorf("%q came as %+v and again as %+v, want one number and it as nowhere handled", text, first, second)
		}
	}
	m.awaits("the service holds the mail given again as confirmed", func() bool {
		_, numbers := m.record(mySession)
		return numbers.GivenAgain == nil
	})
	p.confirms(newest)
	p.host.got("one", "two", again("one"), again("two"))
}
