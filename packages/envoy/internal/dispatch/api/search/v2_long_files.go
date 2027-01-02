package search

import (
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type longFilesQuery struct {
	core.PageQuery `dispatch:"private"`
	Q              string     `query:"q"`
	Project        []string   `query:"project"`
	Status         *string    `query:"status"`
	Author         *string    `query:"author"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	Kind           []string   `query:"kind" enum:"issue,document,comment,ask,message"`
}

// LongFileSearchResults is a page of the files that a search finds by what stands behind their first 64 KiB, and how far
// the server has read for it. FileBytesSearched is how many bytes of each uploaded file the results and this list read
// together. It is absent where the time ran out first, and for a search that reads no text. With Filling, some long files
// wait to be prepared, and nothing of them but their first 64 KiB is read yet.
type LongFileSearchResults struct {
	core.Page[displaymodel.SearchResult] `dispatch:"private"`

	TotalCapped       bool   `json:"total_capped,omitempty"`
	State             string `json:"state" enum:"read,timed_out,off"`
	Filling           bool   `json:"filling"`
	FileBytesSearched int    `json:"file_bytes_searched,omitempty"`
}

// The states of LongFileSearchResults: every prepared file was asked, the time ran out first, and the server searches no files.
const (
	LongFilesRead     = "read"
	LongFilesTimedOut = "timed_out"
	LongFilesOff      = "off"
)

func (s *Server) longFileSearchResults(w http.ResponseWriter, r *http.Request) {
	who, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	query := core.V2Query[longFilesQuery](r)
	parameters, problem := searchParametersV2(r, searchResultsV2Query{
		PageQuery: query.PageQuery, Q: query.Q, Project: query.Project, Status: query.Status, Author: query.Author, From: query.From, To: query.To, Kind: query.Kind,
	})
	if problem != nil {
		s.WriteHandlerError(w, r, longFilesRefusal(problem))
		return
	}
	parameters.Who, parameters.Viewer = who, viewer
	results := LongFileSearchResults{State: LongFilesRead}
	var found searchkit.LongFilesFound
	switch {
	case s.Deps.Store.FileSearch == store.FileSearchOff:
		results.State = LongFilesOff
	case len(query.Kind) == 0 || slices.Contains(query.Kind, "document"):
		var err error
		if found, err = searchkit.Of(s.Server).SearchLongFiles(r.Context(), parameters); searchQueryTooComplex(err) {
			err = longFilesRefusal(errSearchQueryTooComplex())
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if found.TimedOut {
			results.State = LongFilesTimedOut
		} else if !found.ReadsNoText {
			results.FileBytesSearched = filetext.TextLimit
		}
	}
	results.Page, results.TotalCapped, results.Filling = core.NewPage(found.Items, found.Total, query.PageQuery), found.More, found.Filling
	routing.WriteJSON(w, http.StatusOK, results)
}

func longFilesRefusal(problem *apicode.Refused) *apicode.Refused {
	if problem.Code == apicode.CapExceeded {
		return problem
	}
	return core.Errorf(apicode.InvalidInput, "%s", problem.Message)
}
