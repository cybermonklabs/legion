package search

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/relatedsearches"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const relatedExcludeLimit = 50

func (s *Server) postRelated(w http.ResponseWriter, r *http.Request) {
	var request relatedsearches.RelatedCheckInput
	if err := core.DecodeJSON(r, &request); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		core.CapExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	project := r.PathValue("key")
	if !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("key", project))
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	suggestions, err := s.related(r.Context(), viewer, project, request, true, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, suggestions)
}

func (s *Server) related(
	ctx context.Context, viewer model.Viewer, project string, request relatedsearches.RelatedCheckInput, question, trees bool,
) (displaymodel.Suggestions, error) {
	if !slices.Contains(viewer.Sees, project) {
		return displaymodel.Suggestions{}, core.ErrProjectNotFound()
	}
	request.ExcludeIssue = strings.TrimSpace(request.ExcludeIssue)
	if request.ExcludeIssue != "" {
		if err := s.requireProjectIssue(ctx, project, request.ExcludeIssue); err != nil {
			return displaymodel.Suggestions{}, err
		}
	}
	excluded := make([]string, 0, len(request.ExcludeIssues))
	for _, key := range request.ExcludeIssues {
		if key = strings.TrimSpace(key); key != "" {
			excluded = append(excluded, key)
		}
	}
	if err := s.requireProjectIssues(ctx, project, excluded); err != nil {
		return displaymodel.Suggestions{}, err
	}
	return searchkit.Of(s.Server).RelatedCheck(ctx, searchkit.RelatedInput{
		Project:       project,
		Text:          request.CheckText(),
		Title:         request.Title,
		ExcludeIssue:  request.ExcludeIssue,
		ExcludeIssues: excluded,
		KeywordsOnly:  request.KeywordsOnly,
		Question:      question,
		Trees:         trees,
		Viewer:        fixedRelatedViewer(viewer),
	}), nil
}

func (s *Server) requireProjectIssue(ctx context.Context, project, key string) error {
	if !text.IsIssueKey(key) {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue %q is not an issue key", key)
	}
	stop := core.AuthTimeOf(ctx).Span()
	issueProject, err := issues.ProjectOf(ctx, s.Deps.Store.Pool, key)
	stop()
	if errors.Is(err, pgx.ErrNoRows) || err == nil && issueProject != project && !core.ProjectSeen(ctx)(issueProject) {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue issue %s not found", key)
	}
	if err != nil {
		return err
	}
	if issueProject != project {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue %s is not an issue of project %s", key, project)
	}
	return nil
}

func (s *Server) requireProjectIssues(ctx context.Context, project string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > relatedExcludeLimit {
		return core.Errorf(apicode.ExcludeIssueInput,
			"exclude_issues takes at most %d issues; %d were sent", relatedExcludeLimit, len(keys))
	}
	for _, key := range keys {
		if !text.IsIssueKey(key) {
			return core.Errorf(apicode.ExcludeIssueInput, "exclude_issues %q is not an issue key", key)
		}
	}
	var missing []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(array_agg(k.key order by k.ordinality), '{}')
		  from unnest($1::text[]) with ordinality k(key, ordinality)
		 where not exists (select 1 from issues i where i.key = k.key and i.project_key = $2)
	`, keys, project).Scan(&missing); err != nil {
		return err
	}
	if len(missing) > 0 {
		return core.Errorf(apicode.ExcludeIssueInput,
			"exclude_issues %s is not an issue of project %s", missing[0], project)
	}
	return nil
}
