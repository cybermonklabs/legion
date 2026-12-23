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
	// relatedWriteSearchBudget is how long a write's two search steps, the near-copy gate's and
	// the related-item check's, may take together before the check stops waiting on its meaning
	// half (writeMeaningDeadline). The budget of the two is 250 ms at p95; the 50 ms past this one
	// are for the check's work once it has chosen its answer (fillRelatedItems). Past it a write's
	// check still takes the meaning half's answer where that comes before its keyword half's, and
	// answers by keywords alone otherwise (meaning_timeout). The no-write related routes keep
	// relatedMeaningAllowance.
	relatedWriteSearchBudget = 200 * time.Millisecond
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
	// records exist to count. Thirty seconds is well past the five a migration waits for a lock
	// (pgmigrate.LockTimeout), and the retry runs in the background, so no write waits on it.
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
// (0139_related_checks). search_failed also names why a check that answered from its meaning
// stage ranked by meaning alone: stage 1's match of the chosen words failed, so the meaning
// statement read no keyword rows (relatedMeaningStage).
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
// once the edit has committed (at committed), so a block whose question restates a decision
// already made or work already filed is answered with it while the writer is still at the
// document. The checks of the first decisionBlockCheckLimit blocks start at once, all under one
// allowance (relatedBounds), so the edit waits on them no longer than an issue create can wait on
// its one; each block past them answers as not made, and all of those are recorded in one round
// trip. A block's source is the document's issue, or the project document itself when it has no
// issue, left out of its results as an ask's owner is. Nil when the edit added no block.
//
// An edit runs no near-copy gate, so each check waits on its meaning half until the
// write's search budget from the commit has passed (writeMeaningDeadline), or until its keyword
// half answers where that is later. Its text is embedded only as its check starts: the request
// holds no ask block, which only the documents the edit was applied to say.
//
// Starting at once is not searching at once. Each check's meaning stage, and each question's
// cross-project leg, holds one of the process's meaningSearchLimit-1 internal places while it
// embeds or runs its statement (meaningSlots), and they get those places in the order they ask,
// after any other check of the process that asked first. So an edit of five questions asks for up
// to ten places and has three. The fourth and fifth stages start only as earlier ones end, and a
// stage whose embedding and statement have not both answered by its check's deadline searches by
// keywords alone (meaning_timeout), whether it waited for a place or its search ran long. A leg
// asks for its place only once its stage's embedding has answered, behind the stages of the
// edit's later questions, and the check takes nothing from a leg that has not answered within its
// grace of the stage's answer (crossProjectGrace), which its check's deadline also ends: that
// question offers no answered question of another project, and the leg's warning says whether it
// waited for a slot or its read did not answer (relatedMeaningStage).
//
// Each check reads and records under a connection mark of its own (poolguard.ForConcurrentRead): on
// the request's one mark, one check's open cursor would have the pool refuse the others' reads
// and records (poolguard.ErrNestedAcquire).
//
// viewer resolves the edit's live caller, credential and all: every check offers only items of
// the projects it may read now, and where that cannot be read the check answers it was not made.
func (s *server) decisionBlockChecks(
	ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor, committed time.Time,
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
	// meaningBy is a write's deadline on its meaning half (writeMeaningDeadline): the check waits
	// on that half until then, or until its keyword half answers where that is later. Zero for the
	// no-write related routes, whose meaning half has relatedMeaningAllowance from the check's
	// start.
	meaningBy time.Time
	// embedding is the write's embedding of its text, started when its request was read
	// (startRelatedEmbedding), which the meaning half reads instead of embedding text itself; nil
	// where the check embeds its text as it starts.
	embedding *relatedEmbedding
	// trees says the caller sent `Dispatch-Trees: 1` (wantsDisplayTrees), so each snippet an item
	// carries comes with its tree (relatedSearch). answerRelated sets it from the request
	// (wantsDisplayTrees), and a write's own check leaves it false and computes no tree.
	trees bool
	// viewer resolves what the check's caller may read under the check's allowance; a failed or
	// timed-out read makes no check. No read of the check binds it: stage 1's pick and match and
	// each search statement bind the grants their own transaction reads for the caller the check's
	// context carries (snapshotViewerOf, in relatedKeywordSearch, relatedMeaningSearch and
	// relatedOtherProjects), so the rows each reads are held to the grants of the snapshot it reads
	// them in.
	viewer func(context.Context) (model.Viewer, error)
}

// fixedRelatedViewer adapts a viewer already resolved by the route to a check's callback.
func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

// relatedWriteBudget is the write's search budget: relatedWriteSearchBudget on every server the
// deployment builds, and whatever a test set otherwise (writeSearchBudget).
func (s *server) relatedWriteBudget() time.Duration {
	return cmp.Or(s.writeSearchBudget, relatedWriteSearchBudget)
}

// writeMeaningDeadline is the moment a write's related-item check stops waiting on its meaning
// half: once the write's earlier search step (spent, the near-copy gate's time, for an issue
// create) and the check's own time, which runs from committed, the write's commit, have together
// taken the write's search budget. The embedding's own time is not part of it: the call runs
// beside both steps.
func (s *server) writeMeaningDeadline(committed time.Time, spent time.Duration) time.Time {
	return committed.Add(s.relatedWriteBudget() - spent)
}

// relatedEmbedding is a write's embedding of its text for its related-item check, started as soon
// as the request is read (startRelatedEmbedding), so that the call overlaps the near-copy gate and
// the write. done closes once vector and err are set.
type relatedEmbedding struct {
	done   chan struct{}
	vector []float32
	err    error
	stop   context.CancelFunc
	// mu guards called and answered, when the embedding call started and returned, which the
	// create's access-log line reads while the call may still run (took).
	mu       sync.Mutex
	called   time.Time
	answered time.Time
}

// startRelatedEmbedding starts the embedding of text for a write's related-item check, on a
// context of its own under ctx, which end stops: the check ends it once it has chosen its answer,
// and the write's handler once it answers. The call holds a meaning place while it runs, as a
// check's own embedding does (relatedMeaningStage). Nil where the server has no embedder or text
// is blank, which leaves the check nothing to embed.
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

// end stops the embedding where it still runs. It is nil-safe and may be called more than once.
func (e *relatedEmbedding) end() {
	if e != nil {
		e.stop()
	}
}

// took is how long the embedding call has run by now, or ran where it has returned; nil where no
// call started (no embedding, or one stopped while it waited for its meaning place).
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
	// crossProject is what the check's answer took of its cross-project leg; zero where that
	// answer is no meaning stage's answer to a question, the one answer that can carry the leg's.
	crossProject crossProjectOutcome
}

// relatedStage is one search stage's answer and how long it took from the stages' start, which
// is both stages' own: stage 1's time holds the drain and the term selection, which it makes in
// its own transaction, and stage 2's holds the embedding.
type relatedStage struct {
	response displaymodel.SearchResponse
	err      error
	reason   string // stage 2's reason for keywords only when it did not answer
	// cross is where stage 2's cross-project leg hands over what it found, and leg is what the
	// check's wait for it reads besides; both are nil where no leg runs. The stage answers without
	// waiting for the leg; the check waits for it, through its grace (awaitCrossProject).
	cross <-chan []displaymodel.SearchResult
	leg   *crossProjectLeg
	// otherProjects is what that wait got: the answered questions of the other projects
	// (relatedOtherProjects), empty for every check whose write is not a question and for a leg
	// that failed, overran its grace or found nothing. It never decides whether the stage
	// answered: response stands whatever this holds.
	otherProjects []displaymodel.SearchResult
	took          time.Duration
	// keywordsFailed says stage 2 answered with no keyword rows because stage 1's match failed
	// (relatedPick.matchErr), so its answer ranks by meaning alone.
	keywordsFailed bool
	// viewer is what stage 2's own transaction read of what the caller sees (relatedMeaningSearch),
	// which the check holds the cross-project leg's answer to (otherProjects): the leg read the
	// caller's grants in a transaction of its own, which may have read them before the caller lost
	// a project.
	viewer model.Viewer
}

// relatedPick is stage 1's term selection and match as the check and stage 2 both read them:
// ready is closed once terms and err are set, and matched once matches and matchErr are set,
// always after ready; none of them is written after.
type relatedPick struct {
	ready chan struct{}
	terms relatedTerms
	err   error
	// matched closes on the rows relatedKeywordMatchesQuery answered for terms, which stage 1 reads
	// before its keyword statement and stage 2 binds into its meaning statement, or on the error
	// that read ended with. A pick that failed, found no lexeme or chose no term has neither.
	matched  chan struct{}
	matches  relatedMatches
	matchErr error
}

// chose sets the terms and closes ready. A pick that failed, found no lexeme or chose no term has
// no match to read, so it closes matched as well.
func (pick *relatedPick) chose(terms relatedTerms, err error) {
	pick.terms, pick.err = terms, err
	close(pick.ready)
	if err != nil || len(terms.Terms) == 0 {
		pick.found(relatedMatches{}, nil)
	}
}

// found sets the match and closes matched.
func (pick *relatedPick) found(matches relatedMatches, err error) {
	pick.matches, pick.matchErr = matches, err
	close(pick.matched)
}

// relatedCheck is the related-item check every issue create, ask and new ask block runs
// as a write's, and the no-write related route. It never fails and never returns nil: what it did
// not do, it says in the result. It waits at most relatedAllowance.
//
// It resolves the project when the input does not name it, then starts two things at once: stage
// 1, which, in one transaction, reads what the caller sees, picks the text's rarest words under
// that read (pickRelatedTerms), reads the rows of the project they match once
// (relatedMatchKeywords) and runs search's keyword query over those rows, and, when an embedder is
// configured and keywords alone were not asked for, stage 2, which takes the text's embedding (the
// write's own, started with its request, where it has one) and runs search's meaning query over
// the rows stage 1 matched, which fuses the same keyword arms with the nearest vectors. Stage 2's
// answer is the result, searched by meaning and keywords, where it comes within
// relatedMeaningAllowance, or, for a write's check, by the write's deadline (input.meaningBy) or
// before stage 1 answers where that is later; otherwise stage 1's is, searched by keywords only,
// with the reason, and stage 2 stops. Where stage 1's match fails, stage 2 still answers, from no
// keyword rows and so by meaning alone, and the check records the reason search_failed. If stage
// 1 has not answered when the allowance ends, the check was not made, for time; if the request
// that ran it goes away first, it was not made, cancelled.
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
	pick := &relatedPick{ready: make(chan struct{}), matched: make(chan struct{})}
	keyword := make(chan relatedStage, 1)
	s.goReadWorker(func() {
		var stage relatedStage
		// Where no search items worker runs, the queue is drained first, as the worker would, so
		// the pick and both stages read every write committed before the check.
		if stage.err = s.drainSearchItemsBeforeSearch(keywordCtx); stage.err != nil {
			pick.chose(relatedTerms{}, stage.err)
		} else {
			stage.response, stage.err = s.relatedKeywordSearch(keywordCtx, project, input.text, input.title, exclusion, excluded, input.trees, pick)
		}
		stage.took = clk.Now().Sub(stagesStarted)
		keyword <- stage
	})

	// Stage 2 runs on a context of its own ending at relatedMeaningAllowance from the check's
	// start (server.meaningBound in a test), so the embedding and the meaning query both stop
	// there and leave the rest of the allowance to stage 1. A question's cross-project leg runs
	// on that context too, so the wait for it below never outlives it either. The check's wait on
	// the stage ends earlier for a write's check, at meaningWait's end (input.meaningBy), and once
	// the check has chosen its answer it ends the stage and the write's own embedding.
	meaningAllowance := min(cmp.Or(s.meaningBound, relatedMeaningAllowance), allowance)
	defer input.embedding.end()
	var meaning chan relatedStage
	var meaningCtx, meaningWait context.Context
	endMeaning := context.CancelFunc(func() {})
	reason := ""
	// crossRefused says the store refused the cross-project leg's connection, so the leg never ran.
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
				// The leg is dropped: the check's own reason stays empty, because a contained
				// failure of the leg is no reason of the check's, and its leg is recorded as
				// no_connection where the stage answers. The guard logs
				// its own error, with a stack, only the first time a caller is refused
				// (poolguard.ForConcurrentRead), so this line is what says, at every refusal,
				// that a check offered nothing of another project because the store refused
				// the leg's connection, and not because no other project held a qualifying
				// answer.
				s.log().Warn("dispatch: the related-item check offers no answered question of another project",
					"reason", "the store refused a connection for the leg", "error", crossErr)
			}
			crossRefused = crossErr != nil
			// ForConcurrentRead returns a nil context with its error, so a
			// refusal leaves crossRead nil and relatedMeaningStage does not run the leg.
			crossRead = read
		}
		// relatedMeaningStage hands the leg's answer over on the stage it answers
		// (relatedStage.cross), and the leg runs on until the check's wait for it is over.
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
	// early is stage 1's answer where the wait on stage 2 took it.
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
	// The check holds the stage's answer while it waits for the leg, so a grace that runs to
	// the meaning deadline costs it nothing (INFRA-2337 D1, R3). meaning_ms holds the whole
	// meaning stage, that wait with it (D7). A write's check waits for the leg no later than its
	// deadline, which meaningWait carries.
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
	// The check needs nothing more of the meaning context: what still runs on it is a
	// cross-project leg the grace left behind, or the leg of a stage that did not answer, which
	// gives its pool connection back now rather than at the meaning deadline (D6). A write's own
	// embedding stops with it.
	endMeaning()
	input.embedding.end()
	// A meaning stage cut short by the request going away did not time out, and nobody waits on
	// the keyword stage's answer.
	if callerGone(bounded) {
		return notMade(relatedReasonCancelled, relatedCancelledMissing)
	}
	if answered {
		suggestions.Search = relatedMeaningAndKeywords
		if answer.keywordsFailed {
			record.reason = relatedReasonSearchFailed
		}
		// The answered questions of the other projects are the meaning stage's alone: a check
		// that fell back to keywords offers none.
		fillOtherProjectItems(input, answer.otherProjects, suggestions)
		// Stage 1's time is recorded when it has answered by now; it is not waited for.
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
		suggestions.Search = relatedKeywordsOnly
		waited := meaningAllowance.String()
		if !input.meaningBy.IsZero() {
			waited = "the write's " + s.relatedWriteBudget().String() + " search budget"
		}
		suggestions.SearchNote = relatedKeywordsOnlyNote(reason, waited)
		record.reason = reason
	}

	s.fillRelatedItems(bounded, input, answer.response.Results, suggestions)
	suggestions.Outcome = relatedNone
	if len(suggestions.Related) > 0 {
		suggestions.Outcome = relatedFound
	}
	return suggestions, record
}

// relatedMeaningStage is stage 2: the text's embedding, started at once (or the write's own
// embedding, started with its request, where it has one), then, once stage 1 has picked the terms
// and read the rows they match (relatedPick.matched), the meaning query over those rows, which
// leaves out the owners excluded names. Where that match failed, the meaning query reads no
// keyword rows and the stage answers by meaning alone (keywordsFailed): a failure of the keyword
// half takes none of the meaning half's offers away. Its reason is empty when it answered and
// names why it did not otherwise; ctx ends at the meaning allowance, or earlier where the check
// stops waiting on the stage.
//
// crossRead is the second connection mark runRelatedCheck took for the cross-project leg, which
// it takes only where the check's own write is a question (relatedInput.question), and nil
// where it took none or the pool refused it. With a mark in hand this stage also reads the
// answered questions of the other projects (relatedOtherProjects). That leg starts as soon as
// the embedding is in hand, before the wait on pick.matched, because it needs the vector alone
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
// not while it waits for stage 1's terms and rows. If admission or the statement outlasts the
// allowance, the check returns keyword results. decisionBlockChecks describes the
// queue when one edit contains several questions. A write's own embedding holds a slot of its
// own while it runs (startRelatedEmbedding), so the stage takes one only for its statement.
// trees is relatedInput.trees.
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
		// The leg runs on crossRead, a mark of the meaning context, which the check ends once
		// its wait for the leg is over: an overrunning query then gives its pool connection
		// back at the grace rather than at the meaning deadline.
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
		// The check answers not made without reading this.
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

// The reasons related_checks gives for a cross-project leg the check's answer carries nothing of
// (crossProjectOutcome).
const (
	crossProjectGraceEnded   = "grace_ended"
	crossProjectSlotWait     = "slot_wait"
	crossProjectReadFailed   = "read_failed"
	crossProjectNoConnection = "no_connection"
)

// RelatedCrossProjectDropReasons are the words recordRelatedChecks stores as the reason a check's
// answer carries nothing of its cross-project leg.
var RelatedCrossProjectDropReasons = []string{crossProjectGraceEnded, crossProjectSlotWait, crossProjectReadFailed, crossProjectNoConnection}

// crossProjectDropReason says why a cross-project leg that ended with err offers nothing: it never
// had a slot (errMeaningSlotWait), the check stopped waiting for it while it read (ctx, the leg's,
// ended at its grace, the meaning deadline or the request's end), or its read failed on its own.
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

// crossProjectDropWords is how the warning of a leg that ended with an error says each reason
// crossProjectDropReason gives.
var crossProjectDropWords = map[string]string{
	crossProjectSlotWait:   "waited for a meaning-search slot",
	crossProjectGraceEnded: "the check stopped waiting before the read answered",
	crossProjectReadFailed: "the read failed",
}

// crossProjectLeg is a cross-project leg a question's meaning stage started, as the check's wait
// for it reads it (awaitCrossProject). started is when it started, on the server's clock. The leg
// sets reading once it holds its meaning-search slot (relatedOtherProjects), so a leg the check
// stops waiting for before then is told from one cut in its read. It sets took and reason before it
// hands its results over, and the check reads them only once it has those results.
type crossProjectLeg struct {
	started time.Time
	reading atomic.Bool
	took    time.Duration
	reason  string
}

// crossProjectOutcome is what related_checks records of a check's cross-project leg: took, the
// leg's time from its start to its answer or to the end of the check's wait for it, nil for a leg
// that never started; and reason, empty where the check's answer carries the leg's answer, and why
// it carries nothing of the leg otherwise. The zero outcome is that of a check that waited for no
// leg.
type crossProjectOutcome struct {
	took   *int
	reason string
}

// columns is o as cross_project_ms, cross_project_dropped and cross_project_drop_reason, all three
// null for the zero outcome.
func (o crossProjectOutcome) columns() (took *int, dropped, reason any) {
	if o == (crossProjectOutcome{}) {
		return nil, nil, nil
	}
	return o.took, o.reason != "", nullableText(o.reason)
}

// awaitCrossProject is the check's wait for its cross-project leg once the meaning stage has
// answered: what the leg found when it answers within the grace, nothing otherwise, and what the
// check's answer took of the leg. The grace ends at the earlier of crossProjectGrace from now and
// meaningCtx's end, the meaning deadline or, for a write's check, the write's own
// (relatedInput.meaningBy), so it never holds the check past either. The leg runs on the meaning
// context too, so it ends by the meaning deadline itself, but the wait does not depend on the leg
// seeing that.
//
// A leg whose answer the check takes keeps its own time and reason. A leg the grace ends first is
// timed from its start to that end, and dropped as slot_wait where it did not yet hold its
// meaning-search slot, as grace_ended where it was reading.
//
// The leg's answer and the end of the grace can be ready together, and Go then picks between
// them at random; an answer that is already there when the grace ends is taken, as
// runRelatedCheck takes the stage's own.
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

// answered is the outcome of a leg whose answer the check took.
func (leg *crossProjectLeg) answered() crossProjectOutcome {
	return crossProjectOutcome{took: milliseconds(leg.took), reason: leg.reason}
}

// awaitRelatedMeaning is the check's wait on its meaning stage, which runs on meaningCtx: the
// stage's answer (got) where it comes before wait ends. For a write's check (untilKeyword), wait
// ends at the write's deadline, and the stage's answer is still taken where it comes after that
// but before stage 1 answers; early is stage 1's answer where this wait read it.
//
// The stage's answer and the end of a wait can be ready together, and Go then picks between them
// at random, which would have one check answer meaning_and_keywords and the next fall back to
// keywords. So once a wait ends, the stage's channel is read once without blocking and an answer
// already there is used. The stage answers as soon as its own query has, and the wait for the
// cross-project leg is the check's own (awaitCrossProject), so the leg never holds the stage's
// answer back from this wait.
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

// relatedKeywordSearch is stage 1's reads, in a read-only transaction of its own, which it rolls
// back: the pick of text's terms (pickRelatedTerms), which it hands to pick (relatedPick.chose),
// then the match of those terms (relatedMatchKeywords), whose rows, or the error it ended with, it
// hands to pick (relatedPick.found) before it reads on, so that stage 2 reads the same rows
// without matching them again, and then the check's keyword statement over those rows. pick's
// ready and matched are closed once each on every path. text, title and exclusion are what
// pickRelatedTerms reads; excluded and trees are relatedInput's. Search's builders compose
// relatedKeywordStatement's text, so the keyed-write guard (keyed_write_guard_test.go) cannot read
// it where it is sent; Postgres refuses any write in this transaction instead, and a transaction
// that is rolled back takes no commit step, so it marks no Idempotency-Key.
//
// The pick, the match and the statement bind what the check's caller sees read first in this
// transaction (snapshotViewerOf), as the meaning stage's statement does (relatedMeaningSearch),
// never the read the check made before it began (relatedInput.viewer), so a project the caller
// lost before this read lends no word to the pick. The transaction is REPEATABLE READ so the
// read, the pick, the match and the statement read one snapshot, and a project the caller lost
// between them answers no row of it; under READ COMMITTED each would take a snapshot of its own.
// It is read only, so it meets no serialization failure.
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
	picked, err := s.pickRelatedTerms(ctx, tx, project, text, title, exclusion, model.Actor{}, viewer, dropUnheldTerms)
	pick.chose(picked, err)
	switch {
	case err != nil:
		return displaymodel.SearchResponse{}, err
	case len(picked.Terms) == 0:
		// The text holds no lexeme, or every one was dropped (too common, noise, or held by the
		// source alone): no keyword matches anything, so there is no query to run.
		return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}, nil
	}
	matches, err := relatedMatchKeywords(ctx, tx, project, viewer, picked)
	pick.found(matches, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.relatedSearch(ctx, tx, relatedKeywordStatement, project, viewer, picked, matches, excluded, trees, nil)
}

// relatedMatches is what relatedKeywordMatchesQuery answered for a check, one element of each
// slice for each matched row: its kind, its id, its written time and its rank. Both stages bind
// it as it was read (relatedOpener), so the two read the same rows ranked the same way.
type relatedMatches struct {
	kinds     []string
	ids       []string
	writtenAt []time.Time
	ranks     []float64
}

// arguments is m as the check's statements bind it, in relatedOpener's order.
func (m relatedMatches) arguments() []any {
	return []any{m.kinds, m.ids, m.writtenAt, m.ranks}
}

// relatedMatchKeywords runs relatedKeywordMatchesQuery for picked on q: the rows of project the
// chosen lexemes match that viewer may be given, read as one who proves no author (relatedSearch
// says why), each with the check's rank of it.
func relatedMatchKeywords(
	ctx context.Context, q queryer, project string, viewer model.Viewer, picked relatedTerms,
) (relatedMatches, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return relatedMatches{}, err
	}
	// The match goes unnamed (pgx.QueryExecModeCacheDescribe), so Postgres plans it for its values
	// on every run. A connection's prepared statement may run a generic plan from its sixth run,
	// and that plan does not know the project: it reads the whole of search_items and tests each of
	// the project's rows against each lexeme's tsquery, where the plan for the values probes the GIN
	// index once for each lexeme. On the production-sized seed the median create's match took
	// 3,288.4 ms under the generic plan against 68.7 ms for its values.
	rows, err := q.Query(ctx, relatedKeywordMatchesQuery,
		append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, viewer, picked)...)...)
	if err != nil {
		return relatedMatches{}, err
	}
	defer rows.Close()
	var matches relatedMatches
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			return relatedMatches{}, err
		}
		matches.kinds, matches.ids = append(matches.kinds, kind), append(matches.ids, id)
		matches.writtenAt, matches.ranks = append(matches.writtenAt, written), append(matches.ranks, rank)
	}
	if err := rows.Err(); err != nil {
		return relatedMatches{}, err
	}
	return matches, nil
}

// relatedMatchArguments is relatedKeywordMatchesQuery's parameters for a check of project, read
// for viewer, that chose picked: the chosen lexemes as a tsquery, the project, the lexemes and
// their idf in one order, and the acting credential, as relatedSearch binds it, and the viewer.
func relatedMatchArguments(project string, viewer model.Viewer, picked relatedTerms) []any {
	lexemes := make([]string, len(picked.Terms))
	weights := make([]float64, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index], weights[index] = term.Lexeme, term.IDF
	}
	return []any{picked.TSQuery, project, lexemes, weights, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

// relatedMeaningSearch runs the check's meaning statement in a read transaction of its own
// (beginMeaningScan), so that the check's meaning query reads the index as search's own does: it
// runs the same arms, and searchMeaningScan, which that transaction sets, is what either of them
// needs of the index scan (searchMeaningScan says what each setting is for). beginSearchScan
// sets the bound the server holds on the statement (searchStatementBound) ahead of those
// settings, and relatedMeaningStage, the caller, reports a statement that bound ends as the
// meaning search not answering. The reads and the statement bind what the check's caller sees
// read first in this transaction (snapshotViewerOf; beginSearchScan says why), never the read the
// check made before it began (relatedInput.viewer), and it answers that read with the response. The
// keyword arms read matches, the rows stage 1 matched under the grants its own transaction read
// (relatedKeywordSearch), and test no access of their own.
//
// Once the meaning_vectors fill is done with DISPATCH_MEANING_VECTOR_ARMS on, the issue, ask and
// message arms read the check's project as a search of that one project reads it: as a meaning
// queue of its slices, each read exactly below its kind's crossover and walked above it with the
// walk forced, at the one-project depths, and the statement binds the rows their candidate
// statements answered (relatedMeaningBoundStatement). The queue runs on this transaction alone
// (runRelatedMeaningQueue). Otherwise the arms read the project exactly from embeddings inside the
// statement (relatedMeaningStatementFor), as before the fill.
func (s *server) relatedMeaningSearch(
	ctx context.Context, project string, picked relatedTerms, matches relatedMatches,
	vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, model.Viewer, error) {
	// The fill's record is read before the check's transaction takes its connection, as search
	// reads it (runMeaningSearch).
	vectorsFilled := s.meaningVectorsFilled(ctx)
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	// Every matched row is of project (relatedKeywordCoordination), so where this read no longer
	// reads project, which the caller lost since stage 1's read, none of them is kept, and the
	// statement ranks by meaning alone.
	if !viewerReads(viewer, project) {
		matches = relatedMatches{}
	}
	identity := s.deps.Embedder.Identity()
	meaning := []any{embed.Literal(vector), searchMeaningFloor, identity}
	// The check's vector arms reach the check's project, where viewer may read it, as a search's
	// arms do (runMeaningSearch); its statement holds no arm of the vector forms, so their kinds are
	// left out of its reach.
	scope := searchParameters{project: project, viewer: viewer, clock: s.clock()}.withStatementArms()
	if vectorsFilled && s.deps.MeaningVectors != nil {
		queue, err := s.runRelatedMeaningQueue(ctx, tx, scope, searchMeaningVectorArms, meaningVectorReadProjects(scope), vector, identity)
		if err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
		vectors := append(append(meaningVectorBindings(queue.reach()), true), queue.answers(searchMeaningVectorArms)...)
		response, err := s.relatedSearch(ctx, tx, relatedMeaningBoundStatement, project, viewer, picked, matches, excluded, trees, vectors, meaning...)
		return response, viewer, err
	}
	filled, err := s.embeddingProjectKeysFilled(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	reach, err := meaningVectorReachBeforeFill(ctx, tx, scope)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	response, err := s.relatedSearch(ctx, tx, relatedMeaningStatementFor(filled), project, viewer, picked, matches, excluded, trees,
		meaningVectorBindings(reach), meaning...)
	return response, viewer, err
}

// runRelatedMeaningQueue runs arms' meaning queue over their slices of projects for a related read
// like parameters, with the query's vector, on tx, the read's own transaction, and on no helper: a
// related read holds one of the related places (relatedMeaningSlot), and so one connection, and the
// places bound how many run at once. tx reads the reach and takes its lock first, which no other
// connection of the read waits on, so no lock cycle forms. Every item runs within a search
// statement's bound from now (searchBounds), and the statement after them within what is left of it.
func (s *server) runRelatedMeaningQueue(
	ctx context.Context, tx pgx.Tx, parameters searchParameters, arms []*meaningVectorArmKind, projects []string, vector []float32, identity string,
) (*meaningQueue, error) {
	bound, _ := s.searchBounds(ctx)
	clock := parameters.boundClock()
	deadline := clock.Now().Add(bound)
	queue := s.newMeaningQueue(parameters, arms, projects, false, deadline, identity, nil)
	if err := queue.join(ctx, tx, vector); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(clock.Now()))); err != nil {
		return nil, err
	}
	return queue, nil
}

// relatedMeaningStatementFor is the meaning statement a check runs with its vector arms held
// inline, before the meaning_vectors fill is done or with DISPATCH_MEANING_VECTOR_ARMS off, filled
// being what embeddingProjectKeysFilled answered in the check's own transaction: the scoped one,
// whose meaning arms read `e.project_key = $2`, where the fill has labelled the rows stored before
// that column, and the joined one, whose arms read the owner each of them joins, until it has -
// which is the only one of the two a row the fill has not reached can answer. Search picks the same
// way (meaningStatementFor); meaningProjectScope argues why there are two statements rather than
// one predicate.
//
// It takes no filtered case, where search's chooser does: a search narrowing by status, author
// or updated_since has to run the joined statement, whose comment arm applies those three
// inside its candidate limit, and no check can narrow by them at all - the check's own q binds
// all three empty (relatedQOpener), which is the same q every statement here opens with.
func relatedMeaningStatementFor(filled bool) relatedStatement {
	if filled {
		return relatedMeaningScopedBeforeFillStatement
	}
	return relatedMeaningJoinedBeforeFillStatement
}

// relatedSearch runs one of the check's statements over its matched rows with the parameters
// search passes its own ($1 the chosen lexemes as a tsquery, $4 the first term for the snippet
// window), then meaning, the meaning query's further three ($9 the vector, $10 searchMeaningFloor,
// $11 the embedder's identity), none for the keyword query, then matches, the rows the chosen
// lexemes matched with their ranks (relatedMatches), which the keyword arms read. With no term
// chosen there are no matches, so the meaning query then ranks by meaning alone. viewer is what the
// check's caller sees, read on q, the check's own transaction (snapshotViewerOf), which the
// statement binds after the acting credential, as q.viewer.
//
// excluded is the owners the check leaves out (relatedInput.excluded). With any, the statement
// is the one whose kinds CTE filters them (relatedStatement.excluding) and they follow the
// matched rows, which is why that filter reads $13 of the keyword statement and $16 of the
// meaning one; with none, the statement is the one without the filter. vectors is what the meaning
// statement binds after every other parameter (relatedMeaningVectors): its vector arms' reach, and
// for the form that binds its meaning queue's rows the gate and those rows after it; none for the
// keyword statement.
func (s *server) relatedSearch(
	ctx context.Context, q queryer, statement relatedStatement, project string, viewer model.Viewer, picked relatedTerms,
	matches relatedMatches, excluded []string, trees bool, vectors []any, meaning ...any,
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
	// The acting credential, and then the caller's viewer, follow every parameter of the check's
	// own. The check runs off the write that triggered it, on a context of its own and with no
	// credential of that writer's to hand, so it reads as one that proves no author
	// (graphstore.ProvesAuthor): a node reserved for its author is suggested to nobody, which is
	// the answer that can mislead no reader. The viewer was read from the caller's credential in
	// the transaction q reads, so the check offers no item of a project the caller may not read in
	// the snapshot its rows come from.
	// searchOriginLateral's two come last, as a search of the present that draws no tree binds
	// them: the check draws no tree, so its statements select no snippet's source.
	args = append(args, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
	args = appendSearchOrigins(ctx, args, false)
	args = append(args, vectors...)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer rows.Close()
	// A document hit's link opens the document with these words highlighted.
	// The snippet carries its tree for a caller that asked for the trees (relatedInput.trees),
	// which of the reads that run this check is the dashboard's alone: a write's own check asks
	// for none and pays for none.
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
// waited names what the meaning search had to answer within: the meaning allowance, or a write's
// search budget.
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
		 actor_kind, actor_id, outcome, search, reason, terms, keyword_ms, meaning_ms, total_ms, related_count,
		 cross_project_ms, cross_project_dropped, cross_project_drop_reason)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
	on conflict (id) do nothing
`

// recordRelatedChecks writes what each check offered and how it went, on a context of its own
// taken from context.WithoutCancel(ctx) and bounded by relatedRecordTimeout: a check that ran out
// of its allowance is recorded too, and a write that already succeeded is never failed by its
// records, so a row that cannot be written is only logged.
//
// An issue or ask source gets its write_suggestions rows, which the outcome sweep resolves
// (persistSuggestions). Every source with a project and an owner gets one related_checks row: its
// outcome, search mode, reason, the lexemes it searched for, the stages' and the whole check's
// times, how many items it listed and what its answer took of its cross-project leg
// (crossProjectOutcome). A check whose project could not be resolved has no row to
// write, since the row belongs to a project. The rows go in one transaction of the same few round
// trips however many there are (insertRelatedChecks), so an edit's ask blocks beyond
// decisionBlockCheckLimit, however many, cost no more than one.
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
