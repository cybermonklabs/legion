package searchkit

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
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
	suggestions := NotMadeSuggestions(text)
	if input.Record {
		s.RecordRelatedChecks(ctx, RelatedCheckRecord{
			Source: input.Source, Suggestions: suggestions,
			Record: RelatedRecord{Project: input.Project, Reason: reason, Terms: []string{}},
		})
	}
	return suggestions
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

func (s *Server) relatedWriteBudget() time.Duration {
	return cmp.Or(s.WriteSearchBudget, relatedWriteSearchBudget)
}

func (s *Server) WriteMeaningDeadline(committed time.Time, spent time.Duration) time.Time {
	return committed.Add(s.relatedWriteBudget() - spent)
}

type RelatedEmbedding struct {
	done     chan struct{}
	vector   []float32
	err      error
	stop     context.CancelFunc
	mu       sync.Mutex
	called   time.Time
	answered time.Time
}

func (s *Server) StartRelatedEmbedding(ctx context.Context, text string) *RelatedEmbedding {
	if s.Deps.Embedder == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	clk := s.Clock()
	embedCtx, stop := context.WithCancel(ctx)
	embedding := &RelatedEmbedding{done: make(chan struct{}), stop: stop}
	if !s.GoReadWorker(func() {
		defer close(embedding.done)
		slot := relatedMeaningSlot{slots: s.MeaningSearchSlots()}
		defer slot.release()
		if embedding.err = slot.take(embedCtx); embedding.err != nil {
			return
		}
		embedding.mark(&embedding.called, clk.Now())
		embedding.vector, embedding.err = s.embedQuery(embedCtx, text)
		embedding.mark(&embedding.answered, clk.Now())
	}) {
		embedding.err = core.ErrShuttingDown
		close(embedding.done)
	}
	return embedding
}

func (e *RelatedEmbedding) mark(at *time.Time, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	*at = now
}

func (e *RelatedEmbedding) End() {
	if e != nil {
		e.stop()
	}
}

func (e *RelatedEmbedding) Took(now time.Time) *int {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.called.IsZero():
		return nil
	case e.answered.IsZero():
		return Milliseconds(now.Sub(e.called))
	default:
		return Milliseconds(e.answered.Sub(e.called))
	}
}

func (s *Server) RelatedCheckOf(r *http.Request, input RelatedInput) (*displaymodel.Suggestions, *int) {
	input.Viewer = func(ctx context.Context) (model.Viewer, error) {
		return s.CallerViewer(r.WithContext(ctx))
	}
	return s.relatedCheckTimed(r.Context(), input)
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

// RelatedCheckOrRefusal is RelatedCheck for an answer that holds nothing else. A refused wait for a
// database connection is then its error, where RelatedCheck answers a check that was not made.
func (s *Server) RelatedCheckOrRefusal(ctx context.Context, input RelatedInput) (*displaymodel.Suggestions, error) {
	ctx, endReads := connwait.EndOnRefusal(ctx)
	defer endReads()
	suggestions := s.RelatedCheck(ctx, input)
	if refused := connwait.EndedOnRefusal(ctx); refused != nil {
		return nil, refused
	}
	return suggestions, nil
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
	if !s.GoReadWorker(func() {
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
		if !s.GoReadWorker(func() {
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

func (s *Server) RelatedMeaningStage(
	ctx, crossRead context.Context, project, text string, embedding *RelatedEmbedding, viewer model.Viewer,
	pick *RelatedPick, excluded []string, trees bool,
) RelatedStage {
	failed := func(reason string, err error) RelatedStage {
		if ctx.Err() != nil || SearchStatementEnded(err) {
			reason = RelatedReasonMeaningTimeout
		}
		if err != nil {
			s.Log().Warn("dispatch: related-item check searches by keywords only", "reason", reason, "error", err)
		}
		return RelatedStage{reason: reason}
	}
	slot := relatedMeaningSlot{slots: s.MeaningSearchSlots()}
	defer slot.release()
	var vector []float32
	if embedding != nil {
		select {
		case <-embedding.done:
		case <-ctx.Done():
			return failed(RelatedReasonMeaningTimeout, nil)
		}
		if err := embedding.err; err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return failed(RelatedReasonMeaningTimeout, err)
			}
			return failed(RelatedReasonEmbedFailed, err)
		}
		vector = embedding.vector
	} else {
		if err := slot.take(ctx); err != nil {
			return failed(RelatedReasonMeaningTimeout, err)
		}
		var err error
		if vector, err = s.embedQuery(ctx, text); err != nil {
			return failed(RelatedReasonEmbedFailed, err)
		}
	}
	var cross chan []displaymodel.SearchResult
	var leg *CrossProjectLeg
	if crossRead != nil {
		cross = make(chan []displaymodel.SearchResult, 1)
		leg = &CrossProjectLeg{started: s.Clock().Now()}
		if !s.GoReadWorker(func() {
			results, err := s.RelatedOtherProjects(crossRead, vector, project, s.Deps.Embedder.Identity(), viewer, leg)
			leg.took = s.Clock().Now().Sub(leg.started)
			if err != nil {
				leg.reason = crossProjectDropReason(crossRead, err)
				s.Log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", crossProjectDropWords[leg.reason], "error", err)
			}
			cross <- results
		}) {
			leg.reason = CrossProjectReadFailed
			cross <- nil
		}
	}
	select {
	case <-pick.matched:
	default:
		slot.release()
		select {
		case <-pick.matched:
		case <-ctx.Done():
			return failed(RelatedReasonMeaningTimeout, nil)
		}
	}
	if pick.err != nil || pick.terms.NoLexemes {
		return failed(RelatedReasonMeaningFailed, nil)
	}
	if pick.matchErr != nil {
		s.Log().Warn("dispatch: related-item check searches by meaning alone", "reason", RelatedReasonSearchFailed, "error", pick.matchErr)
	}
	if err := slot.take(ctx); err != nil {
		return failed(RelatedReasonMeaningTimeout, err)
	}
	response, granted, err := s.relatedMeaningSearch(ctx, project, pick.terms, pick.matches, vector, excluded, trees)
	if err != nil {
		return failed(RelatedReasonMeaningFailed, err)
	}
	return RelatedStage{response: response, cross: cross, leg: leg, keywordsFailed: pick.matchErr != nil, viewer: granted}
}

const (
	CrossProjectGraceEnded   = "grace_ended"
	CrossProjectSlotWait     = "slot_wait"
	CrossProjectReadFailed   = "read_failed"
	CrossProjectNoConnection = "no_connection"
)

func crossProjectDropReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, errMeaningSlotWait):
		return CrossProjectSlotWait
	case ctx.Err() != nil:
		return CrossProjectGraceEnded
	default:
		return CrossProjectReadFailed
	}
}

var crossProjectDropWords = map[string]string{
	CrossProjectSlotWait:   "waited for a meaning-search slot",
	CrossProjectGraceEnded: "the check stopped waiting before the read answered",
	CrossProjectReadFailed: "the read failed",
}

type CrossProjectLeg struct {
	started time.Time
	reading atomic.Bool
	took    time.Duration
	reason  string
}

func (s *Server) AwaitCrossProject(
	meaningCtx context.Context, cross <-chan []displaymodel.SearchResult, leg *CrossProjectLeg,
) ([]displaymodel.SearchResult, *asks.CrossProject) {
	clk := s.Clock()
	grace, endGrace := clk.WithTimeout(meaningCtx, cmp.Or(s.CrossProjectWait, crossProjectGrace))
	defer endGrace()
	select {
	case results := <-cross:
		return results, leg.answered()
	case <-grace.Done():
	}
	select {
	case results := <-cross:
		return results, leg.answered()
	default:
	}
	reason := CrossProjectSlotWait
	if leg.reading.Load() {
		reason = CrossProjectGraceEnded
	}
	return nil, &asks.CrossProject{MS: Milliseconds(clk.Now().Sub(leg.started)), DropReason: reason}
}

func (leg *CrossProjectLeg) answered() *asks.CrossProject {
	return &asks.CrossProject{MS: Milliseconds(leg.took), DropReason: leg.reason}
}

func awaitRelatedMeaning(
	meaningCtx, wait context.Context, untilKeyword bool, meaning, keyword <-chan RelatedStage,
) (stage RelatedStage, got bool, early *RelatedStage) {
	ready := func() (RelatedStage, bool) {
		select {
		case stage := <-meaning:
			return stage, true
		default:
			return RelatedStage{}, false
		}
	}
	select {
	case stage := <-meaning:
		return stage, true, nil
	case <-wait.Done():
	}
	if stage, got := ready(); got || !untilKeyword {
		return stage, got, nil
	}
	select {
	case answer := <-keyword:
		stage, got := ready()
		return stage, got, &answer
	case stage := <-meaning:
		return stage, true, nil
	case <-meaningCtx.Done():
		stage, got := ready()
		return stage, got, nil
	}
}

func (s *Server) relatedKeywordSearch(
	ctx context.Context, project, text, title string, exclusion RelatedExclusion, excluded []string, trees bool,
	pick *RelatedPick,
) (displaymodel.SearchResponse, error) {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		pick.chose(RelatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		pick.chose(RelatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	picked, err := s.PickRelatedTerms(ctx, tx, project, text, title, exclusion, viewer, dropUnheldTerms)
	pick.chose(picked, err)
	switch {
	case err != nil:
		return displaymodel.SearchResponse{}, err
	case len(picked.Terms) == 0:
		return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}, nil
	}
	matches, err := relatedMatchKeywords(ctx, tx, project, viewer, picked)
	pick.found(matches, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.RelatedSearch(ctx, tx, relatedKeywordStatement, project, viewer, picked, matches, excluded, trees, nil)
}

type RelatedMatches struct {
	viewer    []byte
	kinds     []string
	ids       []string
	writtenAt []time.Time
	ranks     []float64
}

func (m RelatedMatches) arguments() []any {
	return []any{m.kinds, m.ids, m.writtenAt, m.ranks}
}

func relatedMatchKeywords(
	ctx context.Context, q core.Queryer, project string, viewer model.Viewer, picked RelatedTerms,
) (RelatedMatches, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return RelatedMatches{}, err
	}
	rows, err := q.Query(ctx, relatedKeywordMatchesQuery,
		append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, viewer, picked)...)...)
	if err != nil {
		return RelatedMatches{}, err
	}
	defer rows.Close()
	matches := RelatedMatches{viewer: access.VisibilityArgument(viewer)}
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			return RelatedMatches{}, err
		}
		matches.kinds, matches.ids = append(matches.kinds, kind), append(matches.ids, id)
		matches.writtenAt, matches.ranks = append(matches.writtenAt, written), append(matches.ranks, rank)
	}
	if err := rows.Err(); err != nil {
		return RelatedMatches{}, err
	}
	return matches, nil
}

func relatedMatchArguments(project string, viewer model.Viewer, picked RelatedTerms) []any {
	lexemes := make([]string, len(picked.Terms))
	weights := make([]float64, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index], weights[index] = term.Lexeme, term.IDF
	}
	return []any{picked.TSQuery, project, lexemes, weights, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

func (s *Server) relatedMeaningSearch(
	ctx context.Context, project string, picked RelatedTerms, matches RelatedMatches,
	vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, model.Viewer, error) {
	fill := s.meaningVectorArmsFill(ctx, s.Deps.Store.Pool, false)
	tx, err := s.BeginMeaningScan(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	switch {
	case !viewer.Reads(project):
		matches = RelatedMatches{}
	case len(matches.ids) > 0 && !bytes.Equal(matches.viewer, access.VisibilityArgument(viewer)):
		// A status comment matches by the lines its reader sees, so a match made for another view of
		// the projects can rest on a line that is hidden now.
		if matches, err = relatedMatchKeywords(ctx, tx, project, viewer, picked); err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
	}
	identity := s.Deps.Embedder.Identity()
	meaning := []any{embed.Literal(vector), searchMeaningFloor, identity}
	if fill != core.FillNotDone {
		scope := SearchParameters{Project: project, Viewer: viewer, Clock: s.Clock()}.withStatementArms()
		queue, err := s.runRelatedMeaningQueue(ctx, tx, fill, scope, searchMeaningVectorArms, meaningVectorReadProjects(scope), vector, identity)
		if err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
		vectors := append(append(meaningVectorBindings(queue.reach()), true), queue.answers(searchMeaningVectorArms)...)
		response, err := s.RelatedSearch(ctx, tx, relatedMeaningBoundStatement, project, viewer, picked, matches, excluded, trees, vectors, meaning...)
		return response, viewer, err
	}
	response, err := s.RelatedSearch(ctx, tx, relatedMeaningScopedStatement, project, viewer, picked, matches, excluded, trees, nil, meaning...)
	return response, viewer, err
}

func (s *Server) runRelatedMeaningQueue(
	ctx context.Context, tx pgx.Tx, fill core.FillState, parameters SearchParameters, arms []*meaningVectorArmKind, projects []string, vector []float32, identity string,
) (*meaningQueue, error) {
	bound, _ := s.SearchBounds(ctx)
	clock := parameters.boundClock()
	deadline := clock.Now().Add(bound)
	queue := s.newMeaningQueue(parameters, arms, projects, deadline, identity, nil)
	queue.fillUnread = fill == core.FillUnread
	if err := queue.join(ctx, tx, vector); err != nil {
		return nil, err
	}
	if causes := queue.degraded(); len(causes) > 0 {
		return nil, fmt.Errorf("the meaning half left slices out: %s", strings.Join(causes, ", "))
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(clock.Now()))); err != nil {
		return nil, err
	}
	return queue, nil
}

func (s *Server) RelatedSearch(
	ctx context.Context, tx pgx.Tx, statement RelatedStatement, project string, viewer model.Viewer, picked RelatedTerms,
	matches RelatedMatches, excluded []string, trees bool, vectors []any, meaning ...any,
) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	snippetTerm := ""
	if len(picked.Terms) > 0 {
		snippetTerm = cmp.Or(picked.Terms[0].Surface, picked.Terms[0].Lexeme)
	}
	args := []any{picked.TSQuery, project, suggestionSearchDepth, snippetTerm, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	args = append(append(args, meaning...), matches.arguments()...)
	query := statement.plain
	if len(excluded) > 0 {
		query, args = statement.excluding, append(args, excluded)
	}
	args = append(args, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
	args = appendSearchOrigins(ctx, args, false)
	args = append(args, vectors...)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, relatedSearchQuery(picked.Terms), suggestionSearchDepth, 0, trees)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	states, err := relatedAskStates(ctx, tx, response.Results)
	if err != nil && ctx.Err() == nil {
		s.Log().Warn("dispatch: related items carry no ask state", "error", err)
	}
	for index := range response.Results {
		if state, held := states[response.Results[index].ID]; held {
			response.Results[index].Ask = &displaymodel.SearchAsk{State: state}
		}
	}
	return response, nil
}

func relatedSearchQuery(terms []relatedTerm) string {
	words := make([]string, 0, relatedSearchQueryTerms)
	for _, term := range terms[:min(len(terms), relatedSearchQueryTerms)] {
		words = append(words, cmp.Or(term.Surface, term.Lexeme))
	}
	return strings.Join(words, " ")
}

func relatedKeywordsOnlyNote(reason, waited string) string {
	switch reason {
	case RelatedReasonNoEmbedder:
		return "meaning search is off on this server"
	case RelatedReasonMeaningTimeout:
		return "meaning search did not answer within " + waited
	case RelatedReasonEmbedFailed:
		return "the text could not be embedded for meaning search"
	case RelatedReasonMeaningFailed:
		return "meaning search failed"
	case RelatedReasonKeywordsRequested:
		return "keywords only was asked for"
	}
	return ""
}

func Milliseconds(d time.Duration) *int {
	ms := int(d.Milliseconds())
	return &ms
}

func fillRelatedItems(input RelatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions) {
	candidates := make([]displaymodel.SearchResult, 0, len(results))
	for _, result := range results {
		if !input.excludes(result) {
			candidates = append(candidates, result)
		}
	}

	seen := map[string]int{}
	related := make([]displaymodel.SearchResult, 0, len(candidates))
	for _, result := range candidates {
		owner := result.Owner.Kind + ":" + cmp.Or(result.Owner.Key, result.Owner.ArtifactID)
		at, held := seen[owner]
		if !held {
			seen[owner] = len(related)
			related = append(related, result)
			continue
		}
		if related[at].Kind == "document" && result.Kind != "document" {
			related[at] = result
		}
	}
	slices.SortStableFunc(related, func(a, b displaymodel.SearchResult) int {
		return cmp.Compare(relatedItemRank(a), relatedItemRank(b))
	})
	for _, result := range related[:min(len(related), suggestionRelatedCount)] {
		state := ""
		if result.Ask != nil {
			state = result.Ask.State
		}
		suggestions.Related = append(suggestions.Related, suggestionFromResult(result, state))
	}
}

func fillOtherProjectItems(input RelatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions) {
	seen := make(map[string]bool, suggestionOtherProjectCount)
	for _, result := range results {
		if input.excludes(result) || seen[result.ID] {
			continue
		}
		seen[result.ID] = true
		suggestions.OtherProjects = append(suggestions.OtherProjects, suggestionFromResult(result, asks.StateAnswered))
		if len(suggestions.OtherProjects) == suggestionOtherProjectCount {
			return
		}
	}
}

func (s *Server) ResolveSuggestionProject(ctx context.Context, source SuggestionSource) (string, error) {
	var project string
	var err error
	switch {
	case source.IssueKey != "":
		err = s.Deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, source.IssueKey).Scan(&project)
	case source.ArtifactID != "":
		err = s.Deps.Store.Pool.QueryRow(ctx, `select coalesce(project_key, '') from artifacts where id = $1`, source.ArtifactID).Scan(&project)
	}
	return project, err
}

func relatedItemRank(result displaymodel.SearchResult) int {
	switch {
	case closedOwner(result):
		return 2
	case result.Owner.Kind == "issue":
		return 0
	default:
		return 1
	}
}

func closedOwner(result displaymodel.SearchResult) bool {
	return result.Owner.Kind == "issue" && result.Owner.Status == "done"
}

func relatedAskStates(ctx context.Context, q core.Queryer, items []displaymodel.SearchResult) (map[string]string, error) {
	var ids []string
	for _, item := range items {
		if item.Kind == "ask" {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return asks.StatesUnchecked(ctx, q, ids)
}

func suggestionFromResult(result displaymodel.SearchResult, state string) displaymodel.WriteSuggestion {
	item := displaymodel.WriteSuggestion{
		Kind:     result.Kind,
		Owner:    result.Owner,
		Artifact: result.Artifact,
		ID:       result.ID,
		Href:     result.Href,
	}
	if result.Kind != "ask" {
		item.Snippet = result.Snippet
		item.SnippetTree = result.SnippetTree
	} else if state != "" {
		item.Ask = &model.RelatedAsk{State: state}
	}
	return item
}

func suggestedIssueKey(item displaymodel.WriteSuggestion) *string {
	if item.Kind == "issue" {
		return &item.ID
	}
	if item.Owner.Kind == "issue" && item.Owner.Key != "" {
		key := item.Owner.Key
		return &key
	}
	return nil
}

func NullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

type RelatedCheckRecord struct {
	Source      SuggestionSource          `json:"-" dispatch:"private"`
	Suggestions *displaymodel.Suggestions `json:"-" dispatch:"private"`
	Record      RelatedRecord             `json:"-" dispatch:"private"`
}

func (s *Server) RecordRelatedChecks(ctx context.Context, rows ...RelatedCheckRecord) {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), relatedRecordTimeout)
	defer cancel()
	var checks []asks.RelatedCheck
	for _, row := range rows {
		source, record, suggestions := row.Source, row.Record, row.Suggestions
		if source.Kind == "issue" || source.Kind == "ask" {
			s.persistSuggestions(ctx, source, suggestions)
		}
		if record.Project == "" || (source.IssueKey == "" && source.ArtifactID == "") {
			continue
		}
		artifactID := source.ArtifactID
		if source.IssueKey != "" {
			artifactID = ""
		}
		stored := storedSource(source)
		stored.ArtifactID = artifactID
		checks = append(checks, asks.RelatedCheck{
			ID: uuid.New(), Project: record.Project, Source: stored,
			Outcome: suggestions.Outcome, Search: suggestions.Search, Reason: record.Reason, Terms: record.Terms,
			KeywordMS: record.keywordMS, MeaningMS: record.meaningMS, TotalMS: record.totalMS, Related: len(suggestions.Related),
			CrossProject: record.crossProject,
		})
	}
	if len(checks) == 0 {
		return
	}
	err := s.insertRelatedChecks(ctx, checks)
	if err == nil {
		return
	}
	s.RetryRecord(ctx, err, func(ctx context.Context) error { return s.insertRelatedChecks(ctx, checks) },
		"dispatch: related-item check not recorded", "rows", len(checks))
}

func (s *Server) RetryRecord(request context.Context, err error, write func(context.Context) error, message string, attrs ...any) {
	logged := func(err error) []any { return append(slices.Clip(attrs), "error", err) }
	if !relatedRecordRetryable(err) {
		s.Log().Warn(message, logged(err)...)
		return
	}
	if s.RelatedRecordRetrying.Add(1) > relatedRecordRetryLimit {
		s.RelatedRecordRetrying.Add(-1)
		s.Log().Warn(message+": too many records are already being retried", logged(err)...)
		return
	}
	if !s.Detached.Go(func() {
		defer s.RelatedRecordRetrying.Add(-1)
		ctx, cancel := s.Clock().WithTimeout(store.WithFenceStep(s.Lifetime, store.FenceStepOf(request)), RelatedRecordRetryTimeout)
		defer cancel()
		if err := write(ctx); err != nil {
			s.Log().Warn(message, logged(err)...)
		}
	}) {
		s.RelatedRecordRetrying.Add(-1)
		s.Log().Warn(message, logged(err)...)
	}
}

// ExecRecord runs one statement that records what a request did, in a transaction of its own
// aside from the request (store.AsideFromRequest). The fence's step of a daemon's write still runs.
func (s *Server) ExecRecord(ctx context.Context, statement string, args ...any) error {
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) insertRelatedChecks(ctx context.Context, checks []asks.RelatedCheck) error {
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return fmt.Errorf("begin the related_checks rows: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	batch := &pgx.Batch{}
	for _, check := range checks {
		asks.QueueRelatedCheck(batch, check)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func relatedRecordRetryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	s := store.ReadSQLState(err)
	return s.TransactionRollback() || s.ObjectNotInPrerequisiteState()
}

func (s *Server) persistSuggestions(ctx context.Context, source SuggestionSource, suggestions *displaymodel.Suggestions) {
	offered := make([]asks.Suggestion, 0, len(suggestions.Related)+len(suggestions.OtherProjects))
	offer := func(role string, items []displaymodel.WriteSuggestion) {
		for rank, item := range items {
			offered = append(offered, asks.Suggestion{Role: role, Rank: rank, Kind: item.Kind, ID: item.ID, IssueKey: suggestedIssueKey(item)})
		}
	}
	offer("related", suggestions.Related)
	offer("other_project", suggestions.OtherProjects)
	if len(offered) == 0 {
		return
	}
	batch := &pgx.Batch{}
	asks.QueueSuggestions(batch, storedSource(source), offered)
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
	}
}

func storedSource(source SuggestionSource) asks.SuggestionSource {
	return asks.SuggestionSource{
		Kind: source.Kind, IssueKey: source.IssueKey, ArtifactID: source.ArtifactID, AskID: source.AskID,
		BlockID: source.BlockID, Writer: source.Actor,
	}
}
