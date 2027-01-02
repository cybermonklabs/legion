//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/asks/{id}/rewrite":                 "it is null until a model rewords a question, and no planted question was reworded; TestAFinalRouteStreamsAndHidesAsTheReplacedOne shows that a hidden question's rewrite answers as a missing one's",
	"GET /api/v2/asks/{id}/rewrites/stream":         "it says something only while a model rewords a question; TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk shows that a hidden question's stream answers as a missing one then",
	"GET /api/v2/me/asks/waiting-count":             "the number of entries of the caller's Inbox, which this walk reads; TestTheCountReadsAgreeWithTheInbox holds the two together",
	"GET /api/v2/projects/{key}/asks/waiting-count": "a number of the one project that the call names; TestTheCountReadsAgreeWithTheInbox holds it to the Inbox, which this walk reads",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/asks: a source's question map",
	"GET /api/v2/asks: waiting on me, with the thread and the mark",
	"GET /api/v2/related-check-stats",
	"POST /api/v2/answers",
	"POST /api/v2/answers: a review that nobody asked for",
	"POST /api/v2/asks: a dry run on a document",
	"POST /api/v2/asks: a dry run on an issue",
	"POST /api/v2/asks: on a document",
	"POST /api/v2/asks: on an issue",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/asks",
	"GET /api/v2/asks: read by a person who does not see a private project",
	"GET /api/v2/asks: read by a token that does not name a private project",
	"GET /api/v2/me/answers",
	"GET /api/v2/me/asks/by-session",
	"GET /api/v2/me/asks/waiting-count",
})
