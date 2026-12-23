package envoyload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBindingReaderReadsEachSecond holds the binding reads' schedule and record on fakes of the
// servers (H10, "Binding moves"): each second the reader reads every machine's binding durable,
// every server's /connz and /varz, each with its send and answer times on the harness's clock; a
// failed read keeps its error and leaves its read incomplete; the clock margin is 1 s plus the
// largest offset of a /varz now from the midpoint of its read; every process generation's
// instance is unique, whitespace-free and recorded with its process id; and a main listener
// connection's instance is read from the name internal/bus gives it, after its build and privacy
// suffix, while another connection's name names none. The shapes of the servers' answers are the
// head capture's, read by TestTheBindingReadsNameTheBoundConnection once it exists.
func TestTheBindingReaderReadsEachSecond(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)

	t.Run("each read reads every durable and server once a second with its send and answer times", func(t *testing.T) {
		t.Parallel()
		clock := &eventTestClock{at: t0}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reads := 0
		take := func() { _ = clock.Sleep(ctx, 50*time.Millisecond) }
		reader := &BindingReader{
			Machines: []string{"m0", "m1"}, Servers: []string{"nats-0", "nats-1"}, Now: clock.Now, Sleep: clock.Sleep,
			Durable: func(_ context.Context, machine string) (BindingDurableAnswer, error) {
				take()
				if machine == "m1" && reads == 1 {
					return BindingDurableAnswer{}, errors.New("nats: timeout")
				}
				return BindingDurableAnswer{Found: true, PushBound: true, Created: t0.Add(-time.Hour), DeliverSubject: "deliver." + machine, Timestamp: clock.Now()}, nil
			},
			Connz: func(_ context.Context, server string) ([]ConnzRead, error) {
				take()
				return []ConnzRead{{ServerID: server, Now: clock.Now()}}, nil
			},
			Varz: func(_ context.Context, server string) (time.Time, error) {
				take()
				if server == "nats-1" {
					reads++
					if reads == 3 {
						cancel()
					}
				}
				return clock.Now(), nil
			},
		}
		if err := reader.Run(ctx); err != nil {
			t.Fatal(err)
		}
		got := reader.Reads()
		if len(got) != 3 {
			t.Fatalf("%d reads, want 3", len(got))
		}
		for i, read := range got {
			if want := t0.Add(time.Duration(i) * time.Second); !read.StartedAt.Equal(want) {
				t.Fatalf("read %d started at %s, want %s", i, read.StartedAt, want)
			}
			if len(read.Durables) != 2 || len(read.Connz) != 2 || len(read.Varz) != 2 {
				t.Fatalf("read %d is %+v, want two durables and two servers' connz and varz", i, read)
			}
			for _, d := range read.Durables {
				if d.Durable != bus.ListenerDurable(d.MachineID) {
					t.Fatalf("read %d's durable %+v, want the machine's binding durable %s", i, d, bus.ListenerDurable(d.MachineID))
				}
				if d.Error == nil && (d.AnsweredAt == nil || !d.AnsweredAt.After(d.SentAt) || !d.Found || !d.PushBound || d.DeliverSubject != "deliver."+d.MachineID || d.Created == nil || d.AnswerTimestamp == nil) {
					t.Fatalf("read %d's durable %+v, want its answer with its send and answer times", i, d)
				}
			}
			for _, v := range read.Varz {
				if v.Error != nil || v.AnsweredAt == nil || v.Now == nil || !v.AnsweredAt.After(v.SentAt) {
					t.Fatalf("read %d's varz %+v, want now with its send and answer times", i, v)
				}
			}
		}
		if failed := got[1].Durables[1]; failed.Error == nil || failed.AnsweredAt != nil || got[1].Complete() {
			t.Fatalf("the failed durable read is %+v (read complete %t), want its error, no answer and an incomplete read", failed, got[1].Complete())
		}
		if !got[0].Complete() || got.Complete() {
			t.Fatalf("a read with every answer complete is %t and the reads with a failed one %t, want true and false", got[0].Complete(), got.Complete())
		}
	})

	t.Run("the clock margin is 1 s plus the largest offset of a varz now from its read's midpoint", func(t *testing.T) {
		t.Parallel()
		sent := t0
		answered := sent.Add(100 * time.Millisecond)
		reads := BindingReads{
			{StartedAt: sent, Varz: []BindingVarzRead{
				{Server: "nats-0", SentAt: sent, AnsweredAt: new(answered), Now: new(sent.Add(350 * time.Millisecond))},
				{Server: "nats-1", SentAt: sent, AnsweredAt: new(answered), Now: new(sent.Add(-450 * time.Millisecond))},
				{Server: "nats-2", SentAt: sent, Error: new("refused")},
			}},
		}
		clock := reads.Clock()
		if clock.LargestOffsetS != 0.5 || clock.MarginS != 1.5 {
			t.Fatalf("clock %+v, want the largest offset 0.5 s and the margin 1.5 s", clock)
		}
	})

	t.Run("every generation's instance is unique and whitespace-free, with its process id", func(t *testing.T) {
		t.Parallel()
		reader := &BindingReader{}
		if err := reader.RegisterInstance("l0.g0", "0123456789abcdef0123456789abcdef"); err != nil {
			t.Fatal(err)
		}
		if err := reader.RegisterInstance("l0.g0", "fedcba9876543210fedcba9876543210"); err == nil {
			t.Fatal("a duplicate instance was accepted")
		}
		if err := reader.RegisterInstance("l0 g1", "fedcba9876543210fedcba9876543210"); err == nil {
			t.Fatal("an instance with a space was accepted")
		}
		if got := reader.Instances(); len(got) != 1 || got["l0.g0"] != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("instances %v, want l0.g0 with its process id", got)
		}
	})

	t.Run("a main listener connection's name gives its instance after the build and privacy suffix", func(t *testing.T) {
		t.Parallel()
		const build = "legion@0123456789abcdef0123456789abcdef01234567"
		for _, row := range []struct {
			name     string
			instance string
			ok       bool
		}{
			{"envoy-listener l0.g1", "l0.g1", true},
			{"envoy-listener l0.g1 " + build, "l0.g1", true},
			{"envoy-listener l0.g1 " + build + " privacy-required", "l0.g1", true},
			{"envoy-listener l0.g1 privacy-required", "l0.g1", true},
			{"envoy-listener", "", false},
			{"envoy-listener l0.g1 something-else", "", false},
			{"envoy-session-consumers " + build, "", false},
			{"envoy-listener-roles l0.g1", "", false},
		} {
			instance, ok := ListenerInstanceOfConnection(row.name)
			if instance != row.instance || ok != row.ok {
				t.Errorf("%q gives %q, %t; want %q, %t", row.name, instance, ok, row.instance, row.ok)
			}
		}
	})

	t.Run("the monitor reads take a server's real /connz?subs=1 answer whole and its /varz now", func(t *testing.T) {
		t.Parallel()
		connz := tapCapture(t, "server-0", "connz-subs.json")
		varz, err := os.ReadFile(filepath.Join("testdata", "captured", "nats", "varz.json"))
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch {
			case r.URL.Path == "/connz" && q.Get("subs") == "1" && q.Get("auth") == "true" && q.Get("offset") == "0":
				_, _ = w.Write(connz)
			case r.URL.Path == "/varz":
				_, _ = w.Write(varz)
			default:
				http.Error(w, "unexpected "+r.URL.String(), http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		monitors := map[string]string{"nats-0": server.URL}
		pages, err := MonitorConnz(server.Client(), monitors)(testwait.Context(t), "nats-0")
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 1 || len(pages[0].Connections) != 7 || pages[0].ServerID == "" {
			t.Fatalf("pages %+v, want the one page of seven connections", pages)
		}
		read := BindingRead{Connz: []BindingConnzRead{{Server: "nats-0", Pages: pages}}}
		holders := read.Holders("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS")
		if len(holders) == 0 {
			t.Fatal("no connection of the capture subscribes $JS.API, though its observer does")
		}
		for _, h := range holders {
			if h.Instance != "" || h.Name == "" {
				t.Fatalf("holder %+v: a connection whose name is no main listener's names no instance", h)
			}
		}
		now, err := MonitorVarzNow(server.Client(), monitors)(testwait.Context(t), "nats-0")
		want, perr := ParseVarz(varz)
		if err != nil || perr != nil || !now.Equal(want.Now) {
			t.Fatalf("varz now %s (%v), want the captured %s (%v)", now, err, want.Now, perr)
		}
	})
}
