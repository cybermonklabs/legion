//go:build testhooks

package documents_test

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/issues/{key}":                   answerListed,
	"GET /api/v2/issues/{key}/reference-summary": answerLive,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/issues/{key}":                   sentAt(issueDocument, issueTarget("v2", ""), nil),
	"GET /api/v2/issues/{key}/reference-summary": sentAt(issueDocument, issueTarget("v2", "/reference-summary"), nil),
})

var _ = apitest.AddRows(deletedListings, "deletedListings", map[string]deletedListing{
	"GET /api/v2/issues/{key}": {listedIn("artifacts"), true},
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"issues": {
		{route: "/api/v2/issues/{key}/events", kinds: scopedEveryKind(), target: scopedIssueV2("/events?limit=200"),
			texts: scopedItemsOfEvents, expect: scopedIssueEvents(), kept: true},
		{route: "/api/v2/issues/{key}/events", form: "an issue whose spec is reserved", kinds: []string{"message"},
			target: scopedReserved("/api/v2/issues/", "/events?limit=200"), texts: scopedItemsOfEvents, expect: scopedNames("mR", "mRr"), kept: true},
		{route: "/api/v2/issues/{key}/events", form: "replies quoting their asks, by id", kinds: []string{"ask"},
			target: func(f *scopedReadFixture) string {
				return fmt.Sprintf("/api/v2/issues/%s/events?ids=%d,%d,%d", f.issue, f.events["aRvr"], f.events["aPubr"], f.events["aSr"])
			},
			texts: scopedQuotedAsksV2, expect: scopedNames("aRv", "aPub", "aS"), kept: true},
		{route: "/api/v2/issues/{key}", form: "open asks", kinds: []string{"ask"}, target: scopedIssueV2("?include=open_asks"),
			texts: []scopedTextAt{{path: "open_asks[]", kind: "ask"}, {path: "open_asks[].thread.replies[]", kind: "comment"},
				{path: "open_asks[].thread.replies[].reply_block", id: scopedReadHolder}},
			expect: scopedOpenAsks()},
		{route: "/api/v2/issues/{key}/reference-summary", kinds: scopedEveryKind(),
			target: func(f *scopedReadFixture) string { return "/api/v2/issues/" + f.target + "/reference-summary" },
			texts: []scopedTextAt{{path: "links.deliberate[].node"}, {path: "links.mentions.items[].node"},
				{path: "linked_from.deliberate[].node"}, {path: "linked_from.mentions.items[].node"}}, expect: scopedMentioning(), etag: true},
	},
})

var _ = apitest.AddRows(scopedPlacesWithoutText, "scopedPlacesWithoutText", map[string]string{
	"GET /api/v2/issues/{key} open_asks[].thread.replies[]":                    scopedNoThread,
	"GET /api/v2/issues/{key} open_asks[].thread.replies[].reply_block":        scopedNoThread,
	"GET /api/v2/issues/{key}/reference-summary linked_from.deliberate[].node": scopedSetOnPurpose,
	"GET /api/v2/issues/{key}/reference-summary links.deliberate[].node":       scopedSetOnPurpose,
})
