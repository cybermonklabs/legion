package search

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	longFilesDefaultLimit = 10
	longFilesMaxLimit     = 50
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/long-file-search-results", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "The text files that q finds by what stands behind their first 64 KiB: each file once, with the passage that matches best. " +
			"A file is listed when that later text holds a word of q that its first 64 KiB lack, or completes a \"phrase\" or an OR. It can stand in GET /api/v2/search-results too. " +
			"q and the filters read as there: any word of q is enough, and \"phrase\", -word and OR hold over the whole file, which is its first 1 MiB. " +
			"author is the actor that uploaded the file first, and from and to hold its newest version. kind without document leaves nothing. " +
			"Files with more of the words come first, where a rare word counts more, and then the newest. " +
			"The list has a time limit of its own, so a page asks for it beside the results and shows the results first. " +
			"state says how far it was read: read, every prepared file was asked; timed_out, the time ran out first, and items holds what was found until then; off, this server searches no files. " +
			"total_capped says that more files may match than total counts. filling says that long files have waited for more than 10 seconds to be prepared, so they can be missing. " +
			"A q that is one issue key of a project the caller may read, and nothing else (CORE-1042), lists no file, as GET /api/v2/search-results reads no text for it; quote the key to look for it in files. " +
			fmt.Sprintf("limit 1 to %d (default %d) and offset. A q over %d characters is 400 CAP_EXCEEDED. 400 INVALID_INPUT is a q under 2 characters that is not a digit, a project that is not a project key, "+
				"a status or an author that is none, and a from not before to.", longFilesMaxLimit, longFilesDefaultLimit, contracts.SearchQueryMax),
		Handler:  (&Server{Server: s}).longFileSearchResults,
		Resource: "long-file-search-results", Kind: routing.KindCollection, CrossProject: true,
		Query:    longFilesQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: LongFileSearchResults{}},
		List:     routing.ListBounds{Default: longFilesDefaultLimit, Max: longFilesMaxLimit},
		Refusals: core.ListRefusals(core.ValuePastBoundRefusal, core.ValueInvalidRefusal),
	}
})
