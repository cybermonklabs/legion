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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type Rig struct {
	URL  string
	Conn *natsgo.Conn
	JS   natsgo.JetStreamContext
	Logs *logtest.Buffer
}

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

func (r *Rig) Logger() *slog.Logger { return slog.New(slog.NewJSONHandler(r.Logs, nil)) }

type ReceiverSetup struct {
	Store       func(receiver.Store) receiver.Store
	Clock       clock.Clock
	GitHubBound time.Duration
	SlackBound  time.Duration
}

type Receiver struct {
	Server  *httptest.Server
	Metrics *metrics.Registry
}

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
		Clock:        setup.Clock,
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

func (r *Rig) Stored(t testing.TB) uint64 {
	t.Helper()
	info, err := r.JS.StreamInfo(bus.IntakeDeliveriesStream)
	if err != nil {
		t.Fatalf("read the delivery stream: %v", err)
	}
	return info.State.Msgs
}

func (r *Rig) Durable(t testing.TB, route delivery.Route) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(route))
	if err != nil {
		t.Fatalf("read the durable %s: %v", delivery.Durable(route), err)
	}
	return info
}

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

func holds(got, want map[string]string) bool {
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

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
