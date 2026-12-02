package api // want `^headcuts: api/status_change\.go claimedSessionName is an entry of headcuts\.Exempt and makes no plain cut any more: take it off the list$`

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// messageReplyPreview is a listed site, a function.
func messageReplyPreview(body string) string {
	return text.HeadRunes(body, 16) // allowed: a listed site
}

// replyFrame cuts a reply's parent with no entry of its own.
func replyFrame(body string) string {
	return text.HeadRunes(body, 16) // want `^headcuts: api/messages\.go replyFrame cuts Dispatch text with text\.HeadRunes: cut a head a reader draws with refs\.FirstLine, itemExcerpt or BlockExcerpt, or list the site in headcuts\.Exempt with the reason no reader draws it with its references$`
}

// replySummary sums a reply up with the one-line summary, with no entry.
func replySummary(body string) string {
	return contracts.OneLineSummary(body, 80) // want `^headcuts: api/messages\.go replySummary cuts Dispatch text with contracts\.OneLineSummary:`
}

// replyWords cuts at a word, in a function literal, with no entry.
func replyWords(body string) func() string {
	return func() string {
		head, _ := text.HeadWords(body, 40) // want `^headcuts: api/messages\.go replyWords cuts Dispatch text with text\.HeadWords:`
		return head
	}
}

// replyLine cuts with the cut that keeps references whole, and only names a plain cut in a
// comment: text.HeadRunes(body, 16).
func replyLine(body string) string {
	return text.HeadRefs(body, 16) // allowed: the cut that keeps references whole is no plain cut
}

// packageHead is cut outside any function's body.
var packageHead = text.HeadRunes("a package-level head", 4) // allowed: a declaration outside a function's body is not read
