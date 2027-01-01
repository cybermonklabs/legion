//go:build natslive

package waya

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	replayedSlice = 3
	soon          = 20 * time.Millisecond
	settledLead   = 2 * look.LeadSettles
)

// fanoutRig holds the stores that fan-out works on, with the numbers of the log and of the mailboxes as the model
// counts them.
type fanoutRig struct {
	t        *testing.T
	ctx      context.Context
	conn     *nats.Conn
	js       jetstream.JetStream
	raw      nats.JetStreamContext
	states   placeTimes
	stores   slice.Stores
	sessions map[string]string
	lists    []slice.StoredList
	// follow, where a test sets it, puts code with a rule of its own between the slice and the gate.
	follow func(slice.State, *gate) slice.State
}

// placeTimes gives the places of the slices that no test runs as written just now.
type placeTimes struct{ *state.State }

func (p placeTimes) PlaceWritten(ctx context.Context, of int) (time.Time, error) {
	if of != replayedSlice {
		return time.Now(), nil
	}
	return p.State.PlaceWritten(ctx, of)
}

// settledLeader gives the lead of a stream as older than it is, since a test's servers have only just chosen it.
type settledLeader struct{ *look.StreamLeader }

func (l settledLeader) Leader(ctx context.Context) (look.Leadership, error) {
	lead, err := l.StreamLeader.Leader(ctx)
	lead.Since -= int64(settledLead)
	return lead, err
}

func newFanoutRig(t *testing.T) *fanoutRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	r := &fanoutRig{t: t, ctx: testwait.Context(t), sessions: map[string]string{}}
	require.NoError(t, fanouttest.MakeStores(r.ctx, cluster.URLs(), 4<<20))
	cluster.AwaitBucket(t, native.FanoutBucket)
	r.conn = testnats.Connect(t, cluster.URL())
	t.Cleanup(r.conn.Close)
	var err error
	r.js, err = jetstream.New(r.conn)
	require.NoError(t, err)
	r.raw, err = bus.JetStreamOn(r.conn)
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(r.ctx, r.conn, r.raw, native.FanoutBucket)
	require.NoError(t, err)
	r.states = placeTimes{state.New(kv)}
	r.stores = slice.Stores{
		Log: r.lossValue(native.FanoutLossStoreLog, bus.Stream), Mailboxes: r.lossValue(native.FanoutLossStoreMailboxes, native.MailboxStream),
	}
	r.reader(bus.Stream, topology.FanoutLogReaderName(replayedSlice))
	keys := fmt.Sprintf("$KV.%s.%%s.%d.>", native.FanoutBucket, replayedSlice)
	r.reader("KV_"+native.FanoutBucket, topology.FanoutRowsReaderName(replayedSlice), fmt.Sprintf(keys, "newest"), fmt.Sprintf(keys, "behind"))
	return r
}

func (r *fanoutRig) lossValue(store, stream string) slice.Store {
	r.t.Helper()
	info, err := r.js.Stream(r.ctx, stream)
	require.NoError(r.t, err)
	identity := info.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	require.NotEmpty(r.t, identity, stream)
	loss := native.FanoutLoss{Value: id.New(), At: uint64(time.Now().Add(-look.NoPlaceTells).UnixMilli()), StreamID: identity}
	answer, err := r.states.WriteLoss(r.ctx, store, loss, 0)
	require.NoError(r.t, err)
	require.Equal(r.t, state.Stored, answer.Outcome)
	return slice.Store{Ancestry: look.Ancestry{Now: look.Identity{Stream: loss.StreamID, Loss: loss.Value}}, At: time.UnixMilli(int64(loss.At))}
}

func (r *fanoutRig) reader(stream, durable string, filters ...string) {
	r.t.Helper()
	_, err := r.raw.AddConsumer(stream, &nats.ConsumerConfig{
		Durable: durable, Replicas: 3, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy, FilterSubjects: filters,
	}, nats.Context(r.ctx))
	require.NoError(r.t, err)
}

// session names a session of the replayed slice for a session of the model.
func (r *fanoutRig) session(model string) string {
	if real, ok := r.sessions[model]; ok {
		return real
	}
	taken := slices.Collect(maps.Values(r.sessions))
	for i := 0; ; i++ {
		name := "session-" + strconv.Itoa(i)
		if topology.FanoutSliceOf(name) == replayedSlice && !slices.Contains(taken, name) {
			r.sessions[model] = name
			return name
		}
	}
}

func (r *fanoutRig) sessionOf(subject string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
	return name
}

func realTopic(model string) string { return "notifications.team." + strings.ToLower(model) }

func (r *fanoutRig) publish(seq int, entry Entry) error {
	if entry.Kind == "list" {
		return r.publishList(seq, entry)
	}
	name := "message-" + strconv.Itoa(entry.UID)
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: name, Source: "agent", SourceEventID: name, Topic: realTopic(entry.Topic), DedupeKey: name,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: name, TraceID: name,
	})
	if err != nil {
		return err
	}
	return r.append(seq, &nats.Msg{Subject: realTopic(entry.Topic), Data: body})
}

func (r *fanoutRig) append(seq int, msg *nats.Msg) error {
	ack, err := r.js.PublishMsg(r.ctx, msg)
	if err == nil && ack.Sequence != uint64(seq) {
		err = fmt.Errorf("the log gives %s the number %d, and the model %d", msg.Subject, ack.Sequence, seq)
	}
	return err
}

func (r *fanoutRig) publishList(seq int, entry Entry) error {
	session := r.session(entry.Session)
	list := fanouttest.FixtureListEntry{
		Session: session, Kind: route.EntryList, Context: fanouttest.FixtureContext(session), Change: uint64(entry.Generation),
	}
	for _, topic := range entry.Topics {
		list.Topics = append(list.Topics, realTopic(topic))
	}
	body, err := json.Marshal(list)
	if err != nil {
		return err
	}
	msg := &nats.Msg{
		Subject: native.SessionListPrefix + session, Header: nats.Header{fanouttest.FixtureListWriteHeader: {fmt.Sprintf("%032x", entry.UID)}}, Data: body,
	}
	if err := r.append(seq, msg); err != nil {
		return err
	}
	raw, err := r.raw.GetMsg(bus.Stream, uint64(seq), nats.Context(r.ctx))
	if err != nil {
		return err
	}
	decoded, err := replayLists{}.DecodeList(raw.Subject, raw.Header, raw.Data)
	decoded.Seq, decoded.StoredAt = raw.Sequence, raw.Time.UnixNano()
	r.lists = append(r.lists, slice.StoredList{Entry: decoded, Raw: raw.Data})
	return err
}

type replayLists struct{ fanouttest.FixtureLists }

func (replayLists) ListOrigin(string, map[string][]string, []byte) (slice.ListOrigin, error) {
	return slice.ListOrigin{}, nil
}

// Entries gives each session's newest list at or below the place, and every list above it.
func (r *fanoutRig) Entries(_ context.Context, _ int, _ string, place uint64) ([]slice.StoredList, error) {
	newest := map[string]slice.StoredList{}
	var above []slice.StoredList
	for _, list := range r.lists {
		if list.Entry.Seq > place {
			above = append(above, list)
		} else {
			newest[list.Entry.Session] = list
		}
	}
	return append(slices.Collect(maps.Values(newest)), above...), nil
}

func (r *fanoutRig) storePlace(seq int) {
	r.t.Helper()
	key, err := native.FanoutPlaceKey(replayedSlice)
	require.NoError(r.t, err)
	place := native.FanoutPlace{
		LogID: r.stores.Log.ID(), MailboxID: r.stores.Mailboxes.ID(), LogSeq: uint64(seq), EmptyAt: time.Now().UnixNano(),
		Began: &native.FanoutBegan{LogID: r.stores.Log.ID(), LogSeq: uint64(seq)},
	}
	body, err := place.Encode()
	require.NoError(r.t, err)
	_, err = r.js.PublishMsg(r.ctx, &nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: body})
	require.NoError(r.t, err)
}

func (r *fanoutRig) claim(process string) func(context.Context, int) (state.Owner, error) {
	return func(ctx context.Context, of int) (state.Owner, error) {
		standing, err := r.states.ReadOwner(ctx, of)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return state.Owner{}, err
		}
		owner, answer, err := r.states.TakeOwner(ctx, of, process, standing.Revision)
		if err == nil && answer.Outcome != state.Stored {
			err = fmt.Errorf("the claim of %s: %+v", process, answer)
		}
		return owner, err
	}
}

func (r *fanoutRig) look(stores slice.Stores) slice.Look {
	leader := settledLeader{look.NewStreamLeader(r.js, bus.Stream)}
	return look.NewLog(leader, leader, look.Config{Loss: stores.Log.Now.Loss, SignPause: soon})
}

// replica is one process of fan-out: the slice's real loop, with each of its writes held at a gate.
type replica struct {
	from  slice.Start
	gate  *gate
	kill  context.CancelFunc
	ended chan error
}

func (r *fanoutRig) takes(process string) (*replica, error) {
	cfg := slice.Config{Slice: replayedSlice, RecordsID: fanouttest.FixtureRecordsID, PlaceEvery: soon, RetryEvery: soon}
	start, err := slice.Take(r.ctx, cfg, slice.Takeover{
		Claim: r.claim(process), Kept: r.states, Look: r.look, AnyEntry: look.NewStreamLeader(r.js, bus.Stream), Entries: r,
		Lists: replayLists{}, Log: r.js, Mailboxes: r.js,
	})
	if err != nil {
		return nil, err
	}
	ctx, kill := context.WithCancel(r.ctx)
	r.t.Cleanup(kill)
	held := newGate(ctx.Done())
	var states slice.State = &gatedState{State: r.states, gate: held, placed: start.Place}
	if r.follow != nil {
		states = r.follow(states, held)
	}
	writer := copywrite.New(gatedMail{JetStream: r.js, gate: held, of: r.sessionOf}, copywrite.Config{
		MailboxID: r.stores.Mailboxes.ID(), QuietOpen: 4, RequestTimeout: time.Hour,
	})
	mailboxes := look.NewStreamLeader(r.js, native.MailboxStream)
	runner := slice.New(cfg, slice.Dependencies{
		Log: r.js, Mailboxes: r.js, State: states, Writer: writer,
		OwnCopies: look.NewMailboxes(mailboxes, mailboxes, look.Config{Judge: look.NewJudge(), Loss: start.Stores.Mailboxes.Now.Loss, SignPause: soon, Retry: soon}),
		Look:      r.look(start.Stores), Lists: replayLists{}, Visible: fanouttest.FixtureVisibility{},
		Renew: func(ctx context.Context, of int) (state.Owner, error) {
			owner, answer, err := r.states.RenewOwner(ctx, of, start.Owner)
			if err == nil && answer.Outcome != state.Stored {
				err = fmt.Errorf("the renewal of %s: %+v", process, answer)
			}
			return owner, err
		},
	})
	p := &replica{from: start, gate: held, kill: kill, ended: make(chan error, 1)}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		p.ended <- runner.Run(ctx, start)
	}()
	r.t.Cleanup(func() {
		kill()
		<-stopped
		_ = writer.Close(ctx)
	})
	return p, nil
}
