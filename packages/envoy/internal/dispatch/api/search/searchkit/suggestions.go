package searchkit

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	relatedCheckAllowance       = 5 * time.Second
	relatedMeaningAllowance     = 3 * time.Second
	relatedWriteSearchBudget    = 200 * time.Millisecond
	relatedRecordTimeout        = time.Second
	RelatedRecordRetryTimeout   = 30 * time.Second
	relatedRecordRetryLimit     = 4
	suggestionRelatedCount      = 3
	suggestionOtherProjectCount = 2
	crossProjectGrace           = 300 * time.Millisecond
	suggestionSearchDepth       = 10
	relatedSearchQueryTerms     = 3
)

const (
	RelatedFound   = "found"
	RelatedNone    = "none"
	RelatedNotMade = "not_made"

	RelatedMeaningAndKeywords = "meaning_and_keywords"
	RelatedKeywordsOnly       = "keywords_only"
)

const (
	RelatedReasonBlankText         = "blank_text"
	RelatedReasonTimeout           = "timeout"
	RelatedReasonCancelled         = "cancelled"
	RelatedReasonSearchFailed      = "search_failed"
	RelatedReasonAlreadyExists     = "already_exists"
	RelatedReasonProjectUnresolved = "project_unresolved"
	RelatedReasonNoEmbedder        = "no_embedder"
	RelatedReasonMeaningTimeout    = "meaning_timeout"
	RelatedReasonEmbedFailed       = "embed_failed"
	RelatedReasonMeaningFailed     = "meaning_failed"
	RelatedReasonKeywordsRequested = "keywords_only_requested"
	RelatedReasonTooManyBlocks     = "too_many_blocks"
)

const (
	relatedBlankTextMissing    = "the text holds no word to search for"
	RelatedSearchFailedMissing = "the search behind it failed"
	relatedCancelledMissing    = "the request that ran it ended before the check finished"
	relatedAccessTimedOut      = "the read of the caller's access did not answer within "
)

var errRelatedAllowanceEnded = errors.New("the related-item check's allowance ended")

func (s *Server) relatedAllowance() time.Duration {
	return cmp.Or(s.SuggestionTimeout, relatedCheckAllowance)
}

func (s *Server) RelatedBounds(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	allowance := s.relatedAllowance()
	ctx, stop := context.WithCancelCause(ctx)
	bounded, cancel := s.Clock().WithTimeoutCause(ctx, allowance, errRelatedAllowanceEnded)
	return bounded, func() {
		stop(store.ErrStopped)
		cancel()
	}, allowance
}

func (s *Server) RelatedCheckNotRun(ctx context.Context, input RelatedInput, reason, text string) *displaymodel.Suggestions {
	row := NotRunRelatedCheck(input, reason, text)
	if input.Record {
		s.RecordRelatedChecks(ctx, row)
	}
	return row.Suggestions
}

func NotRunRelatedCheck(input RelatedInput, reason, text string) RelatedCheckRecord {
	return RelatedCheckRecord{
		Source: input.Source, Suggestions: NotMadeSuggestions(text),
		Record: RelatedRecord{Project: input.Project, Reason: reason, Terms: []string{}},
	}
}

func NotMadeSuggestions(text string) *displaymodel.Suggestions {
	return &displaymodel.Suggestions{Outcome: RelatedNotMade, Related: []displaymodel.WriteSuggestion{}, Missing: text}
}

// ReplayedSuggestions are the suggestions of a repeat that a recovery point answers: the related-item
// check of the first answer ran after its write, and nothing keeps its result.
func ReplayedSuggestions() *displaymodel.Suggestions {
	return NotMadeSuggestions("this repeats a write whose answer was lost, and Dispatch does not keep the related-item check of that answer")
}

type SuggestionSource struct {
	Kind       string      `json:"-" dispatch:"private"`
	IssueKey   string      `json:"-" dispatch:"private"`
	ArtifactID string      `json:"-" dispatch:"private"`
	AskID      string      `json:"-" dispatch:"private"`
	BlockID    string      `json:"-" dispatch:"private"`
	Actor      model.Actor `json:"-" dispatch:"private"`
}

type RelatedInput struct {
	Project       string                                      `json:"-" dispatch:"private"`
	Text          string                                      `json:"-" dispatch:"private"`
	Title         string                                      `json:"-" dispatch:"private"`
	Source        SuggestionSource                            `json:"-" dispatch:"private"`
	ExcludeIssue  string                                      `json:"-" dispatch:"private"`
	ExcludeIssues []string                                    `json:"-" dispatch:"private"`
	KeywordsOnly  bool                                        `json:"-" dispatch:"private"`
	Question      bool                                        `json:"-" dispatch:"private"`
	Record        bool                                        `json:"-" dispatch:"private"`
	MeaningBy     time.Time                                   `json:"-" dispatch:"private"`
	Embedding     *RelatedEmbedding                           `json:"-" dispatch:"private"`
	Trees         bool                                        `json:"-" dispatch:"private"`
	Viewer        func(context.Context) (model.Viewer, error) `json:"-" dispatch:"private"`
}

//carry:part related_meaning.go

func (s *Server) RelatedCheckOf(r *http.Request, input RelatedInput) (*displaymodel.Suggestions, *int) {
	input.Viewer = func(ctx context.Context) (model.Viewer, error) {
		return s.CallerViewer(r.WithContext(ctx))
	}
	return s.relatedCheckTimed(r.Context(), input)
}

// RelatedCheckFor is RelatedCheckOf for caller, the admitted caller that a handler has read of its
// request.
func (s *Server) RelatedCheckFor(ctx context.Context, caller model.Actor, input RelatedInput) (*displaymodel.Suggestions, *int) {
	input.Viewer = func(ctx context.Context) (model.Viewer, error) { return s.ViewerAt(ctx, caller) }
	return s.relatedCheckTimed(ctx, input)
}

type RelatedRecord struct {
	Project      string   `json:"-" dispatch:"private"`
	Reason       string   `json:"-" dispatch:"private"`
	Terms        []string `json:"-" dispatch:"private"`
	keywordMS    *int
	meaningMS    *int
	totalMS      int
	answerMS     *int
	crossProject *asks.CrossProject
}

type RelatedStage struct {
	response       displaymodel.SearchResponse
	err            error
	reason         string
	cross          <-chan []displaymodel.SearchResult
	leg            *CrossProjectLeg
	otherProjects  []displaymodel.SearchResult
	took           time.Duration
	keywordsFailed bool
	viewer         model.Viewer
}

type RelatedPick struct {
	ready    chan struct{}
	terms    RelatedTerms
	err      error
	matched  chan struct{}
	matches  RelatedMatches
	matchErr error
}

func (pick *RelatedPick) chose(terms RelatedTerms, err error) {
	pick.terms, pick.err = terms, err
	close(pick.ready)
	if err != nil || len(terms.Terms) == 0 {
		pick.found(RelatedMatches{}, nil)
	}
}

func (pick *RelatedPick) found(matches RelatedMatches, err error) {
	pick.matches, pick.matchErr = matches, err
	close(pick.matched)
}

func (s *Server) RelatedCheck(ctx context.Context, input RelatedInput) *displaymodel.Suggestions {
	suggestions, _ := s.relatedCheckTimed(ctx, input)
	return suggestions
}

func (s *Server) relatedCheckTimed(ctx context.Context, input RelatedInput) (*displaymodel.Suggestions, *int) {
	started := s.Clock().Now()
	suggestions, record := s.RunRelatedCheck(ctx, input, started)
	record.totalMS = int(s.Clock().Now().Sub(started).Milliseconds())
	if input.Record {
		s.RecordRelatedChecks(ctx, RelatedCheckRecord{Source: input.Source, Suggestions: suggestions, Record: record})
	}
	return suggestions, record.answerMS
}

func (s *Server) RunRelatedCheck(
	ctx context.Context, input RelatedInput, started time.Time,
) (*displaymodel.Suggestions, RelatedRecord) {
	bounded, cancel, allowance := s.RelatedBounds(ctx)
	defer cancel()
	record := RelatedRecord{Project: input.Project, Terms: []string{}}
	suggestions := &displaymodel.Suggestions{Related: []displaymodel.WriteSuggestion{}}
	notMade := func(reason, text string) (*displaymodel.Suggestions, RelatedRecord) {
		suggestions.Outcome, suggestions.Missing = RelatedNotMade, text
		record.Reason = reason
		return suggestions, record
	}
	timedOut := "the search behind it did not answer within " + allowance.String()
	callerGone := func(end context.Context) bool {
		return end.Err() != nil && !errors.Is(context.Cause(end), errRelatedAllowanceEnded)
	}
	endedBy := func(end context.Context, missing string) (*displaymodel.Suggestions, RelatedRecord) {
		if callerGone(end) {
			return notMade(RelatedReasonCancelled, relatedCancelledMissing)
		}
		return notMade(RelatedReasonTimeout, missing)
	}
	ended := func(missing string) (*displaymodel.Suggestions, RelatedRecord) { return endedBy(bounded, missing) }
	searchFailed := func(err error) (*displaymodel.Suggestions, RelatedRecord) {
		s.Log().Warn("dispatch: related-item check not made", "error", err)
		if bounded.Err() != nil {
			return ended(timedOut)
		}
		return notMade(RelatedReasonSearchFailed, RelatedSearchFailedMissing)
	}

	if input.Viewer == nil {
		return searchFailed(errors.New("related check viewer was not supplied"))
	}
	viewer, err := input.Viewer(bounded)
	switch {
	case err != nil && bounded.Err() != nil:
		s.Log().Warn("dispatch: related-item check not made", "error", err)
		return ended(relatedAccessTimedOut + allowance.String())
	case err != nil && ctx.Err() != nil:
		s.Log().Warn("dispatch: related-item check not made", "error", err)
		return endedBy(ctx, relatedAccessTimedOut+allowance.String())
	case err != nil:
		s.Log().Warn("dispatch: related-item check not made", "error", err)
		return notMade(RelatedReasonSearchFailed, RelatedSearchFailedMissing)
	}
	if err := requireSearchViewer(viewer); err != nil {
		return searchFailed(err)
	}

	if record.Project == "" {
		project, err := s.ResolveSuggestionProject(bounded, input.Source)
		switch {
		case err != nil && bounded.Err() != nil:
			s.Log().Warn("dispatch: related-item check not made", "error", err)
			return ended("the project lookup behind it did not answer within " + allowance.String())
		case err != nil:
			s.Log().Warn("dispatch: related-item check not made", "error", err)
			return notMade(RelatedReasonProjectUnresolved, "the project behind it could not be resolved")
		case project == "":
			return notMade(RelatedReasonProjectUnresolved, "the item it sits on belongs to no project")
		}
		record.Project = project
	}
	project := record.Project
	if strings.TrimSpace(input.Text) == "" {
		return notMade(RelatedReasonBlankText, relatedBlankTextMissing)
	}

	keywordCtx, err := poolguard.ForConcurrentRead(bounded)
	if err != nil {
		s.Log().Warn("dispatch: related-item check not made", "error", err)
		return notMade(RelatedReasonSearchFailed, RelatedSearchFailedMissing)
	}
	exclusion := RelatedExclusion{issueKey: cmp.Or(input.Source.IssueKey, input.ExcludeIssue), artifactID: input.Source.ArtifactID}
	excluded := input.excluded()
	clk := s.Clock()
	stagesStarted := clk.Now()
	pick := &RelatedPick{ready: make(chan struct{}), matched: make(chan struct{})}
	keyword := make(chan RelatedStage, 1)
	if !s.GoReadWorker(ctx, func() {
		var stage RelatedStage
		if stage.err = s.DrainSearchItemsBeforeSearch(keywordCtx); stage.err != nil {
			pick.chose(RelatedTerms{}, stage.err)
		} else {
			stage.response, stage.err = s.relatedKeywordSearch(keywordCtx, project, input.Text, input.Title, exclusion, excluded, input.Trees, pick)
		}
		stage.took = clk.Now().Sub(stagesStarted)
		keyword <- stage
	}) {
		pick.chose(RelatedTerms{}, core.ErrShuttingDown)
		keyword <- RelatedStage{err: core.ErrShuttingDown}
	}

	meaningAllowance := min(cmp.Or(s.MeaningBound, relatedMeaningAllowance), allowance)
	defer input.Embedding.End()
	var meaning chan RelatedStage
	var meaningCtx, meaningWait context.Context
	endMeaning := context.CancelFunc(func() {})
	reason := ""
	var crossRefused bool
	switch {
	case input.KeywordsOnly:
		reason = RelatedReasonKeywordsRequested
	case s.Deps.Embedder == nil:
		reason = RelatedReasonNoEmbedder
	default:
		stoppable, stop := context.WithCancelCause(bounded)
		endMeaning = func() { stop(store.ErrStopped) }
		var endAllowance context.CancelFunc
		meaningCtx, endAllowance = clk.WithDeadline(stoppable, started.Add(meaningAllowance))
		defer endAllowance()
		defer endMeaning()
		meaningWait = meaningCtx
		if !input.MeaningBy.IsZero() {
			var endWait context.CancelFunc
			meaningWait, endWait = clk.WithDeadline(meaningCtx, input.MeaningBy)
			defer endWait()
		}
		meaningRead, err := poolguard.ForConcurrentRead(meaningCtx)
		if err != nil {
			reason = RelatedReasonMeaningFailed
			break
		}
		var crossRead context.Context
		if input.Question {
			read, crossErr := poolguard.ForConcurrentRead(meaningCtx)
			if crossErr != nil {
				s.Log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", "the store refused a connection for the leg", "error", crossErr)
			}
			crossRefused = crossErr != nil
			crossRead = read
		}
		meaning = make(chan RelatedStage, 1)
		if !s.GoReadWorker(ctx, func() {
			stage := s.RelatedMeaningStage(meaningRead, crossRead, project, input.Text, input.Embedding, viewer, pick, excluded, input.Trees)
			stage.took = clk.Now().Sub(stagesStarted)
			meaning <- stage
		}) {
			meaning = nil
			reason = RelatedReasonMeaningFailed
		}
	}

	select {
	case <-pick.ready:
	case <-bounded.Done():
		return ended(timedOut)
	}
	if pick.err != nil {
		return searchFailed(pick.err)
	}
	if pick.terms.NoLexemes {
		return notMade(RelatedReasonBlankText, relatedBlankTextMissing)
	}
	for _, term := range pick.terms.Terms {
		record.Terms = append(record.Terms, term.Lexeme)
	}
	suggestions.SearchQuery = relatedSearchQuery(pick.terms.Terms)

	var answer RelatedStage
	answered := false
	var early *RelatedStage
	if meaning != nil {
		var stage RelatedStage
		var got bool
		stage, got, early = awaitRelatedMeaning(meaningCtx, meaningWait, !input.MeaningBy.IsZero(), meaning, keyword)
		if got {
			record.meaningMS = Milliseconds(stage.took)
			if stage.reason == "" {
				answer, answered = stage, true
			} else {
				reason = stage.reason
			}
		} else {
			record.meaningMS = Milliseconds(clk.Now().Sub(stagesStarted))
			reason = RelatedReasonMeaningTimeout
		}
	}
	if answered && answer.cross != nil {
		results, leg := s.AwaitCrossProject(meaningWait, answer.cross, answer.leg)
		answer.otherProjects = slices.DeleteFunc(results, func(result displaymodel.SearchResult) bool {
			return !answer.viewer.Reads(result.Owner.Project)
		})
		record.crossProject = leg
		record.meaningMS = Milliseconds(clk.Now().Sub(stagesStarted))
	} else if answered && crossRefused {
		record.crossProject = &asks.CrossProject{DropReason: CrossProjectNoConnection}
	}
	endMeaning()
	input.Embedding.End()
	if callerGone(bounded) {
		return notMade(RelatedReasonCancelled, relatedCancelledMissing)
	}
	var chosen time.Time
	if answered {
		chosen = clk.Now()
		suggestions.Search = RelatedMeaningAndKeywords
		if answer.keywordsFailed {
			record.Reason = RelatedReasonSearchFailed
		}
		fillOtherProjectItems(input, answer.otherProjects, suggestions)
		if early == nil {
			select {
			case stage := <-keyword:
				early = &stage
			default:
			}
		}
		if early != nil {
			record.keywordMS = Milliseconds(early.took)
		}
	} else {
		if early == nil {
			select {
			case stage := <-keyword:
				early = &stage
			case <-bounded.Done():
				return ended(timedOut)
			}
		}
		record.keywordMS = Milliseconds(early.took)
		if early.err != nil {
			return searchFailed(early.err)
		}
		answer = *early
		chosen = clk.Now()
		suggestions.Search = RelatedKeywordsOnly
		waited := meaningAllowance.String()
		if !input.MeaningBy.IsZero() {
			waited = "the write's " + s.relatedWriteBudget().String() + " search budget"
		}
		suggestions.SearchNote = relatedKeywordsOnlyNote(reason, waited)
		record.Reason = reason
	}

	fillRelatedItems(input, answer.response.Results, suggestions)
	suggestions.Outcome = RelatedNone
	if len(suggestions.Related) > 0 {
		suggestions.Outcome = RelatedFound
	}
	record.answerMS = Milliseconds(clk.Now().Sub(chosen))
	return suggestions, record
}

//carry:part related_meaning.go

//carry:part related_search.go

//carry:part related_meaning.go

func Milliseconds(d time.Duration) *int {
	ms := int(d.Milliseconds())
	return &ms
}

//carry:part related_items.go

func (s *Server) ResolveSuggestionProject(ctx context.Context, source SuggestionSource) (string, error) {
	var project string
	var err error
	switch {
	case source.IssueKey != "":
		project, err = issues.ProjectOf(ctx, s.Deps.Store.Pool, source.IssueKey)
	case source.ArtifactID != "":
		err = s.Deps.Store.Pool.QueryRow(ctx, `select coalesce(project_key, '') from artifacts where id = $1`, source.ArtifactID).Scan(&project)
	}
	return project, err
}

//carry:part related_items.go

//carry:part related_records.go
