package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const seenWithin = 69 * time.Hour

const readsOfTheEnd = 3

const (
	endStays        = 2 * time.Minute
	hubsClocksApart = 5 * time.Second
)

// OldSide is what the hub holds of a session's old path, each read at the leader. One value serves
// every look of a run: a later answer about the log's end is judged against the first one.
func (h *Hub) OldSide() sessionmove.OldSide {
	return oldSide{hub: h, end: &bus.OldEnd{Quiet: endStays}}
}

type oldSide struct {
	hub *Hub
	end *bus.OldEnd
}

func (o oldSide) Look(ctx context.Context, sessionID string) (sessionmove.OldState, error) {
	log, err := bus.ReadStreamInfo(ctx, o.hub.api(), bus.Stream)
	if err != nil {
		return sessionmove.OldState{}, err
	}
	state := sessionmove.OldState{Log: log.ID, First: log.State.FirstSeq}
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
	names, err := o.names(ctx, sessionID)
	if err != nil {
		state.PlaceErr = err
		return state, nil
	}
	state.Place, state.Lost, state.PlaceErr = o.place(ctx, sessionID, names, state.Topics, log)
	return state, nil
}

func (o oldSide) Gone(ctx context.Context, sessionID string) (bool, error) {
	names, err := o.names(ctx, sessionID)
	switch {
	case errors.Is(err, sessionmove.ErrChanging):
		return false, nil
	case err != nil:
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

func (o oldSide) names(ctx context.Context, sessionID string) ([]string, error) {
	fixed, valid := bus.SessionConsumerName(sessionID)
	if !valid {
		return nil, errors.New("the session's id names no consumer")
	}
	record, _, err := consumernames.NewKVStore(o.hub).Read(ctx, sessionID)
	switch {
	case errors.Is(err, consumernames.ErrNoRecord), errors.Is(err, consumernames.ErrRecordDeleted), errors.Is(err, consumernames.ErrNoStore):
		return []string{fixed}, nil
	case err != nil:
		return nil, readFault("the name of the session's consumer", err)
	case record.Op != nil || record.Restore != nil:
		return nil, sessionmove.ErrChanging
	case record.Current != "" && record.Current != fixed:
		return []string{record.Current, fixed}, nil
	}
	return []string{fixed}, nil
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

func (o oldSide) place(ctx context.Context, sessionID string, names, stored []string, log bus.StreamInfo) (*sessionmove.Place, native.FloorUnknownReason, error) {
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
		if lost, err := o.lost(ctx, log, confirmed.Seq); err != nil || lost {
			return nil, native.FloorUnknownStreamReplaced, err
		}
		topics, err := topicsOf(sessionID, info, stored)
		if err != nil {
			return nil, "", err
		}
		if before, err := o.beforePassedOver(ctx, info, topics, confirmed.Seq); err != nil || before < confirmed.Seq {
			confirmed.Seq = before
			return confirmed, "", err
		}
		if info.NumPending != 0 || info.NumAckPending != 0 {
			return confirmed, "", nil
		}
		newer, err := o.holdsNewer(ctx, info, topics)
		switch {
		case err != nil:
			return nil, "", err
		case !newer && o.seenLately(ctx, sessionID):
			return &sessionmove.Place{Seq: log.State.LastSeq, Source: native.StartSourceLogEnd}, "", nil
		case !newer || reads == readsOfTheEnd:
			return confirmed, "", nil
		}
		if log, err = o.again(ctx, log); err != nil {
			return nil, "", err
		}
	}
}

func (o oldSide) again(ctx context.Context, log bus.StreamInfo) (bus.StreamInfo, error) {
	now, err := bus.ReadStreamInfo(ctx, o.hub.api(), bus.Stream)
	if err == nil && now.ID != log.ID {
		err = errors.New("the log was replaced while the place was read")
	}
	return now, err
}

func (o oldSide) lost(ctx context.Context, log bus.StreamInfo, place uint64) (bool, error) {
	if place == 0 {
		return false, nil
	}
	if place > log.State.LastSeq {
		var err error
		if log, err = o.again(ctx, log); err != nil {
			return false, err
		}
	}
	_, lost, err := o.end.StartAt(ctx, bus.StreamPlace{Start: place + 1, Handed: place}, log.Ends(), o.storedAt)
	if errors.Is(err, bus.ErrOldStreamEnd) {
		return false, sessionmove.ErrOldEnd
	}
	return lost, err
}

func (o oldSide) beforePassedOver(ctx context.Context, info *jetstream.ConsumerInfo, topics []string, place uint64) (uint64, error) {
	by := handedOutBy(info)
	if place == 0 || by.IsZero() {
		return place, nil
	}
	since := by.Add(hubsClocksApart)
	stored, err := o.storedAt(ctx, place)
	if err != nil || !stored.IsZero() && !stored.After(since) {
		return place, err
	}
	for _, topic := range topics {
		first, err := o.firstSince(ctx, topic, since)
		if err != nil {
			return place, err
		}
		if first > 0 {
			place = min(place, first-1)
		}
	}
	return place, nil
}

func (o oldSide) firstSince(ctx context.Context, topic string, since time.Time) (uint64, error) {
	question, err := json.Marshal(struct {
		Since time.Time `json:"start_time"`
		Topic string    `json:"next_by_subj"`
	}{since, topic})
	if err != nil {
		return 0, err
	}
	answer, err := o.hub.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, question)
	if err != nil {
		return 0, fmt.Errorf("read the log's first message on a topic since a time: %w", err)
	}
	var first struct {
		Message *struct {
			Topic    string    `json:"subject"`
			Seq      uint64    `json:"seq"`
			StoredAt time.Time `json:"time"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	switch err := json.Unmarshal(answer.Data, &first); {
	case err != nil:
		return 0, fmt.Errorf("read the answer about the log's first message since a time: %w", err)
	case first.Error != nil && first.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		last, err := bus.LastValue(ctx, o.hub.api(), bus.Stream, topic, writer)
		if err == nil && !last.StoredAt.Before(since) {
			err = errors.New("the log's leader found no message on a topic since a time, and holds a newer one")
		}
		return 0, err
	case first.Error != nil:
		return 0, fmt.Errorf("read the log's first message on a topic since a time: %w", first.Error)
	case first.Message == nil || first.Message.Seq == 0 || first.Message.StoredAt.Before(since) || bus.RefuseOutside(topic, first.Message.Topic) != nil:
		return 0, errors.New("the answer about the log's first message on a topic since a time names another message")
	}
	return first.Message.Seq, nil
}

func (o oldSide) storedAt(ctx context.Context, seq uint64) (time.Time, error) {
	read, err := bus.ReadExactValue(ctx, o.hub.api(), bus.Stream, seq)
	if errors.Is(err, bus.ErrNoMessage) {
		return time.Time{}, nil
	}
	return read.Value.StoredAt, err
}

func handedOutBy(info *jetstream.ConsumerInfo) time.Time {
	switch {
	case info.Delivered.Last != nil:
		return *info.Delivered.Last
	case info.Delivered.Consumer == 0:
		return info.Created
	}
	return time.Time{}
}

func (o oldSide) holdsNewer(ctx context.Context, info *jetstream.ConsumerInfo, topics []string) (bool, error) {
	seen := info.Delivered.Stream
	if info.Config.OptStartSeq > 0 {
		seen = max(seen, info.Config.OptStartSeq-1)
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

func topicsOf(sessionID string, info *jetstream.ConsumerInfo, stored []string) ([]string, error) {
	topics := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		topics = append(topics, info.Config.FilterSubject)
	}
	if len(topics) == 0 {
		return nil, errors.New("the session's consumer names no topic")
	}
	var follows []string
	for _, topic := range stored {
		if native.FollowRefusal(sessionID, topic).Kind == native.Taken && !bus.ReachesPrivateStreamSubject(sessionID, topic, nil) {
			follows = append(follows, contracts.GithubSessionTopics(topic)...)
		}
	}
	topics = append(topics, bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), follows)...)
	slices.Sort(topics)
	return slices.Compact(topics), nil
}

func (o oldSide) seenLately(ctx context.Context, sessionID string) bool {
	known, err := readRow(ctx, o.hub, bus.KnownSessionBucket, func(ctx context.Context, kv bus.KeyValue) (session.KnownSession, error) {
		return session.ReadKnownSession(ctx, kv, sessionID)
	})
	return err == nil && o.hub.clock.Now().Sub(time.UnixMilli(known.LastSeen)) < seenWithin
}

func (o oldSide) note(ctx context.Context, sessionID string, log bus.StreamInfo) (*sessionmove.Place, native.FloorUnknownReason, error) {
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
	lost, err := o.lost(ctx, log, note.Floor)
	if err == nil && !lost && note.Floor > 0 {
		var at time.Time
		at, err = o.storedAt(ctx, note.Floor)
		lost = at.After(stored.StoredAt.Add(hubsClocksApart))
	}
	if err != nil || lost {
		return nil, native.FloorUnknownStreamReplaced, err
	}
	return &sessionmove.Place{Seq: note.Floor, Source: native.StartSourceNote}, "", nil
}
