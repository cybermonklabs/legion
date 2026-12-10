//go:build unix

package intaketest

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Rig is one test's webhook intake on a NATS account of its own (testnats.URL): the stores of
// stores.Declared (MakeStores) and the receivers the test starts on them. Every line they write
// goes to Logs, as JSON. The processor's test support (proctest) wraps it with what processors
// need beside the declaration's stores.
type Rig struct {
	URL  string
	Conn *natsgo.Conn
	JS   natsgo.JetStreamContext
	Logs *logtest.Buffer
}

// NewRig is a rig on a NATS account of t's own, its stores made from the declaration changed by
// options.
func NewRig(t *testing.T, options ...Option) *Rig {
	t.Helper()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r := &Rig{URL: url, Conn: conn, JS: js, Logs: &logtest.Buffer{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the lines the rig's receivers and processors wrote:\n%s", r.Logs.String())
		}
	})
	MakeStores(t, conn, options...)
	return r
}

// Logger is a JSON logger of the rig's Logs.
func (r *Rig) Logger() *slog.Logger { return slog.New(slog.NewJSONHandler(r.Logs, nil)) }

// ReceiverSetup is what a row changes of the receiver it starts.
type ReceiverSetup struct {
	// Store wraps the receiver's NATS store, as a row that plants a kill, a refusal or a late
	// acknowledgement between the receiver and the store does.
	Store func(receiver.Store) receiver.Store
	// Clock is the receiver's clock; the wall clock where nil.
	Clock clock.Clock
	// GitHubBound and SlackBound are the receiver's bounds; the declared ones where zero.
	GitHubBound time.Duration
	SlackBound  time.Duration
}

// Receiver is a receiver the rig serves through httptest.
type Receiver struct {
	Server  *httptest.Server
	Metrics *metrics.Registry
}

// StartReceiver starts a receiver on the rig's stores, served until the test ends.
func (r *Rig) StartReceiver(t *testing.T, setup ReceiverSetup) *Receiver {
	t.Helper()
	store, err := receiver.NATSStore(r.JS)
	if err != nil {
		t.Fatalf("open the receiver's store: %v", err)
	}
	if setup.Store != nil {
		store = setup.Store(store)
	}
	registry := metrics.New()
	served, err := receiver.New(receiver.Config{
		GitHubSecret: GitHubSecret,
		SlackSecret:  SlackSecret,
		Store:        store,
		GitHubBound:  setup.GitHubBound,
		SlackBound:   setup.SlackBound,
		Clock:        orReal(setup.Clock),
		Logger:       r.Logger(),
		Metrics:      registry,
	})
	if err != nil {
		t.Fatalf("start the receiver: %v", err)
	}
	server := httptest.NewServer(served.Handler())
	t.Cleanup(server.Close)
	return &Receiver{Server: server, Metrics: registry}
}

// URL is the address of route on the receiver.
func (r *Receiver) URL(t testing.TB, route delivery.Route) string {
	t.Helper()
	for _, served := range receiver.Routes() {
		if served.Route == route {
			return r.Server.URL + served.Path
		}
	}
	t.Fatalf("the receiver serves no route %s", route)
	return ""
}

// Send sends request and answers its status, the body read and closed; an answer that never
// came, as from a receiver a row killed, is 0.
func Send(t testing.TB, request *http.Request) int {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// Stored is how many deliveries the delivery stream holds.
func (r *Rig) Stored(t testing.TB) uint64 {
	t.Helper()
	info, err := r.JS.StreamInfo(bus.IntakeDeliveriesStream)
	if err != nil {
		t.Fatalf("read the delivery stream: %v", err)
	}
	return info.State.Msgs
}

// Durable is route's durable as the server reads it.
func (r *Rig) Durable(t testing.TB, route delivery.Route) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(route))
	if err != nil {
		t.Fatalf("read the durable %s: %v", delivery.Durable(route), err)
	}
	return info
}

// Objects is the name of each object the body store holds, in order. It reads the store's meta
// subjects from the stream's state and each one's meta record with the stream's message get, and
// no consumer: nats.go's List watches the meta subjects with an ordered consumer and returns only
// once that consumer has delivered the meta records its creation counted, with no deadline, so a
// delete that purges a meta record between the two holds a List for good, which a test that
// lists while a processor deletes would meet. A meta record that is a delete marker names no
// object, as List leaves it out.
func (r *Rig) Objects(t testing.TB) []string {
	t.Helper()
	stream, metas := "OBJ_"+bus.IntakeBodiesBucket, "$O."+bus.IntakeBodiesBucket+".M.>"
	info, err := r.JS.StreamInfo(stream, &natsgo.StreamInfoRequest{SubjectsFilter: metas})
	if err != nil {
		t.Fatalf("read the body store's meta subjects: %v", err)
	}
	var names []string
	for subject := range info.State.Subjects {
		record, err := r.JS.GetLastMsg(stream, subject)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read the meta record on %s: %v", subject, err)
		}
		var object natsgo.ObjectInfo
		if err := json.Unmarshal(record.Data, &object); err != nil {
			t.Fatalf("decode the meta record on %s: %v", subject, err)
		}
		if !object.Deleted {
			names = append(names, object.Name)
		}
	}
	slices.Sort(names)
	return names
}

// Count is the sum of the series of the counter or gauge name in registry whose labels hold each
// of labels, whatever their order and whatever other labels they carry; 0 where the registry
// holds no such series. A nil labels sums every series of name.
func Count(registry *metrics.Registry, name string, labels map[string]string) int64 {
	var total int64
	for line := range strings.Lines(string(registry.Text(name))) {
		line = strings.TrimSpace(line)
		series, value, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		got := map[string]string{}
		if open := strings.IndexByte(series, '{'); open >= 0 {
			if series[:open] != name {
				continue
			}
			for _, pair := range strings.Split(strings.TrimSuffix(series[open+1:], "}"), ",") {
				key, quoted, _ := strings.Cut(pair, "=")
				got[key], _ = strconv.Unquote(quoted)
			}
		} else if series != name {
			continue
		}
		if !holds(got, labels) {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err == nil {
			total += n
		}
	}
	return total
}

// holds reports whether got carries each label of want with its value.
func holds(got, want map[string]string) bool {
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

// LinesOf is each JSON line of logs whose msg is msg, decoded.
func LinesOf(t testing.TB, logs *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(logs.String()) {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) != nil || decoded["msg"] != msg {
			continue
		}
		found = append(found, decoded)
	}
	return found
}

// orReal is c, or the wall clock where c is nil.
func orReal(c clock.Clock) clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return c
}
