package outbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var errCountFullPayload = errors.New("count envelope needs its original payload")

func envelopeMetadata(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	var topic string
	if record != nil {
		if !slices.Contains(model.RecordEventTypes, event.Type) {
			return contracts.Envelope{}, fmt.Errorf("a record row of type %s, which is no record type", event.Type)
		}
		topic = contracts.DispatchRecordSubject(record.project, record.key, event.Type)
		switch record.visibility {
		case model.ProjectPublic:
		case model.ProjectPrivate:
			topic = contracts.PrivateSubject(record.project, topic)
		default:
			return contracts.Envelope{}, fmt.Errorf("record %s requires stored project visibility, got %q", record.key, record.visibility)
		}
	} else if event.ArtifactID != nil {
		if event.Project == "" || slug == "" {
			return contracts.Envelope{}, fmt.Errorf("document event requires project and slug")
		}
		topic = documentTopicPrefix + event.Project + "." + slug + "." + event.Type
	} else if event.IssueKey != nil {
		topic = contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type)
	} else if event.Project != "" {
		topic = dispatchTopicPrefix + "project." + event.Project + "." + event.Type
	} else {
		return contracts.Envelope{}, fmt.Errorf("event requires an owner")
	}
	eventID := events.EnvelopeEventID(event.ID)
	item := contracts.Envelope{
		EventID: eventID, Source: "dispatch", SourceEventID: fmt.Sprint(event.ID), Topic: topic,
		DedupeKey: eventID, IssuedAt: event.CreatedAt.UnixMilli(), TraceID: eventID,
	}
	// An answered ask and an approved artifact are receipts: the event tells its reader what a
	// person decided, and there is nothing to send back. The envelope leaves the field out all
	// the same, as every other event type does, because a listener built before #2903 reads
	// expects_reply only as a string: the literal false fails its decode, and the frame is
	// acknowledged and dropped, so a Dispatch server rolled ahead of the listeners of its
	// deployment would lose every answered ask and approved artifact. What removes the
	// workaround: every listener of a deployment at or after #2903, after which these two types
	// carry contracts.ExpectsReplyNone again and say "nothing wanted back" out loud.
	if event.Actor.Kind == "session" {
		item.SourceSession = event.Actor.ID
	}
	if event.Type == "ask.answered" || event.Type == "ask.resolved" {
		item.InReplyTo = payloadString(event.Payload, "id")
	}
	if event.Type == "comment.created" || event.Type == "comment.answered" {
		if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
			item.InReplyTo = replyTo
		}
		if askID := payloadString(event.Payload, "ask_id"); askID != "" {
			item.InReplyTo = askID
		}
	}
	if event.Type == "message.created" || event.Type == "message.answered" {
		item.InReplyTo = payloadString(event.Payload, "in_reply_to")
	}
	if strings.HasPrefix(event.Type, "ask.") {
		item.Urgency = payloadString(event.Payload, "urgency")
	}
	return item, nil
}

func envelopeSummaryOwner(event model.Event, slug string) string {
	if event.ArtifactID != nil {
		return event.Project + "/" + slug
	}
	if event.IssueKey != nil {
		return *event.IssueKey
	}
	return ""
}

func countSummary(event model.Event, slug string, record *recordIssue) string {
	if record != nil {
		event.IssueKey, event.Project = &record.key, record.project
	}
	return contracts.DispatchPayloadSummary(envelopeSummaryOwner(event, slug), event.Type, "")
}

func countEnvelope(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	if _, err := event.CreatedAt.MarshalJSON(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode event: %w", err)
	}
	item, err := envelopeMetadata(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, err
	}
	item.PayloadSummary = countSummary(event, slug, record)
	if item.PayloadSummary == "" {
		return contracts.Envelope{}, errCountFullPayload
	}
	return item, nil
}
