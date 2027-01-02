package slice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Start) readLists(ctx context.Context, cfg Config, d Takeover) error {
	s.NotReadable = nil
	var err error
	s.Lists, err = d.Entries.Entries(ctx, cfg.Slice, s.Place.LogID, look.StartOf(s.Place).Seq)
	if err = s.withoutUnread(ctx, cfg, err); err != nil {
		return fmt.Errorf("slice: the list entries of slice %d: %w", cfg.Slice, err)
	}
	return nil
}

type unreadNames interface {
	error
	Unread() []string
}

func (s *Start) withoutUnread(ctx context.Context, cfg Config, err error) error {
	var unread unreadNames
	if !errors.As(err, &unread) {
		return err
	}
	slog.ErrorContext(ctx, "fanout: a slice starts without some list entries that it could not read", "slice", cfg.Slice, "sessions", len(unread.Unread()), "error", err)
	for _, session := range unread.Unread() {
		if !slices.Contains(s.NotReadable, session) {
			s.NotReadable = append(s.NotReadable, session)
		}
	}
	return nil
}

func decodeList(lists ListDecoder, m route.Message) (StoredList, error) {
	entry, err := lists.DecodeList(m.Subject, m.Header, m.Data)
	if err != nil {
		return StoredList{}, err
	}
	entry.Seq, entry.StoredAt = m.Seq, m.StoredAt
	origin, err := lists.ListOrigin(m.Subject, m.Header, m.Data)
	return StoredList{Entry: entry, Raw: m.Data, Origin: origin}, err
}

func (s *Start) lookAtRowLists(ctx context.Context, cfg Config, d Takeover, judge Look) (*native.FanoutSign, error) {
	read := readEntries{of: s}
	for session, row := range s.Rows {
		named := row.Row.List
		if named == nil || named.LogID != s.Place.LogID || named.RecordsID != cfg.RecordsID || read.holds(session, *named) {
			continue
		}
		known := knownList(*named)
		verdict, err := judge.Number(ctx, known)
		switch {
		case err != nil:
			return nil, err
		case verdict == look.Uncounted:
			return nil, ErrStoreChanged
		case verdict == look.Sign:
			slog.ErrorContext(ctx, "fanout: neither the records nor the log hold the list entry that a row names",
				"slice", cfg.Slice, "session", session, "list", named.LogSeq, "write", named.WriteID, "stored_at", named.StoredAt)
			return signAt(known, ""), nil
		case verdict == look.NoLoss:
			m, err := look.NewStreamLeader(d.Log, bus.Stream).Get(ctx, named.LogSeq)
			if err != nil {
				return nil, err
			}
			list, err := decodeList(d.Lists, m)
			if err != nil {
				return nil, err
			}
			s.Lists = append(s.Lists, list)
			if err := s.followNamed(ctx, cfg, d, list.Entry); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

func knownList(named native.FanoutListEntry) look.Known {
	return look.Known{LogID: named.LogID, Seq: named.LogSeq, StoredAt: named.StoredAt, Write: named.WriteID}
}

// followNamed reads the entries of the names to which a handover leads that Entries did not know.
func (s *Start) followNamed(ctx context.Context, cfg Config, d Takeover, entry route.ListEntry) error {
	if entry.Kind != route.EntryHandover || d.History == nil {
		return nil
	}
	behind := max(entry.Seq, look.StartOf(s.Place).Seq) + 1
	entries, err := d.History.At(ctx, entry.Session, native.FanoutBehind{LogID: s.Place.LogID, LogSeq: behind})
	if err = s.withoutUnread(ctx, cfg, err); err != nil {
		return fmt.Errorf("slice: the lists to which %s leads at message %d: %w", entry.Session, behind, err)
	}
	for _, entry := range entries {
		if !slices.ContainsFunc(s.Lists, func(list StoredList) bool { return list.Entry.Session == entry.Session }) {
			s.Lists = append(s.Lists, StoredList{Entry: entry})
		}
	}
	return nil
}

type entryName struct {
	session, write string
	seq            uint64
}

// readEntries finds an entry in the lists of a start by its name, also one that the start reads later.
type readEntries struct {
	of    *Start
	named map[entryName]bool
	lists int
}

func (r *readEntries) holds(session string, entry native.FanoutListEntry) bool {
	if r.named == nil {
		r.named = make(map[entryName]bool, len(r.of.Lists))
	}
	for ; r.lists < len(r.of.Lists); r.lists++ {
		list := r.of.Lists[r.lists]
		r.named[entryName{session: list.Entry.Session, write: list.Entry.WriteID, seq: list.ownSeq()}] = true
	}
	return r.named[entryName{session: session, write: entry.WriteID, seq: entry.LogSeq}]
}

func (c *core) tellNotReadable(sessions []string) {
	for _, name := range sessions {
		s := c.sessions[name]
		if s == nil || len(s.lists) == 0 {
			slog.ErrorContext(c.ctx, "fanout: a session with an unreadable list has no entry by whose rights it can be told", "slice", c.cfg.Slice, "session", name)
			continue
		}
		list, ok := s.listAt(c.applied)
		if !ok {
			list = s.lists[0]
		}
		gap := native.FanoutGap{Reason: native.FanoutGapChainNotReadable, Since: c.sincePlace()}
		if o := c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: c.applied + 1}, nil); o != nil {
			o.byID = true
			s.open = append(s.open, o)
			c.send(s)
		}
	}
}
