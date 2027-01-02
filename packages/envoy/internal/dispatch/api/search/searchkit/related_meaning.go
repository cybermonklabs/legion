package searchkit

import (
	"cmp"
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) RelatedMeaningStage(
	ctx, crossRead context.Context, project, text string, viewer model.Viewer, pick *RelatedPick,
	excluded []string, trees bool,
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
	if err := slot.take(ctx); err != nil {
		return failed(RelatedReasonMeaningTimeout, err)
	}
	vector, err := s.embedQuery(ctx, text)
	if err != nil {
		return failed(RelatedReasonEmbedFailed, err)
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

func awaitRelatedMeaning(wait context.Context, meaning <-chan RelatedStage) (stage RelatedStage, got bool) {
	select {
	case stage := <-meaning:
		return stage, true
	case <-wait.Done():
	}
	select {
	case stage := <-meaning:
		return stage, true
	default:
		return RelatedStage{}, false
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
