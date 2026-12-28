package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

const commentPartiesDescription = "A comment delivers dispatch://agent/<session id> and dispatch://role/<token> references outside code to the named sessions and roles. Delivery is btw, aside or steer (the default). An inline [@Name](dispatch://person/<login>) link outside code or a person:<login> target adds the thread to the named person's Inbox if they can read its project and did not write the comment. A person citation without @ does not notify anyone. The response's people field lists the people reached. People do not count toward the limit of 10 session and role targets. A malformed target or an explicit person target whose login has never signed in is refused with 400 MENTION_INPUT."

func replyQuoteDescription(field, code string) string {
	return fmt.Sprintf("Beside %[1]s, quote and occurrence name the words of that block the reply quotes: quote is a run of characters of the block's plain text, its text runs joined with no markdown marks and no heading marker, and occurrence is which match of quote in that one block it is, counted from 0 with overlapping matches counted (0 where none is sent and the block holds quote once); the reply stores both. An occurrence without quote, a quote without %[1]s, an empty quote and an occurrence below 0 are each 400 %[2]s, naming the field. A quote the block's text does not hold, or an occurrence past its last match, is 404 TARGET_NOT_FOUND, and a quote it holds more than once with no occurrence is 409 TARGET_AMBIGUOUS.",
		field, code)
}

func threadPageDescription(entries, filters string) string {
	return fmt.Sprintf("?order=activity answers one page of the issue's threads in place of the list, {threads, before, remaining}: the thread with the newest last activity first, and of two with the same last activity the one with the larger id first. %[3]s A row's last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and written in UTC with six fractional digits; a deleted entry counts and an edit does not. ?limit= is how many threads a page holds at most, an integer from 1 to %[1]d, and %[2]d without it. before is the position of the page's last thread, <last_activity_at>,<id>, and null when no thread follows; ?before= with that value answers the threads that follow the position, in the same order, and a thread written in during a walk moves above it. remaining is the exact number of threads that follow the page under the same filters, counted in the same read, and is 0 only when before is null. ?author= keeps the threads that hold an entry that actor wrote: a person's login, matched with no regard to case, or a session id, matched exactly; remaining counts under it. %[4]s Without ?order= the route answers its list. Each refusal is 400 INVALID_QUERY, names the parameter and the values it takes, and answers no thread: ?limit=, ?before=, ?author= or ?person= without ?order=activity, an order other than activity, a limit that is not an integer from 1 to %[1]d, a before that is not a position this API wrote, an empty author, a person value the route does not take, and any of order, limit, before, author and person given twice.",
		contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit, entries, filters)
}
