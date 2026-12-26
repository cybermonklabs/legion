package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type pointCandidate struct {
	subject string
	source  string
	covered uint64
	minute  int64
}

type mailboxRecovery struct {
	floor    uint64
	through  uint64
	links    []listenerwire.RecoveryLink
	identity string
}

type recoveryStart struct {
	log             *slog.Logger
	partition       uint32
	restoredThrough uint64
	point           string
	oldest          uint64
	floor           uint64
	fallback        bool
	resumed         bool
	logged          bool
}

// LogStart records the selected start and every writer-added context once, after the caller has
// joined its recovered state with any live writers and before it starts replaying.
func (r *Recovery) LogStart(plans []ContextReplay) {
	start := r.start
	if start == nil || start.logged {
		return
	}
	added := append([]ContextReplay{}, plans...)
	attrs := []any{
		"partition", start.partition, "restored_through", start.restoredThrough,
		"point", start.point, "source_stream_id", r.After.StreamID, "source_start", r.After.Seq,
		"mailbox_floor", r.MailboxFloor(), "added_contexts", added,
	}
	switch {
	case start.fallback:
		attrs = append(attrs, "oldest_point", start.oldest, "floor", start.floor)
		start.log.Warn("the mailbox restore predates its recovery points; the rebuild starts at the retained source floor", attrs...)
	case start.resumed:
		start.log.Info("a resumed rebuild keeps its recorded start", attrs...)
	default:
		start.log.Info("a recovery point decides the rebuild's start", attrs...)
	}
	start.logged = true
}

func (w *CopyWriter) recoveryPoint(ctx context.Context, source listenerwire.RecoveryChain, links []listenerwire.RecoveryLink, floor uint64, decision *recoveryStart) (uint64, uint64, error) {
	identities := map[string]string{identityToken(source.Identity): source.Identity}
	for _, link := range source.Links() {
		identities[identityToken(link.From)] = link.From
		identities[identityToken(link.To)] = link.To
	}
	through := uint64(math.MaxUint64)
	var candidates []pointCandidate
	var oldest *pointCandidate
	for _, link := range links {
		through = min(through, link.RestoredThrough)
		if link.From == "" {
			continue
		}
		prefix := stateSubject(pointPrefix(w.owner.cfg.Partition, link.From))
		status, err := w.owner.h.status(ctx, stateStream, prefix+">")
		if err != nil {
			return 0, 0, fmt.Errorf("store: list the recovery points: %w: %w", ErrUndecided, err)
		}
		for subject := range status.Subjects {
			tail, ok := strings.CutPrefix(subject, prefix)
			parts := strings.Split(tail, ".")
			if !ok || len(parts) != 3 {
				return 0, 0, fmt.Errorf("store: malformed recovery point key %s", subject)
			}
			covered, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("store: recovery point %s's coverage: %w", subject, err)
			}
			minute, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("store: recovery point %s's minute: %w", subject, err)
			}
			identity, known := identities[parts[0]]
			if !known {
				continue
			}
			if _, connected := source.Map(identity, 0); !connected {
				continue
			}
			candidate := pointCandidate{subject: subject, source: identity, covered: covered, minute: minute}
			if oldest == nil || candidate.minute < oldest.minute {
				oldest = &candidate
			}
			if covered <= through {
				candidates = append(candidates, candidate)
			}
		}
	}
	slices.SortFunc(candidates, func(a, b pointCandidate) int {
		if a.minute > b.minute {
			return -1
		}
		if a.minute < b.minute {
			return 1
		}
		if a.covered > b.covered {
			return -1
		}
		if a.covered < b.covered {
			return 1
		}
		return strings.Compare(b.subject, a.subject)
	})
	for _, candidate := range candidates {
		msg, err := w.client.LastBySubject(ctx, stateStream, candidate.subject)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return 0, 0, fmt.Errorf("store: read recovery point %s: %w: %w", candidate.subject, ErrUndecided, err)
		}
		var value recoveryPoint
		if err := json.Unmarshal(msg.Data, &value); err != nil {
			return 0, 0, fmt.Errorf("store: decode recovery point %s: %w", candidate.subject, err)
		}
		start, connected := source.Map(candidate.source, value.SourceStart)
		if !connected {
			continue
		}
		mailboxFloor := candidate.covered
		if value.OpenCopyFloorSeq != 0 {
			mailboxFloor = min(mailboxFloor, value.OpenCopyFloorSeq)
		}
		decision.point = candidate.subject
		return start, mailboxFloor, nil
	}
	var oldestStart uint64
	if oldest != nil {
		msg, err := w.client.LastBySubject(ctx, stateStream, oldest.subject)
		if errors.Is(err, bus.ErrNoMessage) {
			oldest = nil
		} else if err != nil {
			return 0, 0, fmt.Errorf("store: read the oldest recovery point: %w: %w", ErrUndecided, err)
		} else {
			var value recoveryPoint
			if err := json.Unmarshal(msg.Data, &value); err != nil {
				return 0, 0, fmt.Errorf("store: decode the oldest recovery point: %w", err)
			}
			oldestStart = value.SourceStart
		}
	}
	decision.fallback, decision.oldest, decision.floor = true, oldestStart, floor
	return floor, 1, nil
}

func (w *CopyWriter) keptCopies(ctx context.Context, filter string, first, through uint64) (map[string]uint64, error) {
	var kept map[string]uint64
	fence := native.MailboxFenceSubject(uint64(w.owner.cfg.Partition))
	for next := max(first, 1); next <= through; {
		msg, err := w.client.NextBySubject(ctx, native.MailboxStream, filter, next)
		err = CountUnreadable(w.owner.h.api.Unreadable, native.MailboxStream, err)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("store: read kept mailbox copies at %d: %w: %w", next, ErrUndecided, err)
		}
		if msg.Sequence > through {
			break
		}
		if copy, ok := partitionCopy(msg, fence); ok {
			if kept == nil {
				kept = map[string]uint64{}
			}
			kept[copy.id] = copy.seq
		}
		next = msg.Sequence + 1
	}
	return kept, nil
}

// MailboxFloor is the first mailbox sequence whose kept copies the recovery reads, or zero when
// the recovery owes no mailbox walk. An open rebuild carries this floor in its checkpoint.
func (r *Recovery) MailboxFloor() uint64 {
	if r.mailbox == nil {
		return 0
	}
	return r.mailbox.floor
}

func (w *CopyWriter) walkRecovery(ctx context.Context, rec *Recovery) error {
	if rec.mailbox == nil {
		return nil
	}
	kept, err := w.keptCopies(ctx, native.SessionMailboxPrefix+">", rec.mailbox.floor, rec.mailbox.through)
	if err != nil {
		return err
	}
	rec.held = kept
	return nil
}

// ContextReplay is one context's writer range that a mailbox restore may have lost. Start is the
// first source to re-decide for this context alone; First and Through bound its kept mailbox copies.
type ContextReplay struct {
	Key            protocol.ContextKey
	Kind           listenerwire.FanoutWriterKind
	Start          protocol.Position
	First, Through uint64
}

// ContextReplays selects only writer records still open or extending past the restored mailbox
// tail under their recorded identity. It never lowers the recovery's global source start.
func (r *Recovery) ContextReplays(values map[protocol.ContextKey]listenerwire.FanoutContextState) []ContextReplay {
	if r.mailbox == nil {
		return nil
	}
	var plans []ContextReplay
	for key, value := range values {
		if value.WriterKind == "" || value.WriterStartSeq == nil || value.WriterFirstSeq == nil || value.WriterLastSeq == nil {
			continue
		}
		through, linked := r.mailbox.through, value.WriterMailboxStreamID == r.mailbox.identity
		if !linked {
			through = math.MaxUint64
			for _, link := range r.mailbox.links {
				through = min(through, link.RestoredThrough)
				if link.From == value.WriterMailboxStreamID {
					linked = true
					break
				}
			}
		}
		if !linked {
			if !value.WriterSettledAt.IsZero() {
				continue
			}
			through = 0
		} else if !value.WriterSettledAt.IsZero() && *value.WriterLastSeq <= through {
			continue
		}
		start, connected := r.Chain.Map(value.WriterStreamID, *value.WriterStartSeq)
		if !connected {
			start = 1
		}
		plans = append(plans, ContextReplay{
			Key: key, Kind: value.WriterKind, Start: protocol.Position{StreamID: r.Chain.Identity, Seq: max(start, 1)},
			First: *value.WriterFirstSeq, Through: through,
		})
	}
	slices.SortFunc(plans, func(a, b ContextReplay) int {
		if order := strings.Compare(a.Key.Session, b.Key.Session); order != 0 {
			return order
		}
		return strings.Compare(a.Key.Context, b.Key.Context)
	})
	return plans
}

// KeepContextCopies reads the kept copies of a replayed context's writer range and takes them as
// stored until ReleaseContextCopies removes them. These maps suppress duplicates; they gate no end phase.
func (w *CopyWriter) KeepContextCopies(ctx context.Context, plan ContextReplay) error {
	if plan.First == 0 || plan.Through == 0 || plan.First > plan.Through {
		return nil
	}
	mailbox, err := native.SessionMailboxSubject(plan.Key.Session, plan.Key.Context)
	if err != nil {
		return err
	}
	kept, err := w.keptCopies(ctx, mailbox, plan.First, plan.Through)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.contextHeld == nil {
		w.contextHeld = map[string]map[string]uint64{}
	}
	w.contextHeld[mailbox] = kept
	return nil
}

// ReleaseContextCopies keeps only the selected mailboxes' duplicate-suppression evidence. An arm
// calls it at global completion and after a checkpoint drops the last existing hold of a mailbox.
func (w *CopyWriter) ReleaseContextCopies(keep func(string) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for mailbox := range w.contextHeld {
		if !keep(mailbox) {
			delete(w.contextHeld, mailbox)
		}
	}
}
