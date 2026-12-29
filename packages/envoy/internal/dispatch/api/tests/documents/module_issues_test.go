//go:build testhooks

package documents_test

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/issues/{key}/events": {"", "an issue whose spec is reserved", "replies quoting their asks, by id"},
	"GET /api/v2/issues/{key}":        {"open asks"},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"issues": func() []scopedRead {
		ask := []string{"ask"}
		message := []string{"message"}
		every := scopedEveryKind
		return []scopedRead{
			{route: "/api/v2/issues/{key}/events", kinds: every(), target: scopedIssueV2("/events?limit=200"),
				texts: scopedItemsOfEvents, expect: scopedIssueEvents(), kept: true},
			{route: "/api/v2/issues/{key}/events", form: "an issue whose spec is reserved", kinds: message,
				target: scopedReserved("/api/v2/issues/", "/events?limit=200"), texts: scopedItemsOfEvents, expect: scopedNames("mR", "mRr"), kept: true},
			{route: "/api/v2/issues/{key}/events", form: "replies quoting their asks, by id", kinds: ask,
				target: func(f *scopedReadFixture) string {
					return fmt.Sprintf("/api/v2/issues/%s/events?ids=%d,%d,%d", f.issue, f.events["aRvr"], f.events["aPubr"], f.events["aSr"])
				},
				texts: scopedQuotedAsksV2, expect: scopedNames("aRv", "aPub", "aS"), kept: true},
			{route: "/api/v2/issues/{key}", form: "open asks", kinds: ask, target: scopedIssueV2("?include=open_asks"),
				texts: []scopedTextAt{{path: "open_asks[]", kind: "ask"}, {path: "open_asks[].thread.replies[]", kind: "comment"},
					{path: "open_asks[].thread.replies[].reply_block", id: scopedReadHolder}},
				expect: scopedOpenAsks()},
		}
	},
})
