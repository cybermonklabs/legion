package outbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func asPublished(event model.Event) (published model.Event, asksUnfollow bool) {
	if event.Type != "subscription.remove_requested" {
		return event, false
	}
	if request, err := model.SubscriptionRemoveRequested.Payload(event); err == nil && request.Pending {
		return event, false
	}
	event.Type = "subscription.removed"
	return event, true
}

func ownerSubjects(event model.Event, item contracts.Envelope) []string {
	if event.Type == model.ControllerFeedEventType || event.Type == model.CheckInChanged {
		return nil
	}
	if event.Type == model.RoleUndeliveredEventType && undeliveredEventType(event) == model.ControllerFeedEventType {
		return nil
	}
	return []string{item.Topic}
}

func undeliveredEventType(event model.Event) string {
	switch undelivered := model.DecodedEventPayload(event).(type) {
	case model.RoleUndeliveredEventPayload:
		return undelivered.EventType
	case model.UndecodedEventPayload:
		return model.StoredPayloadString(undelivered, "event_type")
	default:
		return ""
	}
}

// unpublishedFields are the members of a stored event that no copy holds. A strategic priority belongs to no project, so a copy, which
// names its receivers by the event's project, could show one to a limited member. Who wants an issue's priorities reads the issue.
var unpublishedFields = slices.Concat(contracts.StoredOnlyFields(), contracts.StrategicPriorityFields(), []string{"thread_logins"})

func withoutUnpublished(fields map[string]json.RawMessage) (kept map[string]json.RawMessage, changed bool) {
	for _, name := range unpublishedFields {
		if _, held := fields[name]; !held {
			continue
		}
		if !changed {
			kept, changed = maps.Clone(fields), true
		}
		delete(kept, name)
	}
	return kept, changed
}

func topicPayload(payload any) (any, error) {
	raw, encoded := payload.(json.RawMessage)
	if stored, ok := payload.(interface{ StoredJSON() json.RawMessage }); ok {
		raw, encoded = stored.StoredJSON(), true
	}
	if !encoded {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if kept, changed := withoutUnpublished(fields); changed {
		return kept, nil
	}
	return payload, nil
}

func envelope(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	return envelopeSaying(events.Quiet(event), event, slug, record)
}

func envelopeSaying(quiet bool, event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	carried := event
	if record != nil {
		carried.IssueKey, carried.Project = &record.key, record.project
	}
	summary := payloadSummary(carried, slug)
	var err error
	carried.Payload, err = topicPayload(event.Payload)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode the topic event payload: %w", err)
	}
	payload, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: carried, Quiet: quiet})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode event: %w", err)
	}
	item, err := envelopeMetadata(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, err
	}
	item.PayloadSummary, item.Payload = summary, string(payload)
	return item, nil
}

// deliveryRankCutoverSummary names the one rule in the human-readable summary of each envelope
// the outbox publishes for a delivery-rank cutover event (payloadSummary).
const deliveryRankCutoverSummary = "delivery rank: one board order across projects"

func payloadSummary(event model.Event, slug string) string {
	if event.Type == model.ControllerFeedEventType {
		feed, err := model.ControllerFeed.Payload(event)
		if err != nil {
			return contracts.DispatchPayloadSummary(event.Project, event.Type, "")
		}
		first, _, _ := strings.Cut(feed.Text, "\n")
		if first == "" {
			return contracts.DispatchPayloadSummary(event.Project, event.Type+":", "")
		}
		return contracts.DispatchPayloadSummary(event.Project, event.Type, first)
	}
	detail := ""
	_, undecoded := event.Payload.(model.UndecodedEventPayload)
	switch {
	case event.Type == "project.updated" && event.Actor.SameAs(model.DeliveryRankCutoverActor):
		// The delivery-rank cutover's event carries the project row as every project.updated does,
		// so its summary names the rule that changed.
		detail = deliveryRankCutoverSummary
	case undecoded:
	case event.Type == "ask.answered":
		// The answer, not the question: it is the first thing the asker should read.
		if ask, _ := model.AskOf(event); ask.Answer != nil {
			detail = text.HeadRunes(ask.Answer.Line(), 120)
		}
	case event.Type == "subscription.removed", event.Type == "ask.follower_added", event.Type == "ask.follower_removed",
		event.Type == "thread.follower_added", event.Type == "thread.follower_removed":
		detail = followerSession(event)
	case event.Type == model.CheckInChanged:
		if change, err := model.CheckInChangedEvent.Payload(event); err == nil {
			detail = change.Change
		}
	case event.Type == "issue.claimed", event.Type == "issue.released":
		// "claimed", "takeover", "forced", "released", or "closed": why the holder changed.
		change, _ := claimChangeOf(event)
		detail = change.Reason
	case event.Type == "handoff.recorded":
		// The phase and version, never a body: the event carries none.
		if handoff, err := model.HandoffRecorded.Payload(event); err == nil {
			detail = fmt.Sprintf("%s version %d", handoff.Phase, handoff.Version)
		}
	case event.Type == "step.recorded":
		if step, err := model.StepRecorded.Payload(event); err == nil {
			detail = stepSummary(step)
		}
	case event.Type == "plan.recorded":
		// The run the plan is of and its source, with the owner's version where it has one.
		if plan, err := model.PlanRecorded.Payload(event); err == nil {
			detail = fmt.Sprintf("generation %d %s", plan.Generation, plan.Source)
			if plan.Version != nil {
				detail += fmt.Sprintf(" version %d", *plan.Version)
			}
		}
	case strings.HasPrefix(event.Type, "ask."):
		ask, _ := model.AskOf(event)
		detail = text.HeadRunes(ask.Question, 120)
	case event.Type == "message.created", event.Type == "message.answered",
		event.Type == "message.edited", event.Type == "message.deleted":
		message, _ := messageOf(event)
		detail = message.Body
	case strings.HasPrefix(event.Type, "comment."), strings.HasPrefix(event.Type, "suggestion."):
		comment, _ := commentOf(event)
		detail = comment.Body
	}
	return contracts.DispatchPayloadSummary(envelopeSummaryOwner(event, slug), event.Type, detail)
}

// stepSummary is what a step.recorded's summary says of the run: its role and place, or its kind
// for a retro or a merge, which no plan places, and what this write moved of it: its start, or its
// result with the step a failed or stopped run returned its task to. The names changed carries are
// workflowstore's attributes, which this package may not import;
// TestAStepSummaryReadsChangedAsTheStoreNamesIt holds them to it.
func stepSummary(step model.StepRecordedEventPayload) string {
	run := fmt.Sprintf("%s step %d", step.Role, step.Step)
	if step.Kind != "step" {
		run = step.Kind
	}
	switch {
	case slices.Contains(step.Changed, "result"):
		run += " " + step.Result
		if step.ReturnedTo != nil {
			run += fmt.Sprintf(", back to step %d", *step.ReturnedTo)
		}
	case slices.Contains(step.Changed, "started_at"):
		run += " started"
	}
	return run
}

func carriesMentionIntents(event model.Event) bool {
	comment, _ := commentOf(event)
	return (event.Type == "comment.created" || event.Type == "comment.edited") && len(comment.Mentions) > 0
}

func lostAnswersOf(intents []eventIntent) []string {
	var lost []string
	for _, one := range intents {
		if one.answerLost {
			lost = append(lost, one.intent.ID)
		}
	}
	return lost
}

func mayCarryIntents(event model.Event) bool {
	_, undecoded := event.Payload.(model.UndecodedEventPayload)
	return undecoded || carriesMentionIntents(event)
}

func intentCommentOf(intents []eventIntent) string {
	for _, one := range intents {
		if one.intent.PostKind == model.IntentPostComment {
			return one.intent.PostID
		}
	}
	return ""
}

func intentTargetsOf(intents []eventIntent) []string {
	var targets []string
	for _, one := range intents {
		if !slices.Contains(targets, one.intent.Target) {
			targets = append(targets, one.intent.Target)
		}
	}
	return targets
}

func commentOf(event model.Event) (model.CommentEventPayload, bool) {
	comment, ok := model.DecodedEventPayload(event).(model.CommentEventPayload)
	return comment, ok
}

func messageOf(event model.Event) (model.MessageEventPayload, bool) {
	message, ok := model.DecodedEventPayload(event).(model.MessageEventPayload)
	return message, ok
}

func issueOf(event model.Event) (model.IssueEventPayload, bool) {
	issue, ok := model.DecodedEventPayload(event).(model.IssueEventPayload)
	return issue, ok
}

func claimChangeOf(event model.Event) (model.IssueClaimEventPayload, bool) {
	change, ok := model.DecodedEventPayload(event).(model.IssueClaimEventPayload)
	return change, ok
}

func followerSession(event model.Event) string {
	switch payload := model.DecodedEventPayload(event).(type) {
	case model.AskFollowerEventPayload:
		return payload.SessionID
	case model.SubscriptionRemovedEventPayload:
		return payload.SessionID
	case model.ThreadFollowerEventPayload:
		return payload.SessionID
	default:
		return ""
	}
}

func textOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
