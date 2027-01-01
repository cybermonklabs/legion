// Package state stores fan-out rows, slice places and owning processes with conditional writes. No
// request waits longer than the bucket client's own limit, whatever deadline its caller has.
package state

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

// Owner identifies a process's answered claim on a slice.
type Owner struct {
	Process  string
	Revision uint64
}

const (
	rowLife       = "144h"
	endedMarkLife = "1h"
)

type write struct {
	key, condition string
	revision       uint64
	body           []byte
	life           string
	ended          bool
}

// State keeps conditional write settlement for one program's fan-out bucket handle.
type State struct {
	kv      bus.KeyValue
	js      jetstream.JetStream
	mu      sync.Mutex
	locks   map[string]*sync.Mutex
	pending map[string]bool
}

// New opens state over an existing fan-out bucket; it creates no store.
func New(kv bus.KeyValue) *State {
	return &State{kv: kv, js: kv.Streams(), locks: make(map[string]*sync.Mutex), pending: make(map[string]bool)}
}

func (s *State) lock(key string) func() {
	s.mu.Lock()
	lock := s.locks[key]
	if lock == nil {
		lock = new(sync.Mutex)
		s.locks[key] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	return lock.Unlock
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

// WritePlace writes only under the slice's answered owner claim, and began stays the slice's first
// place. A stored place without a readable began gets number 0 of the current log, never this
// place's own number: from 0 on, every list entry still counts as passed, so a lost row is told.
func (s *State) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner Owner) (Answer, error) {
	key, err := native.FanoutPlaceKey(slice)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	if owner.Revision == 0 || owner.Process == "" {
		return Answer{Outcome: Unknown}, errors.New("state: a place requires an answered owner claim")
	}
	condition, _ := native.FanoutOwnerKey(slice)
	defer s.lock(key)()
	defer s.lock(condition)()
	previous, _, err := s.ReadPlace(ctx, slice)
	notKnown := false
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		place.Began = &native.FanoutBegan{LogID: place.LogID, LogSeq: place.LogSeq}
	case err != nil:
		return Answer{Outcome: Unknown}, err
	case previous.Began == nil:
		place.Began, notKnown = &native.FanoutBegan{LogID: place.LogID}, true
	default:
		place.Began = previous.Began
	}
	body, err := place.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	answer, err := s.writeLocked(ctx, write{key: key, condition: condition, revision: owner.Revision, body: body})
	if notKnown && answer.Outcome == Stored {
		slog.WarnContext(ctx, "fanout: a slice's place had no readable began, so every list entry counts as passed",
			"slice", slice, "log_id", place.LogID, "log_seq", place.LogSeq)
	}
	return answer, err
}

// TakeOwner replaces a slice's owning process on the owner's own revision.
func (s *State) TakeOwner(ctx context.Context, slice int, process string, revision uint64) (Owner, Answer, error) {
	key, err := native.FanoutOwnerKey(slice)
	if err != nil {
		return Owner{}, Answer{Outcome: Unknown}, err
	}
	body, err := (native.FanoutOwner{Process: process}).Encode()
	if err != nil {
		return Owner{}, Answer{Outcome: Unknown}, err
	}
	answer, err := s.write(ctx, write{key: key, condition: key, revision: revision, body: body})
	owner := Owner{Process: process}
	if answer.Outcome == Stored {
		owner.Revision = answer.Seq
	}
	return owner, answer, err
}

// WriteBehind stores a session's behind mark under the slice's answered owner claim.
func (s *State) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner Owner) (Answer, error) {
	body, err := mark.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	return s.writeMark(ctx, slice, session, owner, write{body: body})
}

// EndBehind ends a session's behind mark under the slice's answered owner claim, with a delete marker
// that lives one hour.
func (s *State) EndBehind(ctx context.Context, slice int, session string, owner Owner) (Answer, error) {
	return s.writeMark(ctx, slice, session, owner, write{ended: true, life: endedMarkLife})
}

func (s *State) writeMark(ctx context.Context, slice int, session string, owner Owner, w write) (Answer, error) {
	var err error
	if w.key, err = native.FanoutBehindKey(slice, session); err != nil {
		return Answer{Outcome: Unknown}, err
	}
	if owner.Revision == 0 || owner.Process == "" {
		return Answer{Outcome: Unknown}, errors.New("state: a behind mark requires an answered owner claim")
	}
	w.condition, _ = native.FanoutOwnerKey(slice)
	w.revision = owner.Revision
	return s.write(ctx, w)
}

func (s *State) write(ctx context.Context, w write) (Answer, error) {
	defer s.lock(w.key)()
	if w.condition != w.key {
		defer s.lock(w.condition)()
	}
	return s.writeLocked(ctx, w)
}

func (s *State) writeLocked(ctx context.Context, w write) (Answer, error) {
	header := nats.Header{jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(w.revision, 10)}}
	if w.life != "" {
		header.Set(jetstream.MsgTTLHeader, w.life)
	}
	if w.ended {
		header.Set("KV-Operation", "DEL")
	}
	if w.condition != w.key {
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, "$KV."+s.kv.Bucket()+"."+w.condition)
	}
	s.mu.Lock()
	unsettled := s.pending[w.key]
	s.mu.Unlock()
	if unsettled {
		entry, err := unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (bus.LeaderEntry, error) { return s.kv.ReadFromLeader(ctx, w.key) })
		if err != nil {
			return Answer{Outcome: Unknown}, err
		}
		s.mu.Lock()
		delete(s.pending, w.key)
		s.mu.Unlock()
		if entry.Kind == bus.LeaderPut && bytes.Equal(entry.Value, w.body) && sameHeader(entry.Header, header) {
			return Answer{Outcome: Stored, Seq: entry.Revision}, nil
		}
	}
	ack, err := unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (*jetstream.PubAck, error) {
		return s.js.PublishMsg(ctx, &nats.Msg{Subject: "$KV." + s.kv.Bucket() + "." + w.key, Header: header, Data: w.body}, jetstream.WithRetryAttempts(0))
	})
	if err == nil {
		err = unanswered.Acked(ack, "KV_"+s.kv.Bucket(), w.revision)
	}
	if err == nil {
		return Answer{Outcome: Stored, Seq: ack.Sequence}, nil
	}
	s.mu.Lock()
	s.pending[w.key] = true
	s.mu.Unlock()
	var api *jetstream.APIError
	if errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		seq, _ := strconv.ParseUint(strings.TrimPrefix(api.Description, "wrong last sequence: "), 10, 64)
		return Answer{Outcome: Refused, Seq: seq}, nil
	}
	return Answer{Outcome: Unknown}, err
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

func (s *State) newest(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (nats.KeyValueEntry, error) { return s.kv.GetFromLeader(ctx, key) })
}

// ReadRow reads a session's row from the bucket leader and returns its revision.
func (s *State) ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error) {
	key, err := native.FanoutRowKey(slice, session)
	if err != nil {
		return native.FanoutRow{}, 0, err
	}
	entry, err := s.newest(ctx, key)
	if err != nil {
		return native.FanoutRow{}, 0, err
	}
	row, err := native.DecodeFanoutRow(entry.Value())
	return row, entry.Revision(), err
}

// ReadPlace reads the slice's place from the bucket leader and returns its revision.
func (s *State) ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error) {
	key, err := native.FanoutPlaceKey(slice)
	if err != nil {
		return native.FanoutPlace{}, 0, err
	}
	entry, err := s.newest(ctx, key)
	if err != nil {
		return native.FanoutPlace{}, 0, err
	}
	place, err := native.DecodeFanoutPlace(entry.Value())
	return place, entry.Revision(), err
}

// ReadOwner reads the slice's owning process from the bucket leader.
func (s *State) ReadOwner(ctx context.Context, slice int) (Owner, error) {
	key, err := native.FanoutOwnerKey(slice)
	if err != nil {
		return Owner{}, err
	}
	entry, err := s.newest(ctx, key)
	if err != nil {
		return Owner{}, err
	}
	body, err := native.DecodeFanoutOwner(entry.Value())
	if err != nil {
		return Owner{}, err
	}
	return Owner{Process: body.Process, Revision: entry.Revision()}, nil
}
