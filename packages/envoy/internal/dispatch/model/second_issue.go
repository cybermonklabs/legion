package model

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SecondIssue is the key of the issue that an event tells its owner of, and whether it tells of one: a
// child, or the issue that recorded a result for a check of the owner. An event of a step or a plan
// names its owner there. An event that does not decode may tell of one, so it does, with the key that its
// stored JSON holds.
func SecondIssue(event Event) (key string, told bool) {
	switch payload := DecodedEventPayload(event).(type) {
	case ChildEventPayload:
		return payload.ChildKey, true
	case ChildStatusEventPayload:
		return payload.ChildKey, true
	case CheckResultEventPayload:
		return payload.Issue, true
	case CheckResultRetractedEventPayload:
		return payload.Issue, true
	case CheckStateChangedEventPayload:
		return payload.Issue, true
	case StepRecordedEventPayload:
		return payload.Issue, true
	case PlanRecordedEventPayload:
		return payload.Issue, true
	case UndecodedEventPayload:
		members := StoredPayloadMembers(payload)
		for _, field := range []string{contracts.DispatchChildKeyField, "issue"} {
			if value, has := members[field]; has {
				_ = json.Unmarshal(value, &key)
				break
			}
		}
		return key, true
	default:
		return "", false
	}
}
