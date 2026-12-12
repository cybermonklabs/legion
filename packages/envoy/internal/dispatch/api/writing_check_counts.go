package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const writingCheckCountsDays = 14
const writingCheckCountsMostDays = int(store.WritingCheckCountedRetention / (24 * time.Hour))
const writingCheckCountsUnreadable = "no writing-check counts are this credential's to read: the counts cover every project, and this credential may not read every project"

type writingCheckCountsQuery struct {
	pageQuery
	First string `query:"first"`
	Last  string `query:"last"`
}

func (s *server) getWritingCheckCounts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var everyProject bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !everyProject {
		writeError(w, r, apicode.NotFound, writingCheckCountsUnreadable)
		return
	}
	query := v2Query[writingCheckCountsQuery](r)
	now := s.clock().Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	last := today
	if query.Last != "" {
		last, err = time.Parse(time.DateOnly, query.Last)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, "last must be a UTC day, YYYY-MM-DD")
			return
		}
	}
	first := last.AddDate(0, 0, 1-writingCheckCountsDays)
	if query.First != "" {
		first, err = time.Parse(time.DateOnly, query.First)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, "first must be a UTC day, YYYY-MM-DD")
			return
		}
	}
	if first.After(last) || last.Sub(first) > time.Duration(writingCheckCountsMostDays-1)*24*time.Hour || first.Before(today.AddDate(0, 0, 1-writingCheckCountsMostDays)) {
		writeError(w, r, apicode.InvalidQuery, "first and last must name an ordered range of at most 366 UTC days, starting no earlier than 365 days before today")
		return
	}
	counts, err := s.deps.Store.CountWritingCheck(r.Context(), first, last, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, counts)
}

const WritingCheckEventSweepInterval = 24 * time.Hour

// RunWritingCheckEventSweep runs at startup and daily, on the ordinary pool without a lease.
func RunWritingCheckEventSweep(ctx context.Context, database *store.Store) {
	ticks := clock.NewTicker(clock.Real(), WritingCheckEventSweepInterval, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if _, err := database.SweepWritingCheckEvents(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: writing check event sweep failed", "error", err)
			}
			ticks.Next()
		}
	}
}
