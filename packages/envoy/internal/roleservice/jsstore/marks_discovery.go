package jsstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	errMarksChanged  = errors.New("jsstore: the marks bucket changed during discovery")
	errMarksReplaced = fmt.Errorf("%w: its history was replaced or rolled back", errMarksChanged)
)

// MarkObservation names a session whose mark a qualified read must judge, and the least position
// that read must reflect. A walk above a checkpoint gives the sequence of the session's own mark
// record. A listing gives no record's sequence, so a whole scan gives the last sequence of the
// accepted listing that showed the session, which says nothing about when its keys were written.
type MarkObservation struct {
	Session  string
	Observed native.MarkPosition
}

// MarkDiscovery is one complete discovery: each session once, in session order, and the checkpoint
// above which the next discovery finds every later mark record. It schedules reads and is no
// evidence of a mark, of its end or of its absence. Through is zero where the stream has held no
// record, and a discovery from it scans the whole bucket again.
type MarkDiscovery struct {
	Through  native.MarkPosition
	Sessions []MarkObservation
}

type marksDiscovered struct {
	history marksLeaderHistory
	stale   native.MarkPosition
}

// Discover names the sessions whose marks changed after the checkpoint after, which is zero or the
// Through of the last discovery whose sessions the caller scheduled in full. It walks each retained
// mark record above after through the leader's tail at its start, so a rewrite of a listed key is
// found. A zero after, another stream identity and a tail below after scan the whole bucket
// instead: the held sessions and then the marked ones, with Through at the held listing's tail.
//
// The reader remembers the history of its last complete discovery and the last checkpoint it could
// not walk from. So a stream replaced under the same identity, or rolled back, is scanned whole
// too, and is scanned again until the caller passes another checkpoint. Where the new tail equals
// the old checkpoint, that lasts until the tail moves. A new reader remembers nothing, so its first
// after must be zero to find what an earlier reader's checkpoint hides.
//
// It writes nothing and creates no consumer. A bucket that changes under a discovery is read again
// from the start, at most three times in all. Any failure answers ErrMarksUnavailable and no
// result, and an after that lacks its identity or its sequence is refused before any request. A
// walk takes one request a record, and ctx bounds the whole discovery, at bus.RequestTimeout where
// it has no deadline.
func (r *MarksReader) Discover(ctx context.Context, after native.MarkPosition) (MarkDiscovery, error) {
	if (after.StreamID == "") != (after.Seq == 0) {
		return MarkDiscovery{}, errors.New("jsstore: a discovery checkpoint requires both its stream identity and its sequence")
	}
	ctx, done, err := r.connection.begin(ctx)
	if err != nil {
		return MarkDiscovery{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
	}
	defer done()
	var failed error
	for range marksReadTries {
		discovery, history, err := r.discover(ctx, after)
		if err == nil {
			err = r.connection.active(ctx)
		}
		if err == nil {
			r.mu.Lock()
			r.discovered.history = history
			r.mu.Unlock()
			return discovery, nil
		}
		failed = err
		if !errors.Is(err, errMarksChanged) {
			break
		}
		if errors.Is(err, errMarksReplaced) {
			r.disown(after)
		}
	}
	return MarkDiscovery{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, failed)
}

func (r *MarksReader) discover(ctx context.Context, after native.MarkPosition) (MarkDiscovery, marksLeaderHistory, error) {
	r.mu.Lock()
	known := r.discovered
	r.mu.Unlock()
	if after.Seq != 0 && after != known.stale {
		opening, err := r.leaderHistory(ctx)
		if err != nil {
			return MarkDiscovery{}, marksLeaderHistory{}, err
		}
		if after.StreamID == opening.marksID && after.Seq <= opening.last &&
			(known.history.created.IsZero() || opening.follows(known.history)) {
			return r.walkMarks(ctx, after.Seq, opening)
		}
		r.disown(after)
	}
	return r.scanSessions(ctx)
}

func (r *MarksReader) disown(checkpoint native.MarkPosition) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.discovered.stale = checkpoint
}

func (r *MarksReader) scanSessions(ctx context.Context) (MarkDiscovery, marksLeaderHistory, error) {
	held, observed, err := r.listSessions(ctx, native.HeldKeyPrefix)
	if err != nil {
		return MarkDiscovery{}, marksLeaderHistory{}, err
	}
	marked, markedSessions, err := r.listSessions(ctx, native.MarkRecordKeyPrefix)
	if err != nil {
		return MarkDiscovery{}, marksLeaderHistory{}, err
	}
	if !marked.follows(held) {
		return MarkDiscovery{}, marksLeaderHistory{}, errMarksReplaced
	}
	maps.Copy(observed, markedSessions)
	return held.discovery(observed), marked, nil
}

func (r *MarksReader) listSessions(ctx context.Context, prefix string) (marksLeaderHistory, map[string]uint64, error) {
	filter := r.marks.subject(prefix + "*")
	observed := make(map[string]uint64)
	var opening marksLeaderHistory
	total := 0
	for {
		offset := len(observed)
		page, err := r.connection.info(ctx, r.marks.stream, filter, offset)
		if err != nil {
			return marksLeaderHistory{}, nil, err
		}
		if page.State.Messages == nil {
			return marksLeaderHistory{}, nil, errors.New("jsstore: marks leader omitted its message count")
		}
		history := marksLeaderHistory{
			marksID: page.Config.Metadata[bus.StreamIDMetadataKey], created: page.Created,
			last: page.State.LastSeq, messages: *page.State.Messages,
		}
		if offset == 0 {
			opening, total = history, page.Total
		}
		if err := opening.unchangedBy(history); err != nil {
			return marksLeaderHistory{}, nil, err
		}
		listed := len(page.State.Subjects)
		if page.Total != total || (total > 0 && page.Offset != offset) || listed > total-offset || (listed == 0 && offset != total) {
			return marksLeaderHistory{}, nil, fmt.Errorf("%w: a page of %s holds %d of %d subjects from %d", errMarksChanged, filter, listed, page.Total, offset)
		}
		for subject, count := range page.State.Subjects {
			sid, err := r.sessionOf(subject, prefix)
			if err != nil {
				return marksLeaderHistory{}, nil, err
			}
			if count == 0 {
				return marksLeaderHistory{}, nil, fmt.Errorf("jsstore: the marks leader lists %s with no message", subject)
			}
			observed[sid] = opening.last
		}
		if len(observed) != offset+listed {
			return marksLeaderHistory{}, nil, fmt.Errorf("%w: two pages of %s repeat a subject", errMarksChanged, filter)
		}
		if len(observed) == total {
			break
		}
	}
	closing, err := r.leaderHistory(ctx)
	if err != nil {
		return marksLeaderHistory{}, nil, err
	}
	if err := opening.unchangedBy(closing); err != nil {
		return marksLeaderHistory{}, nil, err
	}
	return opening, observed, nil
}

func (r *MarksReader) walkMarks(ctx context.Context, after uint64, opening marksLeaderHistory) (MarkDiscovery, marksLeaderHistory, error) {
	observed := make(map[string]uint64)
	reached := after
	if after < opening.last {
		filter := r.marks.subject(native.MarkRecordKeyPrefix + "*")
		tail, err := r.lastMark(ctx, filter)
		if err != nil {
			return MarkDiscovery{}, marksLeaderHistory{}, err
		}
		for reached < min(tail, opening.last) {
			sid, sequence, err := r.markRecord(ctx, getRequest{Sequence: reached + 1, Next: filter})
			if errors.Is(err, rolelease.ErrNotFound) {
				return MarkDiscovery{}, marksLeaderHistory{}, fmt.Errorf("%w: %w: no mark answers above %d, below the last at %d", errMarksChanged, rolelease.ErrUnreadableSubject, reached, tail)
			}
			if err != nil {
				return MarkDiscovery{}, marksLeaderHistory{}, err
			}
			if sequence <= reached {
				return MarkDiscovery{}, marksLeaderHistory{}, fmt.Errorf("jsstore: the marks leader answered %d for a mark above %d", sequence, reached)
			}
			reached = sequence
			if sequence <= opening.last {
				observed[sid] = sequence
			}
		}
	}
	closing, err := r.leaderHistory(ctx)
	if err != nil {
		return MarkDiscovery{}, marksLeaderHistory{}, err
	}
	if !closing.follows(opening) {
		return MarkDiscovery{}, marksLeaderHistory{}, errMarksReplaced
	}
	if closing.last < reached || closing.messages < opening.messages ||
		closing.messages-opening.messages > closing.last-opening.last {
		return MarkDiscovery{}, marksLeaderHistory{}, opening.changedTo(closing)
	}
	return opening.discovery(observed), closing, nil
}

func (r *MarksReader) lastMark(ctx context.Context, filter string) (uint64, error) {
	_, sequence, err := r.markRecord(ctx, getRequest{Last: filter})
	if !errors.Is(err, rolelease.ErrNotFound) {
		return sequence, err
	}
	page, err := r.connection.info(ctx, r.marks.stream, filter, 0)
	if err != nil {
		return 0, err
	}
	if page.Total != 0 || len(page.State.Subjects) != 0 {
		return 0, fmt.Errorf("%w: %w: the leader lists %d marks and reads none", errMarksChanged, rolelease.ErrUnreadableSubject, page.Total)
	}
	return 0, nil
}

func (r *MarksReader) markRecord(ctx context.Context, req getRequest) (string, uint64, error) {
	msg, err := r.connection.get(ctx, r.marks.stream, req)
	if err != nil {
		return "", 0, err
	}
	sid, err := r.sessionOf(msg.Subject, native.MarkRecordKeyPrefix)
	return sid, msg.Sequence, err
}

func (r *MarksReader) sessionOf(subject, prefix string) (string, error) {
	sid, ok := strings.CutPrefix(subject, r.marks.subject(prefix))
	if !ok || !native.ValidNativeSessionID(sid) {
		return "", fmt.Errorf("jsstore: the marks leader answered %q, which is no session's %s key", subject, prefix)
	}
	return sid, nil
}

func (h marksLeaderHistory) follows(prior marksLeaderHistory) bool {
	return h.marksID == prior.marksID && h.created.Equal(prior.created) && h.last >= prior.last
}

func (h marksLeaderHistory) unchangedBy(next marksLeaderHistory) error {
	if !next.follows(h) {
		return errMarksReplaced
	}
	if h.last != next.last || h.messages != next.messages {
		return h.changedTo(next)
	}
	return nil
}

func (h marksLeaderHistory) changedTo(next marksLeaderHistory) error {
	return fmt.Errorf("%w: from %d messages through %d to %d through %d", errMarksChanged, h.messages, h.last, next.messages, next.last)
}

func (h marksLeaderHistory) discovery(observed map[string]uint64) MarkDiscovery {
	var found MarkDiscovery
	if h.last != 0 {
		found.Through = native.MarkPosition{StreamID: h.marksID, Seq: h.last}
	}
	found.Sessions = slices.Grow(found.Sessions, len(observed))
	for _, sid := range slices.Sorted(maps.Keys(observed)) {
		found.Sessions = append(found.Sessions, MarkObservation{
			Session: sid, Observed: native.MarkPosition{StreamID: h.marksID, Seq: observed[sid]},
		})
	}
	return found
}
