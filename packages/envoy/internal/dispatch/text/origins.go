package text

import "github.com/sjawhar/envoy/internal/dispatchref"

// Origins is the web origins of one Dispatch whose dashboard URLs text reads as references,
// dispatchref.Origins. The zero value names none, so text read with it reads only `dispatch://`
// references.
type Origins = dispatchref.Origins

// NewOrigins is the origins of canonical and then of each of others, in that order
// (dispatchref.NewOrigins).
func NewOrigins(canonical string, others ...string) Origins {
	return dispatchref.NewOrigins(canonical, others...)
}

// ServerOrigins is the list of origins a Dispatch server reads dashboard links of
// (dispatchref.ServerOrigins): cmd/dispatch's main and rebuild-refs, cmd/dispatch-seed and
// api.NewDeps build theirs through it, so the reference index, the document service, the API's URL
// parameters, rebuild-refs, the seed's mentions and a result line's words read one list.
func ServerOrigins(canonical string, served, former []string) Origins {
	return dispatchref.ServerOrigins(canonical, served, former)
}
