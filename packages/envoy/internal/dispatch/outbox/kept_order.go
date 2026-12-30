package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/roleholder"
)

var (
	errKeptCopiesAhead   = errors.New("the role's live holder was not given every kept copy up to this one")
	errKeptLaneClaimed   = fmt.Errorf("a walk of the role's kept lane holds a claim: %w", errKeptCopiesAhead)
	errKeptCopyInProcess = fmt.Errorf("the stream is still storing another send of the copy: %w", errKeptCopiesAhead)
)

const keptLookBound = time.Second

type keptOrder struct {
	mu    sync.Mutex
	roles map[string]keptRole
}

type keptRole struct {
	holder   string
	sequence uint64
	keeps    int
	searched bus.KeptSearch
	cleared  clearedLane
	unread   bool
	refused  []string
}

type clearedLane struct {
	holder string
	keeps  int
	passed bool
}

func newKeptOrder() *keptOrder {
	return &keptOrder{roles: map[string]keptRole{}}
}

func (d Deps) keptOrder() *keptOrder {
	if d.kept == nil {
		return newKeptOrder()
	}
	return d.kept
}

func (d Deps) handovers() *keptHandovers {
	handed := newKeptHandovers()
	handed.order = d.keptOrder()
	return handed
}

func (o *keptOrder) startTurn() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.roles = map[string]keptRole{}
}

func (o *keptOrder) of(role string) keptRole {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.roles[role]
}

func (o *keptOrder) update(role string, change func(record *keptRole)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	record := o.roles[role]
	change(&record)
	o.roles[role] = record
}

func (o *keptOrder) keeping(role string) {
	o.update(role, func(record *keptRole) { record.keeps++ })
}

func (o *keptOrder) handed(role, holder string, seq uint64) {
	o.update(role, func(record *keptRole) {
		if record.holder != holder || record.sequence < seq {
			record.holder, record.sequence = holder, seq
		}
	})
}

func (o *keptOrder) firstRefusal(role, eventID string) (first bool) {
	o.update(role, func(record *keptRole) {
		if first = !slices.Contains(record.refused, eventID); first {
			record.refused = append(record.refused, eventID)
		}
	})
	return first
}

func (o *keptOrder) leaveUnread(role string, cause error) {
	o.update(role, func(record *keptRole) { record.unread = true })
	slog.Warn("dispatch outbox: a role's kept lane was not read before a forward, so the role's events go through that lane",
		"role", role, "error", cause)
}

func (r *keptRole) clear(holder string, keeps int, passed bool) {
	r.cleared, r.unread = clearedLane{holder: holder, keeps: keeps, passed: passed}, false
}

func (r keptRole) handedTo(holder string) uint64 {
	if r.holder == holder {
		return r.sequence
	}
	return 0
}

func (r keptRole) clearedFor(holder string) bool {
	return r.cleared.holder == holder && r.cleared.keeps == r.keeps
}

func (o *keptOrder) look(ctx context.Context, lanes KeptLaneReader, role, holder string) (ahead, passed bool) {
	known := o.of(role)
	if known.clearedFor(holder) {
		return false, known.cleared.passed
	}
	if known.unread {
		return true, false
	}
	read, cancel := context.WithTimeout(ctx, keptLookBound)
	defer cancel()
	cursor, err := lanes.ReadKeptRoleCursor(read, role)
	switch {
	case errors.Is(err, natsgo.ErrStreamNotFound):
		return false, false
	case errors.Is(err, bus.ErrUnreadableSubject):
		o.update(role, func(record *keptRole) { record.clear(holder, known.keeps, false) })
		slog.Warn("dispatch outbox: a role's drain cursor cannot be read, so the role's events go straight to its holder",
			"role", role, "holder", holder, "error", err)
		return false, false
	case err != nil:
		if ctx.Err() == nil {
			o.leaveUnread(role, fmt.Errorf("read the drain cursor: %w", err))
		}
		return true, false
	}
	after := max(cursor.Cursor.Kept, known.handedTo(holder))
	_, searched, err := lanes.NextKeptMessage(read, bus.KeptRoleSubject(role), after, known.searched)
	none := errors.Is(err, natsgo.ErrMsgNotFound)
	o.update(role, func(record *keptRole) {
		record.searched = searched
		if none {
			record.clear(holder, known.keeps, after > 0)
		}
	})
	if err != nil && !none && ctx.Err() == nil {
		o.leaveUnread(role, fmt.Errorf("read the lane after %d: %w", after, err))
	}
	return !none, after > 0
}

func keepBehindKeptCopies(ctx context.Context, deps Deps, events []*batchEvent) {
	if deps.KeptLanes == nil {
		return
	}
	type straightSend struct {
		event   *batchEvent
		forward *roleForward
	}
	straight := map[string][]straightSend{}
	for _, event := range events {
		if !event.due || event.event.Type == model.ControllerFeedEventType {
			continue
		}
		for _, dest := range event.destinationsOf {
			if dest.forward != nil && dest.forward.straight() && !event.delivered.has(dest.subject) {
				straight[dest.role] = append(straight[dest.role], straightSend{event: event, forward: dest.forward})
			}
		}
	}
	order := deps.keptOrder()
	var looks sync.WaitGroup
	for role, sends := range straight {
		looks.Go(func() {
			ahead, passed := order.look(ctx, deps.KeptLanes, role, sends[0].forward.holder)
			for _, send := range sends {
				if ahead || passed && send.event.mayBeSent {
					send.forward.keptFor = role
				}
			}
		})
	}
	looks.Wait()
}

func (f *roleForward) straight() bool {
	return f.service == nil && f.keptFor == "" && f.skip == "" && f.err == nil
}

func giveNextKeptCopy(ctx context.Context, left time.Duration, deps Deps, sender bus.Sender, role string, item contracts.Envelope, keptAt time.Time, order *keptOrder) (reached bool, err error) {
	reads, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	resolution, err := resolveRole(reads, deps, role)
	if err != nil {
		return false, fmt.Errorf("resolve the holder of role %s, which a copy was just kept for: %w", role, err)
	}
	resolvedAt := time.Now()
	handover := forwardOf(role, item, resolution, nil, resolvedAt)
	if !handover.straight() {
		return true, nil
	}
	holder := handover.holder
	cursor, err := deps.KeptLanes.ReadKeptRoleCursor(reads, role)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		order.update(role, func(record *keptRole) { record.clear(holder, record.keeps, false) })
	}
	if err != nil {
		return false, fmt.Errorf("read the drain cursor of role %s's kept lane: %w", role, err)
	}
	if cursor.Cursor.ClaimOutstanding(cursor.Written, time.Now) && deps.KeptLanes == nil {
		return false, errKeptLaneClaimed
	}
	known := order.of(role)
	after := max(cursor.Cursor.Kept, known.handedTo(holder))
	stored, searched, err := deps.KeptLanes.NextKeptMessage(reads, bus.KeptRoleSubject(role), after, known.searched)
	none := errors.Is(err, natsgo.ErrMsgNotFound)
	order.update(role, func(record *keptRole) {
		record.searched = searched
		if err == nil || none {
			record.unread = false
		}
	})
	switch {
	case none:
		return true, nil
	case errors.Is(err, bus.ErrUnreadableSubject):
		err := handover.giveKept(deps, sender, role, item, keptAt, order)
		return err == nil, err
	case err != nil && searched.Through != known.searched.Through && reads.Err() == nil:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read role %s's kept lane after %d: %w", role, after, err)
	}
	var kept contracts.Envelope
	decoded := json.Unmarshal(stored.Data, &kept) == nil
	reached = decoded && bus.MsgIDKey(kept) == bus.MsgIDKey(item)
	since := keptCopyStart(stored)
	switch {
	case reached:
		if keptAt.Before(since) {
			since = keptAt
		}
	case decoded && kept.Source != item.Source,
		time.Now().After(since.Add(cmp.Or(stored.Keep.For, roleholder.KeptRoleWindow))):
		order.handed(role, holder, stored.Sequence)
		return false, nil
	case !decoded || !keptByAnOutbox(role, stored, kept):
		return false, errKeptCopiesAhead
	default:
		handover = forwardOf(role, kept, resolution, nil, resolvedAt)
	}
	if handover.skip == "" {
		if err := handover.giveKept(deps, sender, role, kept, since, order); err != nil {
			return false, err
		}
	}
	order.handed(role, holder, stored.Sequence)
	return reached, nil
}

func (f *roleForward) giveKept(deps Deps, sender bus.Sender, role string, kept contracts.Envelope, since time.Time, order *keptOrder) error {
	kept.KeptAt = new(since.UnixMilli())
	err := <-f.forward(deps, sender, kept)
	if errors.Is(err, bus.ErrRefused) {
		if order.firstRefusal(role, kept.EventID) || err != nil {
			deps.countPublishFailure("refused")
			slog.Error("dispatch outbox: kept copy refused, so it is sent with its payload left out",
				"event_id", kept.EventID, "role", role, "holder", f.holder, "error", err)
		}
		err = <-f.forward(deps, sender, standInEnvelope(kept))
	}
	switch {
	case errors.Is(err, bus.ErrDuplicateInProcess):
		return errKeptCopyInProcess
	case err != nil:
		return fmt.Errorf("forward role %s's kept copy of %s to %s: %w", role, kept.EventID, f.holder, err)
	}
	return nil
}

func keptCopyStart(stored bus.StoredMessage) time.Time {
	if !stored.Keep.Since.IsZero() {
		return stored.Keep.Since
	}
	return stored.Time
}

func keptByAnOutbox(role string, stored bus.StoredMessage, kept contracts.Envelope) bool {
	attempt := bus.KeptCopyAttempt(stored.MsgID, kept.DedupeKey, role)
	return bus.ClassifyKeptCopyFor(kept, stored.Keep.For) == bus.KeptCopyOutbox &&
		stored.MsgID == bus.KeptAttemptMsgID(kept.DedupeKey, role, attempt)
}
