package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// The local setting gates the extra source columns without changing the keyword, meaning and
// related statements' parameter numbering. It is transaction-scoped, so a pooled connection
// cannot pass a request's tree policy or cut on to another read. Related searches never enable it.
const searchOriginSourcesSetting = `set local dispatch.search_snippet_sources = 'on'`

func (s *server) beginSnippetScan(ctx context.Context, scan []string, bound time.Duration, trees bool) (pgx.Tx, error) {
	if !trees {
		return s.beginSearchScan(ctx, scan, bound)
	}
	settings := make([]string, len(scan), len(scan)+2)
	copy(settings, scan)
	settings = append(settings, searchOriginSourcesSetting)
	if cut, atCut := asof.CutFrom(ctx); atCut {
		// Cut.String is a validated timestamp, not request SQL.
		settings = append(settings, `set local dispatch.search_snippet_cut = '`+cut.String()+`'`)
	}
	return s.beginSearchScan(ctx, settings, bound)
}

var searchOriginLateralSQL = `  left join lateral (select r.id as id) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select ` + askSearchPiecesOf("origin_ask") + ` from asks origin_ask where origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)) end as pieces
     where current_setting('dispatch.search_snippet_sources', true) = 'on'
       and r.kind not in ('comment', 'message')
       and strpos(src.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or nullif(current_setting('dispatch.search_snippet_cut', true), '') is null then true
                else not exists (` + asof.AsksWordingUnknownSQL("array[origin_hit.id]::text[]", "nullif(current_setting('dispatch.search_snippet_cut', true), '')::timestamptz") + `) end
  ) origin on true
`
