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
	// relatedCheckAllowance is the most a write waits on its related-item check: the
	// meaning search's relatedMeaningAllowance and the time the keyword search may still need
	// after it. At its end only the keyword search can still be running, and the check answers
	// that it was not made rather than hold the write longer.
	relatedCheckAllowance = 5 * time.Second
	// relatedMeaningAllowance is the time from the check's start that the meaning search, the
	// text's embedding and then the meaning query, has to answer. Past it the check answers its
	// keyword search's result and says it searched by keywords only. searchEmbedTimeout bounds
	// the embedding alone at the same three seconds, so a slow model service costs a check no
	// more than it costs a search.
	relatedMeaningAllowance = 3 * time.Second
	// relatedRecordTimeout bounds the check's records (write_suggestions and related_checks). It
	// runs on a context of its own, not the check's, so a check that ran out of time is still
	// recorded; write_suggestions rows that cannot be written in a second are only logged, and a
	// related_checks row is retried once (relatedRecordRetryTimeout).
	relatedRecordTimeout = time.Second
	// relatedRecordRetryTimeout bounds the one retry of a record the first attempt could not
	// write in its second (retryRecord): a related_checks row, or a near_copy_checks row written
	// after its create's commit. Each insert locks every table its foreign keys name (asks,
	// artifacts, issues; projects), so a migration's ACCESS EXCLUSIVE lock on one of them holds
	// it up - just when the check, held up by the same lock, ran out of time and is the one the
	// records exist to count. Thirty seconds is well past the half second a migration waits for
	// each lock (store.MigrationLockTimeout), and the retry runs in the background, so no write
	// waits on it.
	relatedRecordRetryTimeout = 30 * time.Second
	// relatedRecordRetryLimit is the most record retries that run at once, of both kinds. Each
	// holds, or waits for, a connection of the shared pool for up to relatedRecordRetryTimeout,
	// and a lock that holds up the first attempts holds up every check's: without a bound, those
	// retries alone could take every connection the requests need.
	relatedRecordRetryLimit = 4
	// suggestionRelatedCount is "the three items most like what was just filed" (LEGION-550's spec).
	suggestionRelatedCount = 3
	// suggestionOtherProjectCount is how many answered questions of the other projects a check
	// whose write is a question offers (Suggestions.OtherProjects). Two: they stand beside the
	// project's own items, which keep their three places.
	suggestionOtherProjectCount = 2
	// crossProjectGrace is how long the check waits for the cross-project query once the
	// meaning stage has answered (awaitCrossProject); the meaning deadline cuts it shorter. The
	// check's own bound is five seconds (relatedCheckAllowance) and its recorded median is
	// 1,615 ms, so a grace of this size cannot push a median check into its allowance.
	crossProjectGrace = 300 * time.Millisecond
	// suggestionSearchDepth widens the search past suggestionRelatedCount so that three distinct
	// owners remain once an issue and its document collapse into one item.
	suggestionSearchDepth = 10
	// relatedSearchQueryTerms is how many of the chosen terms Suggestions.SearchQuery holds: enough
	// for a reader's own dispatch search to find what the check found, few enough that search's
	// AND of them still matches something.
	relatedSearchQueryTerms = 3
	// decisionBlockCheckLimit is how many of one edit's new ask blocks are checked; each past
	// it answers that its check was not made (decisionBlockChecks).
	decisionBlockCheckLimit = 5
)

// The check's outcomes and search modes, as Suggestions and related_checks hold them.
const (
	relatedFound   = "found"
	relatedNone    = "none"
	relatedNotMade = "not_made"

	relatedMeaningAndKeywords = "meaning_and_keywords"
	relatedKeywordsOnly       = "keywords_only"
)

// The reasons a check was not made, or searched by keywords alone: related_checks.reason's values
// (0139_related_checks).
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

// What a reader is told for the reasons more than one step of the check can reach.
const (
	relatedBlankTextMissing    = "the text holds no word to search for"
	relatedSearchFailedMissing = "the search behind it failed"
	relatedCancelledMissing    = "the request that ran it ended before the check finished"
	// relatedAccessTimedOut opens the text of a check whose caller's access did not answer within
	// its allowance (relatedInput.viewer), the allowance itself following.
	relatedAccessTimedOut = "the read of the caller's access did not answer within "
)

// errRelatedAllowanceEnded is the cause a check's allowance context ends with when its own
// deadline fires. A check whose context ended with any other cause stopped because the request
// that ran it ended first - its client leaving, for a write sent without an Idempotency-Key; for a
// keyed write, whose context no client's leaving ends (keyedWrites), the keyed run's own bound,
// IdempotencyRunLimit - which says nothing of how long the search takes, so it is recorded as
// cancelled rather than timeout (GET /api/v1/related-checks counts only timeout as skipped for
// time).
var errRelatedAllowanceEnded = errors.New("the related-item check's allowance ended")

// relatedAllowance is the deadline the whole check runs under: relatedCheckAllowance on every
// server the deployment builds, since register sets no suggestionTimeout, and whatever a test set
// otherwise.
func (s *server) relatedAllowance() time.Duration {
	return cmp.Or(s.suggestionTimeout, relatedCheckAllowance)
}

// relatedBounds is the context a check's work runs under and the allowance it ends at: ctx
// bounded by relatedAllowance on the server's clock (clock.Clock's WithTimeoutCause), ending with
// context.DeadlineExceeded and errRelatedAllowanceEnded as its cause so that a check whose context
// is done can tell its own deadline from the request that ran it going away (runRelatedCheck's
// callerGone), on the real clock and a test's fake alike. Every site that bounds a check uses it,
// so an ask block's per-check context inherits the edit's allowance with that same cause. The
// caller cancels, and names the allowance in what it answers. An allowance already spent ends the
// context before this returns, on either clock, which is what a case setting suggestionTimeout
// relies on.
func (s *server) relatedBounds(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	allowance := s.relatedAllowance()
	bounded, cancel := s.clock().WithTimeoutCause(ctx, allowance, errRelatedAllowanceEnded)
	return bounded, cancel, allowance
}

// relatedCheckNotRun answers, and records unless input.record is false, a check its route decided
// not to make (reason and text say why), so that write's result still says no check was made.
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

// notMadeSuggestions is the answer of a check that was not made; text says why.
func notMadeSuggestions(text string) *displaymodel.Suggestions {
	return &displaymodel.Suggestions{Outcome: relatedNotMade, Related: []displaymodel.WriteSuggestion{}, Missing: text}
}

// withSuggestions wraps a write's payload with its advice carrying the check's result, or, when
// writeAdvice answered nil (a project document has no issue state, or the write-advice read
// failed), with suggestionsOnlyAdvice: every issue and ask write answers its check.
func withSuggestions(payload any, advice *writeAdvice, suggestions *displaymodel.Suggestions) any {
	if advice != nil {
		advice.Suggestions = suggestions
		return withAdvice(payload, advice)
	}
	return withRawAdvice(payload, suggestionsOnlyAdvice{Suggestions: suggestions})
}

// decisionBlockChecks runs the related-item check for each ask block a document edit added,
// once the edit has committed, so a block whose question restates a decision already made or work
// already filed is answered with it while the writer is still at the document. The checks of the
// first decisionBlockCheckLimit blocks start at once, all under one allowance (relatedBounds), so
// the edit waits on them no longer than an issue create can wait on its one; each block past
// them answers as not made, and all of those are recorded in one round trip. A block's source is
// the document's issue, or the project document itself when it has no issue, left out of its
// results as an ask's owner is. Nil when the edit added no block.
//
// Starting at once is not searching at once. Each check's meaning stage, and each question's
// cross-project leg, holds one of the process's meaningSearchLimit-1 internal places while it
// embeds or runs its statement (meaningSlots), and they get those places in the order they ask,
// after any other check of the process that asked first. So an edit of five questions asks for up
// to ten places and has three. The fourth and fifth stages start only as earlier ones end, and a
// stage whose embedding and statement have not both answered when its meaning allowance ends
// (relatedMeaningAllowance from its check's start, the edit's) searches by keywords alone
// (meaning_timeout), whether it waited for a place or its search ran long. A leg asks for its
// place only once its stage's embedding has answered, behind the stages of the edit's later
// questions, and the check takes nothing from a leg that has not answered within its grace of
// the stage's answer (crossProjectGrace): that question offers no answered question of another
// project, and the leg's warning says whether it waited for a slot or its read did not answer
// (relatedMeaningStage).
//
// Each check reads and records under a connection mark of its own (poolguard.ForConcurrentRead): on
// the request's one mark, one check's open cursor would have the pool refuse the others' reads
// and records (poolguard.ErrNestedAcquire).
//
// viewer resolves the edit's live caller, credential and all: every check offers only items of
// the projects it may read now, and where that cannot be read the check answers it was not made.
func (s *server) decisionBlockChecks(
	ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor,
	viewer func(context.Context) (model.Viewer, error),
) []decisionBlockCheck {
	if len(blocks) == 0 {
		return nil
	}
	bounded, cancel, _ := s.relatedBounds(ctx)
	defer cancel()
	// Give the shared viewer read its own connection mark before any checks or overflow
	// records start. They run concurrently, so using bounded's mark could make one of
	// their open cursors look like a nested acquisition by the viewer read.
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

// suggestionSource identifies what a check was run for: a newly created issue, a newly created
// ask on an issue or on an unlinked project document, or an ask block a document edit added.
// At most one of issueKey and artifactID is set: the issue, or the project document the ask or
// block sits on. A check run for no source (the no-write route) sets neither.
type suggestionSource struct {
	kind       string // "issue", "ask" or "decision_block"
	issueKey   string
	artifactID string // an ask or ask block on an unlinked project document
	askID      string // set for an ask source alone
	blockID    string // set for an ask block source alone
	actor      model.Actor
}

// relatedInput is one related-item check's question.
type relatedInput struct {
	// project is the project to search; empty resolves it from source's owner.
	project string
	// text is what is checked: a new issue's title and spec, an ask's or ask block's question,
	// or the no-write route's title and text.
	text string
	// title is the part of text the chosen terms are written as (relatedTerm.Surface): a new
	// issue's or the no-write route's title, an ask's or ask block's question.
	title  string
	source suggestionSource
	// excludeIssue leaves that issue and everything it owns out of the results and out of the
	// terms' document frequencies, as an issue source's own issue is (the no-write route's
	// exclude_issue).
	excludeIssue string
	// excludeIssues leaves each of those issues and everything it owns out of the results, and
	// out of the results alone: the single exclude_issue exists to stop a text inflating the
	// rarity of its own words, and an ancestor or a descendant of the query is not the query's
	// own text, so the list's issues keep their place in the word statistics (the no-write
	// route's exclude_issues).
	excludeIssues []string
	// keywordsOnly skips the meaning search.
	keywordsOnly bool
	// question says the write is a question to a person: an ask create, a new ask block, or
	// the POST form of the related route, which `dispatch related` calls. Such a check also
	// offers the answered questions of the other projects (relatedOtherProjects). An issue
	// create and the GET form of the related route leave it false, so they offer the items of
	// the asking project alone.
	question bool
	// record writes the check's records: write_suggestions rows for an issue or ask source and one
	// related_checks row. The no-write route leaves it false.
	record bool
	// trees says the caller sent `Dispatch-Trees: 1` (wantsDisplayTrees), so each snippet an item
	// carries comes with its tree (relatedSearch). answerRelated sets it from the request
	// (wantsDisplayTrees), and a write's own check leaves it false and computes no tree.
	trees bool
	// viewer resolves what the check's caller may read under the check's allowance; a failed or
	// timed-out read makes no check. No statement binds it: each binds the grants its own
	// transaction reads for the caller the check's context carries (snapshotViewerOf, in
	// relatedKeywordSearch, relatedMeaningSearch and relatedOtherProjects), so the rows each reads
	// are held to the grants of the snapshot it reads them in.
	viewer func(context.Context) (model.Viewer, error)
}

// fixedRelatedViewer adapts a viewer already resolved by the route to a check's callback.
func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

// relatedCheckOf is relatedCheck for the caller of r, a write whose check rides its answer: the
// check offers only items of the projects that caller may read now (callerViewer, read under the
// check's allowance: relatedInput.viewer), and a caller whose access cannot be read in time
// is answered, and recorded, as a check not made.
func (s *server) relatedCheckOf(r *http.Request, input relatedInput) *displaymodel.Suggestions {
	input.viewer = func(ctx context.Context) (model.Viewer, error) {
		return s.callerViewer(r.WithContext(ctx))
	}
	return s.relatedCheck(r.Context(), input)
}

// relatedRecord is what the related_checks row of one check holds besides its source and what
// the check answered (its outcome, search mode and how many items it listed).
type relatedRecord struct {
	project   string
	reason    string
	terms     []string
	keywordMS *int
	meaningMS *int
	totalMS   int
	// tieCapped is that the statement that answered marked its answer capped: a kind's tied rows
	// outran the tie bound (relatedTieBound), so the order within a tie may not be the exact rank's.
	tieCapped bool
}

// relatedStage is one search stage's answer and how long it took from the stages' start (stage 1
// starts with the term selection, stage 2 with the embedding, both at once).
type relatedStage struct {
	response displaymodel.SearchResponse
	err      error
	reason   string // stage 2's reason for keywords only when it did not answer
	// cross is where stage 2's cross-project leg hands over what it found, nil where no leg
	// runs. The stage answers without waiting for it; the check waits for it, through its grace
	// (awaitCrossProject).
	cross <-chan []displaymodel.SearchResult
	// otherProjects is what that wait got: the answered questions of the other projects
	// (relatedOtherProjects), empty for every check whose write is not a question and for a leg
	// that failed, overran its grace or found nothing. It never decides whether the stage
	// answered: response stands whatever this holds.
	otherProjects []displaymodel.SearchResult
	took          time.Duration
}

// relatedPick is stage 1's term selection as the check and stage 2 both read it: ready is closed
// once terms and err are set, and neither is written after.
type relatedPick struct {
	ready chan struct{}
	terms relatedTerms
	err   error
}

// relatedCheck is the related-item check every issue create, ask and new ask block runs
// as a write's, and the no-write related route. It never fails and never returns nil: what it did
// not do, it says in the result. It waits at most relatedAllowance.
//
// It resolves the project when the input does not name it, then starts two things at once: stage
// 1, which picks the text's rarest words (pickRelatedTerms) and runs search's keyword query over
// them, and, when an embedder is configured and keywords alone were not asked for, the text's
// embedding followed by stage 2, search's meaning query, which fuses the same keyword arms with
// the nearest vectors. Stage 2's answer within relatedMeaningAllowance is the result, searched by
// meaning and keywords; otherwise stage 1's is, searched by keywords only, with the reason. If
// stage 1 has not answered when the allowance ends, the check was not made, for time; if the
// request that ran it goes away first, it was not made, cancelled.
//
// The source's own items are left out, each owner keeps its best-ranked item, open owners come
// before done issues, and the best three are Related. A check whose write is a question
// (input.question) and whose meaning stage answered also carries OtherProjects, the answered
// questions of the other projects nearest it in meaning (relatedMeaningStage). Unless record is
// false it then records what it offered and how it went (recordRelatedChecks).
func (s *server) relatedCheck(ctx context.Context, input relatedInput) *displaymodel.Suggestions {
	started := s.clock().Now()
	suggestions, record := s.runRelatedCheck(ctx, input, started)
	record.totalMS = int(s.clock().Now().Sub(started).Milliseconds())
	if input.record {
		s.recordRelatedChecks(ctx, relatedCheckRecord{source: input.source, suggestions: suggestions, record: record})
	}
	return suggestions
}

// runRelatedCheck is relatedCheck up to its records: the result and the related_checks row's
// fields, all but the total time.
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
	// callerGone reports that end, a context the check runs under, ended because the request that
	// ran the check went away, not because the allowance ran out. An ask block's checks run under
	// the edit's one allowance, which ends theirs with the same cause as their own.
	callerGone := func(end context.Context) bool {
		return end.Err() != nil && !errors.Is(context.Cause(end), errRelatedAllowanceEnded)
	}
	// endedBy answers a check after end, a context it runs under, has ended: timed out (missing
	// says what did not answer) when the allowance ran out, cancelled when the request went away
	// first.
	endedBy := func(end context.Context, missing string) (*displaymodel.Suggestions, relatedRecord) {
		if callerGone(end) {
			return notMade(relatedReasonCancelled, relatedCancelledMissing)
		}
		return notMade(relatedReasonTimeout, missing)
	}
	ended := func(missing string) (*displaymodel.Suggestions, relatedRecord) { return endedBy(bounded, missing) }
	// searchFailed answers a stage 1 read that failed: ended when the allowance context was done
	// by then, failed otherwise.
	searchFailed := func(err error) (*displaymodel.Suggestions, relatedRecord) {
		s.log().Warn("dispatch: related-item check not made", "error", err)
		if bounded.Err() != nil {
			return ended(timedOut)
		}
		return notMade(relatedReasonSearchFailed, relatedSearchFailedMissing)
	}

	// Read the caller's access under the allowance, before any project search.
	if input.viewer == nil {
		return searchFailed(errors.New("related check viewer was not supplied"))
	}
	viewer, err := input.viewer(bounded)
	switch {
	case err != nil && bounded.Err() != nil:
		s.log().Warn("dispatch: related-item check not made", "error", err)
		return ended(relatedAccessTimedOut + allowance.String())
	case err != nil && ctx.Err() != nil:
		// An edit's ask blocks share one read of the caller's access, made under the edit's
		// allowance (decisionBlockChecks), an ancestor of ctx and so of bounded. The read can
		// answer that allowance's end before bounded has taken it, since a context ends its
		// children only after its own Done has closed; ctx has ended by then, and its cause tells
		// the allowance from the request going away.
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
			// A document no project holds (a conversation's file): the terms' statistics and the
			// search are both per project, and searching every project would weigh words against
			// none of them.
			return notMade(relatedReasonProjectUnresolved, "the item it sits on belongs to no project")
		}
		record.project = project
	}
	project := record.project
	// A blank text has nothing to pick terms from; the same answer for stopwords alone comes from
	// the picker, which tokenizes as stored vectors are built.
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
			// Every lexeme was dropped (too common, noise, or held by the source alone): no
			// keyword matches anything, so there is no query to run.
			stage.response = displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}
		default:
			stage.response, stage.err = s.relatedKeywordSearch(keywordCtx, project, pick.terms, excluded, input.trees)
		}
		stage.took = clk.Now().Sub(stagesStarted)
		keyword <- stage
	})

	// Stage 2 runs on a context of its own ending at relatedMeaningAllowance from the check's
	// start (server.meaningBound in a test), so the embedding and the meaning query both stop
	// there and leave the rest of the allowance to stage 1. A question's cross-project leg runs
	// on that context too, so the wait for it below never outlives it either.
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
		// The cross-project leg reads on a connection mark of its own, taken only where the
		// write is a question, since no other check runs that leg. Both marks are taken here,
		// before beginMeaningScan opens the one-project transaction: Pool.Begin marks the
		// context it is given, and a later ForConcurrentRead on a marked context is refused
		// (poolguard.ErrNestedAcquire). Where this mark is refused, that leg alone is dropped and
		// the stage runs as it runs without it.
		//
		// One check held two marks; a question's makes three. One document edit runs up to
		// decisionBlockCheckLimit (5) checks at once, so an edit moves from 10 to 15
		// connections of the shared pool (store.sharedPoolSize). That is accepted.
		var crossRead context.Context
		if input.question {
			read, crossErr := poolguard.ForConcurrentRead(meaningCtx)
			if crossErr != nil {
				// The leg is dropped, and the check's own record names no reason, because a
				// contained failure of the leg records none. The guard logs
				// its own error, with a stack, only the first time a caller is refused
				// (poolguard.ForConcurrentRead), so this line is what says, at every refusal,
				// that a check offered nothing of another project because the store refused
				// the leg's connection, and not because no other project held a qualifying
				// answer.
				s.log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", "the store refused a connection for the leg", "error", crossErr)
			}
			// ForConcurrentRead returns a nil context with its error, so a
			// refusal leaves crossRead nil and relatedMeaningStage does not run the leg.
			crossRead = read
		}
		// relatedMeaningStage hands the leg's answer over on the stage it answers
		// (relatedStage.cross), and the leg runs on until the check's wait for it is over.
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
			// Both channels can be ready at once, and Go then picks between them at random,
			// which would have one check answer meaning_and_keywords and the next fall back to
			// keywords. So read the stage's channel once without blocking first and use an
			// answer that is already there. The stage answers as soon as its own query has,
			// and the wait for the cross-project leg is the check's own (below), so the leg
			// never holds the stage's answer back from this deadline.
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
	// The check holds the stage's answer while it waits for the leg, so a grace that runs to
	// the meaning deadline costs it nothing (INFRA-2337 D1, R3). meaning_ms holds the whole
	// meaning stage, that wait with it (D7).
	if answered && answer.cross != nil {
		answer.otherProjects = s.awaitCrossProject(meaningCtx, answer.cross)
		record.meaningMS = milliseconds(clk.Now().Sub(stagesStarted))
	}
	// The check needs nothing more of the meaning context: what still runs on it is a
	// cross-project leg the grace left behind, or the leg of a stage that did not answer, which
	// gives its pool connection back now rather than at the meaning deadline (D6).
	endMeaning()
	// A meaning stage cut short by the request going away did not time out, and nobody waits on
	// the keyword stage's answer.
	if callerGone(bounded) {
		return notMade(relatedReasonCancelled, relatedCancelledMissing)
	}
	if answered {
		suggestions.Search = relatedMeaningAndKeywords
		// The answered questions of the other projects are the meaning stage's alone: a check
		// that fell back to keywords offers none.
		fillOtherProjectItems(input, answer.otherProjects, suggestions)
		// Stage 1's time is recorded when it has answered by now; it is not waited for.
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
	if answer.response.TotalCapped {
		record.tieCapped = true
		s.log().Info(relatedTieCappedLine, "project", project, "search", suggestions.Search, "terms", len(record.terms))
	}

	s.fillRelatedItems(bounded, input, answer.response.Results, suggestions)
	suggestions.Outcome = relatedNone
	if len(suggestions.Related) > 0 {
		suggestions.Outcome = relatedFound
	}
	return suggestions, record
}

// relatedMeaningStage is stage 2: the text's embedding, started at once, then, once stage 1 has
// picked the terms, the meaning query over them, which leaves out the owners excluded names. Its
// reason is empty when it answered and names why it did not otherwise; ctx ends at the meaning
// allowance.
//
// crossRead is the second connection mark runRelatedCheck took for the cross-project leg, which
// it takes only where the check's own write is a question (relatedInput.question), and nil
// where it took none or the pool refused it. With a mark in hand this stage also reads the
// answered questions of the other projects (relatedOtherProjects). That leg starts as soon as
// the embedding is in hand, before the wait on pick.ready, because it needs the vector alone
// and starting it there gives it the most time. It reuses this stage's own embedding, so the
// check calls the embedding service no more often than it does without it.
//
// The stage returns its one-project answer without waiting for the cross-project read.
// awaitCrossProject applies the grace, and crossProjectDropReason classifies failures.
//
// A meaning search this stage's own context ended, and one the server ended itself at the bound
// beginSearchScan sets on each search statement (searchStatementBound), are the same thing to
// the caller: the meaning search did not answer, so the check answers by keywords alone and says
// so. Which of the two clocks ran out first is not the caller's business, and only
// one of them shows in ctx: a statement Postgres ended arrives as SQLSTATE 57014
// (searchStatementEnded) and may arrive while this stage's own context is still live, so the
// reason is read from the error too. Were it not, the bound this server holds on its own query
// would reach the writer as "meaning search failed", which is what the check says when something
// broke.
//
// The stage holds a relatedMeaningSlot during embedding and the meaning statement,
// not while it waits for keyword terms. If admission or the statement outlasts the
// allowance, the check returns keyword results. decisionBlockChecks describes the
// queue when one edit contains several questions. trees is relatedInput.trees.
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
		// The leg runs on crossRead, a mark of the meaning context, which the check ends once
		// its wait for the leg is over: an overrunning query then gives its pool connection
		// back at the grace rather than at the meaning deadline.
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
		// The check answers not made without reading this.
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

// crossProjectDropReason says why a cross-project leg that ended with err offers nothing: it never
// had a slot (errMeaningSlotWait), the check stopped waiting for it while it read (ctx, the leg's,
// ended at its grace, the meaning deadline or the request's end), or its read failed on its own.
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

// awaitCrossProject is the check's wait for its cross-project leg once the meaning stage has
// answered: what the leg found when it answers within the grace, nothing otherwise. The grace
// ends at the earlier of crossProjectGrace from now and the meaning deadline (meaningCtx's), so
// it never holds the check past the meaning allowance (INFRA-2337 D1). The leg runs on the
// meaning context too, so it ends by that deadline itself, but the wait does not depend on the
// leg seeing that.
//
// The leg's answer and the end of the grace can be ready together, and Go then picks between
// them at random; an answer that is already there when the grace ends is taken, as
// runRelatedCheck takes the stage's own.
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

// relatedKeywordSearch runs the check's keyword statement in a read-only transaction of its own,
// which it rolls back. Search's builders compose the statement's text, so the keyed-write guard
// (keyed_write_guard_test.go) cannot read it where it is sent; Postgres refuses any write in this
// transaction instead, and a transaction that is rolled back takes no commit step, so it marks no
// Idempotency-Key. trees is relatedInput.trees.
//
// The statement binds what the check's caller sees read first in this transaction
// (snapshotViewerOf), as the meaning stage's does (relatedMeaningSearch), so both legs of one
// check hold their rows to one rule, never the read the check made before it began
// (relatedInput.viewer). The transaction is REPEATABLE READ so the read and the statement read one
// snapshot, and a project the caller lost between them answers no row of it; under READ COMMITTED
// each would take a snapshot of its own. It is read only, so it meets no serialization failure.
func (s *server) relatedKeywordSearch(
	ctx context.Context, project string, picked relatedTerms, excluded []string, trees bool,
) (displaymodel.SearchResponse, error) {
	statements, err := s.relatedStatementsNow(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.relatedSearch(ctx, tx, statements.keyword, project, viewer, picked, excluded, trees)
}

// relatedMeaningSearch runs the check's meaning search in a read transaction of its own
// (beginMeaningScan), so that the check's meaning query reads the index as search's own does: it
// runs the same arms, and searchMeaningScan, which that transaction sets, is what either of them
// needs of the index scan (searchMeaningScan says what each setting is for). beginSearchScan
// sets the bound the server holds on the transaction (searchStatementBound) ahead of those
// settings, with the record of its end (searchDeadlineSetting), each of the search's two
// statements runs to that end (relatedMeaningRead), and relatedMeaningStage, the caller, reports a
// statement that bound ends as the meaning search not answering. The statements bind what the
// check's caller sees read first in this transaction (snapshotViewerOf; beginSearchScan says why),
// never the read the check made before it began (relatedInput.viewer).
func (s *server) relatedMeaningSearch(
	ctx context.Context, project string, picked relatedTerms, vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, error) {
	statements, err := s.relatedStatementsNow(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	var response displaymodel.SearchResponse
	err = s.beginMeaningScan(ctx, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
		ctx, viewer, err := snapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		// The flag is read only where it can change the statement, as search reads it
		// (runMeaningSearch): a check naming no project runs the unscoped one either way.
		filled := false
		if project != "" {
			if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
				return err
			}
		}
		response, err = relatedMeaningRead(ctx, tx, relatedMeaningStatementFor(statements, project, filled), project, viewer, picked, excluded, trees,
			embed.Literal(vector), searchMeaningFloor, s.deps.Embedder.Identity())
		return err
	})
	return response, err
}

// relatedMeaningRead runs statement, a meaning search's, on tx, its REPEATABLE READ transaction
// (beginSearchScan), with the parameters relatedSearch binds, meaning the meaning statement's
// three: the walks first, then the keyword CTEs and the page over the walks' rows (relatedWalks),
// each to the end of the transaction's bound, the deadline it records, which the walks' gates read
// too (queryWithin, searchWalkDeadline). The two read one snapshot, so the page reads every row as
// the walks did, and a row written between them is in neither. A walk past its gate
// (searchMeaningWalkCalls) ends the walks as the bound does.
func relatedMeaningRead(
	ctx context.Context, tx pgx.Tx, statement relatedStatement, project string, viewer model.Viewer, picked relatedTerms,
	excluded []string, trees bool, meaning ...any,
) (displaymodel.SearchResponse, error) {
	plain, err := relatedArguments(ctx, project, viewer, picked, nil, meaning...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	var walked []byte
	if err := queryWithin(ctx, tx, searchStatementLeft, func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&walked}, func() error { return nil })
		return err
	}, statement.walks.text, statement.walks.arguments(plain)...); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	query, arguments := statement.plain, plain
	if len(excluded) > 0 {
		if arguments, err = relatedArguments(ctx, project, viewer, picked, excluded, meaning...); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		query = statement.excluding
	}
	var response displaymodel.SearchResponse
	err = queryWithin(ctx, tx, searchStatementLeft, func(rows pgx.Rows) (err error) {
		response, err = scanRelatedRows(rows, picked, trees)
		return err
	}, query, append(arguments, walked)...)
	return response, err
}

// relatedStatementsNow is the form of the check's statements this server runs now
// (relatedPostsIndexed). Where that form reads search_items and no search items worker runs in the
// process, as in every server a test builds, it drains search_items_queue first
// (drainSearchItemsBeforeSearch), so the check reads every write committed before it, as a search
// of the present does. The drain writes search_items in the worker's stead, no part of the
// request's own work, so its transactions take no step of the request's (store.WithoutBeforeCommit):
// a keyed check writes nothing and leaves its Idempotency-Key uncommitted
// (markRequestKeyCommitted).
func (s *server) relatedStatementsNow(ctx context.Context) (relatedStatements, error) {
	posts, err := s.relatedPostsIndexed(ctx)
	if err != nil {
		return relatedStatements{}, err
	}
	if posts {
		if err := s.drainSearchItemsBeforeSearch(store.WithoutBeforeCommit(ctx)); err != nil {
			return relatedStatements{}, err
		}
	}
	return relatedStatementsFor(posts), nil
}

// relatedPostsIndexed is whether the check reads its comment, ask and message arms from
// search_items (relatedOverPostIndex): once the table's fill has finished (store.SearchItemsFillDone)
// and its post index is valid (store.SearchItemsPostSearchIndex), which a background task builds
// after a deploy that adds it. Until then the check reads those arms from the live tables
// (relatedOverLiveTables), as it does where the fill has no record. A finished fill stays finished
// and nothing drops the index at run time, so the server reads both only until it reads them so
// (server.relatedPostsRead).
func (s *server) relatedPostsIndexed(ctx context.Context) (bool, error) {
	if s.relatedPostsRead.Load() {
		return true, nil
	}
	filled, err := s.deps.Store.SearchItemsFillDone(ctx)
	switch {
	case errors.Is(err, store.ErrSearchItemsFillGone):
		return false, nil
	case err != nil || !filled:
		return false, err
	}
	built, err := s.deps.Store.SearchIndexesBuilt(ctx, store.SearchItemsPostSearchIndex)
	if err != nil || !built {
		return false, err
	}
	s.relatedPostsRead.Store(true)
	return true, nil
}

// relatedMeaningStatementFor is the meaning statement of statements for a check of project, filled
// being what embeddingProjectKeysFilled answered in the check's own transaction: the unscoped one,
// whose arms carry no project predicate, where no project is named; the scoped one, whose meaning
// arms read `e.project_key = $2`, where one is named and the fill has labelled the rows stored
// before that column; and the joined one, whose arms read the owner each of them joins, until
// it has - which is the only one of the three a row the fill has not reached can answer.
// Search picks among the same three the same way (meaningStatementFor); meaningProjectScope
// argues why there are three statements rather than one predicate.
//
// It takes no filtered case, where search's chooser does: a search narrowing by status, author
// or updated_since has to run the joined statement, whose comment arm applies those three
// inside its candidate limit, and no check can narrow by them at all - the check's own q binds
// all three empty (relatedQOpener), which is the same q every statement here opens with.
func relatedMeaningStatementFor(statements relatedStatements, project string, filled bool) relatedStatement {
	switch {
	case project == "":
		return statements.meaningEvery
	case filled:
		return statements.meaningScoped
	default:
		return statements.meaningJoined
	}
}

// relatedSearch runs the check's keyword statement with the parameters search passes its own ($1
// the chosen lexemes as a tsquery, $4 the first term for the snippet window), then the chosen
// lexemes and their idf, the keyword arms' weights (relatedArguments). An empty tsquery (no term
// chosen) matches nothing. viewer is what the check's caller sees, read on q, the check's own
// transaction (snapshotViewerOf), which the statement binds after the acting credential, as
// q.viewer.
//
// excluded is the owners the check leaves out (relatedInput.excluded). With any, the statement
// is the one whose kinds CTE filters them (relatedStatement.excluding) and they follow the
// lexemes' weights, which is why that filter reads $11 of the keyword statement; with none, the
// statement is the one without the filter.
func (s *server) relatedSearch(
	ctx context.Context, q queryer, statement relatedStatement, project string, viewer model.Viewer, picked relatedTerms,
	excluded []string, trees bool,
) (displaymodel.SearchResponse, error) {
	arguments, err := relatedArguments(ctx, project, viewer, picked, excluded)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	query := statement.plain
	if len(excluded) > 0 {
		query = statement.excluding
	}
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer rows.Close()
	return scanRelatedRows(rows, picked, trees)
}

// relatedArguments is what a statement of the check binds: search's own first eight, then
// meaning, a meaning statement's further three ($9 the vector, $10 searchMeaningFloor, $11 the
// embedder's identity), none for the keyword statement, then the chosen lexemes and their idf, the
// owners the check leaves out where excluded holds any, and last the acting credential, the
// caller's viewer and searchOriginLateral's two. viewer is what the check's caller may read now
// (relatedInput.viewer), which the statement binds after the acting credential, as q.viewer.
func relatedArguments(
	ctx context.Context, project string, viewer model.Viewer, picked relatedTerms, excluded []string, meaning ...any,
) ([]any, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return nil, err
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
	arguments := []any{picked.TSQuery, project, suggestionSearchDepth, snippetTerm, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	arguments = append(append(arguments, meaning...), lexemes, weights)
	if len(excluded) > 0 {
		arguments = append(arguments, excluded)
	}
	// The acting credential, and then the caller's viewer, follow every parameter of the check's
	// own. The check runs off the write that triggered it, on a context of its own and with no
	// credential of that writer's to hand, so it reads as one that proves no author
	// (graphstore.ProvesAuthor): a node reserved for its author is suggested to nobody, which is
	// the answer that can mislead no reader. The viewer was read from the caller's credential in
	// the transaction q reads, so the check offers no item of a project the caller may not read in
	// the snapshot its rows come from.
	// searchOriginLateral's two come last, as a search of the present that draws no tree binds
	// them: the check draws no tree, so its statements select no snippet's source.
	arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
	return appendSearchOrigins(ctx, arguments, false), nil
}

// scanRelatedRows is the check's answer from its statement's rows. A document hit's link opens the
// document with these words highlighted. The snippet carries its tree for a caller that asked for
// the trees (relatedInput.trees), which of the reads that run this check is the dashboard's alone:
// a write's own check asks for none and pays for none.
func scanRelatedRows(rows pgx.Rows, picked relatedTerms, trees bool) (displaymodel.SearchResponse, error) {
	return scanSearchRows(rows, relatedSearchQuery(picked.Terms), suggestionSearchDepth, 0, trees)
}

// relatedSearchQuery is Suggestions.SearchQuery: the best relatedSearchQueryTerms chosen terms,
// each as the title spells it where one word of the title yields it, else its lexeme.
func relatedSearchQuery(terms []relatedTerm) string {
	words := make([]string, 0, relatedSearchQueryTerms)
	for _, term := range terms[:min(len(terms), relatedSearchQueryTerms)] {
		words = append(words, cmp.Or(term.Surface, term.Lexeme))
	}
	return strings.Join(words, " ")
}

// relatedKeywordsOnlyNote is Suggestions.SearchNote: why the check searched by keywords alone.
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

// fillRelatedItems turns the search's results into Related. Everything the input excludes is
// left out first, as the statement that answered already left it out of the rows it ranked and
// paged (relatedExcludedOwners): the same rule over what came back, so an item the check must
// not offer cannot reach a reader through a statement that answered anything else. Each owner
// (an issue, or a project document) keeps one
// item, which the loop below picks, so an issue matched through its title, its spec and a
// comment fills one place, not three. Related then takes the best suggestionRelatedCount in
// relatedItemRank's order, keeping the search's order within each rank.
func (s *server) fillRelatedItems(
	ctx context.Context, input relatedInput, results []displaymodel.SearchResult, suggestions *displaymodel.Suggestions,
) {
	candidates := make([]displaymodel.SearchResult, 0, len(results))
	for _, result := range results {
		if !input.excludes(result) {
			candidates = append(candidates, result)
		}
	}

	// One item per owner: the owner's best-ranked row that is not a document, and the document
	// only when no other row of that owner reached the page. An issue and its spec share an
	// owner, and a row's label reads the issue's key and title either way, so listing the
	// document sends a reader who clicks it to /issues/KEY/spec?q=… rather than to the issue,
	// with nothing on screen to say so. Every other row an issue owns - an ask, a comment, a
	// message - carries what the document row does not. An ask row can tell the filer whether
	// the question is open, answered or closed. This is why the held document gives way to
	// any later row that is not itself a document, and not to an issue row alone. An owner's
	// rows arrive in the fused order. An owner whose document arrives ahead of its ask would
	// keep that document until the issue row
	// replaced it, and the ask - the one row that tells a filer the question is already open -
	// would be passed over. A later document is the one row that does not take the held one's
	// place: an issue owns a row per doc artifact and not its spec alone, and the fusion has
	// already ranked those rows against each other, so the first of them to arrive is the better
	// match and letting a second replace it would list the weaker document of the two.
	//
	// The owner key carries the owner's kind, so this reaches a project document's own owner too:
	// there the held row is the document itself, and a later ask or comment on it takes its
	// place. Same trade - an ask row carries a state a document row has none of - on an owner
	// that has no issue row to fall back on.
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

// fillOtherProjectItems turns the cross-project leg's results into OtherProjects: the answered
// questions of the other projects for a check whose write is a question (relatedOtherProjects).
// Everything the input excludes is left out first, the rule fillRelatedItems runs over the
// one-project items, so an item the check must not offer cannot reach a reader through this leg
// either. The best suggestionOtherProjectCount are kept, each a different ask: the statement
// already folds an ask matched through more than one window into its best one, and this keeps
// that true of whatever came back. Only answered asks qualify for this leg.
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

// resolveSuggestionProject reads the project a source's own owner belongs to, on ctx: the check's
// own bounded deadline, so this lookup cannot hold a write past it.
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

// relatedItemRank orders the check's related items: up to three open issues come before any item
// of another kind, and everything a done issue owns comes last.
//
// The rank is the item's owner, not the item's own kind. An open issue is what a filer can act
// on - fold into it, comment on it, file under it - and it is that issue whether the text
// matched its title, its spec or a comment on it, since each fills the same one place and the
// reader is given the issue's key either way. What takes a place an issue needs is an item on a
// project document: a project-level document or an answered ask on one, which a filer can read
// and nothing more (dispatch://INFRA-1160/spec, "Problem"). Ranking by the item's own kind
// instead costs recall, measured: over the 71 known duplicate pairs of INFRA it listed the
// earlier issue for 17, against 25 for the order this replaces, because a target matched
// through its spec fell below weaker matches on another issue's title.
//
// Keyword search ranks an issue already closed as a duplicate above the open issue it was closed
// into whenever its words are closer to the new filing's, which they often are (a duplicate
// restates the bug the way the next duplicate will); the open issue is the one an agent can act
// on, so done comes last whatever the item is.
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

// closedOwner reports whether result belongs to an issue that is done.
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

// suggestedIssueKey is the issue a suggested item's activity would show up on: the item's own
// key for an issue, its owner's key for anything issue-owned, nil for a project-level document,
// ask, comment or message that the outcome sweep's direct-activity signal cannot evaluate.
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

// nullableText is value, or SQL null for an empty one.
func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// relatedCheckRecord is one check's records: its source, what it answered, and the rest of its
// related_checks row.
type relatedCheckRecord struct {
	source      suggestionSource
	suggestions *displaymodel.Suggestions
	record      relatedRecord
}

// relatedCheckInsert writes one related_checks row; a row whose id exists is left as it is.
const relatedCheckInsert = `
	insert into related_checks
		(id, project_key, source_kind, source_issue_key, source_artifact_id, source_ask_id, source_block_id,
		 actor_kind, actor_id, outcome, search, reason, terms, keyword_ms, meaning_ms, total_ms, related_count, tie_capped)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
	on conflict (id) do nothing
`

// relatedTieCappedLine is the INFO line a check whose answering statement marked its answer capped
// writes, with its project, its search mode and how many terms it searched for: a kind's tied rows
// outran the tie bound (relatedTieBound), so its page may order the rows of a tie otherwise than
// the exact rank would. Its related_checks row records the same (tie_capped).
const relatedTieCappedLine = "dispatch: the related-item check's tie step reached its bound; rows tied past it keep their coordination rank alone"

// recordRelatedChecks writes what each check offered and how it went, on a context of its own
// taken from context.WithoutCancel(ctx) and bounded by relatedRecordTimeout: a check that ran out
// of its allowance is recorded too, and a write that already succeeded is never failed by its
// records, so a row that cannot be written is only logged.
//
// An issue or ask source gets its write_suggestions rows, which the outcome sweep resolves
// (persistSuggestions). Every source with a project and an owner gets one related_checks row: its
// outcome, search mode, reason, the lexemes it searched for, the stages' and the whole check's
// times, how many items it listed and whether its answer's tie step reached its bound. A check
// whose project could not be resolved has no row to write, since the row belongs to a project.
// The rows go in one transaction of the same few round trips however many there are
// (insertRelatedChecks), so an edit's ask blocks beyond decisionBlockCheckLimit, however many,
// cost no more than one.
//
// related_checks rows the first attempt could not write are tried once more in the background
// (retryRecord). Each row's id is chosen here and the insert does nothing where it exists, since
// the first attempt's statement may still land after its context gave up on it.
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
			record.keywordMS, record.meaningMS, record.totalMS, len(suggestions.Related), record.tieCapped,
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

// retryRecord tries a record's write once more in the background, when its first attempt failed
// with err for a reason a retry can cure (relatedRecordRetryable): a related_checks row
// (recordRelatedChecks) or a near_copy_checks row written after its create's commit
// (recordNearCopyCheck). The retry runs on the server's lifetime bounded by
// relatedRecordRetryTimeout, and waitBackground waits it out. At most relatedRecordRetryLimit
// retries of either record run at once, each holding or waiting on a connection of the shared
// pool; past them the record is dropped and logged under message with attrs, as it is when err is
// one a retry cannot cure or the retry fails too, so a lock that holds up every record cannot take
// the pool from the requests.
//
// write must be one that can run twice: pgx cancels a statement whose context ends only by a
// cancel request it sends afterwards, and a lock released before that request arrives lets the
// first attempt's statement land after all.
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

// insertRelatedChecks writes inserts' related_checks rows in a transaction of its own, in one
// round trip between its BEGIN and its COMMIT. A batch is built for each attempt: pgx keeps what it
// learned of a statement on the batch's queued queries, which belongs to the connection that sent
// it. The rows are no write of the request that ran the check: they record a write that has
// already committed and marked its key, so they are made outside its transaction, under a context
// with the request's commit step taken off (store.WithoutBeforeCommit), so that the record never
// marks the request's Idempotency-Key, and a failure is only logged.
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

// relatedRecordRetryable says whether a related_checks insert that failed may succeed when tried
// again: one that ran out of time, waiting on a lock, or that Postgres refused for a lock or a
// serialization conflict (SQLSTATE classes 55 and 40). Any other refusal, such as a constraint
// the row breaks (class 23), would only be refused again.
func relatedRecordRetryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	s := store.ReadSQLState(err)
	return s.TransactionRollback() || s.ObjectNotInPrerequisiteState()
}

// persistSuggestions records every item a check offered, so the outcome sweep has something to
// resolve and a later count has something to count, in one round trip (store.Pool.SendBatch): up
// to five rows, one per item. The check's own project's items come first, up to three under the
// role `related`, then the answered questions of the other projects, up to two under the role
// `other_project` (Suggestions.OtherProjects), each ranked in the order it stands in. A row that
// cannot be inserted is only logged.
//
// recordRelatedChecks calls this for an issue source and an ask source alone, so an ask create's
// cross-project offers are recorded, on an issue and on a project document alike, and a new
// ask block's offers reach no row. That is what the table admits: it keys such a row by the
// ask the offer was made on (source_ask_id, which every row of an ask source holds), and an
// ask block's check holds the document block's own id and no ask id. So the role is written
// for an ask create alone, which is what lets the records route count the writes that offered
// one by that column (relatedChecksOffersQuery).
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
