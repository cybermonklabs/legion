package api // want `^headcuts: api/results_ci\.go ciUnreadDetail is an entry of headcuts\.Exempt and makes no plain cut any more: take it off the list$`

import "github.com/sjawhar/envoy/internal/dispatch/text"

// ciObserved is a listed site; ciUnreadDetail, listed beside it, is gone.
func ciObserved(output string) []string {
	var parts []string
	parts = append(parts, text.HeadRunes(output, 2000)) // allowed: a listed site
	return parts
}
