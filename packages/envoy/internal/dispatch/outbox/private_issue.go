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
	if err != nil || record != nil || event.IssueKey == nil || event.ArtifactID != nil {
		return item, err
	}
	switch visibility {
	case model.ProjectPublic:
	case model.ProjectPrivate:
		if event.Project == "" {
			return contracts.Envelope{}, fmt.Errorf("private issue %s requires its stored project", *event.IssueKey)
		}
		item.Topic = contracts.PrivateSubject(event.Project, contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type))
	default:
		return contracts.Envelope{}, fmt.Errorf("issue %s requires stored project visibility, got %q", *event.IssueKey, visibility)
	}
	return item, nil
}
