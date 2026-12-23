package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type destination struct {
	subject       string
	label         string
	id            string
	role          string
	dedupeKey     string
	mentionKeys   map[string]string
	settledKeys   map[string]string
	mentionStates mentionHolds
	liveMention   bool
	waiting       bool
	heldAsARow    bool
	forward       *roleForward
}

const ownerTopicKey = "owner"

func destinationKey(subject string) string {
	if strings.HasPrefix(subject, dispatchTopicPrefix) {
		return ownerTopicKey
	}
	return subject
}

func (d destination) key() string {
	if d.forward != nil && d.forward.holder != "" {
		return contracts.LegacyAgentSubject(d.forward.holder)
	}
	return destinationKey(d.subject)
}

type batchEvent struct {
	pendingEvent
	item           contracts.Envelope
	delivered      map[string]struct{}
	destinationsOf []destination
	resolveErr     error
	resolveLost    bool
	mentionPending bool
	incomplete     bool
	sends          []*chainSend
	held           []blocker
	outcome        outcome
}

type blocker struct {
	event *batchEvent
	until *time.Time
}

type sendState int

const (
	unsent sendState = iota
	reached
	refused
	failed
	lost
	held
)

type chainSend struct {
	event              *batchEvent
	dest               destination
	answer             <-chan error
	state              sendState
	err                error
	fenced, connection bool
	heldBy             *batchEvent
	after              *chainSend
	standIn            *contracts.Envelope
}

func (s *chainSend) sent() bool {
	skipped := s.dest.forward != nil && s.dest.forward.skip != ""
	return s.state != unsent && s.state != held && !s.fenced && !skipped
}

func (s *chainSend) heldByHolder() *roleForward {
	if forward := s.dest.forward; forward != nil && forward.err != nil {
		return forward
	}
	return nil
}

type chain struct {
	owner string
	sends []*chainSend
	next  int
}

func planChains(events []*batchEvent) []*chain {
	type unknownSessions struct {
		named map[string]struct{}
		by    blocker
	}
	var chains []*chain
	byOwner := map[string]map[string]*chain{}
	blocked := map[string]map[string]blocker{}
	unknown := map[string][]unknownSessions{}
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		if byOwner[event.owner] == nil {
			byOwner[event.owner] = map[string]*chain{}
			blocked[event.owner] = map[string]blocker{}
		}
		var after *chainSend
		if topic := byOwner[event.owner][ownerTopicKey]; topic != nil {
			after = topic.sends[len(topic.sends)-1]
		}
		for _, dest := range event.destinationsOf {
			if _, ok := event.delivered[dest.subject]; ok {
				continue
			}
			if dest.heldAsARow {
				continue
			}
			if dest.forward != nil && dest.forward.skip != "" {
				if event.due {
					event.sends = append(event.sends, &chainSend{event: event, dest: dest, state: reached})
				}
				continue
			}
			key := dest.key()
			if !event.due || dest.waiting {
				if _, ok := blocked[event.owner][key]; !ok {
					by := blocker{until: event.nextAttempt}
					if event.due {
						by = blocker{event: event}
					}
					blocked[event.owner][key] = by
				}
				continue
			}
			held := len(event.held)
			if by, ok := blocked[event.owner][key]; ok && by.event != event {
				event.held = append(event.held, by)
			}
			if key != ownerTopicKey {
				if by, ok := blocked[event.owner][ownerTopicKey]; ok && by.event != event {
					event.held = append(event.held, by)
				}
			}
			for _, earlier := range unknown[event.owner] {
				if _, ok := earlier.named[key]; !ok {
					event.held = append(event.held, earlier.by)
				}
			}
			if len(event.held) > held {
				continue
			}
			keyed := byOwner[event.owner][key]
			if keyed == nil {
				keyed = &chain{owner: event.owner}
				byOwner[event.owner][key] = keyed
				chains = append(chains, keyed)
			}
			send := &chainSend{event: event, dest: dest}
			if key != ownerTopicKey {
				send.after = after
			}
			keyed.sends = append(keyed.sends, send)
			event.sends = append(event.sends, send)
		}
		if event.incomplete {
			hold := unknownSessions{named: make(map[string]struct{}, len(event.destinationsOf)+len(event.delivered)), by: blocker{event: event}}
			if !event.due {
				hold.by = blocker{until: event.nextAttempt}
			}
			for _, dest := range event.destinationsOf {
				if _, ok := event.delivered[dest.subject]; ok {
					continue
				}
				hold.named[dest.key()] = struct{}{}
			}
			for subject := range event.delivered {
				hold.named[destinationKey(subject)] = struct{}{}
			}
			unknown[event.owner] = append(unknown[event.owner], hold)
		}
	}
	return chains
}

func sendChains(ctx context.Context, deps Deps, sender bus.Sender, chains []*chain, settled func(owner string)) {
	handed := newKeptHandovers()
	stopped := false
	var inflight []*chain
	var parked []*chain
	left := map[string]int{}
	for _, c := range chains {
		left[c.owner]++
	}
	finish := func(c *chain) {
		left[c.owner]--
		if left[c.owner] == 0 {
			settled(c.owner)
		}
	}
	holdRest := func(c *chain, by *batchEvent) {
		for _, rest := range c.sends[c.next:] {
			rest.state, rest.heldBy = held, by
		}
		c.next = len(c.sends)
		finish(c)
	}
	issue := func(c *chain) {
		if stopped || ctx.Err() != nil {
			finish(c)
			return
		}
		send := c.sends[c.next]
		if send.after != nil && send.after.state != reached && send.after.state != refused {
			parked = append(parked, c)
			return
		}
		routed := send.event.item
		if send.standIn != nil {
			routed = *send.standIn
		}
		routed.Topic = send.dest.subject
		if send.dest.dedupeKey != "" {
			routed.DedupeKey = send.dest.dedupeKey
		}
		switch forward := send.dest.forward; {
		case forward == nil:
			send.answer = sender.PublishAsync(routed)
		case forward.err != nil:
			send.answer = failedAnswer(forward.err)
		default:
			send.answer = forward.send(ctx, deps, sender, routed, handed)
		}
		inflight = append(inflight, c)
	}
	unpark := func() {
		taken := parked
		parked = parked[:0]
		for _, c := range taken {
			after := c.sends[c.next].after
			switch {
			case stopped || ctx.Err() != nil:
				finish(c)
			case after.state == reached, after.state == refused:
				issue(c)
			case after.state == failed:
				holdRest(c, after.event)
			case after.state == held:
				holdRest(c, after.heldBy)
			default:
				parked = append(parked, c)
			}
		}
	}
	settle := func(index int, err error) {
		defer unpark()
		c := inflight[index]
		inflight = append(inflight[:index], inflight[index+1:]...)
		send := c.sends[c.next]
		send.err = err
		send.fenced = errors.Is(err, bus.ErrWindowDeadline)
		switch {
		case err == nil:
			if send.standIn != nil {
				slog.Warn("dispatch outbox: a stand-in went out with the payload left out",
					"event_id", send.event.event.ID, "topic", send.dest.subject)
			}
			send.state = reached
		case errors.Is(err, bus.ErrRefused):
			if send.standIn != nil {
				slog.Error("dispatch outbox: the stand-in was refused too",
					"event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
				send.state = refused
				break
			}
			deps.countPublishFailure("refused")
			slog.Error("dispatch outbox: destination refused", "event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
			if stopped || ctx.Err() != nil {
				send.state = lost
				break
			}
			standIn := standInEnvelope(send.event.item)
			send.standIn = &standIn
			issue(c)
			return
		case send.fenced, errors.Is(err, bus.ErrUnavailable):
			if !send.fenced {
				deps.countPublishFailure("failed")
			}
			send.state = lost
			send.connection = errors.Is(err, bus.ErrUnavailable)
			stopped = true
		case lostToContextEnd(ctx, err):
			send.state = lost
		default:
			switch hold := send.heldByHolder(); {
			case errors.Is(err, bus.ErrPublishDenied):
				deps.countPublishFailure("denied")
			case hold != nil:
				deps.countRoleForwardHeld(hold.heldState)
			case forwardUnanswered(send.dest.forward != nil, err):
				deps.countPublishFailure("unanswered")
			default:
				deps.countPublishFailure("failed")
			}
			send.state = failed
			send.connection = errors.Is(err, bus.ErrNotAcknowledged)
		}
		c.next++
		switch {
		case send.state == failed:
			holdRest(c, send.event)
		case send.state != reached && send.state != refused:
			c.next = len(c.sends)
			finish(c)
		case c.next < len(c.sends):
			issue(c)
		default:
			finish(c)
		}
	}
	for _, c := range chains {
		issue(c)
	}
	cases := make([]reflect.SelectCase, 0, len(chains)+1)
	for len(inflight) > 0 {
		if index, err, ok := firstAnswered(inflight); ok {
			settle(index, err)
			continue
		}
		if ctx.Err() != nil {
			for len(inflight) > 0 {
				settle(0, ctx.Err())
			}
			break
		}
		cases = cases[:0]
		for _, c := range inflight {
			cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(c.sends[c.next].answer)})
		}
		cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())})
		chosen, value, _ := reflect.Select(cases)
		if chosen == len(inflight) {
			continue
		}
		var err error
		if !value.IsNil() {
			err = value.Interface().(error)
		}
		settle(chosen, err)
	}
}

func forwardUnanswered(forward bool, err error) bool {
	return forward && errors.Is(err, bus.ErrNotAcknowledged) && !errors.Is(err, bus.ErrPublishUnconfirmed)
}

func firstAnswered(inflight []*chain) (int, error, bool) {
	for index, c := range inflight {
		select {
		case err := <-c.sends[c.next].answer:
			return index, err, true
		default:
		}
	}
	return 0, nil, false
}

const standInPayloadFieldBytes = 256

var standInWholeFields = map[string]bool{
	"ask_sessions": true, "project_key": true, "artifact_slug": true, "named_targets": true,
}

func standInEnvelope(item contracts.Envelope) contracts.Envelope {
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &event) != nil || event == nil {
		event = map[string]json.RawMessage{}
	}
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(event["payload"], &payload)
	kept := make(map[string]json.RawMessage, len(payload)+1)
	for name, value := range payload {
		if len(value) <= standInPayloadFieldBytes || standInWholeFields[name] {
			kept[name] = value
		}
	}
	kept["payload_omitted"] = json.RawMessage("true")
	event["payload"], _ = json.Marshal(kept)
	encoded, _ := json.Marshal(event)
	item.Payload = string(encoded)
	return item
}
