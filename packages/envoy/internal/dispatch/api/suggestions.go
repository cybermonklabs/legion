package api

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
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
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	relatedCheckAllowance       = 5 * time.Second
	relatedMeaningAllowance     = 3 * time.Second
	relatedWriteSearchBudget    = 200 * time.Millisecond
	relatedRecordTimeout        = time.Second
	relatedRecordRetryTimeout   = 30 * time.Second
	relatedRecordRetryLimit     = 4
	suggestionRelatedCount      = 3
	suggestionOtherProjectCount = 2
	crossProjectGrace           = 300 * time.Millisecond
	suggestionSearchDepth       = 10
	relatedSearchQueryTerms     = 3
	decisionBlockCheckLimit     = 5
)

const (
	relatedFound   = "found"
	relatedNone    = "none"
	relatedNotMade = "not_made"

	relatedMeaningAndKeywords = "meaning_and_keywords"
	relatedKeywordsOnly       = "keywords_only"
)

const (
	relatedReasonBlankText         = "blank_text"
	relatedReasonTimeout           = "timeout"
	relatedReasonCancelled         = "cancelled"
	relatedReasonSearchFailed      = "search_failed"
	relatedReasonAlreadyExists     = "already_exists"
	relatedReasonProjectUnresolved = "project_unresolved"
	relatedReasonNoEmbedder        = "no_embedder"
	relatedReasonMeaningTimeout    = "meaning_timeout"
	relatedReasonEmbedFailed       = "embed_failed"
	relatedReasonMeaningFailed     = "meaning_failed"
	relatedReasonKeywordsRequested = "keywords_only_requested"
	relatedReasonTooManyBlocks     = "too_many_blocks"
)

const (
	relatedBlankTextMissing    = "the text holds no word to search for"
	relatedSearchFailedMissing = "the search behind it failed"
	relatedCancelledMissing    = "the request that ran it ended before the check finished"
	relatedAccessTimedOut      = "the read of the caller's access did not answer within "
)

var errRelatedAllowanceEnded = errors.New("the related-item check's allowance ended")

func (s *server) relatedAllowance() time.Duration {
	return cmp.Or(s.suggestionTimeout, relatedCheckAllowance)
}

func (s *server) relatedBounds(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	allowance := s.relatedAllowance()
	bounded, cancel := s.clock().WithTimeoutCause(ctx, allowance, errRelatedAllowanceEnded)
	return bounded, cancel, allowance
}

func (s *server) relatedCheckNotRun(ctx context.Context, input relatedInput, reason, text string) *displaymodel.Suggestions {
	suggestions := notMadeSuggestions(text)
	if input.record {
		s.recordRelatedChecks(ctx, relatedCheckRecord{
			source: input.source, suggestions: suggestions,
			record: relatedRecord{project: input.project, reason: reason, terms: []string{}},
		})
	}
	return suggestions
}

func notMadeSuggestions(text string) *displaymodel.Suggestions {
	return &displaymodel.Suggestions{Outcome: relatedNotMade, Related: []displaymodel.WriteSuggestion{}, Missing: text}
}

func withSuggestions(payload any, advice *writeAdvice, suggestions *displaymodel.Suggestions) any {
	if advice != nil {
		advice.Suggestions = suggestions
		return withAdvice(payload, advice)
	}
	return withRawAdvice(payload, suggestionsOnlyAdvice{Suggestions: suggestions})
}

func (s *server) decisionBlockChecks(
	ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor, committed time.Time,
	viewer func(context.Context) (model.Viewer, error),
) []decisionBlockCheck {
	if len(blocks) == 0 {
		return nil
	}
	bounded, cancel, _ := s.relatedBounds(ctx)
	defer cancel()
	viewerCtx, viewerCtxErr := poolguard.ForConcurrentRead(bounded)
	resolveViewer := sync.OnceValues(func() (model.Viewer, error) {
		if viewerCtxErr != nil {
			return model.Viewer{}, viewerCtxErr
		}
		return viewer(viewerCtx)
	})
	checks := make([]decisionBlockCheck, len(blocks))
	var overflow []relatedCheckRecord
	var running sync.WaitGroup
	for index, block := range blocks {
		source := suggestionSource{kind: "decision_block", blockID: block.ID, actor: actor}
		if artifact.IssueKey != nil {
			source.issueKey = *artifact.IssueKey
		} else {
			source.artifactID = artifact.ID
		}
		input := relatedInput{
			project: artifact.Project, text: block.Question, title: block.Question,
			source: source, question: true, record: true,
			meaningBy: s.writeMeaningDeadline(committed, 0),
			viewer:    func(context.Context) (model.Viewer, error) { return resolveViewer() },
		}
		checks[index] = decisionBlockCheck{BlockID: block.ID, Question: block.Question}
		if index >= decisionBlockCheckLimit {
			suggestions := notMadeSuggestions("more than five new ask blocks in one edit")
			checks[index].Suggestions = suggestions
			overflow = append(overflow, relatedCheckRecord{
				source: source, suggestions: suggestions,
				record: relatedRecord{project: artifact.Project, reason: relatedReasonTooManyBlocks, terms: []string{}},
			})
			continue
		}
		checkCtx, err := poolguard.ForConcurrentRead(bounded)
		if err != nil {
			slog.Warn("dispatch: related-item check not made", "error", err)
			checks[index].Suggestions = s.relatedCheckNotRun(ctx, input, relatedReasonSearchFailed, relatedSearchFailedMissing)
			continue
		}
		running.Go(func() {
			checks[index].Suggestions = s.relatedCheck(checkCtx, input)
		})
	}
	if len(overflow) > 0 {
		s.recordRelatedChecks(ctx, overflow...)
	}
	running.Wait()
	return checks
}

type suggestionSource struct {
	kind       string
	issueKey   string
	artifactID string
	askID      string
	blockID    string
	actor      model.Actor
}

type relatedInput struct {
	project       string
	text          string
	title         string
	source        suggestionSource
	excludeIssue  string
	excludeIssues []string
	keywordsOnly  bool
	question      bool
	record        bool
	meaningBy     time.Time
	embedding     *relatedEmbedding
	read          *relatedLexemes
	trees         bool
	viewer        func(context.Context) (model.Viewer, error)
}

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

func (s *server) relatedWriteBudget() time.Duration {
	return cmp.Or(s.writeSearchBudget, relatedWriteSearchBudget)
}

func (s *server) writeMeaningDeadline(committed time.Time, spent time.Duration) time.Time {
	return committed.Add(s.relatedWriteBudget() - spent)
}

type relatedEmbedding struct {
	done     chan struct{}
	vector   []float32
	err      error
	stop     context.CancelFunc
	mu       sync.Mutex
	called   time.Time
	answered time.Time
}

func (s *server) startRelatedEmbedding(ctx context.Context, text string) *relatedEmbedding {
	if s.deps.Embedder == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	clk := s.clock()
	embedCtx, stop := context.WithCancel(ctx)
	embedding := &relatedEmbedding{done: make(chan struct{}), stop: stop}
	s.goReadWorker(func() {
		defer close(embedding.done)
		slot := relatedMeaningSlot{slots: s.meaningSearchSlots()}
		defer slot.release()
		if embedding.err = slot.take(embedCtx); embedding.err != nil {
			return
		}
		embedding.mark(&embedding.called, clk.Now())
		embedding.vector, embedding.err = s.embedQuery(embedCtx, text)
		embedding.mark(&embedding.answered, clk.Now())
	})
	return embedding
}

func (e *relatedEmbedding) mark(at *time.Time, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	*at = now
}

func (e *relatedEmbedding) end() {
	if e != nil {
		e.stop()
	}
}

func (e *relatedEmbedding) took(now time.Time) *int {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.called.IsZero():
		return nil
	case e.answered.IsZero():
		return milliseconds(now.Sub(e.called))
	default:
		return milliseconds(e.answered.Sub(e.called))
	}
}

func (s *server) relatedCheckOf(r *http.Request, input relatedInput) (*displaymodel.Suggestions, *int) {
	input.viewer = func(ctx context.Context) (model.Viewer, error) {
		return s.callerViewer(r.WithContext(ctx))
	}
	return s.relatedCheckTimed(r.Context(), input)
}

type relatedRecord struct {
	project      string
	reason       string
	terms        []string
	keywordMS    *int
	meaningMS    *int
	totalMS      int
	answerMS     *int
	crossProject crossProjectOutcome
}

type relatedStage struct {
	response       displaymodel.SearchResponse
	err            error
	reason         string
	cross          <-chan []displaymodel.SearchResult
	leg            *crossProjectLeg
	otherProjects  []displaymodel.SearchResult
	took           time.Duration
	keywordsFailed bool
	viewer         model.Viewer
}

type relatedPick struct {
	read     *relatedLexemes
	ready    chan struct{}
	terms    relatedTerms
	err      error
	matched  chan struct{}
	matches  relatedMatches
	matchErr error
}

func (pick *relatedPick) chose(terms relatedTerms, err error) {
	pick.terms, pick.err = terms, err
	close(pick.ready)
	if err != nil || len(terms.Terms) == 0 {
		pick.found(relatedMatches{}, nil)
	}
}

func (pick *relatedPick) found(matches relatedMatches, err error) {
	pick.matches, pick.matchErr = matches, err
	close(pick.matched)
}

func (s *server) relatedCheck(ctx context.Context, input relatedInput) *displaymodel.Suggestions {
	suggestions, _ := s.relatedCheckTimed(ctx, input)
	return suggestions
}

func (s *server) relatedCheckTimed(ctx context.Context, input relatedInput) (*displaymodel.Suggestions, *int) {
	started := s.clock().Now()
	suggestions, record := s.runRelatedCheck(ctx, input, started)
	record.totalMS = int(s.clock().Now().Sub(started).Milliseconds())
	if input.record {
		s.recordRelatedChecks(ctx, relatedCheckRecord{source: input.source, suggestions: suggestions, record: record})
	}
	return suggestions, record.answerMS
}

func (s *server) runRelatedCheck(
	ctx context.Context, input relatedInput, started time.Time,
) (*displaymodel.Suggestions, relatedRecord) {
	bounded, cancel, allowance := s.relatedBounds(ctx)
	defer cancel()
	record := relatedRecord{project: input.project, terms: []string{}}
	suggestions := &displaymodel.Suggestions{Related: []displaymodel.WriteSuggestion{}}
	notMade := func(reason, text string) (*displaymodel.Suggestions, relatedRecord) {
		suggestions.Outcome, suggestions.Missing = relatedNotMade, text
		record.reason = reason
		return suggestions, record
	}
	timedOut := "the search behind it did not answer within " + allowance.String()
	callerGone := func(end context.Context) bool {
		return end.Err() != nil && !errors.Is(context.Cause(end), errRelatedAllowanceEnded)
	}
	endedBy := func(end context.Context, missing string) (*displaymodel.Suggestions, relatedRecord) {
		if callerGone(end) {
			return notMade(relatedReasonCancelled, relatedCancelledMissing)
		}
		return notMade(relatedReasonTimeout, missing)
	}
	ended := func(missing string) (*displaymodel.Suggestions, relatedRecord) { return endedBy(bounded, missing) }
	searchFailed := func(err error) (*displaymodel.Suggestions, relatedRecord) {
		s.log().Warn("dispatch: related-item check not made", "error", err)
		if bounded.Err() != nil {
			return ended(timedOut)
		}
		return notMade(relatedReasonSearchFailed, relatedSearchFailedMissing)
	}

	if input.viewer == nil {
		return searchFailed(errors.New("related check viewer was not supplied"))
	}
	viewer, err := input.viewer(bounded)
	switch {
	case err != nil && bounded.Err() != nil:
		s.log().Warn("dispatch: related-item check not made", "error", err)
		return ended(relatedAccessTimedOut + allowance.String())
	case err != nil && ctx.Err() != nil:
		s.log().Warn("dispatch: related-item check not made", "error", err)
		return endedBy(ctx, relatedAccessTimedOut+allowance.String())
	case err != nil:
		s.log().Warn("dispatch: related-item check not made", "error", err)
		return notMade(relatedReasonSearchFailed, relatedSearchFailedMissing)
	}
	if err := requireSearchViewer(viewer); err != nil {
		return searchFailed(err)
	}

	if record.project == "" {
		project, err := s.resolveSuggestionProject(bounded, input.source)
		switch {
		case err != nil && bounded.Err() != nil:
			s.log().Warn("dispatch: related-item check not made", "error", err)
			return ended("the project lookup behind it did not answer within " + allowance.String())
		case err != nil:
			s.log().Warn("dispatch: related-item check not made", "error", err)
			return notMade(relatedReasonProjectUnresolved, "the project behind it could not be resolved")
		case project == "":
			return notMade(relatedReasonProjectUnresolved, "the item it sits on belongs to no project")
		}
		record.project = project
	}
	project := record.project
	if strings.TrimSpace(input.text) == "" {
		return notMade(relatedReasonBlankText, relatedBlankTextMissing)
	}

	keywordCtx, err := poolguard.ForConcurrentRead(bounded)
	if err != nil {
		s.log().Warn("dispatch: related-item check not made", "error", err)
		return notMade(relatedReasonSearchFailed, relatedSearchFailedMissing)
	}
	exclusion := relatedExclusion{issueKey: cmp.Or(input.source.issueKey, input.excludeIssue), artifactID: input.source.artifactID}
	excluded := input.excluded()
	clk := s.clock()
	stagesStarted := clk.Now()
	pick := &relatedPick{read: input.read, ready: make(chan struct{}), matched: make(chan struct{})}
	keyword := make(chan relatedStage, 1)
	s.goReadWorker(func() {
		var stage relatedStage
		if stage.err = s.drainSearchItemsBeforeSearch(keywordCtx); stage.err != nil {
			pick.chose(relatedTerms{}, stage.err)
		} else {
			stage.response, stage.err = s.relatedKeywordSearch(keywordCtx, project, input.text, input.title, exclusion, excluded, input.trees, pick)
		}
		stage.took = clk.Now().Sub(stagesStarted)
		keyword <- stage
	})

	meaningAllowance := min(cmp.Or(s.meaningBound, relatedMeaningAllowance), allowance)
	defer input.embedding.end()
	var meaning chan relatedStage
	var meaningCtx, meaningWait context.Context
	endMeaning := context.CancelFunc(func() {})
	reason := ""
	var crossRefused bool
	switch {
	case input.keywordsOnly:
		reason = relatedReasonKeywordsRequested
	case s.deps.Embedder == nil:
		reason = relatedReasonNoEmbedder
	default:
		meaningCtx, endMeaning = clk.WithDeadline(bounded, started.Add(meaningAllowance))
		defer endMeaning()
		meaningWait = meaningCtx
		if !input.meaningBy.IsZero() {
			var endWait context.CancelFunc
			meaningWait, endWait = clk.WithDeadline(meaningCtx, input.meaningBy)
			defer endWait()
		}
		meaningRead, err := poolguard.ForConcurrentRead(meaningCtx)
		if err != nil {
			reason = relatedReasonMeaningFailed
			break
		}
		var crossRead context.Context
		if input.question {
			read, crossErr := poolguard.ForConcurrentRead(meaningCtx)
			if crossErr != nil {
				s.log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", "the store refused a connection for the leg", "error", crossErr)
			}
			crossRefused = crossErr != nil
			crossRead = read
		}
		meaning = make(chan relatedStage, 1)
		s.goReadWorker(func() {
			stage := s.relatedMeaningStage(meaningRead, crossRead, project, input.text, input.embedding, viewer, pick, excluded, input.trees)
			stage.took = clk.Now().Sub(stagesStarted)
			meaning <- stage
		})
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
		return notMade(relatedReasonBlankText, relatedBlankTextMissing)
	}
	for _, term := range pick.terms.Terms {
		record.terms = append(record.terms, term.Lexeme)
	}
	suggestions.SearchQuery = relatedSearchQuery(pick.terms.Terms)

	var answer relatedStage
	answered := false
	var early *relatedStage
	if meaning != nil {
		var stage relatedStage
		var got bool
		stage, got, early = awaitRelatedMeaning(meaningCtx, meaningWait, !input.meaningBy.IsZero(), meaning, keyword)
		if got {
			record.meaningMS = milliseconds(stage.took)
			if stage.reason == "" {
				answer, answered = stage, true
			} else {
				reason = stage.reason
			}
		} else {
			record.meaningMS = milliseconds(clk.Now().Sub(stagesStarted))
			reason = relatedReasonMeaningTimeout
		}
	}
	if answered && answer.cross != nil {
		results, leg := s.awaitCrossProject(meaningWait, answer.cross, answer.leg)
		answer.otherProjects = slices.DeleteFunc(results, func(result displaymodel.SearchResult) bool {
			return !viewerReads(answer.viewer, result.Owner.Project)
		})
		record.crossProject = leg
		record.meaningMS = milliseconds(clk.Now().Sub(stagesStarted))
	} else if answered && crossRefused {
		record.crossProject = crossProjectOutcome{reason: crossProjectNoConnection}
	}
	endMeaning()
	input.embedding.end()
	if callerGone(bounded) {
		return notMade(relatedReasonCancelled, relatedCancelledMissing)
	}
	var chosen time.Time
	if answered {
		chosen = clk.Now()
		suggestions.Search = relatedMeaningAndKeywords
		if answer.keywordsFailed {
			record.reason = relatedReasonSearchFailed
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
			record.keywordMS = milliseconds(early.took)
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
		record.keywordMS = milliseconds(early.took)
		if early.err != nil {
			return searchFailed(early.err)
		}
		answer = *early
		chosen = clk.Now()
		suggestions.Search = relatedKeywordsOnly
		waited := meaningAllowance.String()
		if !input.meaningBy.IsZero() {
			waited = "the write's " + s.relatedWriteBudget().String() + " search budget"
		}
		suggestions.SearchNote = relatedKeywordsOnlyNote(reason, waited)
		record.reason = reason
	}

	fillRelatedItems(input, answer.response.Results, suggestions)
	suggestions.Outcome = relatedNone
	if len(suggestions.Related) > 0 {
		suggestions.Outcome = relatedFound
	}
	record.answerMS = milliseconds(clk.Now().Sub(chosen))
	return suggestions, record
}

func (s *server) relatedMeaningStage(
	ctx, crossRead context.Context, project, text string, embedding *relatedEmbedding, viewer model.Viewer,
	pick *relatedPick, excluded []string, trees bool,
) relatedStage {
	failed := func(reason string, err error) relatedStage {
		if ctx.Err() != nil || searchStatementEnded(err) {
			reason = relatedReasonMeaningTimeout
		}
		if err != nil {
			s.log().Warn("dispatch: related-item check searches by keywords only", "reason", reason, "error", err)
		}
		return relatedStage{reason: reason}
	}
	slot := relatedMeaningSlot{slots: s.meaningSearchSlots()}
	defer slot.release()
	var vector []float32
	if embedding != nil {
		select {
		case <-embedding.done:
		case <-ctx.Done():
			return failed(relatedReasonMeaningTimeout, nil)
		}
		if err := embedding.err; err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return failed(relatedReasonMeaningTimeout, err)
			}
			return failed(relatedReasonEmbedFailed, err)
		}
		vector = embedding.vector
	} else {
		if err := slot.take(ctx); err != nil {
			return failed(relatedReasonMeaningTimeout, err)
		}
		var err error
		if vector, err = s.embedQuery(ctx, text); err != nil {
			return failed(relatedReasonEmbedFailed, err)
		}
	}
	var cross chan []displaymodel.SearchResult
	var leg *crossProjectLeg
	if crossRead != nil {
		cross = make(chan []displaymodel.SearchResult, 1)
		leg = &crossProjectLeg{started: s.clock().Now()}
		s.goReadWorker(func() {
			results, err := s.relatedOtherProjects(crossRead, vector, project, s.deps.Embedder.Identity(), viewer, leg)
			leg.took = s.clock().Now().Sub(leg.started)
			if err != nil {
				leg.reason = crossProjectDropReason(crossRead, err)
				s.log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", crossProjectDropWords[leg.reason], "error", err)
			}
			cross <- results
		})
	}
	select {
	case <-pick.matched:
	default:
		slot.release()
		select {
		case <-pick.matched:
		case <-ctx.Done():
			return failed(relatedReasonMeaningTimeout, nil)
		}
	}
	if pick.err != nil || pick.terms.NoLexemes {
		return failed(relatedReasonMeaningFailed, nil)
	}
	if pick.matchErr != nil {
		s.log().Warn("dispatch: related-item check searches by meaning alone", "reason", relatedReasonSearchFailed, "error", pick.matchErr)
	}
	if err := slot.take(ctx); err != nil {
		return failed(relatedReasonMeaningTimeout, err)
	}
	response, granted, err := s.relatedMeaningSearch(ctx, project, pick.terms, pick.matches, vector, excluded, trees)
	if err != nil {
		return failed(relatedReasonMeaningFailed, err)
	}
	return relatedStage{response: response, cross: cross, leg: leg, keywordsFailed: pick.matchErr != nil, viewer: granted}
}

const (
	crossProjectGraceEnded   = "grace_ended"
	crossProjectSlotWait     = "slot_wait"
	crossProjectReadFailed   = "read_failed"
	crossProjectNoConnection = "no_connection"
)

var RelatedCrossProjectDropReasons = []string{crossProjectGraceEnded, crossProjectSlotWait, crossProjectReadFailed, crossProjectNoConnection}

func crossProjectDropReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, errMeaningSlotWait):
		return crossProjectSlotWait
	case ctx.Err() != nil:
		return crossProjectGraceEnded
	default:
		return crossProjectReadFailed
	}
}

var crossProjectDropWords = map[string]string{
	crossProjectSlotWait:   "waited for a meaning-search slot",
	crossProjectGraceEnded: "the check stopped waiting before the read answered",
	crossProjectReadFailed: "the read failed",
}

type crossProjectLeg struct {
	started time.Time
	reading atomic.Bool
	took    time.Duration
	reason  string
}

type crossProjectOutcome struct {
	took   *int
	reason string
}

func (o crossProjectOutcome) columns() (took *int, dropped, reason any) {
	if o == (crossProjectOutcome{}) {
		return nil, nil, nil
	}
	return o.took, o.reason != "", nullableText(o.reason)
}

func (s *server) awaitCrossProject(
	meaningCtx context.Context, cross <-chan []displaymodel.SearchResult, leg *crossProjectLeg,
) ([]displaymodel.SearchResult, crossProjectOutcome) {
	clk := s.clock()
	grace, endGrace := clk.WithTimeout(meaningCtx, cmp.Or(s.crossProjectWait, crossProjectGrace))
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
	reason := crossProjectSlotWait
	if leg.reading.Load() {
		reason = crossProjectGraceEnded
	}
	return nil, crossProjectOutcome{took: milliseconds(clk.Now().Sub(leg.started)), reason: reason}
}

func (leg *crossProjectLeg) answered() crossProjectOutcome {
	return crossProjectOutcome{took: milliseconds(leg.took), reason: leg.reason}
}

func awaitRelatedMeaning(
	meaningCtx, wait context.Context, untilKeyword bool, meaning, keyword <-chan relatedStage,
) (stage relatedStage, got bool, early *relatedStage) {
	ready := func() (relatedStage, bool) {
		select {
		case stage := <-meaning:
			return stage, true
		default:
			return relatedStage{}, false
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

func (s *server) relatedKeywordSearch(
	ctx context.Context, project, text, title string, exclusion relatedExclusion, excluded []string, trees bool,
	pick *relatedPick,
) (displaymodel.SearchResponse, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		pick.chose(relatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		pick.chose(relatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	read := pick.read
	if !read.of(text, title) {
		if read, err = readRelatedText(ctx, tx, text, title); err != nil {
			pick.chose(relatedTerms{}, err)
			return displaymodel.SearchResponse{}, err
		}
	}
	picked, err := read.pick(ctx, tx, project, exclusion, model.Actor{}, viewer, dropUnheldTerms)
	pick.chose(picked, err)
	switch {
	case err != nil:
		return displaymodel.SearchResponse{}, err
	case len(picked.Terms) == 0:
		return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}, nil
	}
	matches, err := relatedMatchKeywords(ctx, tx, project, viewer, picked, excluded)
	pick.found(matches, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.relatedSearch(ctx, tx, relatedKeywordStatement, project, viewer, picked, matches, excluded, trees)
}

type relatedMatches struct {
	viewer    []byte
	kinds     []string
	ids       []string
	writtenAt []time.Time
	ranks     []float64
	// cut names the kinds whose matches were cut to those that can stand among a kind's first
	// SearchKindDepth (reachableMatches), and every holds each match where one was cut.
	cut   []string
	every []relatedMatch
}

func (m relatedMatches) arguments() []any {
	return []any{m.kinds, m.ids, m.writtenAt, m.ranks, m.cut}
}

func relatedMatchesOf(viewer []byte, found []relatedMatch) relatedMatches {
	matches := relatedMatches{viewer: viewer}
	for _, match := range found {
		matches.kinds, matches.ids = append(matches.kinds, match.kind), append(matches.ids, match.id)
		matches.writtenAt, matches.ranks = append(matches.writtenAt, match.writtenAt), append(matches.ranks, match.rank)
	}
	return matches
}

func relatedMatchKeywords(
	ctx context.Context, q queryer, project string, viewer model.Viewer, picked relatedTerms, excluded []string,
) (relatedMatches, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return relatedMatches{}, err
	}
	rows, err := q.Query(ctx, relatedKeywordMatchesQuery,
		append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, viewer, picked)...)...)
	if err != nil {
		return relatedMatches{}, err
	}
	defer rows.Close()
	var found []relatedMatch
	for rows.Next() {
		var match relatedMatch
		if err := rows.Scan(&match.kind, &match.id, &match.issueKey, &match.writtenAt, &match.rank); err != nil {
			return relatedMatches{}, err
		}
		found = append(found, match)
	}
	if err := rows.Err(); err != nil {
		return relatedMatches{}, err
	}
	reachable, cut := reachableMatches(found, excluded, contracts.SearchKindDepth)
	matches := relatedMatchesOf(access.VisibilityArgument(viewer), reachable)
	if len(cut) > 0 {
		matches.cut, matches.every = cut, found
	}
	return matches, nil
}

type relatedMatch struct {
	kind, id  string
	issueKey  *string
	writtenAt time.Time
	rank      float64
}

// reachableMatches answers the matches that can stand among the first depth of their kind, and the
// kinds it cut. The statement that reads them orders a kind by rank and then by the owner's last
// change, which a match does not hold, so every match that ranks with the last place stays. It
// leaves out the items of excluded owners, so each kind keeps one place more for each match that
// such an owner can hold. A match that leaves its kind for another reason, such as a deletion, can
// still leave a cut kind short of depth, which the statement answers (relatedShortOfDepth).
func reachableMatches(found []relatedMatch, excluded []string, depth int) (reachable []relatedMatch, cut []string) {
	documents, asks := false, 0
	for _, owner := range excluded {
		documents = documents || strings.HasPrefix(owner, "document:")
		if strings.HasPrefix(owner, "ask:") {
			asks++
		}
	}
	ranks, places := make(map[string][]float64), make(map[string]int)
	for _, match := range found {
		ranks[match.kind] = append(ranks[match.kind], match.rank)
		if match.issueKey == nil && documents || match.issueKey != nil && slices.Contains(excluded, "issue:"+*match.issueKey) {
			places[match.kind]++
		}
	}
	least := make(map[string]float64)
	for kind, of := range ranks {
		least[kind] = math.Inf(-1)
		if last := depth + places[kind] + asks; len(of) > last {
			slices.SortFunc(of, func(a, b float64) int { return cmp.Compare(b, a) })
			if least[kind] = of[last-1]; of[len(of)-1] < least[kind] {
				cut = append(cut, kind)
			}
		}
	}
	for _, match := range found {
		if match.rank >= least[match.kind] {
			reachable = append(reachable, match)
		}
	}
	return reachable, cut
}

func relatedMatchArguments(project string, viewer model.Viewer, picked relatedTerms) []any {
	lexemes := make([]string, len(picked.Terms))
	weights := make([]float64, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index], weights[index] = term.Lexeme, term.IDF
	}
	return []any{picked.TSQuery, project, lexemes, weights, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

func (s *server) relatedMeaningSearch(
	ctx context.Context, project string, picked relatedTerms, matches relatedMatches,
	vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, model.Viewer, error) {
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	switch {
	case !viewerReads(viewer, project):
		matches = relatedMatches{}
	case len(matches.ids) > 0 && !bytes.Equal(matches.viewer, access.VisibilityArgument(viewer)):
		// A status comment matches by the lines its reader sees, so a match made for another view of
		// the projects can rest on a line that is hidden now.
		if matches, err = relatedMatchKeywords(ctx, tx, project, viewer, picked, excluded); err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
	}
	identity := s.deps.Embedder.Identity()
	meaning := []any{embed.Literal(vector), searchMeaningFloor, identity}
	response, err := s.relatedSearch(ctx, tx, relatedMeaningScopedStatement, project, viewer, picked, matches, excluded, trees, meaning...)
	return response, viewer, err
}

func (s *server) relatedSearch(
	ctx context.Context, q queryer, statement relatedStatement, project string, viewer model.Viewer, picked relatedTerms,
	matches relatedMatches, excluded []string, trees bool, meaning ...any,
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
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, relatedSearchQuery(picked.Terms), suggestionSearchDepth, 0, trees)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if response.TotalCapped {
		return s.relatedSearch(ctx, q, statement, project, viewer, picked, relatedMatchesOf(matches.viewer, matches.every), excluded, trees, meaning...)
	}
	states, err := relatedAskStates(ctx, q, response.Results)
	if err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: related items carry no ask state", "error", err)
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
	case relatedReasonNoEmbedder:
		return "meaning search is off on this server"
	case relatedReasonMeaningTimeout:
		return "meaning search did not answer within " + waited
	case relatedReasonEmbedFailed:
		return "the text could not be embedded for meaning search"
	case relatedReasonMeaningFailed:
		return "meaning search failed"
	case relatedReasonKeywordsRequested:
		return "keywords only was asked for"
	}
	return ""
}

func milliseconds(d time.Duration) *int {
	ms := int(d.Milliseconds())
	return &ms
}

func fillRelatedItems(input relatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions) {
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

func fillOtherProjectItems(input relatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions) {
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

func (s *server) resolveSuggestionProject(ctx context.Context, source suggestionSource) (string, error) {
	var project string
	var err error
	switch {
	case source.issueKey != "":
		err = s.deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, source.issueKey).Scan(&project)
	case source.artifactID != "":
		err = s.deps.Store.Pool.QueryRow(ctx, `select coalesce(project_key, '') from artifacts where id = $1`, source.artifactID).Scan(&project)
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

func relatedAskStates(ctx context.Context, q queryer, items []displaymodel.SearchResult) (map[string]string, error) {
	var ids []string
	for _, item := range items {
		if item.Kind == "ask" {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select a.id::text, `+asks.NodeStateOf("a")+` from asks a where a.id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]string, len(ids))
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return states, nil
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

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

type relatedCheckRecord struct {
	source      suggestionSource
	suggestions *displaymodel.Suggestions
	record      relatedRecord
}

const relatedCheckInsert = `
	insert into related_checks
		(id, project_key, source_kind, source_issue_key, source_artifact_id, source_ask_id, source_block_id,
		 actor_kind, actor_id, outcome, search, reason, terms, keyword_ms, meaning_ms, total_ms, related_count,
		 cross_project_ms, cross_project_dropped, cross_project_drop_reason)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
	on conflict (id) do nothing
`

func (s *server) recordRelatedChecks(ctx context.Context, rows ...relatedCheckRecord) {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), relatedRecordTimeout)
	defer cancel()
	var inserts [][]any
	for _, row := range rows {
		source, record, suggestions := row.source, row.record, row.suggestions
		if source.kind == "issue" || source.kind == "ask" {
			s.persistSuggestions(ctx, source, suggestions)
		}
		if record.project == "" || (source.issueKey == "" && source.artifactID == "") {
			continue
		}
		artifactID := source.artifactID
		if source.issueKey != "" {
			artifactID = ""
		}
		crossMS, crossDropped, crossReason := record.crossProject.columns()
		inserts = append(inserts, []any{
			uuid.New(), record.project, source.kind, nullableText(source.issueKey), nullableText(artifactID),
			nullableText(source.askID), nullableText(source.blockID), source.actor.Kind, source.actor.ID,
			suggestions.Outcome, nullableText(suggestions.Search), nullableText(record.reason), record.terms,
			record.keywordMS, record.meaningMS, record.totalMS, len(suggestions.Related),
			crossMS, crossDropped, crossReason,
		})
	}
	if len(inserts) == 0 {
		return
	}
	err := s.insertRelatedChecks(ctx, inserts)
	if err == nil {
		return
	}
	s.retryRecord(err, func(ctx context.Context) error { return s.insertRelatedChecks(ctx, inserts) },
		"dispatch: related-item check not recorded", "rows", len(inserts))
}

func (s *server) retryRecord(err error, write func(context.Context) error, message string, attrs ...any) {
	logged := func(err error) []any { return append(slices.Clip(attrs), "error", err) }
	if !relatedRecordRetryable(err) {
		s.log().Warn(message, logged(err)...)
		return
	}
	if s.relatedRecordRetrying.Add(1) > relatedRecordRetryLimit {
		s.relatedRecordRetrying.Add(-1)
		s.log().Warn(message+": too many records are already being retried", logged(err)...)
		return
	}
	s.detached.Go(func() {
		defer s.relatedRecordRetrying.Add(-1)
		ctx, cancel := s.clock().WithTimeout(s.lifetime, relatedRecordRetryTimeout)
		defer cancel()
		if err := write(ctx); err != nil {
			s.log().Warn(message, logged(err)...)
		}
	})
}

func (s *server) insertRelatedChecks(ctx context.Context, inserts [][]any) error {
	tx, err := s.deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin the related_checks rows: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	batch := &pgx.Batch{}
	for _, args := range inserts {
		batch.Queue(relatedCheckInsert, args...)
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

func (s *server) persistSuggestions(ctx context.Context, source suggestionSource, suggestions *displaymodel.Suggestions) {
	type row struct {
		role string
		rank int
		item displaymodel.WriteSuggestion
	}
	rows := make([]row, 0, len(suggestions.Related)+len(suggestions.OtherProjects))
	for i, item := range suggestions.Related {
		rows = append(rows, row{role: "related", rank: i, item: item})
	}
	for i, item := range suggestions.OtherProjects {
		rows = append(rows, row{role: "other_project", rank: i, item: item})
	}
	if len(rows) == 0 {
		return
	}
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(`
			insert into write_suggestions
				(source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				 role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`,
			source.kind, nullableText(source.issueKey), nullableText(source.artifactID), nullableText(source.askID),
			source.actor.Kind, source.actor.ID, r.role, r.rank, r.item.Kind, r.item.ID, suggestedIssueKey(r.item),
		)
	}
	results := s.deps.Store.Pool.SendBatch(ctx, batch)
	for range rows {
		if _, err := results.Exec(); err != nil {
			slog.Warn("dispatch: write suggestion not recorded", "error", err)
			break
		}
	}
	_ = results.Close()
}
