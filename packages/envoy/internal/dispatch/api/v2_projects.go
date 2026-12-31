package api

import (
	"context"

	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	apiMoveChecks "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func projectSourcesRefusal(ctx context.Context, q core.Queryer, key string) error {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from architecture_sources where project_key = $1)`, key).Scan(&held); err != nil {
		return fmt.Errorf("read whether %s holds an architecture source: %w", key, err)
	}
	if !held {
		return apiMoveChecks.ProjectSourceMissingError(key)
	}
	return nil
}

type relatedCheckStatsV2Query struct {
	Project    []string   `query:"project"`
	SourceKind string     `query:"source_kind" enum:"issue,ask,decision_block"`
	From       *time.Time `query:"from"`
	To         *time.Time `query:"to"`
}

type relatedCheckStatsV2 struct {
	Project            []string                 `json:"project"`
	SourceKind         *string                  `json:"source_kind"`
	From               *time.Time               `json:"from"`
	To                 *time.Time               `json:"to"`
	Total              int                      `json:"total"`
	BySourceKind       map[string]int           `json:"by_source_kind"`
	ByOutcome          map[string]int           `json:"by_outcome"`
	BySearch           map[string]int           `json:"by_search"`
	ByReason           map[string]int           `json:"by_reason"`
	Completed          int                      `json:"completed"`
	SkippedForTime     int                      `json:"skipped_for_time"`
	OtherProjectOffers int                      `json:"other_project_offers"`
	KeywordMS          model.RelatedCheckTiming `json:"keyword_ms"`
	TotalMS            model.RelatedCheckTiming `json:"total_ms"`
}

func (s *server) getRelatedCheckStatsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[relatedCheckStatsV2Query](r)
	projects := []string{}
	for _, project := range query.Project {
		project = strings.TrimSpace(project)
		if !core.ProjectKeyPattern.MatchString(project) {
			core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	report := model.RelatedChecksReport{From: query.From, To: query.To}
	if query.SourceKind != "" {
		report.SourceKind = &query.SourceKind
	}
	var filter []string
	if len(projects) > 0 {
		filter = projects
	}
	if err := asks.ReportRelatedChecksUnchecked(r.Context(), s.Deps.Store.Pool, &report, core.SeenProjects(r.Context(), filter)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, relatedCheckStatsV2{
		Project: projects, SourceKind: report.SourceKind, From: report.From, To: report.To,
		Total: report.Total, BySourceKind: report.BySourceKind, ByOutcome: report.ByOutcome, BySearch: report.BySearch,
		ByReason: report.ByReason, Completed: report.Completed, SkippedForTime: report.SkippedForTime,
		OtherProjectOffers: report.OtherProjectOffers, KeywordMS: report.KeywordMS, TotalMS: report.TotalMS,
	})
}
