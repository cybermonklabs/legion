package markcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type crowd struct {
	w             *world
	side          *markstore.Owner
	sessions, ids []string
	woken         chan string

	mu       sync.Mutex
	sleeping int
	wakes    map[string]wake
}

type wake struct {
	at   time.Time
	text []byte
}

func (w *world) storeCrowd(n int) *crowd {
	w.t.Helper()
	c := &crowd{w: w, woken: make(chan string, n), wakes: map[string]wake{}}
	for i := range n {
		c.sessions, c.ids = append(c.sessions, fmt.Sprintf("%c%05d", "ab"[i%2], i)), append(c.ids, newID())
	}
	w.putsAll(c.stored())
	w.passesTheLog()
	return c
}

// passesTheLog has each slice of fan-out begin at the end of the log, as one does whose former owner has read it.
func (w *world) passesTheLog() {
	w.t.Helper()
	ctx, cancel := w.context()
	defer cancel()
	stores, err := present(ctx, w.api)
	require.NoError(w.t, err)
	log, err := w.js.Stream(ctx, logStore)
	require.NoError(w.t, err)
	for index := range sliceCount {
		_, err := write(ctx, w.admin, (&slice{index: index}).cursorKey(), cursor{stores.Log, log.CachedInfo().State.LastSeq}, 0)
		require.NoError(w.t, err)
	}
}

func (w *world) startCrowd(n int) *crowd {
	w.t.Helper()
	c := w.storeCrowd(n)
	c.side = w.opensOwner(w.cluster.URL(), ownerA)
	w.start(0, c.hears)
	for range 8 {
		w.start(0, c.startsNext)
	}
	return c
}

func (c *crowd) stored() iter.Seq2[*nats.Msg, error] {
	return func(yield func(*nats.Msg, error) bool) {
		ctx, cancel := c.w.context()
		defer cancel()
		stores, err := present(ctx, c.w.api)
		if err != nil {
			yield(nil, err)
			return
		}
		info, err := c.w.js.Stream(ctx, marksStore)
		if err != nil {
			yield(nil, err)
			return
		}
		puts := func(subject string, data []byte, err error) bool {
			message := nats.NewMsg(subject)
			message.Data = data
			return yield(message, err)
		}
		for i, session := range c.sessions {
			id := c.ids[i]
			list, err := json.Marshal(listEntry{ListID: newID(), Owner: ownerA, StatedLogID: stores.Log})
			if !puts(listPrefix+session, list, err) {
				return
			}
			kept, err := json.Marshal(record{Owner: ownerA, Mailbox: stores.Mailbox, StatedRecordsID: stores.Records, Written: time.Now()})
			if !puts(recordKey(session).subject(), kept, err) {
				return
			}
			mark, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: id, At: time.Now(), Host: "host", Title: session})
			if !puts(markKey(ownerA, session).subject(), mark, err) {
				return
			}
			answer, err := native.EncodeAnswer(native.Answer{ID: id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Stores: stores.Digest()}})
			if !puts(key{fanoutStore, native.MarkKindMail + "." + ownerA + "." + session}.subject(), answer, err) {
				return
			}
			answer, err = native.EncodeAnswer(native.Answer{ID: id, State: native.AnswerStateNone})
			if !puts(key{rolesStore, native.MarkKindRoles + "." + ownerA + "." + session}.subject(), answer, err) {
				return
			}
		}
		complete, err := native.EncodeComplete(native.Complete{Store: info.CachedInfo().Config.Metadata[consumernames.StreamIdentityMetadataKey]})
		puts(key{marksStore, native.MarkKindComplete + "." + ownerA}.subject(), complete, err)
	}
}

func (w *world) putsAll(messages iter.Seq2[*nats.Msg, error]) {
	w.t.Helper()
	var refused atomic.Int64
	js, err := jetstream.New(w.connect(adminName), jetstream.WithPublishAsyncMaxPending(512),
		jetstream.WithPublishAsyncErrHandler(func(jetstream.JetStream, *nats.Msg, error) { refused.Add(1) }))
	require.NoError(w.t, err)
	for message, err := range messages {
		require.NoError(w.t, err)
		_, err = js.PublishMsgAsync(message, jetstream.WithStallWait(time.Minute))
		require.NoError(w.t, err)
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-testwait.Context(w.t).Done():
		require.Fail(w.t, "the servers have not confirmed every message")
	}
	require.Zero(w.t, refused.Load(), "the servers refuse no message")
}

func (c *crowd) hears(ctx context.Context) error {
	brought, err := c.side.Changes(ctx, native.MarkKindMail, time.Second)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, look := range brought.Looks {
		answer, err := native.DecodeAnswer(look.Data)
		switch _, isKnown := c.wakes[look.Key.Session]; {
		case err != nil || isKnown:
		case answer.State == native.AnswerStateNone:
			c.sleeping++
		case answer.State == native.AnswerStateWaits:
			c.wakes[look.Key.Session] = wake{now, look.Data}
			c.woken <- look.Key.Session
		}
	}
	return err
}

func (c *crowd) startsNext(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case session := <-c.woken:
		var last newestCopy
		_, err := read(ctx, c.w.api, key{fanoutStore, "newest." + session}, &last)
		if err == nil {
			err = c.handles(ctx, session, last.Number)
		}
		if err == nil {
			err = c.endsMark(ctx, session)
		}
		if err != nil && ctx.Err() == nil {
			c.woken <- session
		}
		return err
	}
}

func (c *crowd) handles(ctx context.Context, session string, number uint64) error {
	stored, revision, err := readRecord(ctx, c.w.api, session)
	if err == nil {
		stored.Place = number
		_, err = write(ctx, c.w.admin, recordKey(session), stored, revision)
	}
	return err
}

func (c *crowd) endsMark(ctx context.Context, session string) error {
	look, err := c.side.Look(ctx, native.MarkKindMark, session)
	if err != nil {
		return err
	}
	mark, err := native.DecodeMark(look.Data)
	if err != nil || mark.State == native.MarkStateEnded {
		return err
	}
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, native.MarkEndResumed, time.Now()
	_, err = c.side.Set(ctx, "", look, mark)
	return err
}

func (c *crowd) asleep() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sleeping
}

func (c *crowd) heard(sessions []string) []wake {
	c.mu.Lock()
	defer c.mu.Unlock()
	var all []wake
	for _, session := range sessions {
		one, isWoken := c.wakes[session]
		if !isWoken {
			return nil
		}
		all = append(all, one)
	}
	return all
}

func (c *crowd) stillMarked(sessions []string) int {
	c.w.t.Helper()
	store, err := markstore.New(c.w.admin, "markcheck", nil)
	require.NoError(c.w.t, err)
	var standing atomic.Int64
	ctx := testwait.Context(c.w.t)
	require.NoError(c.w.t, sideBySide(len(sessions), func(i int) error {
		reading, err := store.Read(ctx, ownerA, sessions[i])
		if is, _ := reading.Judge(bothOwners); err == nil && is == marks.Stands {
			standing.Add(1)
		}
		return err
	}))
	return int(standing.Load())
}

type load struct {
	*process
	began         time.Time
	sent, refused atomic.Int64
}

func (w *world) startLoad(perSecond, size int) *load {
	w.t.Helper()
	l := &load{began: time.Now()}
	js, err := jetstream.New(w.connect(adminName), jetstream.WithPublishAsyncMaxPending(64*perSecond),
		jetstream.WithPublishAsyncErrHandler(func(jetstream.JetStream, *nats.Msg, error) { l.refused.Add(1) }))
	require.NoError(w.t, err)
	text := make([]byte, size)
	l.process = w.start(5*time.Millisecond, func(context.Context) error {
		for owed := int64(time.Since(l.began).Seconds() * float64(perSecond)); l.sent.Load() < owed; {
			n := l.sent.Add(1)
			if _, err := js.PublishAsync(fmt.Sprintf("%s%c-awake-%d", directPrefix, "ab"[n%2], n%2000), text); err != nil {
				return err
			}
		}
		return nil
	})
	return l
}

func (l *load) perSecond() float64 { return float64(l.sent.Load()) / time.Since(l.began).Seconds() }
