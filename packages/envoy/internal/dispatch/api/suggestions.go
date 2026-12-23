package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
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
	ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor,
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
			viewer: func(context.Context) (model.Viewer, error) { return resolveViewer() },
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
	trees         bool
	viewer        func(context.Context) (model.Viewer, error)
}

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

func (s *server) relatedCheckOf(r *http.Request, input relatedInput) *displaymodel.Suggestions {
	input.viewer = func(ctx context.Context) (model.Viewer, error) {
		return s.callerViewer(r.WithContext(ctx))
	}
	return s.relatedCheck(r.Context(), input)
}

type relatedRecord struct {
	project   string
	reason    string
	terms     []string
	keywordMS *int
	meaningMS *int
	totalMS   int
}

type relatedStage struct {
	response      displaymodel.SearchResponse
	err           error
	reason        string
	cross         <-chan []displaymodel.SearchResult
	otherProjects []displaymodel.SearchResult
	took          time.Duration
}

type relatedPick struct {
	ready chan struct{}
	terms relatedTerms
	err   error
}

func (s *server) relatedCheck(ctx context.Context, input relatedInput) *displaymodel.Suggestions {
	started := s.clock().Now()
	suggestions, record := s.runRelatedCheck(ctx, input, started)
	record.totalMS = int(s.clock().Now().Sub(started).Milliseconds())
	if input.record {
		s.recordRelatedChecks(ctx, relatedCheckRecord{source: input.source, suggestions: suggestions, record: record})
	}
	return suggestions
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
	pick := &relatedPick{ready: make(chan struct{})}
	keyword := make(chan relatedStage, 1)
	s.goReadWorker(func() {
		pick.terms, pick.err = s.pickRelatedTerms(keywordCtx, s.deps.Store.Pool, project, input.text, input.title, exclusion, probeUnknownTerms)
		close(pick.ready)
		stage := relatedStage{err: pick.err}
		switch {
		case pick.err != nil || pick.terms.NoLexemes:
		case len(pick.terms.Terms) == 0:
			stage.response = displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}
		default:
			stage.response, stage.err = s.relatedKeywordSearch(keywordCtx, project, pick.terms, excluded, input.trees)
		}
		stage.took = clk.Now().Sub(stagesStarted)
		keyword <- stage
	})

	meaningAllowance := min(cmp.Or(s.meaningBound, relatedMeaningAllowance), allowance)
	var meaning chan relatedStage
	var meaningCtx context.Context
	endMeaning := context.CancelFunc(func() {})
	reason := ""
	switch {
	case input.keywordsOnly:
		reason = relatedReasonKeywordsRequested
	case s.deps.Embedder == nil:
		reason = relatedReasonNoEmbedder
	default:
		meaningCtx, endMeaning = clk.WithDeadline(bounded, started.Add(meaningAllowance))
		defer endMeaning()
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
			crossRead = read
		}
		meaning = make(chan relatedStage, 1)
		s.goReadWorker(func() {
			stage := s.relatedMeaningStage(meaningRead, crossRead, project, input.text, viewer, pick, excluded, input.trees)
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
	if meaning != nil {
		var stage relatedStage
		got := false
		select {
		case stage = <-meaning:
			got = true
		case <-meaningCtx.Done():
			select {
			case stage = <-meaning:
				got = true
			default:
				record.meaningMS = milliseconds(clk.Now().Sub(stagesStarted))
				reason = relatedReasonMeaningTimeout
			}
		}
		if got {
			record.meaningMS = milliseconds(stage.took)
			if stage.reason == "" {
				answer, answered = stage, true
			} else {
				reason = stage.reason
			}
		}
	}
	if answered && answer.cross != nil {
		answer.otherProjects = s.awaitCrossProject(meaningCtx, answer.cross)
		record.meaningMS = milliseconds(clk.Now().Sub(stagesStarted))
	}
	endMeaning()
	if callerGone(bounded) {
		return notMade(relatedReasonCancelled, relatedCancelledMissing)
	}
	if answered {
		suggestions.Search = relatedMeaningAndKeywords
		fillOtherProjectItems(input, answer.otherProjects, suggestions)
		select {
		case stage := <-keyword:
			record.keywordMS = milliseconds(stage.took)
		default:
		}
	} else {
		select {
		case stage := <-keyword:
			record.keywordMS = milliseconds(stage.took)
			if stage.err != nil {
				return searchFailed(stage.err)
			}
			answer = stage
		case <-bounded.Done():
			return ended(timedOut)
		}
		suggestions.Search = relatedKeywordsOnly
		suggestions.SearchNote = relatedKeywordsOnlyNote(reason, meaningAllowance)
		record.reason = reason
	}

	s.fillRelatedItems(bounded, input, answer.response.Results, suggestions)
	suggestions.Outcome = relatedNone
	if len(suggestions.Related) > 0 {
		suggestions.Outcome = relatedFound
	}
	return suggestions, record
}

func (s *server) relatedMeaningStage(
	ctx, crossRead context.Context, project, text string, viewer model.Viewer, pick *relatedPick, excluded []string, trees bool,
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
	if err := slot.take(ctx); err != nil {
		return failed(relatedReasonMeaningTimeout, err)
	}
	vector, err := s.embedQuery(ctx, text)
	if err != nil {
		return failed(relatedReasonEmbedFailed, err)
	}
	var cross chan []displaymodel.SearchResult
	if crossRead != nil {
		cross = make(chan []displaymodel.SearchResult, 1)
		s.goReadWorker(func() {
			results, err := s.relatedOtherProjects(crossRead, vector, project, s.deps.Embedder.Identity(), viewer)
			if err != nil {
				s.log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", crossProjectDropReason(crossRead, err), "error", err)
			}
			cross <- results
		})
	}
	select {
	case <-pick.ready:
	default:
		slot.release()
		select {
		case <-pick.ready:
		case <-ctx.Done():
			return failed(relatedReasonMeaningTimeout, nil)
		}
	}
	if pick.err != nil || pick.terms.NoLexemes {
		return failed(relatedReasonMeaningFailed, nil)
	}
	if err := slot.take(ctx); err != nil {
		return failed(relatedReasonMeaningTimeout, err)
	}
	response, err := s.relatedMeaningSearch(ctx, project, pick.terms, vector, excluded, trees)
	if err != nil {
		return failed(relatedReasonMeaningFailed, err)
	}
	return relatedStage{response: response, cross: cross}
}

func crossProjectDropReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, errMeaningSlotWait):
		return "waited for a meaning-search slot"
	case ctx.Err() != nil:
		return "the check stopped waiting before the read answered"
	default:
		return "the read failed"
	}
}

func (s *server) awaitCrossProject(meaningCtx context.Context, cross <-chan []displaymodel.SearchResult) []displaymodel.SearchResult {
	grace, endGrace := s.clock().WithTimeout(meaningCtx, cmp.Or(s.crossProjectWait, crossProjectGrace))
	defer endGrace()
	select {
	case results := <-cross:
		return results
	case <-grace.Done():
	}
	select {
	case results := <-cross:
		return results
	default:
		return nil
	}
}

func (s *server) relatedKeywordSearch(
	ctx context.Context, project string, picked relatedTerms, excluded []string, trees bool,
) (displaymodel.SearchResponse, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.relatedSearch(ctx, tx, relatedKeywordStatement, project, viewer, picked, excluded, trees)
}

func (s *server) relatedMeaningSearch(
	ctx context.Context, project string, picked relatedTerms, vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, error) {
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	filled := false
	if project != "" {
		if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
			return displaymodel.SearchResponse{}, err
		}
	}
	return s.relatedSearch(ctx, tx, relatedMeaningStatementFor(project, filled), project, viewer, picked, excluded, trees,
		embed.Literal(vector), searchMeaningFloor, s.deps.Embedder.Identity())
}

func relatedMeaningStatementFor(project string, filled bool) relatedStatement {
	switch {
	case project == "":
		return relatedMeaningStatement
	case filled:
		return relatedMeaningScopedStatement
	default:
		return relatedMeaningJoinedStatement
	}
}

func (s *server) relatedSearch(
	ctx context.Context, q queryer, statement relatedStatement, project string, viewer model.Viewer, picked relatedTerms,
	excluded []string, trees bool, meaning ...any,
) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	snippetTerm := ""
	if len(picked.Terms) > 0 {
		snippetTerm = cmp.Or(picked.Terms[0].Surface, picked.Terms[0].Lexeme)
	}
	lexemes := make([]string, len(picked.Terms))
	weights := make([]float64, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index], weights[index] = term.Lexeme, term.IDF
	}
	args := []any{picked.TSQuery, project, suggestionSearchDepth, snippetTerm, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	args = append(append(args, meaning...), lexemes, weights)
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
	return scanSearchRows(rows, relatedSearchQuery(picked.Terms), suggestionSearchDepth, 0, trees)
}

func relatedSearchQuery(terms []relatedTerm) string {
	words := make([]string, 0, relatedSearchQueryTerms)
	for _, term := range terms[:min(len(terms), relatedSearchQueryTerms)] {
		words = append(words, cmp.Or(term.Surface, term.Lexeme))
	}
	return strings.Join(words, " ")
}

func relatedKeywordsOnlyNote(reason string, meaningAllowance time.Duration) string {
	switch reason {
	case relatedReasonNoEmbedder:
		return "meaning search is off on this server"
	case relatedReasonMeaningTimeout:
		return "meaning search did not answer within " + meaningAllowance.String()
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

func (s *server) fillRelatedItems(
	ctx context.Context, input relatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions,
) {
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
	picked := related[:min(len(related), suggestionRelatedCount)]
	states, err := relatedAskStates(ctx, s.deps.Store.Pool, picked)
	if err != nil {
		s.log().Warn("dispatch: related items carry no ask state", "error", err)
	}
	for _, result := range picked {
		suggestions.Related = append(suggestions.Related, suggestionFromResult(result, states[result.ID]))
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
		 actor_kind, actor_id, outcome, search, reason, terms, keyword_ms, meaning_ms, total_ms, related_count)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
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
		inserts = append(inserts, []any{
			uuid.New(), record.project, source.kind, nullableText(source.issueKey), nullableText(artifactID),
			nullableText(source.askID), nullableText(source.blockID), source.actor.Kind, source.actor.ID,
			suggestions.Outcome, nullableText(suggestions.Search), nullableText(record.reason), record.terms,
			record.keywordMS, record.meaningMS, record.totalMS, len(suggestions.Related),
		})
	}
	if len(inserts) == 0 {
		return
	}
	err := s.insertRelatedChecks(ctx, inserts)
	if err == nil {
		return
	}
	s.retryRecord(ctx, err, func(ctx context.Context) error { return s.insertRelatedChecks(ctx, inserts) },
		"dispatch: related-item check not recorded", "rows", len(inserts))
}

// A record's retry takes the Legion fence's step over from request, the context of the request
// whose record it is (store.FenceStepOf), so a raise between attempts still refuses its commit.
func (s *server) retryRecord(request context.Context, err error, write func(context.Context) error, message string, attrs ...any) {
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
		ctx, cancel := s.clock().WithTimeout(store.WithFenceStep(s.lifetime, store.FenceStepOf(request)), relatedRecordRetryTimeout)
		defer cancel()
		if err := write(ctx); err != nil {
			s.log().Warn(message, logged(err)...)
		}
	})
}

// execRecord runs statement, a record's write, in a transaction of its own taken
// store.WithoutBeforeCommit: it runs after the request's own transactions marked its key, and it
// keeps the request's Legion fence step, so the record of a daemon's write is refused when a raise
// returned before it commits (going_request_posts, search_records).
func (s *server) execRecord(ctx context.Context, statement string, args ...any) error {
	tx, err := s.deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// insertRelatedChecks takes one round trip between its BEGIN and its COMMIT, and one more for a
// Legion daemon's write, whose fence step sends its own batch before the COMMIT. The rows record a
// write that already committed and marked its key, so they are made under a context with the
// request's commit step taken off (store.WithoutBeforeCommit), which keeps the fence step.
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

// The rows persistSuggestions writes commit after the request marked its key. Their transaction is
// taken store.WithoutBeforeCommit as insertRelatedChecks takes its: it keeps the request's fence
// step, so a raise between the request's commit and the suggestions' commit still refuses these
// rows.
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
	tx, err := s.deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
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
