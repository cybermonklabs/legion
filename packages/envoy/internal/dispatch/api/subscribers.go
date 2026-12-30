package api

import (
	"context"
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func legacyIssueSubject(key string) core.EventSubject {
	return func(typ string) string { return contracts.LegacyDispatchIssueSubject(key, typ) }
}

func issueSubjects(project, key string) []core.EventSubject {
	subjects := []core.EventSubject{legacyIssueSubject(key)}
	if project != "" {
		subjects = append(subjects, func(typ string) string { return contracts.DispatchIssueSubject(project, key, typ) })
	}
	return subjects
}

func documentSubject(project, slug string) core.EventSubject {
	return func(typ string) string { return contracts.DispatchDocumentSubject(project, slug, typ) }
}

func (s *server) ownerSubscribers(w http.ResponseWriter, r *http.Request, own core.Owner, subjects ...core.EventSubject) ([]core.Subscriber, bool) {
	return s.OwnerSubscribers(w, r, own, func(ctx context.Context, ids []string) (map[string]bool, error) {
		visibility, err := s.agentRosterVisibility(ctx, w, ids, false)
		return visibility.seen, err
	}, subjects...)
}

func (s *server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, subscribers)
}

func (s *server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, subscribers)
}

var errNoSeenIssue = errors.New("api: an issue's subscriber removal reached its handler with no issue its caller rule held the caller to")

func (s *server) seenIssueProject(w http.ResponseWriter, r *http.Request, key string) (project string, ok bool) {
	seen, carried := r.Context().Value(core.SeenIssueKey{}).(core.SeenIssueRow)
	if !carried || seen.Key != key {
		s.WriteHandlerError(w, r, errNoSeenIssue)
		return "", false
	}
	return seen.Project, true
}

func (s *server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) removesAsPerson(w http.ResponseWriter, r *http.Request) (person, ok bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false, false
	}
	return human || caller.Credential.Holds(model.ScopePerson), true
}

func (s *server) unsubscribeIssueSession(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if !person {
		project, ok = s.seenIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	actor, ok := s.SubscriptionRemoverV1(w, r)
	if !ok {
		return
	}
	if person {
		project, ok = s.SubscriberIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	s.UnsubscribeSession(w, r, actor, core.IssueOwner(key), issueSubjects(project, key)...)
}

func (s *server) unsubscribeArtifactSession(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok {
		return
	}
	actor, ok := s.SubscriptionRemoverV1(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.UnsubscribeSession(w, r, actor, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
}
