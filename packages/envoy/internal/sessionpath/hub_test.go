package sessionpath_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	bucket     = "KV_" + native.TransfersBucket
	keys       = "$KV." + native.TransfersBucket + "."
	readsInfo  = "$JS.API.STREAM.INFO." + bucket
	readsValue = "$JS.API.STREAM.MSG.GET." + bucket
	topic      = "notifications.github.example.app.pull.7"
	noMessage  = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
)

type hub struct {
	t     *testing.T
	ctx   context.Context
	conn  *nats.Conn
	js    jetstream.JetStream
	clock *clocktest.Fake
	log   *bytes.Buffer
	*sessionpath.Records

	mu       sync.Mutex
	asked    []string
	damaged  map[uint64]bool
	info     func(answer map[string]any)
	instead  func(ctx context.Context, subject string) error
	answered func(subject string)
	changes  []string
}

func newHub(t *testing.T) *hub {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	h := &hub{t: t, ctx: testnats.Context(t), conn: conn, js: js, clock: clocktest.New(time.Now()), log: &bytes.Buffer{}, damaged: map[uint64]bool{}}
	h.startAnew()
	return h
}

func (h *hub) startAnew() {
	h.Records = sessionpath.New(sessionpath.Options{API: bus.JetStreamAPI{Requests: h}, Clock: h.clock, Logger: slog.New(slog.NewTextHandler(h.log, nil))})
}

func (h *hub) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	h.mu.Lock()
	h.asked = append(h.asked, subject)
	instead, answered := h.instead, h.answered
	h.mu.Unlock()
	if instead != nil {
		if err := instead(ctx, subject); err != nil {
			return nil, err
		}
	}
	answer, err := h.conn.RequestWithContext(ctx, subject, data)
	if err != nil {
		return nil, err
	}
	h.spoil(answer)
	if answered != nil {
		answered(subject)
	}
	return answer, nil
}

func (h *hub) spoil(answer *nats.Msg) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var got map[string]any
	require.NoError(h.t, json.Unmarshal(answer.Data, &got))
	if message, holds := got["message"].(map[string]any); holds && h.damaged[uint64(message["seq"].(float64))] {
		answer.Data = []byte(noMessage)
	}
	if _, holds := got["config"]; holds && h.info != nil {
		h.info(got)
		spoiled, err := json.Marshal(got)
		require.NoError(h.t, err)
		answer.Data = spoiled
	}
}

func (h *hub) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

func (h *hub) damage(seqs ...uint64) {
	h.set(func() {
		for _, seq := range seqs {
			h.damaged[seq] = true
		}
	})
}

func (h *hub) heal() { h.set(func() { clear(h.damaged) }) }

func (h *hub) fails(instead func(ctx context.Context, subject string) error) {
	h.set(func() { h.instead = instead })
}

func hangs(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func denied(context.Context, string) error { return errors.Join(bus.ErrPublishDenied) }

func down(context.Context, string) error { return errors.New("no answer") }

func (h *hub) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	asked := h.asked
	h.asked = nil
	return asked
}

func (h *hub) makeBucket(id string) {
	err := h.js.DeleteStream(h.ctx, bucket)
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		require.NoError(h.t, err)
	}
	config := jetstream.StreamConfig{Name: bucket, Subjects: []string{keys + ">"}, MaxMsgsPerSubject: 1, Storage: jetstream.MemoryStorage}
	if id != "" {
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: id}
	}
	_, err = h.js.CreateStream(h.ctx, config)
	require.NoError(h.t, err)
}

func (h *hub) put(sessionID string, value []byte) uint64 {
	h.t.Helper()
	ack, err := h.js.Publish(h.ctx, keys+sessionID, value)
	require.NoError(h.t, err)
	return ack.Sequence
}

func (h *hub) putRecord(sessionID string, changes ...func(*native.Transfer)) uint64 {
	h.t.Helper()
	return h.put(sessionID, encoded(h.t, record(sessionID, changes...)))
}

func (h *hub) deleteKey(sessionID string) {
	h.t.Helper()
	_, err := h.js.PublishMsg(h.ctx, &nats.Msg{Subject: keys + sessionID, Header: nats.Header{"KV-Operation": {"DEL"}}})
	require.NoError(h.t, err)
}

func (h *hub) run() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.ctx)
	ended := make(chan error, 1)
	before := h.clock.Now()
	go func() {
		ended <- h.Run(ctx, func(sessionID string) {
			h.Last(sessionID, nil)
			h.set(func() { h.changes = append(h.changes, sessionID) })
		})
	}()
	h.t.Cleanup(func() {
		cancel()
		require.ErrorIs(h.t, <-ended, context.Canceled)
	})
	h.clock.AwaitArmedAt(h.t, "the end of the first look", before.Add(sessionpath.LookEvery))
}

func (h *hub) look() []string {
	h.t.Helper()
	return h.lookAfter(sessionpath.LookEvery)
}

func (h *hub) lookAfter(d time.Duration) []string {
	h.t.Helper()
	h.changed()
	h.requests()
	h.clock.Advance(d)
	h.clock.AwaitArmedAt(h.t, "the end of a look", h.clock.Now().Add(sessionpath.LookEvery))
	return h.changed()
}

func (h *hub) changed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	changes := h.changes
	h.changes = nil
	slices.Sort(changes)
	return changes
}

func (h *hub) lines(part string) int { return strings.Count(h.log.String(), part) }

func encoded(t *testing.T, record native.Transfer) []byte {
	t.Helper()
	raw, err := native.EncodeTransfer(record)
	require.NoError(t, err)
	return raw
}

var morning = time.Date(2026, 3, 2, 10, 2, 11, 0, time.UTC)

func record(sessionID string, changes ...func(*native.Transfer)) native.Transfer {
	r := native.Transfer{
		State: native.TransferOpen, SessionID: sessionID, TransferID: strings.Repeat("a", 32), To: native.SideNative,
		OpenedAt: morning, Run: strings.Repeat("b", 32), Log: "n7Kd2pQwZr9xLmTa",
		Step: native.TransferStepAsk, StepSince: morning, PathLink: strings.Repeat("c", 64),
	}
	for _, change := range changes {
		change(&r)
	}
	return r
}

func closed(r *native.Transfer) {
	r.State, r.Step, r.StepSince, r.PathLink, r.Delete = native.TransferClosed, "", time.Time{}, "", false
}

func kept(r *native.Transfer) { r.Kept = true }

func went(side native.Side, at time.Time) func(*native.Transfer) {
	return func(r *native.Transfer) {
		r.Change = &native.TransferChange{TransferID: r.TransferID, Place: 1, Link: strings.Repeat("d", 64), At: at, Side: side}
		if side == native.SideNative && r.State == native.TransferClosed {
			withStart(r)
		}
	}
}

func withStart(r *native.Transfer) {
	r.Change.Start = &native.TransferStart{Seq: 41, Source: native.StartSourceServer, Log: r.Log, Topics: []string{topic}}
}

func startsOnTheOldSide(r *native.Transfer) {
	r.To = native.SideLegacy
	withStart(r)
	r.Change.Start.Source = native.StartSourceNewSide
}

func afterAWayBack(r *native.Transfer) {
	before := *r
	went(native.SideLegacy, morning)(&before)
	startsOnTheOldSide(&before)
	before.Change.TransferID = strings.Repeat("e", 32)
	r.Before = before.Change
}

func deletes(r *native.Transfer) {
	went(native.SideNative, morning)(r)
	withStart(r)
	r.Step, r.Delete = native.TransferStepDelete, true
}
