package api // want `^headcuts: api/status_change\.go claimedSessionName is an entry of headcuts\.Exempt and makes no plain cut any more: take it off the list$`

import "github.com/sjawhar/envoy/internal/dispatch/text"

// checkStatesCIAt cuts the settler's own words on a CI read it could not make.
func checkStatesCIAt(detail string) string {
	return text.HeadRunes(detail, 16) // allowed: a listed site
}
