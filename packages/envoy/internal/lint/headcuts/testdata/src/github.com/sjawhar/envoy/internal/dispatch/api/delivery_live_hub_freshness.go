package api

import "github.com/sjawhar/envoy/internal/dispatch/text"

// freshnessError cuts the reconcile error a live hub's freshness frame carries.
func freshnessError(lastError string) string {
	return text.HeadRunes(lastError, 16) // allowed: a listed site
}
