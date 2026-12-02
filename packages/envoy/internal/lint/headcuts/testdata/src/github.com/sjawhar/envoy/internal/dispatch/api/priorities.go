package api

import "github.com/sjawhar/envoy/internal/dispatch/text"

// priorityChangedQuote is listed, and quotes the value whole now.
func priorityChangedQuote(value string) string { // want `^headcuts: api/priorities\.go priorityChangedQuote is an entry of headcuts\.Exempt and makes no plain cut any more: take it off the list$`
	return text.HeadRefs(value, 80)
}
