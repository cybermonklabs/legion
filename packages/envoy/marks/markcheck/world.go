package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

const (
	ownerA = "theorem-session"
	ownerB = "legion"

	marksStore   = "KV_" + native.MarksBucket
	fanoutStore  = "KV_" + native.FanoutBucket
	rolesStore   = "KV_envoy_role_succession"
	recordsStore = "KV_envoy_session_records"
	mailboxStore = "MAILBOX"
	logStore     = "LOG"
)

var bothOwners = marks.Owners{ownerA: {}, ownerB: {}}

type ages struct {
	tick, pass, minute time.Duration
	silence, hold      time.Duration
	renew              time.Duration
	log, mail          time.Duration
	giveUp, again      time.Duration
}

var short = ages{
	tick: 20 * time.Millisecond, pass: 300 * time.Millisecond, minute: 300 * time.Millisecond,
	silence: 2 * time.Second, hold: 3 * time.Second,
	renew: time.Hour, log: time.Hour, mail: time.Hour, giveUp: 20 * time.Second, again: 500 * time.Millisecond,
}

type world struct {
	t                  *testing.T
	cluster            *testnats.Cluster
	seeds              map[string]string
	admin              *nats.Conn
	api                bus.JetStreamAPI
	js                 jetstream.JetStream
	ages               ages
	holds              *holds
	marksLimit         int64
	marksCopies        int
	firstNumbers       map[string]uint64
	withoutMarks       bool
	comparesEachMinute bool
	readsAnew          bool
	copiesTogether     bool
}

const (
	adminName = "admin"
	endTool   = "end-tool"
)

func newID() string { return marks.NewID(rand.Reader) }

type startCluster func(t testing.TB, n int, authorization, seed string) *testnats.Cluster

func startWorld(t *testing.T) *world {
	t.Helper()
	return startWorldOn(t, testnats.StartClusterConfigWithSeed)
}

func startWorldOnDisk(t *testing.T) *world {
	t.Helper()
	w := startWorldOn(t, startClusterOnDisk)
	testwait.Eventually(t, "the servers hold a stream together", func() bool {
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second/2)
		defer cancel()
		_, err := w.js.CreateStream(ctx, jetstream.StreamConfig{Name: "TOGETHER", Subjects: []string{"together"}, Replicas: 3})
		return err == nil
	})
	return w
}

func startClusterOnDisk(t testing.TB, n int, authorization, seed string) *testnats.Cluster {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(n)
	require.NoError(t, err)
	var routes []string
	for _, port := range ports {
		routes = append(routes, fmt.Sprintf("%q", fmt.Sprintf("nats-route://%s:%d", host, port)))
	}
	cluster := &testnats.Cluster{}
	for i, port := range ports {
		config := fmt.Sprintf("server_name: \"n%d\"\njetstream {}\ncluster { name: \"markcheck\", listen: \"%s:%d\", routes: [ %s ] }\n%s",
			i+1, host, port, strings.Join(routes, ", "), authorization)
		server, _ := testnats.StartConfig(t, config, []string{"-js"}, false, testnats.AwaitSeed(seed))
		cluster.Servers = append(cluster.Servers, server)
	}
	return cluster
}

func startWorldOn(t *testing.T, start startCluster) *world {
	t.Helper()
	w := &world{t: t, seeds: map[string]string{}, ages: short, holds: &holds{at: map[string]*hold{}}}
	type user struct {
		Nkey        string          `json:"nkey"`
		Permissions *testnats.Grant `json:"permissions,omitempty"`
	}
	seed, public := testnats.User(t)
	w.seeds[adminName] = seed
	users := []user{{Nkey: public}}
	grants := map[string]testnats.Grant{endTool: endToolGrant()}
	for owner := range bothOwners {
		grants[owner] = ownerGrant(owner)
	}
	for name, grant := range grants {
		w.seeds[name], public = testnats.User(t)
		users = append(users, user{public, &grant})
	}
	var admitted strings.Builder
	encoder := json.NewEncoder(&admitted)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(users))
	w.cluster = start(t, 3, "authorization { users: "+admitted.String()+" }\n", seed)
	w.admin = w.connect(adminName)
	w.api = bus.JetStreamAPI{Requests: w.admin}
	js, err := jetstream.New(w.admin)
	require.NoError(t, err)
	w.js = js
	return w
}

func ownerGrant(owner string) testnats.Grant {
	keys := "$KV." + native.MarksBucket + "."
	allow := []string{
		keys + native.MarkKindMark + "." + owner + ".*", keys + native.MarkKindComplete + "." + owner,
		"$JS.API.DIRECT.GET." + marksStore + "." + keys + native.MarkKindComplete + "." + owner,
		"$JS.API.CONSUMER.RESET." + marksStore + "." + topology.OwnerReaderName(owner),
	}
	for store, kind := range map[string]string{marksStore: native.MarkKindMark, fanoutStore: native.MarkKindMail, rolesStore: native.MarkKindRoles} {
		allow = append(allow, "$JS.API.DIRECT.GET."+store+"."+key{store, kind + "." + owner + ".*"}.subject())
	}
	for _, store := range []string{marksStore, fanoutStore, rolesStore} {
		reader := store + "." + topology.OwnerReaderName(owner)
		allow = append(allow, "$JS.API.CONSUMER.INFO."+reader, "$JS.API.CONSUMER.MSG.NEXT."+reader)
	}
	return testnats.Grant{Publish: testnats.GrantRules{Allow: allow}, Subscribe: hears(owner)}
}

func endToolGrant() testnats.Grant {
	keys := "$KV." + native.MarksBucket + "."
	return testnats.Grant{Publish: testnats.GrantRules{Allow: []string{
		"$JS.API.STREAM.INFO." + marksStore, "$JS.API.STREAM.MSG.GET." + marksStore,
		keys + native.MarkKindMark + ".*.*", keys + native.MarkKindComplete + ".*",
	}}, Subscribe: hears(endTool)}
}

func inboxOf(login string) string { return "_INBOX_" + login }

func hears(login string) testnats.GrantRules {
	return testnats.GrantRules{Allow: []string{inboxOf(login) + ".>"}}
}

func reconnects(options *nats.Options) error {
	options.AllowReconnect = true
	return nil
}

func (w *world) connectsOnce(url, owner string) markstore.Connect {
	return func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(w.t, url, w.seeds[owner], nats.CustomInboxPrefix(inboxOf(owner)), nats.ReconnectBufSize(-1), nats.Timeout(2*time.Second))
	}
}

func (w *world) opensOwner(url, name string) *markstore.Owner {
	w.t.Helper()
	side, err := markstore.NewOwner(w.connectsOnce(url, name), name)
	require.NoError(w.t, err)
	w.t.Cleanup(side.Close)
	return side
}

func (w *world) connect(user string) *nats.Conn {
	w.t.Helper()
	conn, err := testnats.ConnectSeed(w.t, w.cluster.URL(), w.seeds[user], nats.CustomInboxPrefix(inboxOf(user)), nats.ReconnectBufSize(-1),
		reconnects, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	require.NoError(w.t, err)
	w.t.Cleanup(conn.Close)
	return conn
}

func (w *world) fresh() {
	w.t.Helper()
	w.lose(marksStore, fanoutStore, rolesStore, recordsStore, mailboxStore, logStore)
}

func (w *world) lose(stores ...string) {
	w.t.Helper()
	var all sync.WaitGroup
	for _, store := range stores {
		all.Add(1)
		go func() {
			defer all.Done()
			w.remake(store, newID())
		}()
	}
	all.Wait()
	require.False(w.t, w.t.Failed(), "a store was not made again")
}

func (w *world) remake(store, identity string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.js.DeleteStream(ctx, store); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		w.t.Errorf("delete %s: %v", store, err)
		return
	}
	config, readers := w.declared(store, identity)
	if _, err := w.js.CreateStream(ctx, config); err != nil {
		w.t.Errorf("make %s: %v", store, err)
		return
	}
	for _, reader := range readers {
		if _, err := w.js.CreateConsumer(ctx, store, reader); err != nil {
			w.t.Errorf("make the reader %s of %s: %v", reader.Durable, store, err)
		}
	}
}

func (w *world) declared(store, identity string) (jetstream.StreamConfig, []jetstream.ConsumerConfig) {
	var config jetstream.StreamConfig
	var readers []jetstream.ConsumerConfig
	number, err := topology.FirstMarkNumber(rand.Reader)
	if err != nil {
		w.t.Errorf("draw the first number of %s: %v", store, err)
	}
	if first := w.firstNumbers[store]; first > 0 {
		number = first
	}
	if store == marksStore {
		row, err := topology.SessionMarks(identity, number)
		if err == nil {
			err = recode(row.Stream, &config)
		}
		if err != nil {
			w.t.Errorf("declare %s: %v", store, err)
		}
		if w.marksLimit > 0 {
			config.MaxBytes = w.marksLimit
		}
		if w.marksCopies > 0 {
			config.Replicas = w.marksCopies
		}
	} else {
		config = jetstream.StreamConfig{Name: store, Replicas: 3, Storage: jetstream.FileStorage, AllowDirect: true,
			Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: identity}}
		switch store {
		case mailboxStore:
			config.Subjects, config.MaxAge = []string{mailboxPrefix + ">", roleMailPrefix + ">"}, w.ages.mail
		case logStore:
			config.Subjects, config.MaxAge = []string{topicPrefix + ">", directPrefix + ">", listPrefix + ">"}, w.ages.log
		default:
			config.Subjects = []string{"$KV." + strings.TrimPrefix(store, "KV_") + ".>"}
			config.MaxMsgsPerSubject, config.AllowMsgTTL = 1, true
		}
		if store == rolesStore {
			config.FirstSeq = number
		}
		config.Duplicates = min(time.Minute, max(100*time.Millisecond, config.MaxAge))
		if config.MaxAge == 0 {
			config.Duplicates = time.Minute
		}
	}
	for owner := range bothOwners {
		rows, err := topology.OwnerReaders(identity, owner)
		if err != nil {
			w.t.Errorf("declare the readers of %s: %v", owner, err)
			continue
		}
		for _, row := range rows {
			if row.Stream != store {
				continue
			}
			var reader jetstream.ConsumerConfig
			if err := recode(row.Consumer.Config, &reader); err != nil {
				w.t.Errorf("declare a reader of %s: %v", owner, err)
			}
			readers = append(readers, reader)
		}
	}
	return config, readers
}

func recode(from, to any) error {
	text, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(text, to)
}

const (
	topicPrefix   = "log.topic."
	directPrefix  = "log.direct."
	listPrefix    = "log.list."
	mailboxPrefix = "mailbox.session."
)

func (w *world) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (w *world) publishes(subject, text string) {
	w.t.Helper()
	ctx, cancel := w.context()
	defer cancel()
	_, err := w.js.Publish(ctx, subject, []byte(text))
	require.NoError(w.t, err)
}

type key struct{ store, name string }

func (k key) subject() string { return "$KV." + strings.TrimPrefix(k.store, "KV_") + "." + k.name }

func read[T any](ctx context.Context, api bus.JetStreamAPI, k key, value *T) (uint64, error) {
	stored, err := bus.LastValue(ctx, api, k.store, k.subject(), "markcheck")
	if err != nil || stored.Data == nil {
		return stored.Seq, err
	}
	return stored.Seq, json.Unmarshal(stored.Data, value)
}

func write(ctx context.Context, conn *nats.Conn, k key, value any, revision uint64) (uint64, error) {
	text, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	return kvpublish.Update(ctx, conn, k.subject(), text, revision)
}

type load struct {
	*process
	w               *world
	js              jetstream.JetStream
	perSecond       int
	stored, refused atomic.Int64
}

type progress struct {
	stored           int64
	copied           uint64
	storedAt, readAt time.Time
}

func (w *world) startLoad(perSecond, size int) *load {
	w.t.Helper()
	l := &load{w: w, perSecond: perSecond}
	var err error
	l.js, err = jetstream.New(w.connect(adminName), jetstream.WithPublishAsyncMaxPending(perSecond),
		jetstream.WithPublishAsyncAckHandler(func(jetstream.JetStream, *nats.Msg, *jetstream.PubAck) { l.stored.Add(1) }),
		jetstream.WithPublishAsyncErrHandler(func(jetstream.JetStream, *nats.Msg, error) { l.refused.Add(1) }))
	require.NoError(w.t, err)
	text, began, sent := make([]byte, size), time.Now(), 0
	l.process = w.start(5*time.Millisecond, func(ctx context.Context) error {
		for ctx.Err() == nil && sent < int(time.Since(began).Seconds()*float64(perSecond)) {
			sent++
			subject := fmt.Sprintf("%s%c-awake-%d", directPrefix, "ab"[sent%2], sent%2000)
			if _, err := l.js.PublishAsync(subject, text, jetstream.WithStallWait(time.Minute)); err != nil {
				return err
			}
		}
		return nil
	})
	return l
}

func (l *load) progress() progress {
	l.w.t.Helper()
	at := progress{stored: l.stored.Load(), storedAt: time.Now()}
	ctx, cancel := l.w.context()
	defer cancel()
	mailbox, err := l.w.js.Stream(ctx, mailboxStore)
	require.NoError(l.w.t, err)
	at.copied, at.readAt = mailbox.CachedInfo().State.LastSeq, mailbox.CachedInfo().TimeStamp
	return at
}

func (p progress) since(from progress) (stored, copied float64) {
	return float64(p.stored-from.stored) / p.storedAt.Sub(from.storedAt).Seconds(), float64(p.copied-from.copied) / p.readAt.Sub(from.readAt).Seconds()
}

func (l *load) holds(stored float64) bool { return stored >= 0.95*float64(l.perSecond) }

func (l *load) reachesItsRate() (from progress) {
	l.w.t.Helper()
	var stored float64
	defer func() {
		if l.w.t.Failed() {
			l.w.t.Logf("the servers stored %.0f of %d messages in the last second", stored, l.perSecond)
		}
	}()
	from = l.progress()
	testwait.Eventually(l.w.t, "the servers store the messages of the load at its rate", func() bool {
		time.Sleep(time.Second)
		now := l.progress()
		stored, _ = now.since(from)
		from = now
		return l.holds(stored)
	})
	return from
}

func (l *load) finishes() {
	l.w.t.Helper()
	l.ends()
	require.Empty(l.w.t, l.String(), "each message of the load is sent")
	select {
	case <-l.js.PublishAsyncComplete():
	case <-testwait.Context(l.w.t).Done():
		require.Fail(l.w.t, "the servers have not confirmed every message of the load")
	}
	require.Zero(l.w.t, l.refused.Load(), "the servers refuse no message of the load")
}

type holds struct {
	mu sync.Mutex
	at map[string]*hold
}

type hold struct {
	reached, released chan struct{}
	arrival, once     sync.Once
	isForEach         bool
}

func (h *holds) has(point string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.at[point] != nil
}

func (w *world) hold(point string) (reached, release func()) { return w.holds.add(w.t, point, false) }

func (w *world) holdsInTurn(points ...string) (next func() (point string, release func())) {
	held := map[string]*hold{}
	for _, point := range points {
		w.holds.add(w.t, point, false)
		held[point] = w.holds.at[point]
	}
	return func() (string, func()) {
		w.t.Helper()
		var reached string
		testwait.Eventually(w.t, "one of the points "+strings.Join(points, ", "), func() bool {
			for point, one := range held {
				select {
				case <-one.reached:
					reached = point
					return true
				default:
				}
			}
			return false
		})
		one := held[reached]
		delete(held, reached)
		return reached, func() { one.once.Do(func() { close(one.released) }) }
	}
}

func (w *world) holdEach(point string) (reached, release func()) {
	return w.holds.add(w.t, point, true)
}

func (h *holds) add(t *testing.T, point string, isForEach bool) (reached, release func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	held := &hold{reached: make(chan struct{}), released: make(chan struct{}), isForEach: isForEach}
	h.at[point] = held
	reached = func() {
		t.Helper()
		testwait.Eventually(t, "the point: "+point, func() bool {
			select {
			case <-held.reached:
				return true
			default:
				return false
			}
		})
	}
	return reached, func() { held.once.Do(func() { close(held.released) }) }
}

func (h *holds) stops(p *process, point string) (isHeld bool, err error) {
	isHeld = h.has(point)
	return isHeld, h.pass(p.running, point)
}

func (h *holds) pass(ctx context.Context, point string) error {
	h.mu.Lock()
	held := h.at[point]
	if held != nil && !held.isForEach {
		delete(h.at, point)
	}
	h.mu.Unlock()
	if held == nil {
		return nil
	}
	held.arrival.Do(func() { close(held.reached) })
	select {
	case <-held.released:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type process struct {
	running context.Context
	stop    context.CancelFunc
	done    chan struct{}
	turn    sync.Mutex

	mu     sync.Mutex
	failed map[string]int
}

func (w *world) runs(loop func(ctx context.Context, failed func(error))) *process {
	ctx, stop := context.WithCancel(context.Background())
	p := &process{running: ctx, stop: stop, done: make(chan struct{}), failed: map[string]int{}}
	go func() {
		defer close(p.done)
		loop(ctx, p.fails)
	}()
	w.t.Cleanup(p.ends)
	return p
}

func (w *world) start(every time.Duration, step func(context.Context) error) *process {
	ctx, stop := context.WithCancel(context.Background())
	p := &process{running: ctx, stop: stop, done: make(chan struct{}), failed: map[string]int{}}
	go func() {
		defer close(p.done)
		for ctx.Err() == nil {
			p.between(func() {
				if err := step(ctx); err != nil && ctx.Err() == nil {
					p.fails(err)
				}
			})
			select {
			case <-ctx.Done():
			case <-time.After(every):
			}
		}
	}()
	w.t.Cleanup(p.ends)
	return p
}

func (p *process) between(change func()) {
	p.turn.Lock()
	defer p.turn.Unlock()
	change()
}

func (p *process) fails(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failed[err.Error()]++
}

func (p *process) ends() {
	p.stop()
	<-p.done
}

func (p *process) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var lines []string
	for _, failure := range slices.Sorted(maps.Keys(p.failed)) {
		lines = append(lines, fmt.Sprintf("%d x %s", p.failed[failure], failure))
	}
	return strings.Join(lines, "\n")
}
