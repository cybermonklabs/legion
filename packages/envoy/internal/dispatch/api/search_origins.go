package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// searchSnippetOriginMissEvent reports a hit drawn without task-comment ordinals because its
// snippet could not be traced to its source.
const searchSnippetOriginMissEvent = "dispatch: a search snippet's source could not be traced"

// searchOriginLateral selects the whole text behind a snippet and an ask's authored pieces.
// The scan uses them to trace task-form comments (pmdoc.DisplaySearchSnippetJSON). Two parameters
// follow the acting credential at seen and the caller's viewer at seen+1: seen+2 enables sources
// only for tree requests, and seen+3 is the request's cut, or null at the present
// (appendSearchOrigins). An ask whose wording is unknown at that cut supplies neither column.
// Only parameter numbers enter the statement text, so changing these values keeps the same
// prepared statement.
func searchOriginLateral(seen int) string {
	sources, cut := searchParam(seen+2)+"::boolean", searchParam(seen+3)+"::timestamptz"
	return `  left join lateral (select r.id as id) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select ` + askSearchPiecesOf("origin_ask") + ` from asks origin_ask where origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)) end as pieces
     where ` + sources + `
       and r.kind not in ('comment', 'message')
       and strpos(snippet_source.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or ` + cut + ` is null then true
                else not exists (` + asof.AsksWordingUnknownSQL("array[origin_hit.id]::text[]", cut) + `) end
  ) origin on true
`
}

// appendSearchOrigins binds whether the caller draws trees and the request's cut, or SQL null
// for a read of the present. Both follow the statement's acting credential and caller's viewer.
func appendSearchOrigins(ctx context.Context, arguments []any, trees bool) []any {
	var cut *time.Time
	if at, held := asof.CutFrom(ctx); held {
		instant := at.Time()
		cut = &instant
	}
	return append(arguments, trees, cut)
}
