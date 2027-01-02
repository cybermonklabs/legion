package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const seenWithin = 69 * time.Hour

const readsOfTheEnd = 3

const (
	namesStream       = "KV_" + consumernames.SessionBucket
	namesSubject      = "$KV." + consumernames.SessionBucket + "."
	nameOfTheConsumer = "the name of the session's consumer"
)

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
	state.Topics, state.TopicsStay, state.ListErr = o.topics(ctx, sessionID)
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
	if known, err := o.known(ctx, sessionID); err == nil && known.Returned != nil && known.Returned.Told {
		state.Told = sessionmove.Told{Stay: known.Returned.Stay, LostSince: known.Returned.LostSince, WentToSince: known.Returned.WentToSince}
	}
	return state, nil
}

func (o oldSide) Gone(ctx context.Context, sessionID string) (bool, error) {
	record, fixed, err := o.recorded(ctx, sessionID)
	if err != nil {
		return false, err
	}
	gone := record.Op == nil && record.Restore == nil
	names := []string{record.Current, fixed}
	if op := record.Op; op != nil {
		names = append(names, op.Candidate, op.Old)
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		stands, err := o.consumer(ctx, []string{name})
		if err != nil {
			return false, err
		}
		if stands == nil {
			continue
		}
		if err := refused(sessionID, record, stands); err != nil {
			return false, fmt.Errorf("the listener does not delete the session's consumer: %w", err)
		}
		gone = false
	}
	return gone, nil
}

func refused(sessionID string, record consumernames.Record, stands *consumer) error {
	if err := consumernames.SessionNaming().Owns(sessionID, &stands.ConsumerInfo); err != nil {
		return err
	}
	if record.Op == nil || record.Op.Candidate != stands.Name {
		return nil
	}
	if err := record.Takes(&stands.ConsumerInfo); err != nil {
		return err
	}
	return bus.SessionConsumerAdoptable(sessionID, stands.Name, stands.answer)
}

func (o oldSide) topics(ctx context.Context, sessionID string) (topics []string, stay uint64, err error) {
	row, err := readRow(ctx, o.hub, bus.InterestBucket, func(ctx context.Context, kv bus.KeyValue) (store.Interest, error) {
		return store.ReadInterestRow(ctx, kv, sessionID)
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, badRow{fmt.Errorf("the session has no row of topics in %s: %w", bus.InterestBucket, err)}
	}
	if err != nil {
		err = readFault("the session's row of topics in "+bus.InterestBucket, err)
		if errors.As(err, &damaged{}) {
			err = badRow{err}
		}
		return nil, 0, err
	}
	return row.Topics, row.Stay, nil
}

type badRow struct{ error }

func (badRow) Is(target error) bool { return target == sessionmove.ErrBadRow }

func (b badRow) Unwrap() error { return b.error }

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
	record, fixed, err := o.recorded(ctx, sessionID)
	switch {
	case err != nil:
		return nil, err
	case record.Op != nil || record.Restore != nil:
		return nil, sessionmove.ErrChanging
	case record.Current != "" && record.Current != fixed:
		return []string{record.Current, fixed}, nil
	}
	return []string{fixed}, nil
}

func (o oldSide) recorded(ctx context.Context, sessionID string) (consumernames.Record, string, error) {
	var none consumernames.Record
	fixed, valid := bus.SessionConsumerName(sessionID)
	if !valid {
		return none, "", errors.New("the session's id names no consumer")
	}
	stored, err := bus.LastValue(ctx, o.hub.api(), namesStream, namesSubject+sessionID, writer)
	switch {
	case hasCode(err, jetstream.JSErrCodeStreamNotFound), err == nil && stored.Seq == 0:
		return none, fixed, nil
	case err == nil && stored.Marker:
		err = errors.New("somebody deleted it")
	}
	if err != nil {
		return none, "", fmt.Errorf("read %s: %w", nameOfTheConsumer, err)
	}
	record, _, _, err := consumernames.DecodeKVValue(sessionID, stored.Data)
	if err != nil {
		return none, "", damaged{nameOfTheConsumer, err}
	}
	return record, fixed, nil
}

type consumer struct {
	jetstream.ConsumerInfo
	answer []byte
}

func (o oldSide) consumer(ctx context.Context, names []string) (*consumer, error) {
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
		return &consumer{info.ConsumerInfo, answer.Data}, nil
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
		confirmed := &sessionmove.Place{Source: native.StartSourceServer, Stay: bus.ConsumerStay(&info.ConsumerInfo), Seq: bus.AckFloor(bus.ConsumerPosition{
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
		if before, err := o.beforePassedOver(ctx, log, info, topics, confirmed.Seq); err != nil || before < confirmed.Seq {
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
			return &sessionmove.Place{Seq: log.State.LastSeq, Source: native.StartSourceLogEnd, Stay: confirmed.Stay}, "", nil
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

func (o oldSide) beforePassedOver(ctx context.Context, log bus.StreamInfo, info *consumer, topics []string, place uint64) (uint64, error) {
	by := handedOutBy(info)
	if place == 0 || place < log.State.FirstSeq || by.IsZero() {
		return place, nil
	}
	since := by.Add(hubsClocksApart)
	stored, err := o.storedAt(ctx, place)
	if err != nil || !stored.IsZero() && !stored.After(since) {
		return place, err
	}
	number, err := o.firstSince(ctx, since, log.State.FirstSeq, place)
	if err != nil {
		return place, err
	}
	for _, topic := range topics {
		first, err := o.next(ctx, topic, number)
		if err != nil {
			return place, err
		}
		if first > 0 {
			place = min(place, first-1)
		}
	}
	return place, nil
}

func (o oldSide) firstSince(ctx context.Context, since time.Time, first, last uint64) (uint64, error) {
	for first < last {
		middle := first + (last-first)/2
		stored, err := numbered(bus.NextValue(ctx, o.hub.api(), bus.Stream, ">", middle))
		if err != nil {
			return 0, fmt.Errorf("search the log for its first message since a time: %w", err)
		}
		if stored.StoredAt.After(since) {
			last = middle
		} else {
			first = stored.Seq + 1
		}
	}
	return first, nil
}

func (o oldSide) next(ctx context.Context, topic string, from uint64) (uint64, error) {
	stored, err := numbered(bus.NextValue(ctx, o.hub.api(), bus.Stream, topic, from))
	if !errors.Is(err, bus.ErrNoMessage) {
		return stored.Seq, err
	}
	last, err := o.last(ctx, topic)
	if err == nil && last.Seq >= from {
		err = fmt.Errorf("the log holds message %d on a topic, and a search from message %d did not find it", last.Seq, from)
	}
	return 0, err
}

func (o oldSide) last(ctx context.Context, topic string) (bus.StreamValue, error) {
	return numbered(bus.LastValue(ctx, o.hub.api(), bus.Stream, topic, writer))
}

func numbered(stored bus.StreamValue, err error) (bus.StreamValue, error) {
	if errors.Is(err, bus.ErrBrokenHeader) {
		return stored, nil
	}
	return stored, err
}

func (o oldSide) storedAt(ctx context.Context, seq uint64) (time.Time, error) {
	read, err := bus.ReadExactValue(ctx, o.hub.api(), bus.Stream, seq)
	if !errors.Is(err, bus.ErrNoMessage) {
		stored, err := numbered(read.Value, err)
		return stored.StoredAt, err
	}
	held, err := bus.HoldsSequence(ctx, o.hub.api(), bus.Stream, seq)
	if err == nil && held {
		err = fmt.Errorf("the log holds message %d and does not return it", seq)
	}
	return time.Time{}, err
}

func handedOutBy(info *consumer) time.Time {
	switch {
	case info.Delivered.Last != nil:
		return *info.Delivered.Last
	case info.Delivered.Consumer == 0:
		return info.Created
	}
	return time.Time{}
}

func (o oldSide) holdsNewer(ctx context.Context, info *consumer, topics []string) (bool, error) {
	seen := info.Delivered.Stream
	if info.Config.OptStartSeq > 0 {
		seen = max(seen, info.Config.OptStartSeq-1)
	}
	for _, topic := range topics {
		last, err := o.last(ctx, topic)
		if err != nil {
			return false, err
		}
		if last.Seq > seen {
			return true, nil
		}
	}
	return false, nil
}

func (oldSide) CanName(sessionID string) bool {
	_, can := bus.SessionConsumerName(sessionID)
	return can
}

func (oldSide) Brings(sessionID, topic string) bool {
	return !bus.ReachesPrivateStreamSubject(sessionID, topic, nil)
}

func topicsOf(sessionID string, info *consumer, stored []string) ([]string, error) {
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

func (o oldSide) known(ctx context.Context, sessionID string) (session.KnownSession, error) {
	return readRow(ctx, o.hub, bus.KnownSessionBucket, func(ctx context.Context, kv bus.KeyValue) (session.KnownSession, error) {
		return session.ReadKnownSession(ctx, kv, sessionID)
	})
}

func (o oldSide) seenLately(ctx context.Context, sessionID string) bool {
	known, err := o.known(ctx, sessionID)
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
	return &sessionmove.Place{Seq: note.Floor, Source: native.StartSourceNote, Stay: note.Stay}, "", nil
}
