// Package state stores what fan-out keeps of each slice, its rows, place, owner, behind marks and notes
// of a loss, with conditional writes. No request waits longer than the bucket client's own limit, whatever
// deadline its caller has.
package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	operationHeader = "KV-Operation"
	deleteMarker    = "DEL"
	purgeMarker     = "PURGE"
)

// Outcome distinguishes an unknown answer, a stored write and a refusal.
type Outcome int

const (
	Unknown Outcome = iota
	Stored
	Refused
)

// Answer carries the stored revision or the revision named by a refusal.
type Answer struct {
	Outcome Outcome
	Seq     uint64
}

const (
	rowLife       = "144h"
	endedMarkLife = "1h"
)

type write struct {
	key, condition string
	revision       uint64
	keyAt          uint64
	body           []byte
	life           string
	ended          bool
	claimed, mark  bool
}

// State keeps conditional write settlement for one program's fan-out bucket handle.
type State struct {
	kv         bus.KeyValue
	js         jetstream.JetStream
	readWait   time.Duration
	mu         sync.Mutex
	turns      map[string]*turn
	pending    map[string]bool
	unanswered map[string]uint64
	lowered    map[string]uint64
}

// ErrFormRefused is the answer to a place or a mark that its own form refuses, which was not sent.
var ErrFormRefused = errors.New("state: the value does not fit its stored form")

// New opens state over an existing fan-out bucket; it creates no store.
func New(kv bus.KeyValue) *State {
	return &State{
		kv: kv, js: kv.Streams(), readWait: defaultReadWait,
		turns: make(map[string]*turn), pending: make(map[string]bool),
		unanswered: make(map[string]uint64), lowered: make(map[string]uint64),
	}
}

// WriteRow replaces a row on its own revision, including zero for its first write.
func (s *State) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (Answer, error) {
	key, err := native.FanoutRowKey(slice, session)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	body, err := row.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	return s.write(ctx, write{key: key, condition: key, revision: revision, body: body, life: rowLife})
}

// WritePlace writes only under the slice's answered owner claim, and a stored place's began stays. A
// first place carries the began that its caller gives, since only the caller can tell a new slice from
// one whose place was lost, and is refused without one before it is sent. A stored place without a
// readable began gets number 0 of the current log, never this place's own number: from 0 on, every
// list entry still counts as passed, so a lost row is told.
func (s *State) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner Owner) (Answer, error) {
	key, err := native.FanoutPlaceKey(slice)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	w, err := underClaim(write{key: key}, slice, owner)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	defer s.lock(w)()
	if err := s.standing(w); err != nil {
		return Answer{Outcome: Unknown}, err
	}
	previous, keyAt, err := s.ReadPlace(ctx, slice)
	notKnown := false
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
	case err != nil:
		return Answer{Outcome: Unknown}, err
	case previous.Began == nil:
		place.Began, notKnown = &native.FanoutBegan{LogID: place.LogID}, true
	default:
		place.Began = previous.Began
	}
	w.keyAt = keyAt
	w.body, err = place.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, fmt.Errorf("%w: %w", ErrFormRefused, err)
	}
	answer, err := s.writeLocked(ctx, w)
	if notKnown && answer.Outcome == Stored {
		slog.WarnContext(ctx, "fanout: a slice's place had no readable began, so every list entry counts as passed",
			"slice", slice, "log_id", place.LogID, "log_seq", place.LogSeq)
	}
	return answer, err
}

func (s *State) write(ctx context.Context, w write) (Answer, error) {
	defer s.lock(w)()
	return s.writeLocked(ctx, w)
}

func (s *State) writeLocked(ctx context.Context, w write) (Answer, error) {
	if answer, err := s.settle(ctx, w); err != nil || answer.Outcome == Stored {
		return answer, err
	}
	answer, err := s.send(ctx, w)
	if answer.Outcome == Refused && !errors.Is(err, ErrOwnerNumberLowered) {
		return answer, nil
	}
	return answer, err
}

func (s *State) settle(ctx context.Context, w write) (Answer, error) {
	s.mu.Lock()
	unsettled := s.pending[w.key]
	s.mu.Unlock()
	if !unsettled {
		return Answer{Outcome: Unknown}, nil
	}
	entry, err := unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (bus.LeaderEntry, error) { return s.kv.ReadFromLeader(ctx, w.key) })
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	s.mu.Lock()
	delete(s.pending, w.key)
	s.mu.Unlock()
	header := s.header(w)
	if w.condition != w.key {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, entry.Header.Get(jetstream.ExpectedLastSubjSeqHeader))
	}
	if bytes.Equal(entry.Value, w.body) && sameHeader(entry.Header, header) {
		return Answer{Outcome: Stored, Seq: entry.Revision}, nil
	}
	return Answer{Outcome: Unknown}, nil
}

func (s *State) header(w write) nats.Header {
	header := nats.Header{jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(w.revision, 10)}}
	if w.condition != w.key {
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, s.subject(w.condition))
	}
	if w.life != "" {
		header.Set(jetstream.MsgTTLHeader, w.life)
	}
	if w.ended {
		header.Set(operationHeader, deleteMarker)
	}
	return header
}

func (s *State) send(ctx context.Context, w write) (Answer, error) {
	known := max(w.revision, w.keyAt)
	ack, err := unanswered.Write(ctx, s.js, &nats.Msg{Subject: s.subject(w.key), Header: s.header(w), Data: w.body}, "KV_"+s.kv.Bucket(), known, s.limit())
	if err == nil {
		return Answer{Outcome: Stored, Seq: ack.Sequence}, nil
	}
	named, numbered, refused := refusal(err)
	s.mu.Lock()
	s.pending[w.key] = true
	if w.mark && !refused {
		s.unanswered[w.condition] = w.revision
	}
	s.mu.Unlock()
	if !refused {
		return Answer{Outcome: Unknown}, err
	}
	if w.claimed && numbered && named < w.revision {
		s.lower(ctx, w, named)
		err = ErrOwnerNumberLowered
	}
	return Answer{Outcome: Refused, Seq: named}, err
}

func (s *State) subject(key string) string { return "$KV." + s.kv.Bucket() + "." + key }

func refusal(err error) (named uint64, numbered, refused bool) {
	var api *jetstream.APIError
	if !errors.As(err, &api) || (api.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence && api.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return 0, false, false
	}
	number, numbered := strings.CutPrefix(api.Description, "wrong last sequence: ")
	named, err = strconv.ParseUint(number, 10, 64)
	return named, numbered && err == nil, true
}

func sameHeader(got, want nats.Header) bool {
	if len(got) != len(want) {
		return false
	}
	for key, values := range want {
		actual := got.Values(key)
		if len(actual) != len(values) {
			return false
		}
		for i := range values {
			if actual[i] != values[i] {
				return false
			}
		}
	}
	return true
}

func (s *State) limit() time.Duration { return s.js.Options().DefaultTimeout }

func (s *State) entry(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (nats.KeyValueEntry, error) { return s.kv.GetFromLeader(ctx, key) })
}

// listed is entry where a value that the leader lists and does not return is bus.ErrUnreadableSubject, and no absent one.
func (s *State) listed(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (nats.KeyValueEntry, error) { return s.kv.GetListedFromLeader(ctx, key) })
}

func readKey[T any](ctx context.Context, read func(context.Context, string) (nats.KeyValueEntry, error), key string, keyErr error, decode func([]byte) (T, error)) (value T, revision uint64, err error) {
	if keyErr != nil {
		return value, 0, keyErr
	}
	entry, err := read(ctx, key)
	if err != nil {
		return value, 0, err
	}
	value, err = decode(entry.Value())
	return value, entry.Revision(), err
}

// ReadRow reads a session's row from the bucket leader and returns its revision. A row that the leader lists and does not
// return is bus.ErrUnreadableSubject.
func (s *State) ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error) {
	key, err := native.FanoutRowKey(slice, session)
	return readKey(ctx, s.listed, key, err, native.DecodeFanoutRow)
}

// ReadPlace reads the slice's place from the bucket leader and returns its revision. A place that the leader lists and does
// not return is bus.ErrUnreadableSubject.
func (s *State) ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error) {
	key, err := native.FanoutPlaceKey(slice)
	return readKey(ctx, s.listed, key, err, native.DecodeFanoutPlace)
}

// PlaceWritten is when the bucket stored the slice's place, and the zero time where the bucket leader says that
// none stands, or where the one that stands cannot be decoded.
func (s *State) PlaceWritten(ctx context.Context, slice int) (time.Time, error) {
	key, err := native.FanoutPlaceKey(slice)
	if err != nil {
		return time.Time{}, err
	}
	entry, err := s.entry(ctx, key)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, err
	}
	if _, err := native.DecodeFanoutPlace(entry.Value()); err != nil {
		return time.Time{}, nil
	}
	return entry.Created(), nil
}
