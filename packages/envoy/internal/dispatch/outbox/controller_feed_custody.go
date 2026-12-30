package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const controllerFeedCheckInterval = 5 * time.Minute

const controllerFeedCheckBatch = 16

type controllerFeedLane interface {
	ReadControllerFeedReceipt(context.Context, bus.ControllerFeedID) (bus.ControllerFeedReceipt, time.Time, error)
	FirstStoredMessageSince(context.Context, string, time.Time) (bus.StoredMessage, error)
	NextStoredMessage(context.Context, string, uint64) (bus.StoredMessage, error)
	TakeoverRecords(context.Context, string) ([]bus.StoredTakeoverRecord, error)
}

type controllerFeedPlacement struct {
	holder string
	at     time.Time
}

func controllerFeedPlacementOf(event *batchEvent) *controllerFeedPlacement {
	if event.event.Type != model.ControllerFeedEventType {
		return nil
	}
	for _, send := range event.sends {
		if forward := send.dest.forward; send.state == reached && forward != nil && forward.keptFor == "" &&
			(forward.service != nil || forward.holder != "") {
			placement := controllerFeedPlacementFor(event.event, forward)
			return &placement
		}
	}
	return nil
}

func controllerFeedPlacementFor(event model.Event, forward *roleForward) controllerFeedPlacement {
	if forward.service == nil {
		return controllerFeedPlacement{holder: forward.holder, at: forward.resolvedAt}
	}
	placement := controllerFeedPlacement{at: event.CreatedAt.Truncate(time.Millisecond)}
	if answer := forward.service.answered.Load(); answer != nil && answer.Outcome == rolesend.Delivered && native.ValidSubjectToken(answer.Holder) {
		placement.holder = answer.Holder
	}
	return placement
}

func observeAcceptedControllerFeeds(ctx context.Context, deps Deps, items []*batchEvent) {
	lane, ok := deps.Publisher.(controllerFeedLane)
	if !ok {
		return
	}
	for _, item := range items {
		if !item.due || item.event.Type != model.ControllerFeedEventType || item.resolveErr != nil || item.failure != nil {
			continue
		}
		role := contracts.ControllerRoleToken(strings.ToLower(item.event.Project))
		carried := item.item
		carried.Topic = contracts.RoleTopicPrefix + role
		read, cancel := context.WithTimeout(ctx, probeTimeout)
		accepted, err := bus.AcceptedControllerFeed(read, lane, bus.ControllerFeedReceiptIDs(carried))
		cancel()
		switch {
		case errors.Is(err, nats.ErrStreamNotFound):
			return
		case err != nil:
			for i := range item.destinationsOf {
				destination := &item.destinationsOf[i]
				if destination.role == role {
					destination.forward = &roleForward{
						err: fmt.Errorf("read controller feed receipt: %w", err), heldState: heldStateUnresolved,
					}
				}
			}
		case !accepted.IsZero():
			if item.delivered == nil {
				item.delivered = make(recordedSet)
			}
			item.delivered[recordedKey(contracts.RoleTopicPrefix+role)] = struct{}{}
		}
	}
}

func acceptedControllerFeedForExpiry(ctx context.Context, deps Deps, eventID int64, item contracts.Envelope) (bool, error) {
	read, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var settled bool
	if err := deps.Store.Pool.QueryRow(read, `
		select exists (select 1 from outbox_controller_feeds where event_id = $1 and accepted_at is not null)
	`, eventID).Scan(&settled); err != nil || settled {
		return settled, err
	}
	lane, ok := deps.Publisher.(controllerFeedLane)
	if !ok {
		return false, nil
	}
	ids := bus.ControllerFeedReceiptIDs(item)
	if len(ids) == 0 {
		return false, fmt.Errorf("invalid controller feed %d in expiry replay", eventID)
	}
	accepted, err := bus.AcceptedControllerFeed(read, lane, ids)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return false, nil
	}
	return !accepted.IsZero(), err
}

type controllerFeedDebt struct {
	id        bus.ControllerFeedID
	placement controllerFeedPlacement
}

func (o *Outbox) passControllerFeedCustody(ctx context.Context, hold fence) bool {
	lane, ok := o.deps.Publisher.(controllerFeedLane)
	if !ok {
		return false
	}
	rows, err := o.deps.Store.Pool.Query(ctx, `
		select f.event_id, f.project_key, f.holder_session, f.sent_since, e.created_at
		from outbox_controller_feeds f
		join events e on e.id = f.event_id
		where f.accepted_at is null and f.check_at <= now()
		order by f.check_at, f.event_id
		limit $1
	`, controllerFeedCheckBatch)
	if err != nil {
		o.deps.log().Warn("dispatch outbox: read controller feed custody", "error", err)
		return false
	}
	var debts []controllerFeedDebt
	for rows.Next() {
		var debt controllerFeedDebt
		var project string
		var createdAt time.Time
		if err := rows.Scan(&debt.id.EventID, &project, &debt.placement.holder, &debt.placement.at, &createdAt); err != nil {
			rows.Close()
			o.deps.log().Warn("dispatch outbox: read controller feed custody", "error", err)
			return false
		}
		debt.id.Role = contracts.ControllerRoleToken(strings.ToLower(project))
		debt.id.IssuedAt = createdAt.UnixMilli()
		debts = append(debts, debt)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		o.deps.log().Warn("dispatch outbox: finish reading controller feed custody", "error", err)
		return false
	}
	for _, debt := range debts {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false
		}
		read, cancel := context.WithTimeout(ctx, probeTimeout)
		placement, accepted, err := o.checkControllerFeedDebt(read, hold, lane, debt)
		cancel()
		if err != nil {
			if errors.Is(err, nats.ErrStreamNotFound) {
				return false
			}
			o.deps.log().Warn("dispatch outbox: check controller feed custody", "event_id", debt.id.EventID, "role", debt.id.Role, "error", err)
		}
		var taken *time.Time
		if !accepted.IsZero() {
			taken = &accepted
		}
		if _, err := o.deps.Store.Pool.Exec(ctx, `
			update outbox_controller_feeds
			set holder_session = $2, sent_since = $3, accepted_at = $4, check_at = now() + $5::interval
			where event_id = $1 and accepted_at is null and exists (
				select 1 from duty_holds where name = $6 and holder = $7 and expires_at > now()
			)
		`, debt.id.EventID, placement.holder, placement.at, taken, controllerFeedCheckInterval, publisherHold, o.instance); err != nil {
			o.deps.log().Warn("dispatch outbox: record controller feed custody", "event_id", debt.id.EventID, "error", err)
			return false
		}
	}
	return len(debts) == controllerFeedCheckBatch
}

func (o *Outbox) checkControllerFeedDebt(ctx context.Context, hold fence, lane controllerFeedLane, debt controllerFeedDebt) (controllerFeedPlacement, time.Time, error) {
	previous := debt.placement
	events, err := readEvents(ctx, o.deps.Store.Pool, []int64{debt.id.EventID})
	if err != nil || len(events) == 0 {
		return previous, time.Time{}, err
	}
	event := events[0]
	item, err := envelope(event.event, event.slug, nil)
	if err != nil {
		return previous, time.Time{}, err
	}
	item.Topic = contracts.RoleTopic(debt.id.Role)
	ids := bus.ControllerFeedReceiptIDs(item)
	if len(ids) == 0 || ids[0].IssuedAt != debt.id.IssuedAt {
		return previous, time.Time{}, fmt.Errorf("invalid committed controller feed %d", debt.id.EventID)
	}
	accepted, err := bus.AcceptedControllerFeed(ctx, lane, ids)
	if err != nil || !accepted.IsZero() {
		return previous, accepted, err
	}
	resolution, err := resolveRole(ctx, o.deps, debt.id.Role)
	resolvedAt := o.deps.now()
	if err != nil || resolution.Holder == "" {
		return previous, time.Time{}, err
	}
	currentCopy, err := retainedControllerFeed(ctx, lane, ids, event.project(), resolution.Holder, previous.at)
	if err != nil || currentCopy {
		return previous, time.Time{}, err
	}
	if resolution.Holder != previous.holder {
		original, err := retainedControllerFeed(ctx, lane, ids, event.project(), previous.holder, previous.at)
		if err != nil {
			return previous, time.Time{}, err
		}
		if original {
			records, err := lane.TakeoverRecords(ctx, debt.id.Role)
			if err != nil {
				return previous, time.Time{}, err
			}
			for _, record := range records {
				if record.Record.Previous == previous.holder && !record.Record.Finished &&
					record.Record.ClaimedAt >= previous.at.UnixMilli() {
					return previous, time.Time{}, nil
				}
			}
		}
	}
	deps := o.deps
	deps.holdDeadline = hold.Deadline
	event.item = item
	forward := eventRoleForward(deps, event, debt.id.Role, roleResolution{resolution: resolution, at: resolvedAt})
	if forward.err != nil || forward.skip != "" {
		return previous, time.Time{}, nil
	}
	accepted, err = bus.AcceptedControllerFeed(ctx, lane, ids)
	if err != nil || !accepted.IsZero() {
		return previous, accepted, err
	}
	sender := deps.Publisher.WindowUntil(hold.Deadline)
	err = awaitAnswer(ctx, forward.send(ctx, deps, sender, item, nil))
	if _, final := endedForGood(err); errors.Is(err, bus.ErrRefused) && !final {
		manifest, feed, manifestErr := contracts.DispatchControllerFeedManifest(item)
		if manifestErr != nil {
			return previous, time.Time{}, manifestErr
		}
		if feed {
			err = awaitAnswer(ctx, forward.send(ctx, deps, sender, manifest, nil))
		}
	}
	if err != nil {
		return previous, time.Time{}, err
	}
	placement := controllerFeedPlacementFor(event.event, forward)
	if placement.holder == "" {
		return previous, time.Time{}, nil
	}
	return placement, time.Time{}, nil
}

func retainedControllerFeed(ctx context.Context, lane controllerFeedLane, ids []bus.ControllerFeedID, project, holder string, since time.Time) (bool, error) {
	if holder == "" {
		return false, nil
	}
	agent := contracts.LegacyAgentSubject(holder)
	placed, _ := subjectnames.SessionCopyForm(true).Place(project, holder)
	found, err := retainedControllerFeedOn(ctx, lane, ids, agent, since)
	if found || agent == placed.Subject {
		return found, err
	}
	other, otherErr := retainedControllerFeedOn(ctx, lane, ids, placed.Subject, since)
	if other {
		return true, nil
	}
	return false, errors.Join(err, otherErr)
}

func retainedControllerFeedOn(ctx context.Context, lane controllerFeedLane, ids []bus.ControllerFeedID, subject string, since time.Time) (bool, error) {
	message, err := lane.FirstStoredMessageSince(ctx, subject, since)
	for err == nil {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil {
			if found, valid := bus.ControllerFeedOf(item); valid && slices.Contains(ids, found) {
				return true, nil
			}
		}
		message, err = lane.NextStoredMessage(ctx, subject, message.Sequence+1)
	}
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	return false, err
}
