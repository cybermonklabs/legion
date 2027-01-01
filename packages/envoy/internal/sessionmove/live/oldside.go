package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const seenWithin = 69 * time.Hour

const readsOfTheEnd = 3

// OldSide is what the hub holds of a session's old path, each read at the leader.
func (h *Hub) OldSide() sessionmove.OldSide { return oldSide{h} }

type oldSide struct{ hub *Hub }

func (o oldSide) Look(ctx context.Context, sessionID string) (sessionmove.OldState, error) {
	log, err := bus.ReadStreamSummary(ctx, o.hub.api(), bus.Stream)
	if err != nil {
		return sessionmove.OldState{}, err
	}
	state := sessionmove.OldState{Log: log.ID, First: log.FirstSeq}
	state.Topics, state.ListErr = o.topics(ctx, sessionID)
	for _, topic := range state.Topics {
		if _, is := bus.ControllerNoticeRole(topic); !is {
			continue
		}
		if state.Lanes == nil {
			state.Lanes = map[string]sessionmove.Lane{}
		}
		held, err := bus.CountOnSubject(ctx, o.hub.api(), bus.Stream, topic)
		state.Lanes[topic] = sessionmove.Lane{Held: held, Err: err}
	}
	names, changing, err := o.names(ctx, sessionID)
	if err != nil {
		state.PlaceErr = err
		return state, nil
	}
	state.Changing = changing
	state.Place, state.Lost, state.PlaceErr = o.place(ctx, sessionID, names, log)
	return state, nil
}

func (o oldSide) Gone(ctx context.Context, sessionID string) (bool, error) {
	names, changing, err := o.names(ctx, sessionID)
	if err != nil || changing {
		return false, err
	}
	info, err := o.consumer(ctx, names)
	return err == nil && info == nil, err
}

func (o oldSide) topics(ctx context.Context, sessionID string) ([]string, error) {
	row, err := readRow(ctx, o.hub, bus.InterestBucket, func(ctx context.Context, kv bus.KeyValue) (store.Interest, error) {
		return store.ReadInterestRow(ctx, kv, sessionID)
	})
	if err != nil {
		return nil, readFault("the session's stored topics", err)
	}
	return row.Topics, nil
}

func readFault(what string, err error) error {
	var form *json.SyntaxError
	var kind *json.UnmarshalTypeError
	if errors.As(err, &form) || errors.As(err, &kind) || errors.Is(err, consumernames.ErrMalformedRecord) || errors.Is(err, store.ErrInterestUnbound) || errors.Is(err, kvchunk.ErrDamaged) {
		return damaged{what, err}
	}
	return fmt.Errorf("read %s: %w", what, err)
}

type damaged struct {
	what string
	error
}

func (d damaged) Error() string { return d.what + ": the stored value does not decode" }

func (d damaged) Unwrap() error { return d.error }

func (o oldSide) names(ctx context.Context, sessionID string) (names []string, changing bool, err error) {
	fixed, valid := bus.SessionConsumerName(sessionID)
	if !valid {
		return nil, false, errors.New("the session's id names no consumer")
	}
	record, _, err := consumernames.NewKVStore(o.hub).Read(ctx, sessionID)
	switch {
	case errors.Is(err, consumernames.ErrNoRecord), errors.Is(err, consumernames.ErrRecordDeleted), errors.Is(err, consumernames.ErrNoStore):
		return []string{fixed}, false, nil
	case err != nil:
		return nil, false, readFault("the name of the session's consumer", err)
	}
	if record.Current != "" && record.Current != fixed {
		names = append(names, record.Current)
	}
	return append(names, fixed), record.Op != nil || record.Restore != nil, nil
}

func (o oldSide) consumer(ctx context.Context, names []string) (*jetstream.ConsumerInfo, error) {
	for _, name := range names {
		answer, err := o.hub.RequestWithContext(ctx, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name, nil)
		if err != nil {
			return nil, fmt.Errorf("read the session's consumer: %w", err)
		}
		var info struct {
			jetstream.ConsumerInfo
			Error *jetstream.APIError `json:"error"`
		}
		switch err := json.Unmarshal(answer.Data, &info); {
		case err != nil:
			return nil, fmt.Errorf("read the answer about the session's consumer: %w", err)
		case info.Error != nil && info.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound:
			continue
		case info.Error != nil:
			return nil, fmt.Errorf("read the session's consumer: %w", info.Error)
		case info.Name != name:
			return nil, errors.New("the answer about the session's consumer names another one")
		}
		return &info.ConsumerInfo, nil
	}
	return nil, nil
}

func (o oldSide) place(ctx context.Context, sessionID string, names []string, log bus.StreamSummary) (*sessionmove.Place, native.FloorUnknownReason, error) {
	for reads := 1; ; reads++ {
		info, err := o.consumer(ctx, names)
		if err != nil {
			return nil, "", err
		}
		if info == nil {
			return o.note(ctx, sessionID, log)
		}
		confirmed := &sessionmove.Place{Source: native.StartSourceServer, Seq: bus.AckFloor(bus.ConsumerPosition{
			AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
			OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream, NumAckPending: info.NumAckPending,
		})}
		if past, err := o.pastTheEnd(ctx, log, confirmed.Seq); err != nil || past {
			return nil, native.FloorUnknownStreamReplaced, err
		}
		if info.NumPending != 0 || info.NumAckPending != 0 {
			return confirmed, "", nil
		}
		newer, err := o.holdsNewer(ctx, info)
		switch {
		case err != nil:
			return nil, "", err
		case !newer && o.seenLately(ctx, sessionID):
			return &sessionmove.Place{Seq: log.LastSeq, Source: native.StartSourceLogEnd}, "", nil
		case !newer || reads == readsOfTheEnd:
			return confirmed, "", nil
		}
		if log, err = o.again(ctx, log); err != nil {
			return nil, "", err
		}
	}
}

func (o oldSide) again(ctx context.Context, log bus.StreamSummary) (bus.StreamSummary, error) {
	now, err := bus.ReadStreamSummary(ctx, o.hub.api(), bus.Stream)
	if err == nil && now.ID != log.ID {
		err = errors.New("the log was replaced while the place was read")
	}
	return now, err
}

func (o oldSide) pastTheEnd(ctx context.Context, log bus.StreamSummary, place uint64) (bool, error) {
	if place <= log.LastSeq {
		return false, nil
	}
	now, err := o.again(ctx, log)
	return err == nil && place > now.LastSeq, err
}

func (o oldSide) holdsNewer(ctx context.Context, info *jetstream.ConsumerInfo) (bool, error) {
	seen := info.Delivered.Stream
	if info.Config.OptStartSeq > 0 {
		seen = max(seen, info.Config.OptStartSeq-1)
	}
	topics := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		topics = append(topics, info.Config.FilterSubject)
	}
	if len(topics) == 0 {
		return false, errors.New("the session's consumer names no topic")
	}
	for _, topic := range topics {
		last, err := bus.LastValue(ctx, o.hub.api(), bus.Stream, topic, writer)
		if err != nil {
			return false, err
		}
		if last.Seq > seen {
			return true, nil
		}
	}
	return false, nil
}

func (o oldSide) seenLately(ctx context.Context, sessionID string) bool {
	known, err := readRow(ctx, o.hub, bus.KnownSessionBucket, func(ctx context.Context, kv bus.KeyValue) (session.KnownSession, error) {
		return session.ReadKnownSession(ctx, kv, sessionID)
	})
	return err == nil && o.hub.clock.Now().Sub(time.UnixMilli(known.LastSeen)) < seenWithin
}

func (o oldSide) note(ctx context.Context, sessionID string, log bus.StreamSummary) (*sessionmove.Place, native.FloorUnknownReason, error) {
	stored, err := bus.LastValue(ctx, o.hub.api(), bus.Stream, bus.SessionResumeSubject(sessionID), writer)
	if err != nil {
		return nil, "", err
	}
	if stored.Seq == 0 {
		return nil, native.FloorUnknownConsumerMissing, nil
	}
	var note bus.SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &note); err != nil {
		return nil, "", damaged{"the listener's note of the place", err}
	}
	switch {
	case note.StreamID == "":
		return nil, native.FloorUnknownConsumerMissing, nil
	case note.StreamID != log.ID:
		return nil, native.FloorUnknownStreamReplaced, nil
	case !note.Counts(log.ID, o.hub.clock.Now()):
		return nil, native.FloorUnknownExpired, nil
	}
	if past, err := o.pastTheEnd(ctx, log, note.Floor); err != nil || past {
		return nil, native.FloorUnknownStreamReplaced, err
	}
	return &sessionmove.Place{Seq: note.Floor, Source: native.StartSourceNote}, "", nil
}
