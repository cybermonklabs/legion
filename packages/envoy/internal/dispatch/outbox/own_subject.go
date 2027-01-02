package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	ownSubjectTogether   = 2 * time.Second
	ownSubjectAlone      = time.Second
	ownSubjectLastOfPass = 4 * time.Second
)

var (
	errOwnSubjectUnasked = errors.New("a project is private, and this outbox cannot ask what the subject of an issue or a project is told")
	errOwnSubjectBehind  = errors.New("what an earlier event of the same issue or project tells could not be read")
	errOwnSubjectLater   = errors.New("the reads of this pass took all their time")
)

func (e *batchEvent) owesOwnSubject() bool {
	return e.anyPrivate && e.record == nil && e.event.ArtifactID == nil && e.event.Project != "" && !e.delivered.has(e.item.Topic) &&
		slices.ContainsFunc(e.destinationsOf, func(dest destination) bool { return dest.subject == e.item.Topic })
}

func tellOwnSubjects(ctx context.Context, deps Deps, events []*batchEvent) {
	var asked []*batchEvent
	for _, event := range events {
		switch {
		case !event.owesOwnSubject():
		case event.due:
			asked = append(asked, event)
		case event.owesNoTopic:
			event.leaveOutOwnSubject()
		}
	}
	if len(asked) == 0 {
		return
	}
	told, unread := ownSubjectEvents(ctx, deps, asked)
	for _, event := range asked {
		shown, tells := told[event.event.ID]
		failure := unread[event.event.ID]
		if failure == nil && !tells {
			event.leaveOutOwnSubject()
			continue
		}
		for index := range event.destinationsOf {
			if dest := &event.destinationsOf[index]; dest.subject == event.item.Topic {
				dest.envelope, dest.unjudged = ownSubjectEnvelope(event, shown, failure)
			}
		}
	}
}

func (e *batchEvent) leaveOutOwnSubject() {
	e.destinationsOf = slices.DeleteFunc(e.destinationsOf, func(dest destination) bool { return dest.subject == e.item.Topic })
}

type ownSubjectRead func(context.Context, []model.Event) (map[int64]model.Event, error)

type ownSubjectAsk struct {
	owner    string
	attempts int
	event    model.Event
}

func ownSubjectEvents(ctx context.Context, deps Deps, events []*batchEvent) (told map[int64]model.Event, unread map[int64]error) {
	read := ownSubjectRead(deps.OwnSubjectEvents)
	if read == nil {
		read = func(context.Context, []model.Event) (map[int64]model.Event, error) { return nil, errOwnSubjectUnasked }
	}
	asks, unread := make([]ownSubjectAsk, 0, len(events)), map[int64]error{}
	for _, event := range events {
		cut, err := event.asAgentsGetIt()
		if err != nil {
			unread[event.event.ID] = err
			continue
		}
		asks = append(asks, ownSubjectAsk{event.owner, event.attempts, cut})
	}
	told, failed := read.togetherOrAlone(ctx, asks)
	maps.Copy(unread, failed)
	return told, unread
}

func (e *batchEvent) asAgentsGetIt() (model.Event, error) {
	var text struct {
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(e.item.Payload), &text); err != nil {
		return model.Event{}, fmt.Errorf("read the message that agents get of the event: %w", err)
	}
	event := e.event
	event.Actor, event.Payload = text.Actor, text.Payload
	return event, nil
}

func (read ownSubjectRead) within(ctx context.Context, limit time.Duration, asks ...ownSubjectAsk) (map[int64]model.Event, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	events := make([]model.Event, 0, len(asks))
	for _, ask := range asks {
		events = append(events, ask.event)
	}
	return read(ctx, events)
}

func (read ownSubjectRead) togetherOrAlone(ctx context.Context, asks []ownSubjectAsk) (told map[int64]model.Event, unread map[int64]error) {
	last := time.Now().Add(ownSubjectLastOfPass)
	told, err := read.within(ctx, ownSubjectTogether, asks...)
	switch {
	case err == nil:
		return told, nil
	case len(asks) == 1:
		return nil, map[int64]error{asks[0].event.ID: err}
	}
	told, unread = map[int64]model.Event{}, map[int64]error{}
	stopped := map[string]bool{}
	for _, ask := range inTurns(asks) {
		switch {
		case stopped[ask.owner]:
			unread[ask.event.ID] = errOwnSubjectBehind
			continue
		case !time.Now().Before(last):
			unread[ask.event.ID] = errOwnSubjectLater
			continue
		}
		one, err := read.within(ctx, ownSubjectAlone, ask)
		if err != nil {
			unread[ask.event.ID], stopped[ask.owner] = err, true
			continue
		}
		maps.Copy(told, one)
	}
	return told, unread
}

func inTurns(asks []ownSubjectAsk) []ownSubjectAsk {
	turns := make(map[int64]int, len(asks))
	of := map[string]int{}
	for _, ask := range asks {
		turns[ask.event.ID] = of[ask.owner]
		of[ask.owner]++
	}
	return slices.SortedStableFunc(slices.Values(asks), func(a, b ownSubjectAsk) int {
		return cmp.Or(cmp.Compare(turns[a.event.ID], turns[b.event.ID]), cmp.Compare(a.attempts, b.attempts))
	})
}

func ownSubjectEnvelope(event *batchEvent, shown model.Event, unread error) (*contracts.Envelope, error) {
	if unread != nil {
		return nil, fmt.Errorf("read what the event's own subject is told: %w", unread)
	}
	if stored, encoded := shown.Payload.(json.RawMessage); encoded {
		shown.Payload, _ = decodeStoredPayload(shown.Type, stored)
	}
	item, err := envelopeSaying(events.Quiet(event.event), shown, event.slug, nil)
	if err == nil {
		err = item.Validate()
	}
	if err != nil {
		return nil, fmt.Errorf("build the message on the event's own subject: %w", err)
	}
	return &item, nil
}
