package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func (r keptRole) handedTo(holder string) uint64 {
	if r.holder == holder {
		return r.sequence
	}
	return 0
}

func (r keptRole) clearedFor(holder string) bool {
	return r.cleared.holder == holder && r.cleared.keeps == r.keeps
}

func (o *keptOrder) look(ctx context.Context, lanes KeptLaneReader, role, holder string) (ahead, passed bool, err error) {
	known := o.of(role)
	if known.clearedFor(holder) {
		return false, known.cleared.passed, nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cursor, err := lanes.ReadKeptRoleCursor(ctx, role)
	if errors.Is(err, natsgo.ErrStreamNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read the drain cursor of role %s's kept lane: %w", role, err)
	}
	after := max(cursor.Cursor.Kept, known.handedTo(holder))
	passed = after > 0
	_, searched, err := lanes.NextKeptMessage(ctx, bus.KeptRoleSubject(role), after, known.searched)
	none := errors.Is(err, natsgo.ErrMsgNotFound)
	o.update(role, func(record *keptRole) {
		record.searched = searched
		if none {
			record.cleared = clearedLane{holder: holder, keeps: known.keeps, passed: passed}
		}
	})
	if err != nil && !none {
		return false, false, fmt.Errorf("read role %s's kept lane after %d: %w", role, after, err)
	}
	return !none, passed, nil
}

func keepBehindKeptCopies(ctx context.Context, deps Deps, events []*batchEvent) {
	if deps.KeptLanes == nil {
		return
	}
	type straightSend struct {
		event *batchEvent
		dest  *destination
	}
	straight := map[string][]straightSend{}
	for _, event := range events {
		if !event.due || event.event.Type == model.ControllerFeedEventType {
			continue
		}
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			if dest.forward != nil && dest.forward.straight() && !event.delivered.has(dest.subject) {
				straight[dest.role] = append(straight[dest.role], straightSend{event: event, dest: dest})
			}
		}
	}
	order := deps.keptOrder()
	var looks sync.WaitGroup
	for role, sends := range straight {
		looks.Go(func() {
			keep, passed, err := order.look(ctx, deps.KeptLanes, role, sends[0].dest.forward.holder)
			for _, send := range sends {
				forward := send.dest.forward
				if err != nil {
					forward.heldState, forward.err = heldStateUnresolved, err
					continue
				}
				keep = keep || passed && send.event.mayBeSent && send.dest.postIntentComment != ""
				if keep {
					forward.keptFor = role
				}
			}
		})
	}
	looks.Wait()
}

func (f *roleForward) straight() bool {
	return f.service == nil && f.keptFor == "" && f.skip == "" && f.err == nil
}
