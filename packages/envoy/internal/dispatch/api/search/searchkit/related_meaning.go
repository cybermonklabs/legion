package searchkit

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

var errMeaningVectorsNotFilled = errors.New("the fill of meaning_vectors is not done")

func (s *Server) meaningVectorsFilled(ctx context.Context) error {
	switch s.meaningVectorsFillOn(ctx, s.Deps.Store.Pool) {
	case core.FillDone:
		return nil
	case core.FillUnread:
		return errMeaningFillUnread
	}
	return errMeaningVectorsNotFilled
}

func (s *Server) StartRelatedEmbedding(ctx context.Context, text string) *RelatedEmbedding {
	if s.Deps.Embedder == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	clk := s.Clock()
	embedCtx, stop := context.WithCancel(ctx)
	embedding := &RelatedEmbedding{done: make(chan struct{}), stop: stop}
	if !s.GoReadWorker(store.WithoutAttempt(embedCtx), func() {
		defer close(embedding.done)
		if embedding.err = s.meaningVectorsFilled(embedCtx); embedding.err != nil {
			return
		}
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
			if errors.Is(err, errMeaningVectorsNotFilled) {
				return RelatedStage{reason: RelatedReasonNoEmbedder}
			}
			if errors.Is(err, errMeaningFillUnread) {
				return failed(RelatedReasonMeaningFailed, err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return failed(RelatedReasonMeaningTimeout, err)
			}
			return failed(RelatedReasonEmbedFailed, err)
		}
		vector = embedding.vector
	} else {
		if err := s.meaningVectorsFilled(ctx); err != nil {
			if errors.Is(err, errMeaningVectorsNotFilled) {
				return RelatedStage{reason: RelatedReasonNoEmbedder}
			}
			return failed(RelatedReasonMeaningFailed, err)
		}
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
		if !s.GoReadWorker(ctx, func() {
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
