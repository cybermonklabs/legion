package searchtest

import (
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
)

const RowShape = `select 1::int, 1::int, 'document'::text, 'issue'::text,
	'SRCH-1'::text, 'Navigation instruments'::text, 'open'::text,
	null::text, null::text, null::text, null::text,
	'spec'::text, 'spec.md'::text, true,
	'0f3b7c1e-8f0a-4a2b-9c6d-2b1f5a7e4c10'::text, null::text, null::text, 0.42::float8, $1::text, $2::text,
	'` + MarkStart + `'::text, '` + MarkEnd + `'::text, true,
	1::int, $2::text, null::text[], null::text, null::text, false`

const (
	MarkStart = "\uE000"
	MarkEnd   = "\uE001"
)

func HeadlineOptionsFor(start, stop string) string {
	return "StartSel=" + start + ", StopSel=" + stop + ", " + searchroutes.HeadlineOptions
}
