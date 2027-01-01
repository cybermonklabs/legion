package slice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (s *Start) readLists(ctx context.Context, cfg Config, d Takeover) error {
	s.NotReadable = nil
	var err error
	s.Lists, err = d.Entries.Entries(ctx, cfg.Slice, s.Place.LogID, lookStart(s.Place).Seq)
	if err = s.withoutUnread(ctx, cfg, err); err != nil {
		return fmt.Errorf("slice: the list entries of slice %d: %w", cfg.Slice, err)
	}
	return nil
}

func (s *Start) withoutUnread(ctx context.Context, cfg Config, err error) error {
	var unread interface {
		error
		Unread() []string
	}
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
	for session, row := range s.Rows {
		named := row.Row.List
		if named == nil || named.LogID != s.Place.LogID || named.RecordsID != cfg.RecordsID || s.reads(session, *named) {
			continue
		}
		known := look.Known{LogID: named.LogID, Seq: named.LogSeq, StoredAt: named.StoredAt}
		verdict, err := judge.Number(ctx, known)
		switch {
		case err != nil:
			return nil, err
		case verdict == look.Uncounted:
			return nil, ErrStoreChanged
		case verdict == look.Sign:
			slog.ErrorContext(ctx, "fanout: neither the records nor the log hold the list entry that a row names",
				"slice", cfg.Slice, "session", session, "list", named.LogSeq, "write", named.WriteID, "stored_at", named.StoredAt)
			return signOfList(known, named.WriteID), nil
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
		}
	}
	return nil, nil
}

func (s *Start) reads(session string, named native.FanoutListEntry) bool {
	return slices.ContainsFunc(s.Lists, func(list StoredList) bool {
		return list.Entry.Session == session && list.Entry.Seq == named.LogSeq && list.Entry.WriteID == named.WriteID
	})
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

func (c *core) chainChanged(listed string, m route.Message) {
	if c.d.ListChanged == nil {
		return
	}
	if c.owns(listed) {
		c.d.ListChanged(listed)
	}
	if end, ok := c.route.End(listed, m.StoredAt); ok && end != listed && c.owns(end) {
		c.d.ListChanged(end)
	}
}
