package fencewrite_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/lint/fencewrite"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The scope gate lets a daemon's token past a route whose one scope is the token's own. fencewrite
// spells that scope itself, since an import of oauthwire would put the wire contracts into the
// checker, and each edit of them would check every package again.
func TestTheScopeOfADaemonsTokenPassesTheScopeGate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scopes []string
		want   fencewrite.Refusal
	}{
		{[]string{oauthwire.ScopeLegionStatus}, ""},
		{[]string{oauthwire.ScopeLegionStatus, oauthwire.ScopePerson}, fencewrite.ScopeGate},
	} {
		if got := fencewrite.OuterRefusal(fencewrite.Route{OAuthScopes: c.scopes}); got != c.want {
			t.Errorf("a route with the scopes %v is refused by %q, want %q", c.scopes, got, c.want)
		}
	}
}

func reported(t *testing.T, dir string, keep func(line string) bool) []string {
	t.Helper()
	got := linttest.Reported(t, dir, fencewrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	return slices.DeleteFunc(got, func(line string) bool { return !keep(line) })
}

func census(line string) bool {
	return strings.Contains(line, "a census of fencewrite names") || strings.Contains(line, "(fencewrite.")
}

func contextual(line string) bool {
	return strings.Contains(line, "on a context that is not the request's")
}

func unread(line string) bool {
	return strings.Contains(line, "the route reader cannot read")
}

func selecting(line string) bool {
	return strings.Contains(line, "api/method_selections.go:") || strings.Contains(line, "startup/startup.go:")
}

func at(file string, line int, function, what string) string {
	return fmt.Sprintf("cmd/tool: internal/dispatch/%s:%d: fencewrite: a route a Legion daemon's write reaches runs, in %s, %s", file, line, function, what)
}

func TestEachBareWriteADaemonRouteReachesIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), func(line string) bool {
		return !census(line) && !contextual(line) && !unread(line) && !selecting(line)
	})
	want := []string{
		at("api/settings.go", 8, "api.server.putDefaultAssignee", "a bare write: update projects set default_assignee = $1"),
		at("api/handlers.go", 16, "api.server.postComment", "a bare write: insert into comments (id) values ($1)"),
		at("api/handlers.go", 19, "the function literal at internal/dispatch/api/handlers.go:19 in api.server.postComment", "a bare write: update issues set seen = true"),
		at("api/handlers.go", 46, "api.server.postStatus", "a bare write: insert into statuses (id) values ($1)"),
		at("api/handlers.go", 108, "api.server.postDevice", "a bare write: insert into devices (id) values ($1)"),
		at("api/handlers.go", 60, "api.server.replayComment", "a bare write: update comments set replayed = true"),
		at("api/handlers.go", 66, "api.server.claimQueuedMention", "a bare write: update mention_deliveries set claimed_at = now()"),
		at("api/handlers.go", 83, "the function literal at internal/dispatch/api/handlers.go:82 in api.server.goingSearch", "a bare write: insert into search_records (q) values ($1)"),
		at("api/expressed.go", 32, "the function literal at internal/dispatch/api/expressed.go:31 in api.server.expressedReplay", "a bare write: update expressed set replayed = true"),
		at("api/lanes.go", 26, "api.server.sendOnLane", "a bare write: insert into lane_sends (id) values ($1)"),
		at("api/mentions.go", 47, "api.server.sendCommentMention", "a bare write: update mention_attempts set sent = true"),
		at("api/mentions.go", 58, "api.server.releaseMentionClaims", "a bare write: update mention_attempts set claimed_at = null"),
		at("api/mentions.go", 84, "api.server.sendStoredMention", "a bare write: update mention_attempts set stored = true"),
		at("api/mentions.go", 95, "api.server.sendForwardedMention", "a bare write: update mention_attempts set forwarded = true"),
		at("api/mentions.go", 122, "api.server.sendWrappedMention", "a bare write: update mention_attempts set wrapped = true"),
		at("api/mentions.go", 144, "api.server.sendCalledMention", "a bare write: update mention_attempts set called = true"),
		at("api/mentions.go", 186, "api.server.sendExpressedMention", "a bare write: update mention_attempts set expressed = true"),
		at("api/uploads.go", 18, "the function literal at internal/dispatch/api/uploads.go:14 in api.server.replayUpload", "a bare write: update uploads set replayed = true"),
		at("api/keyed.go", 30, "the function literal at internal/dispatch/api/keyed.go:26 in api.server.replayKeptUpload", "a bare write: update uploads set kept = true"),
		at("api/rereads.go", 27, "api.server.rereadCommentReply", "a bare write: update comments set reread = true"),
		at("api/refusals.go", 13, "api.server.refuseClaimKey", "a bare write: update claims set refused = true"),
		at("api/refusals.go", 24, "api.server.patchIssueKeyedRoute", "a bare write: update issues set keyed = true"),
		at("api/refusals.go", 35, "api.server.refuseStatusKey", "a bare write: update issues set refused = true"),
		at("api/refusals.go", 41, "api.server.authorizeClaimKey", "a bare write: update claims set authorized = true"),
		at("api/refusals.go", 48, "api.server.authorizeStoredIssue", "a bare write: update issues set released = true"),
		at("api/server.go", 48, "the function literal at internal/dispatch/api/server.go:46 in api.server.nameWriteRecipients", "a bare write: insert into write_recipients (id) values ($1)"),
		at("api/server.go", 99, "the function literal at internal/dispatch/api/server.go:97 in api.server.timesHandler", "a bare write: update handler_times set seen = true"),
		at("api/server.go", 106, "the function literal at internal/dispatch/api/server.go:104 in api.server.reportsContextEnd", "a bare write: update context_ends set seen = true"),
		at("api/callers.go", 72, "api.refusesInTheLatePart", "a bare write: update callers set refused = true"),
		at("api/callers.go", 77, "the function literal at internal/dispatch/api/callers.go:76 in api.server.gateDaemonWriter", "a bare write: update callers set judged = true"),
		at("api/callers.go", 121, "api.server.putUngated", "a bare write: update ungated set written = true"),
		at("api/raw_leases.go", 14, "api.server.postRawLease", "a bare write: update raw_lease set written = true"),
		at("api/raw_leases.go", 15, "api.server.postRawLease", "a transaction on github.com/sjawhar/envoy/internal/dispatch/store.RawLeasePool, which the commit step never joins"),
		at("api/coordination.go", 16, "api.server.postCoordination", "a bare write: insert into going_requests (id) values ('business-write')"),
		at("duty/hold.go", 29, "duty.Hold.Lapse", "a bare write: update duty_holds set expired = true"),
		at("duty/hold.go", 33, "duty.Hold.SetToken", "a bare write: update duty_holds set token = 'changed'"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

func TestEachTransactionOnAContextThatIsNotTheRequestsIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), func(line string) bool {
		return contextual(line) && !selecting(line)
	})
	tx := func(file string, line int, function, root string) string {
		return at(file, line, function, "a transaction of the shared pool on a context that is not the request's ("+root+"), so it holds no fence step")
	}
	background := func(file string, line int) string {
		return fmt.Sprintf("context.Background(), which takes no context at internal/dispatch/%s:%d", file, line)
	}
	want := []string{
		tx("api/derived.go", 17, "api.server.postDerived", background("api/derived.go", 17)),
		tx("api/expressed.go", 17, "api.server.postExpressed", background("api/expressed.go", 17)),
		tx("api/rereads.go", 33, "api.server.rereadMessageReply", background("api/rereads.go", 33)),
		tx("api/expressed.go", 23, "api.server.begin", "the parameter ctx, which api.server.postExpressed's call at internal/dispatch/api/expressed.go:15, which hands it "+background("api/expressed.go", 15)),
		tx("api/mentions.go", 48, "api.server.sendCommentMention", "the parameter ctx, which api.mentionSender.serve's call at internal/dispatch/api/mentions.go:42, "+
			"which hands it the field ctx, which no reached function fills at internal/dispatch/api/mentions.go:42"),
		tx("api/mentions.go", 85, "api.server.sendStoredMention", "the parameter ctx, which api.mentionSender.serve's call at internal/dispatch/api/mentions.go:42, "+
			"which hands it the field ctx, which no reached function fills at internal/dispatch/api/mentions.go:42"),
		tx("api/mentions.go", 96, "api.server.sendForwardedMention", "the parameter ctx, which api.mentionSender.serve's call at internal/dispatch/api/mentions.go:42, "+
			"which hands it the field ctx, which no reached function fills at internal/dispatch/api/mentions.go:42"),
		tx("api/records.go", 31, "api.server.insertRelated", "the parameter ctx, which the function literal at internal/dispatch/api/records.go:19 in api.server.recordRelated's call at internal/dispatch/api/records.go:19, "+
			"which hands it the parameter ctx, which the function literal at internal/dispatch/api/records.go:25 in api.server.retryRecord's call at internal/dispatch/api/records.go:26, "+
			"which hands it the field lifetime, which no reached function fills at internal/dispatch/api/records.go:26"),
		tx("api/sessions.go", 15, "api.server.postSession", background("api/sessions.go", 15)),
		tx("api/sessions.go", 17, "api.server.postSession", "store.WithFenceStep with a step that is not the request's at internal/dispatch/api/sessions.go:17"),
		tx("api/sessions.go", 18, "api.server.postSession", "store.WithFenceStep with a step that is not the request's at internal/dispatch/api/sessions.go:18"),
		tx("api/sessions.go", 21, "api.server.postSession", background("docs/docs.go", 39)),
		tx("api/sessions.go", 24, "api.server.postSession", background("api/sessions.go", 24)),
		tx("api/sessions.go", 26, "api.server.postSession", background("api/sessions.go", 26)),
		tx("api/sessions.go", 29, "api.server.postSession", background("api/sessions.go", 29)),
		tx("api/sessions.go", 56, "api.server.refreshStats", "the parameter ctx, which api.server.postSession's call at internal/dispatch/api/sessions.go:28, which hands it "+background("api/sessions.go", 28)),
		tx("docs/docs.go", 16, "docs.Service.Apply", "the parameter ctx, which api.server.postSession's call at internal/dispatch/api/sessions.go:22, which hands it "+background("api/sessions.go", 22)),
		tx("docs/docs.go", 70, "docs.Service.removeRoom", "the parameter ctx, which the function literal at internal/dispatch/docs/docs.go:58 in docs.Service.closeElsewhere's call at internal/dispatch/docs/docs.go:59, "+
			"which hands it "+background("docs/docs.go", 59)),
		tx("api/clocked.go", 26, "api.server.postClocked", background("api/clocked.go", 24)),
		tx("api/interface_begins.go", 25, "api.server.postInterfaced", background("api/interface_begins.go", 25)),
		tx("api/interface_begins.go", 26, "api.server.postInterfaced", background("api/interface_begins.go", 26)),
		tx("api/interface_begins.go", 27, "api.server.postInterfaced", background("api/interface_begins.go", 27)),
		tx("api/interface_begins.go", 28, "api.server.postInterfaced", background("api/interface_begins.go", 28)),
		tx("api/interface_begins.go", 45, "api.server.beginWrapped", "the parameter ctx, which api.server.postInterfaced's call at internal/dispatch/api/interface_begins.go:29, which hands it "+background("api/interface_begins.go", 29)),
		tx("api/begin_forms.go", 30, "api.server.postBeginForms", background("api/begin_forms.go", 30)),
		tx("api/begin_forms.go", 31, "api.server.postBeginForms", background("api/begin_forms.go", 31)),
		tx("api/begin_forms.go", 35, "api.server.postBeginForms", background("api/begin_forms.go", 35)),
		tx("api/begin_forms.go", 36, "api.server.postBeginForms", background("api/begin_forms.go", 36)),
		tx("api/begin_forms.go", 40, "api.server.postBeginForms", background("api/begin_forms.go", 40)),
		tx("api/begin_forms.go", 41, "api.server.postBeginForms", background("api/begin_forms.go", 41)),
		tx("api/begin_forms.go", 56, "api.server.postBeginForms", background("api/begin_forms.go", 56)),
		tx("api/begin_forms.go", 57, "api.server.postBeginForms", background("api/begin_forms.go", 57)),
		tx("api/begin_forms.go", 58, "api.server.postBeginForms", background("api/begin_forms.go", 58)),
		tx("api/begin_forms.go", 59, "api.server.postBeginForms", background("api/begin_forms.go", 59)),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

func TestEachKeyedCallbackTheRouteReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), unread)
	want := []string{
		"cmd/tool: internal/dispatch/api/rereads.go:16: fencewrite: the route reader cannot read the Reread of a route of package api " +
			"(a keyedRereads value for POST /api/v1/comments/{id}/reply that is no method of package api, as (*server).name or s.name writes one), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
		"cmd/tool: internal/dispatch/api/routes_table.go:157: fencewrite: the route reader cannot read the AuthorizeRequestKey of a route of package api " +
			"(a AuthorizeRequestKey that is no method of package api, as (*server).name or s.name writes one), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
		"cmd/tool: internal/dispatch/api/routes_table.go:158: fencewrite: the route reader cannot read the AuthorizeStoredSuccess of a route of package api " +
			"(a AuthorizeStoredSuccess that is no method of package api, as (*server).name or s.name writes one), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
		"cmd/tool: internal/dispatch/api/callers.go:113: fencewrite: the route reader cannot read the Caller of a route of package api " +
			"(a Caller of kind callerWithoutFacts, which has no facts the reader can read: ",
		"cmd/tool: internal/dispatch/api/callers.go:116: fencewrite: the route reader cannot read the Caller of a route of package api (a declaration that names no Caller), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
	}
	for _, callback := range []struct {
		field string
		line  int
	}{
		{"AuthorizeStoredSuccess", 40},
		{"AuthorizeRequestKey", 41},
		{"RefuseKey", 42},
		{"KeyedFor", 43},
		{"Replay", 44},
		{"Handler", 49},
		{"Reread", 55},
	} {
		want = append(want, fmt.Sprintf("cmd/tool: internal/dispatch/api/interface_callbacks.go:%d: fencewrite: the route reader cannot read the %s of a route of package api", callback.line, callback.field))
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

func TestRelevantDatabaseSelectionsAreRefused(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), selecting)
	const method = "github.com/sjawhar/envoy/internal/dispatch/store.Pool."
	selected := func(file string, line int, name string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/%s:%d: fencewrite: an unsupported database method value: %s", file, line, name)
	}
	selection := func(line int, name string) string {
		return selected("api/method_selections.go", line, name)
	}
	want := []string{
		selection(49, method+"Exec"),
		selection(50, method+"Exec"),
		selection(63, method+"Exec"),
		selection(71, method+"Exec"),
		selection(73, method+"Exec"),
		selection(74, method+"Exec"),
		selection(76, method+"Exec"),
		selection(78, method+"Exec"),
		selection(82, "github.com/sjawhar/envoy/internal/dispatch/api.framePool.Begin"),
		selection(85, method+"Exec"),
		selection(91, method+"Begin"),
		selection(94, method+"Query"),
		selection(95, method+"QueryRow"),
		selection(96, method+"CopyFrom"),
		selection(97, method+"SendBatch"),
		selection(98, method+"BeginTx"),
		selection(119, method+"Exec"),
		selection(129, method+"Exec"),
		selection(143, method+"Exec"),
		selection(147, method+"Exec"),
		selection(151, method+"Exec"),
		selected("startup/startup.go", 10, method+"Exec"),
		selected("startup/startup.go", 18, method+"Exec"),
		at("api/method_selections.go", 70, "api.server.postMethodSelections", "a bare write: update selection_direct set written = true"),
		at("api/method_selections.go", 113, "api.server.postMethodSelections", "a bare write: update selection_direct_expression set written = true"),
		at("api/method_selections.go", 80, "api.server.postMethodSelections", "a transaction of the shared pool on a context that is not the request's (context.Background(), which takes no context at internal/dispatch/api/method_selections.go:80)"),
		selection(207, "github.com/sjawhar/envoy/internal/dispatch/api.regressionHolds.Exec"),
		at("api/method_selections.go", 199, "api.server.postMethodRegressions", "a bare "+method+"Exec whose SQL the rule cannot read"),
		at("api/method_selections.go", 200, "api.server.postMethodRegressions", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 178, "api.server.regressionDetached", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 209, "api.server.postMethodRegressions", "a bare write: update regression_promoted set written = true"),
		at("api/method_selections.go", 194, "api.regressionWrite", "a bare write: update regression_callback set written = true"),
		at("api/method_selections.go", 226, "api.server.regressionNamedDetached", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 234, "api.regressionTupleCallback", "a bare statement for api.server.regressionTupleSQL whose SQL the rule cannot read"),
		at("api/method_selections.go", 234, "api.regressionTupleCallback", "a bare statement for api.server.regressionTupleInterface whose SQL the rule cannot read"),
		at("api/method_selections.go", 259, "api.server.postTupleInvocations", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 260, "api.server.postTupleInvocations", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 264, "api.server.postTupleInvocations", "a bare statement for api.regressionInterfaceSQL whose SQL the rule cannot read"),
		at("api/method_selections.go", 292, "api.regressionWorker.send", "a bare write: update regression_unbound_receiver set written = true"),
		at("api/method_selections.go", 333, "api.server.postReceiverAlignment", "a bare statement for api.regressionInterfaceSQL whose SQL the rule cannot read"),
		at("api/method_selections.go", 341, "api.regressionContextSlotStart", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 353, "api.regressionWorker.sendGeneric", "a bare write: update regression_generic_receiver set written = true"),
		at("api/method_selections.go", 376, "api.regressionWorker.sendIntersection", "a bare write: update regression_intersection_receiver set written = true"),
		at("api/method_selections.go", 408, "api.server.regressionUnknownCallbackStart", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 440, "api.server.regressionUnknownReturnedWrite", "a bare write: update regression_unknown_returned set written = true"),
		at("api/method_selections.go", 456, "api.server.beginCarrierContext", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 472, "api.regressionUnknownFuncContext", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 495, "api.server.regressionMixedAllowed", "a transaction of the shared pool on a context that is not the request's"),
		at("api/method_selections.go", 520, "api.server.postRecurringFields", "a transaction of the shared pool on a context that is not the request's"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}
