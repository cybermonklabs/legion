package outbox

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func scopedEnvelope(event model.Event, slug string, record *recordIssue, visibility string) (contracts.Envelope, error) {
	return scopeEnvelope(event, slug, record, visibility, envelope)
}

func scopedCountEnvelope(event model.Event, slug string, record *recordIssue, visibility string) (contracts.Envelope, error) {
	return scopeEnvelope(event, slug, record, visibility, countEnvelope)
}

func scopeEnvelope(event model.Event, slug string, record *recordIssue, visibility string,
	build func(model.Event, string, *recordIssue) (contracts.Envelope, error)) (contracts.Envelope, error) {
	if event.Type == contracts.TaskDependencyChangedEvent {
		return taskReconciliationEnvelope(event, visibility)
	}
	item, err := build(event, slug, record)
	if err != nil || record != nil {
		return item, err
	}
	canonical, owner := item.Topic, "project "+event.Project
	ofIssue := event.IssueKey != nil && event.ArtifactID == nil
	if ofIssue {
		canonical, owner = contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type), "issue "+*event.IssueKey
	}
	switch {
	case visibility == model.ProjectPublic, visibility == "" && !ofIssue:
	case visibility == model.ProjectPrivate:
		if event.Project == "" {
			return contracts.Envelope{}, fmt.Errorf("private %s requires its stored project", owner)
		}
		item.Topic = contracts.PrivateSubject(event.Project, canonical)
	default:
		return contracts.Envelope{}, fmt.Errorf("%s requires stored project visibility, got %q", owner, visibility)
	}
	return item, nil
}
