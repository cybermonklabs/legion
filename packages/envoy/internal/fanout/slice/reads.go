package slice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var errNumberLost = errors.New("slice: the log no longer holds the message that an entry names")

type readMessage struct {
	look.Known
	m      *route.Message
	digest string
	write  string
	gapAt  int64
}

func (r readMessage) sign() *native.FanoutSign {
	known := r.Known
	known.StoredAt = cmp.Or(known.StoredAt, r.gapAt)
	if r.write != "" {
		return signOfList(known, r.write)
	}
	return signAt(known, cmp.Or(r.digest, digestOf(known, r.m)))
}

type reads struct {
	lead look.Leadership
	from uint64
	of   map[look.Known]readMessage
}

func newReads(from uint64, compared []readMessage) *reads {
	r := &reads{from: from, of: make(map[look.Known]readMessage)}
	for _, m := range compared {
		r.add(m)
	}
	return r
}

func (r *reads) add(m readMessage) {
	if m.Seq < r.from || m.Seq == 0 || m.StoredAt == 0 {
		return
	}
	if known, stands := r.of[m.Known]; !stands || known.m == nil && known.digest == "" {
		r.of[m.Known] = m
	}
}

func (r *reads) now() *reads { return &reads{lead: r.lead, from: r.from, of: maps.Clone(r.of)} }

func (r *reads) newest() uint64 {
	newest := r.from
	for known := range r.of {
		newest = max(newest, known.Seq)
	}
	return newest
}

func (r *reads) due(lead look.Lead) []look.Known {
	from := r.from
	if lead.Leadership == r.lead && !lead.Young {
		from = r.newest()
	}
	var due []look.Known
	for known := range r.of {
		if known.Seq >= from {
			due = append(due, known)
		}
	}
	return due
}

func (r *reads) foundRight(lead look.Lead, seen *reads) {
	if lead.Young {
		return
	}
	r.lead, r.from = lead.Leadership, seen.newest()
	maps.DeleteFunc(r.of, func(known look.Known, _ readMessage) bool { return known.Seq < r.from })
}

// readSoFar returns every number that the slice has received until now. A look must ask after the log's leader
// has told its age: a message that arrives between an earlier question and that answer can still come from the
// leader before, and no later look would compare it.
func (c *core) readSoFar(ctx context.Context) *reads {
	answer := make(chan *reads, 1)
	c.r.queue.put(func() { answer <- c.reads.now() })
	select {
	case read := <-answer:
		return read
	case <-ctx.Done():
		return newReads(0, nil)
	}
}

func namedBy(r copywrite.Result, body []byte, logID string) []readMessage {
	if r.Header.LogID != logID {
		return nil
	}
	named := readMessage{Known: look.Known{LogID: logID, Seq: r.Header.LogSeq, StoredAt: r.Header.LogTime}}
	if r.Header.Kind == native.SessionLiveGap {
		named.Seq, named.StoredAt = r.Gap.LogSeq, r.Gap.LogTime
	} else if text, err := native.DecodeCopyBody(r.Header.Kind, body); err == nil {
		named.digest = text.PublicationDigest
	}
	if named.Seq == 0 || named.StoredAt == 0 {
		return nil
	}
	return []readMessage{named}
}

func knownOf(named []readMessage) []look.Known {
	known := make([]look.Known, len(named))
	for i, m := range named {
		known[i] = m.Known
	}
	return known
}

func signOf(found look.Known, named []readMessage) *native.FanoutSign {
	return named[slices.IndexFunc(named, func(m readMessage) bool { return m.Known == found })].sign()
}

func (c *core) compareNamed(ctx context.Context, named []readMessage) error {
	if len(named) == 0 {
		return nil
	}
	found, err := c.d.Look.Compare(ctx, func(look.Lead) []look.Known { return knownOf(named) })
	switch {
	case err != nil:
		return err
	case found.Verdict == look.Uncounted:
		c.r.queue.put(func() { c.stop(ErrStoreChanged) })
		return ErrStoreChanged
	case found.Verdict == look.Sign:
		c.r.queue.put(func() { c.noteLoss(*signOf(found.Known, named)) })
		return errNumberLost
	}
	c.r.queue.put(func() {
		for _, m := range named {
			c.reads.add(m)
		}
	})
	return nil
}

type lateCopy struct {
	entry storedEntry
	held  *copyWork
}

func (c *core) compareLate(s *session) {
	late := s.late[0]
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		err := c.compareNamed(ctx, late.entry.named)
		c.r.queue.put(func() {
			if err != nil {
				slog.WarnContext(c.ctx, "fanout: a former owner's copy is not compared with the log yet, so it has no row", "slice", c.cfg.Slice,
					"session", s.name, "copy", late.entry.Answer.Seq, "error", err)
				c.later(func() { c.compareLate(s) })
				return
			}
			s.late = s.late[1:]
			c.takeFound(s, late.entry)
			c.front.cannotLand(late.held)
			if len(s.late) > 0 {
				c.compareLate(s)
			}
		})
	}()
}
