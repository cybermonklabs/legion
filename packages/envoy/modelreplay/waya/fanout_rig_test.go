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

const (
	replayFirstSeq   = "Replay-First-Seq"
	replayFirstWrite = "Replay-First-Write"
	replayBefore     = "Replay-Before"
	replayRestsOn    = "Replay-Rests-On"
)

func writeID(entry Entry) string { return fmt.Sprintf("%032x", entry.UID) }

func (r *fanoutRig) publishList(seq int, entry Entry) error {
	session := r.session(entry.Session)
	list := fanouttest.FixtureListEntry{
		Session: session, Kind: route.EntryList, Context: fanouttest.FixtureContext(session), Change: uint64(entry.Generation),
	}
	for _, topic := range entry.Topics {
		list.Topics = append(list.Topics, realTopic(topic))
	}
	header := nats.Header{fanouttest.FixtureListWriteHeader: {writeID(entry)}}
	for _, before := range slices.Backward(r.lists) {
		if before.Entry.Session == session {
			list.WriteBefore = before.Entry.WriteID
			header.Set(replayBefore, strconv.FormatUint(before.Entry.Seq, 10))
			break
		}
	}
	if entry.FirstSeq != seq {
		header.Set(replayFirstSeq, strconv.Itoa(entry.FirstSeq))
	}
	if entry.RestsOn != 0 {
		header.Set(replayRestsOn, strconv.Itoa(entry.RestsOn))
	}
	body, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return r.appendList(seq, &nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
}

func (r *fanoutRig) appendList(seq int, msg *nats.Msg) error {
	if err := r.append(seq, msg); err != nil {
		return err
	}
	raw, err := r.raw.GetMsg(bus.Stream, uint64(seq), nats.Context(r.ctx))
	if err != nil {
		return err
	}
	list, err := storedList(raw)
	r.lists = append(r.lists, list)
	return err
}

func storedList(raw *nats.RawStreamMsg) (slice.StoredList, error) {
	entry, err := replayLists{}.DecodeList(raw.Subject, raw.Header, raw.Data)
	if err != nil {
		return slice.StoredList{}, err
	}
	entry.Seq, entry.StoredAt = raw.Sequence, raw.Time.UnixNano()
	origin, err := replayLists{}.ListOrigin(raw.Subject, raw.Header, raw.Data)
	return slice.StoredList{Entry: entry, Raw: raw.Data, Origin: origin}, err
}

// replayLists reads the lists that the rig writes: the fixtures' form, and headers for what the model says of an entry's
// origin.
type replayLists struct{ fanouttest.FixtureLists }

func (l replayLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	entry, err := l.FixtureLists.DecodeList(subject, header, body)
	entry.FirstSeq = numberIn(header, replayFirstSeq)
	return entry, err
}

func (replayLists) ListOrigin(_ string, header map[string][]string, _ []byte) (slice.ListOrigin, error) {
	return slice.ListOrigin{
		Before: numberIn(header, replayBefore), RestsOn: numberIn(header, replayRestsOn), FirstWrite: nats.Header(header).Get(replayFirstWrite),
	}, nil
}

func numberIn(header map[string][]string, name string) uint64 {
	number, _ := strconv.ParseUint(nats.Header(header).Get(name), 10, 64)
	return number
}

func (r *fanoutRig) entryAt(ctx context.Context, seq uint64) (session string, header native.CopyHeader, gap native.FanoutGap, err error) {
	raw, err := r.raw.GetMsg(native.MailboxStream, seq, nats.Context(ctx))
	if err != nil {
		return "", header, gap, err
	}
	if header, err = native.ParseCopyHeader(raw.Header); err == nil && header.Kind == native.SessionLiveGap {
		gap, err = native.DecodeFanoutGap(raw.Data)
	}
	return r.sessionOf(raw.Subject), header, gap, err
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

func (r *fanoutRig) storePlace(place native.FanoutPlace) error {
	key, err := native.FanoutPlaceKey(replayedSlice)
	if err != nil {
		return err
	}
	body, err := place.Encode()
	return r.store(key, body, err)
}

func (r *fanoutRig) storeRow(session string, row native.FanoutRow) error {
	key, err := native.FanoutRowKey(replayedSlice, session)
	if err != nil {
		return err
	}
	body, err := row.Encode()
	return r.store(key, body, err)
}

func (r *fanoutRig) store(key string, body []byte, err error) error {
	if err == nil {
		_, err = r.js.PublishMsg(r.ctx, &nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: body})
	}
	return err
}

func (r *fanoutRig) loseRow(session string) error {
	key, err := native.FanoutRowKey(replayedSlice, session)
	if err != nil {
		return err
	}
	return r.raw.PurgeStream("KV_"+native.FanoutBucket, &nats.StreamPurgeRequest{Subject: "$KV." + native.FanoutBucket + "." + key}, nats.Context(r.ctx))
}

// grows lets the stored place and the stored rows grow older. The servers give an entry its time by themselves, so what
// fan-out noted of those times is all that can be set back.
func (r *fanoutRig) grows(by time.Duration) error {
	place, _, err := r.states.ReadPlace(r.ctx, replayedSlice)
	if err != nil {
		return err
	}
	for _, at := range []*int64{&place.LogAt, &place.LookAt, &place.EmptyAt, &place.NamedAt} {
		if *at != 0 {
			*at -= int64(by)
		}
	}
	if err := r.storePlace(place); err != nil {
		return err
	}
	for _, session := range r.sessions {
		row, _, err := r.states.ReadRow(r.ctx, replayedSlice, session)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		row.List.StoredAt -= int64(by)
		if err := r.storeRow(session, row); err != nil {
			return err
		}
	}
	return nil
}

// endBelow takes the entries below first away from the log's start, as their age does.
func (r *fanoutRig) endBelow(first int) error {
	info, err := r.raw.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		return err
	}
	kept := info.Config
	info.Config.Discard, info.Config.MaxMsgs = nats.DiscardOld, int64(info.State.LastSeq)-int64(first)+1
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		return err
	}
	_, err = r.raw.UpdateStream(&kept, nats.Context(r.ctx))
	return err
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
		err := runner.Run(ctx, start)
		r.t.Logf("the run of %s ends: %v", process, err)
		p.ended <- err
	}()
	r.t.Cleanup(func() {
		kill()
		<-stopped
		_ = writer.Close(ctx)
	})
	return p, nil
}
