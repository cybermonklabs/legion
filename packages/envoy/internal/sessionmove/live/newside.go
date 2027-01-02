package live

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// NewSide is what the servers hold of a session's native path, each read at the leader, and the read service's call.
// The log is h's. The stores of the native path and the read service are newServers', which is h where the native
// path has no servers of its own.
func (h *Hub) NewSide(newServers *Hub) sessionmove.NewSide {
	return newSide{hub: h, newServers: newServers, places: stores.NewPlaces()}
}

type newSide struct {
	hub, newServers *Hub
	places          *stores.Places
}

type lookSum struct{ sum signkey.Sum }

func (s *lookSum) Add(message sessionmove.LogMessage) {
	s.sum = s.sum.With(message.Seq, message.StoredAt.UnixNano())
}

func (s *lookSum) String() string { return s.sum.String() }

func (n newSide) NewLookSum() sessionmove.LookSum { return new(lookSum) }

func readStores[T any](ctx context.Context, n newSide, read func(ctx context.Context, s *stores.Store) (T, error)) (T, error) {
	return asked(ctx, n.hub, "", func(ctx context.Context) (T, error) {
		return asked(ctx, n.newServers, "", func(ctx context.Context) (T, error) {
			var value T
			s, err := stores.New(stores.Conns{Log: n.hub.conn, Native: n.newServers.conn}, n.places, stores.Tool, &bus.LeaderAsks{})
			if err == nil {
				value, err = read(ctx, s)
			}
			if errors.Is(err, bus.ErrPublishDenied) {
				err = fmt.Errorf("%w: %v", sessionmove.ErrDenied, err)
			}
			return value, err
		})
	})
}

func (n newSide) Log(ctx context.Context) (sessionmove.LogState, error) {
	identity, err := readStores(ctx, n, func(ctx context.Context, s *stores.Store) (stores.Identity, error) {
		return s.ReadLogIdentity(ctx)
	})
	switch {
	case errors.As(err, new(unreachedError)), errors.Is(err, sessionmove.ErrDenied), errors.Is(err, stores.ErrLossUnread), errors.Is(err, stores.ErrRecoveryNotSettled):
		log, unread := bus.ReadStreamInfo(ctx, n.hub.api(), bus.Stream)
		if unread != nil {
			return sessionmove.LogState{}, unread
		}
		return sessionmove.LogState{ID: log.ID, First: log.State.FirstSeq, FirstAt: log.State.FirstTime, Unread: err}, nil
	case err != nil:
		return sessionmove.LogState{}, err
	}
	before, through, known := identity.Previous()
	if !known {
		before = identity.Loss.Before
	}
	return sessionmove.LogState{
		ID: identity.Name, Before: before, Through: through, Since: identity.Drawn, First: identity.Info.State.FirstSeq, FirstAt: identity.Info.State.FirstTime,
	}, nil
}

func (n newSide) Entries(ctx context.Context, sessionID string) (sessionmove.ListEntries, error) {
	log, err := n.Log(ctx)
	if err != nil {
		return sessionmove.ListEntries{}, err
	}
	subject := native.SessionListPrefix + sessionID
	last, err := numbered(bus.LastValue(ctx, n.hub.api(), bus.Stream, subject, writer))
	if err != nil {
		return sessionmove.ListEntries{}, err
	}
	entries := sessionmove.ListEntries{LogID: log.ID}
	for from := uint64(1); from <= last.Seq; {
		stored, err := bus.NextValue(ctx, n.hub.api(), bus.Stream, subject, from)
		if err != nil {
			return sessionmove.ListEntries{}, fmt.Errorf("read the session's list: %w", err)
		}
		entry, err := listEntry(stored)
		if err != nil {
			return sessionmove.ListEntries{}, fmt.Errorf("read entry %d of the session's list: %w", stored.Seq, err)
		}
		entries.Each, from = append(entries.Each, entry), stored.Seq+1
	}
	now, err := n.Log(ctx)
	if err == nil && now.ID != log.ID {
		err = errors.New("the log lost its end or was replaced while the session's list was read")
	}
	return entries, err
}

func listEntry(stored bus.StreamValue) (sessionmove.ListEntry, error) {
	header, err := nats.DecodeHeadersMsg(stored.Header)
	if err != nil {
		return sessionmove.ListEntry{}, err
	}
	entry, err := listentry.Decode(header, stored.Data)
	return sessionmove.ListEntry{LogMessage: sessionmove.LogMessage{Seq: stored.Seq, StoredAt: stored.StoredAt}, Entry: entry}, err
}

func (n newSide) Places(ctx context.Context, sessionID string) (sessionmove.Places, error) {
	places := sessionmove.Places{Own: topology.FanoutSliceOf(sessionID)}
	for slice := range native.FanoutSlices {
		place, err := readStores(ctx, n, func(ctx context.Context, s *stores.Store) (sessionmove.SlicePlace, error) {
			reading, place, err := s.ReadFanoutPlace(ctx, slice)
			if err == nil && reading.Value.Data == nil {
				err = errors.New("the slice has stored no place")
			}
			if err != nil {
				return sessionmove.SlicePlace{}, fmt.Errorf("read the place of fan-out's slice %d: %w", slice, err)
			}
			return n.slicePlace(place, reading.Value.StoredAt), nil
		})
		if err != nil {
			return sessionmove.Places{}, err
		}
		places.Each = append(places.Each, place)
	}
	return places, nil
}

func (n newSide) slicePlace(stored native.FanoutPlace, at time.Time) sessionmove.SlicePlace {
	place := sessionmove.SlicePlace{
		LogID: stored.LogID, Seq: stored.LogSeq, At: nanoseconds(stored.LogAt),
		LookSeq: stored.LookSeq, LookAt: nanoseconds(stored.LookAt), LookSum: stored.LookSum, StoredAt: at,
	}
	if place.LookSum == "" {
		place.LookSeq, place.LookAt, place.LookSum = place.Seq, place.At, n.NewLookSum().String()
	}
	return place
}

func nanoseconds(at int64) time.Time {
	if at == 0 {
		return time.Time{}
	}
	return time.Unix(0, at).UTC()
}

func (n newSide) Mark(ctx context.Context, sessionID string) (*sessionmove.Mark, error) {
	return readStores(ctx, n, func(ctx context.Context, s *stores.Store) (*sessionmove.Mark, error) {
		reading, behind, err := s.ReadFanoutBehind(ctx, sessionID)
		if err != nil || reading.Value.Data == nil {
			return nil, err
		}
		mark := &sessionmove.Mark{LogID: behind.LogID, Seq: behind.LogSeq, Stay: behind.Change}
		if behind.OwesSince > 0 {
			mark.OwesSince = time.UnixMilli(int64(behind.OwesSince)).UTC()
		}
		if behind.NewSession != nil {
			mark.NewSessionAt = reading.Value.StoredAt
		}
		return mark, nil
	})
}

func (n newSide) Newest(ctx context.Context, sessionID string) (*sessionmove.NewestCopy, error) {
	return readStores(ctx, n, func(ctx context.Context, s *stores.Store) (*sessionmove.NewestCopy, error) {
		_, row, err := s.ReadFanoutRow(ctx, sessionID)
		if err != nil || row.Copy == 0 {
			return nil, err
		}
		return &sessionmove.NewestCopy{MailboxID: row.MailboxID, Copy: row.Copy, LogID: row.LogID, Stay: row.Change}, nil
	})
}

func (n newSide) Session(ctx context.Context, sessionID string) (*sessionmove.SessionRecord, error) {
	return readStores(ctx, n, func(ctx context.Context, s *stores.Store) (*sessionmove.SessionRecord, error) {
		at, record, err := s.ReadSession(ctx, sessionID)
		if err != nil || at.Value.Data == nil {
			return nil, err
		}
		_, replaced, err := s.ReadReplaced(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		return &sessionmove.SessionRecord{
			MailboxID: record.MailboxID, Place: record.Place.Seq, LogID: cmp.Or(record.Place.LogID, record.LogID), LogSeq: record.Place.LogSeq,
			LostOf: record.MoveLost, ReplacedNone: len(record.Unfinished) == 0 && len(replaced.Sessions) == 0 && replaced.LeftOut == 0,
		}, nil
	})
}

func (n newSide) NextMessage(ctx context.Context, after uint64) (*sessionmove.LogMessage, error) {
	stored, err := numbered(bus.NextValue(ctx, n.hub.api(), bus.Stream, ">", after+1))
	if errors.Is(err, bus.ErrNoMessage) {
		log, err := bus.ReadStreamInfo(ctx, n.hub.api(), bus.Stream)
		if err == nil && log.State.Msgs > 0 && log.State.LastSeq > after {
			err = fmt.Errorf("the log ends at message %d, and a search from message %d did not find one", log.State.LastSeq, after+1)
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return &sessionmove.LogMessage{Seq: stored.Seq, StoredAt: stored.StoredAt}, nil
}

func (n newSide) NextDirect(ctx context.Context, sessionID string, after uint64) (*sessionmove.LogMessage, error) {
	var next *sessionmove.LogMessage
	for _, filters := range route.DirectNames(sessionID) {
		for _, filter := range filters {
			subjects, err := bus.ListSubjects(ctx, n.hub.api(), bus.Stream, filter)
			if err != nil {
				return nil, err
			}
			for _, subject := range subjects {
				stored, err := numbered(bus.NextValue(ctx, n.hub.api(), bus.Stream, subject, after+1))
				switch {
				case errors.Is(err, bus.ErrNoMessage):
				case err != nil:
					return nil, err
				case next == nil || stored.Seq < next.Seq:
					next = &sessionmove.LogMessage{Seq: stored.Seq, StoredAt: stored.StoredAt}
				}
			}
		}
	}
	return next, nil
}

func (n newSide) Subagents(ctx context.Context, sessionID string, after uint64) ([]string, error) {
	subjects, err := bus.ListSubjects(ctx, n.hub.api(), bus.Stream, contracts.AgentTopicPrefix+">")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, subject := range subjects {
		if owner, is := contracts.TaskSubagentTopicOwner(subject); !is || owner != sessionID {
			continue
		}
		last, err := numbered(bus.LastValue(ctx, n.hub.api(), bus.Stream, subject, writer))
		if err != nil {
			return nil, err
		}
		if last.Seq > after {
			names = append(names, subject[strings.LastIndexByte(subject, '.')+1:])
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
