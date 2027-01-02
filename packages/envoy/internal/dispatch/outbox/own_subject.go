package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ownSubjectWait = 5 * time.Second

var errOwnSubjectUnasked = errors.New("a project is private, and this outbox cannot ask what the subject of an issue or a project is told")

func (e *batchEvent) owesOwnSubject() bool {
	return e.anyPrivate && e.record == nil && e.event.ArtifactID == nil && e.event.Project != "" && !e.delivered.has(e.item.Topic) &&
		slices.ContainsFunc(e.destinationsOf, func(dest destination) bool { return dest.subject == e.item.Topic })
}

func tellOwnSubjects(ctx context.Context, deps Deps, events []*batchEvent) {
	events = slices.DeleteFunc(slices.Clone(events), func(event *batchEvent) bool { return !event.owesOwnSubject() })
	if len(events) == 0 {
		return
	}
	told, unread := ownSubjectEvents(ctx, deps, events)
	for _, event := range events {
		shown, tells := told[event.event.ID]
		failure := unread[event.event.ID]
		kept := event.destinationsOf[:0]
		for _, dest := range event.destinationsOf {
			if dest.subject == event.item.Topic {
				if failure == nil && !tells {
					continue
				}
				dest.envelope, dest.unjudged = ownSubjectEnvelope(event, shown, failure)
			}
			kept = append(kept, dest)
		}
		event.destinationsOf = kept
	}
}

func ownSubjectEvents(ctx context.Context, deps Deps, events []*batchEvent) (told map[int64]model.Event, unread map[int64]error) {
	read := deps.OwnSubjectEvents
	if read == nil {
		read = func(context.Context, []model.Event) (map[int64]model.Event, error) { return nil, errOwnSubjectUnasked }
	}
	asked, unread := make([]model.Event, 0, len(events)), map[int64]error{}
	for _, event := range events {
		cut, err := event.asAgentsGetIt()
		if err != nil {
			unread[event.event.ID] = err
			continue
		}
		asked = append(asked, cut)
	}
	ctx, cancel := context.WithTimeout(ctx, ownSubjectWait)
	defer cancel()
	told, failed := readTogetherOrAlone(ctx, read, asked)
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

func readTogetherOrAlone(ctx context.Context, read func(context.Context, []model.Event) (map[int64]model.Event, error),
	events []model.Event,
) (told map[int64]model.Event, unread map[int64]error) {
	told, err := read(ctx, events)
	switch {
	case err == nil:
		return told, nil
	case len(events) == 1:
		return nil, map[int64]error{events[0].ID: err}
	}
	told, unread = map[int64]model.Event{}, map[int64]error{}
	for _, event := range events {
		one, failed := readTogetherOrAlone(ctx, read, []model.Event{event})
		maps.Copy(told, one)
		maps.Copy(unread, failed)
	}
	return told, unread
}

func ownSubjectEnvelope(event *batchEvent, shown model.Event, unread error) (*contracts.Envelope, error) {
	if unread != nil {
		return nil, fmt.Errorf("read what the event's own subject is told: %w", unread)
	}
	if stored, encoded := shown.Payload.(json.RawMessage); encoded {
		shown.Payload, _ = decodeStoredPayload(shown.Type, stored)
	}
	item, err := envelope(shown, event.slug, nil)
	if err == nil {
		err = item.Validate()
	}
	if err != nil {
		return nil, fmt.Errorf("build the message on the event's own subject: %w", err)
	}
	return &item, nil
}
