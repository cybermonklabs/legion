package api

import dtext "github.com/sjawhar/envoy/internal/dispatch/text"

// renamedCut cuts through another name of the package.
func renamedCut(kept string) string {
	return dtext.HeadRunes(kept, 120) // allowed: a call is read by the name text qualifies it with, as the deleted test read it
}
