//go:build natslive

package markcheck_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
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

// ages are the times of the parts, each far shorter than in production.
type ages struct {
	// tick is how often a part looks for work, and pass how often it compares everything.
	tick, pass time.Duration
	// silence is after how long without a heartbeat a session counts as silent, and hold how long the role
	// service keeps a role after its session stopped being marked.
	silence, hold time.Duration
	// renew is how old a list gets before the read service writes it again.
	renew time.Duration
	// log and mail are how long the log and the mailbox keep a message.
	log, mail time.Duration
	// giveUp is after how long without two answers the owner gives a suspend up.
	giveUp time.Duration
}

var short = ages{
	tick: 20 * time.Millisecond, pass: 300 * time.Millisecond,
	silence: 2 * time.Second, hold: 2 * time.Second,
	renew: time.Minute, log: time.Hour, mail: time.Hour, giveUp: 20 * time.Second,
}

// world is one cluster with every store, and what each stand-in needs of it.
type world struct {
	t       *testing.T
	cluster *testnats.Cluster
	seeds   map[string]string
	admin   *nats.Conn
	api     bus.JetStreamAPI
	js      jetstream.JetStream
	ages    ages
	holds   *holds
	// marksLimit is the size of the store of marks, 0 for the declared one, and marksCopies how many
	// servers hold it, 0 for the declared three.
	marksLimit  int64
	marksCopies int
	// withoutMarks is a build of fan-out that knows no marks, and withoutMinute one that does not compare
	// once a minute.
	withoutMarks, withoutMinute bool
}

const adminName = "admin"

func startWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, seeds: map[string]string{}, ages: short, holds: &holds{at: map[string]*hold{}}}
	var users []testnats.GrantedUser
	for owner := range bothOwners {
		seed, public := testnats.User(t)
		w.seeds[owner] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: ownerGrant(owner)})
	}
	w.cluster, w.seeds[adminName] = testnats.StartGrantedCluster(t, 3, users...)
	w.admin = w.connect(adminName)
	w.api = bus.JetStreamAPI{Requests: w.admin}
	js, err := jetstream.New(w.admin)
	require.NoError(t, err)
	w.js = js
	return w
}

// ownerGrant is what INFRA-7057 gives an owner: its fixed readers, a direct read of its own marks, and the
// writes of its own keys.
func ownerGrant(owner string) testnats.Grant {
	keys := "$KV." + native.MarksBucket + "."
	allow := []string{
		keys + native.MarkKindMark + "." + owner + ".*", keys + native.MarkKindComplete + "." + owner,
		"$JS.API.DIRECT.GET." + marksStore + "." + keys + native.MarkKindMark + "." + owner + ".*",
	}
	for _, store := range []string{marksStore, fanoutStore, rolesStore} {
		reader := store + "." + topology.OwnerReaderName(owner)
		allow = append(allow, "$JS.API.CONSUMER.INFO."+reader, "$JS.API.CONSUMER.RESET."+reader, "$JS.API.CONSUMER.MSG.NEXT."+reader)
	}
	return testnats.Grant{Publish: testnats.GrantRules{Allow: allow}, Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}}}
}

// reconnects turns testnats's NoReconnect off: a part goes on after one of the servers has stopped.
func reconnects(options *nats.Options) error {
	options.AllowReconnect = true
	return nil
}

func (w *world) connect(user string) *nats.Conn {
	w.t.Helper()
	conn, err := testnats.ConnectSeed(w.t, w.cluster.URL(), w.seeds[user], nats.ReconnectBufSize(-1),
		reconnects, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	require.NoError(w.t, err)
	w.t.Cleanup(conn.Close)
	return conn
}

// fresh gives each store a new identity and empties it, as at the start of a case.
func (w *world) fresh() {
	w.t.Helper()
	w.lose(marksStore, fanoutStore, rolesStore, recordsStore, mailboxStore, logStore)
}

// lose empties each of stores and gives it a new identity.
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
	if store == marksStore {
		row, err := topology.SessionMarks(identity)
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
			config.MaxMsgsPerSubject, config.AllowAtomicPublish = 1, true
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

// Subjects of the log and of the mailbox.
const (
	topicPrefix   = "log.topic."
	directPrefix  = "log.direct."
	listPrefix    = "log.list."
	mailboxPrefix = "mailbox.session."
)

func (w *world) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

// publishes writes one message to a topic or to a session, and returns once the log has it.
func (w *world) publishes(subject, text string) {
	w.t.Helper()
	ctx, cancel := w.context()
	defer cancel()
	_, err := w.js.Publish(ctx, subject, []byte(text))
	require.NoError(w.t, err)
}

// key is one key of a bucket.
type key struct{ store, name string }

func (k key) subject() string { return "$KV." + strings.TrimPrefix(k.store, "KV_") + "." + k.name }

// read reads k from the leader into value, and returns its revision, 0 for a missing key.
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

// holds stop a stand-in at a named point.
type holds struct {
	mu sync.Mutex
	at map[string]*hold
}

type hold struct {
	reached, released chan struct{}
	once              sync.Once
}

// hold stops the next one who comes to point. The returned reached waits until one is there, and release
// lets it go on.
func (w *world) hold(point string) (reached, release func()) {
	h := w.holds
	h.mu.Lock()
	defer h.mu.Unlock()
	held := &hold{reached: make(chan struct{}), released: make(chan struct{})}
	h.at[point] = held
	reached = func() {
		w.t.Helper()
		testwait.Eventually(w.t, "the point: "+point, func() bool {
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

func (h *holds) pass(ctx context.Context, point string) error {
	h.mu.Lock()
	held := h.at[point]
	delete(h.at, point)
	h.mu.Unlock()
	if held == nil {
		return nil
	}
	close(held.reached)
	select {
	case <-held.released:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// process runs one stand-in until stop.
type process struct {
	stop context.CancelFunc
	done chan struct{}

	mu     sync.Mutex
	failed map[string]int
}

func (w *world) start(every time.Duration, step func(context.Context) error) *process {
	ctx, stop := context.WithCancel(context.Background())
	p := &process{stop: stop, done: make(chan struct{}), failed: map[string]int{}}
	go func() {
		defer close(p.done)
		for ctx.Err() == nil {
			if err := step(ctx); err != nil && ctx.Err() == nil {
				p.fails(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(every):
			}
		}
	}()
	w.t.Cleanup(p.ends)
	return p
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
