package api

import (
	"cmp"
	"errors"
	"net/http"
	"time"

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
	if !s.requireEveryProjectReader(w, r, writingCheckCountsUnreadable) {
		return
	}
	query := v2Query[writingCheckCountsQuery](r)
	now := s.clock().Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	last := today
	var err error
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
	counts, err := s.deps.Store.CountWritingCheck(r.Context(), first, last, query.Limit, query.Offset, s.writingCheckCountsBound)
	if errors.Is(err, store.ErrWritingCheckCountsTimedOut) {
		s.writeHandlerError(w, r, errorf(apicode.WritingCheckCountsTimeout,
			"the writing-check counts did not finish within their %s bound, so they are unknown: this is not a count of zero; try again later",
			cmp.Or(s.writingCheckCountsBound, store.WritingCheckCountsStatementTimeout)))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, counts)
}
