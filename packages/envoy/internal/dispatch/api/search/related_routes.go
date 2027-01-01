package search

import (
	"errors"

	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const relatedExcludeLimit = 50

func (s *Server) getRelated(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	keywordsOnly, present, valid := apiform.QueryBool(query, "keywords_only", false, true)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "keywords_only must be true or false")
		return
	}
	request := RelatedRequest{
		Title:         query.Get("title"),
		Text:          query.Get("text"),
		ExcludeIssue:  query.Get("exclude_issue"),
		ExcludeIssues: query["exclude_issues"],
		KeywordsOnly:  keywordsOnly,
	}
	if length := text.Units16(request.CheckText()); length > contracts.SearchQueryMax {
		tooLong := apiform.CapExceeded("title and text", length, contracts.SearchQueryMax)
		core.WriteError(w, r, tooLong.Code, tooLong.Message+"; send a longer text with POST")
		return
	}
	s.answerRelated(w, r, request, false)
}

func (s *Server) postRelated(w http.ResponseWriter, r *http.Request) {
	var request RelatedRequest
	if err := core.DecodeJSON(r, &request); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		core.CapExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, true)
}

func (s *Server) answerRelated(w http.ResponseWriter, r *http.Request, request RelatedRequest, question bool) {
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
	if !slices.Contains(viewer.Sees, project) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	request.ExcludeIssue = strings.TrimSpace(request.ExcludeIssue)
	if request.ExcludeIssue != "" {
		if err := s.requireProjectIssue(r, project, request.ExcludeIssue); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	excluded := make([]string, 0, len(request.ExcludeIssues))
	for _, key := range request.ExcludeIssues {
		if key = strings.TrimSpace(key); key != "" {
			excluded = append(excluded, key)
		}
	}
	if err := s.requireProjectIssues(r, project, excluded); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	suggestions := searchkit.Of(s.Server).RelatedCheck(r.Context(), searchkit.RelatedInput{
		Project:       project,
		Text:          request.CheckText(),
		Title:         request.Title,
		ExcludeIssue:  request.ExcludeIssue,
		ExcludeIssues: excluded,
		KeywordsOnly:  request.KeywordsOnly,
		Question:      question,
		Trees:         texttrees.Wanted(r),
		Viewer:        fixedRelatedViewer(viewer),
	})
	routing.WriteJSON(w, http.StatusOK, suggestions)
}

func (s *Server) requireProjectIssue(r *http.Request, project, key string) error {
	if !text.IsIssueKey(key) {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue %q is not an issue key", key)
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	issueProject, err := issues.ProjectOf(r.Context(), s.Deps.Store.Pool, key)
	stop()
	if errors.Is(err, pgx.ErrNoRows) || err == nil && issueProject != project && !core.ProjectSeen(r.Context())(issueProject) {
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

func (s *Server) requireProjectIssues(r *http.Request, project string, keys []string) error {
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
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `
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

type RelatedRequest struct {
	Title         string   `json:"title"`
	Text          string   `json:"text"`
	ExcludeIssue  string   `json:"exclude_issue"`
	ExcludeIssues []string `json:"exclude_issues"`
	KeywordsOnly  bool     `json:"keywords_only"`
}

func (request RelatedRequest) CheckText() string {
	title, text := strings.TrimSpace(request.Title), strings.TrimSpace(request.Text)
	if title == "" || text == "" {
		return title + text
	}
	return title + "\n" + text
}
