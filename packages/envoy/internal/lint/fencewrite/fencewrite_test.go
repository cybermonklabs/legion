package fencewrite_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/fencewrite"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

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

func at(file string, line int, function, what string) string {
	return fmt.Sprintf("cmd/tool: internal/dispatch/%s:%d: fencewrite: a route a Legion daemon's write reaches runs, in %s, %s", file, line, function, what)
}

// From the write routes a Legion daemon's credential reaches the fence's wrapper on (a POST of a
// route file, one that needs the legion-status scope the daemon holds, one any credential may call,
// a row of the settings scope that names the controller rule, and the rows of /api/v1 and
// /api/v2), each bare write is reported where it is made: in a handler; in the work a handler hands
// the server's background tracker; in the Replay a call in a row's declaration builds, and in the
// callback a call that call is handed returns (replayUpload's), and so in each replay keyedReplays
// builds (replayKeptUpload's), which no route's declaration names; in the Reread, the RefuseKey,
// the KeyedFor, the AuthorizeRequestKey and the AuthorizeStoredSuccess a row's declaration names
// (rereadCommentReply, refuseClaimKey, patchIssueKeyedRoute, authorizeClaimKey,
// authorizeStoredIssue); in a function written into a field of keyedRoute that no call reaches
// (refuseStatusKey); in a layer
// routeLayers puts inside fenceDaemonWrites, in one whose call's result is only handed to such a
// layer (reportsContextEnd), and in one handed in turn to that one (routeOwnHandler's
// timesHandler); in a function a call returns that a struct field of another package holds
// (going.Request's Search); in a function reached only through the field a constructor's
// parameter fills, handed on from the constructor that names it (newMentionSender to
// newMentionSenderOn); in one a helper returns into a variable that is handed to that constructor
// (startStoredMentionSender) or to the one that hands it on (startForwardedMentionSender), the
// variable passed first through a function that returns its parameter (startWrappedMentionSender),
// one passed through a method that returns its parameter, called as a method expression, whose
// receiver is its first argument (startExpressedMentionSender), or a call through a variable that
// holds what a helper returns (startCalledMentionSender); and in
// one handed on from one package's first function to another's (relay.Forward to lane.New). What
// the rule leaves is not: a read; a GET; the raise; a route whose OAuth scopes the daemon lacks,
// that only a person signed in at a browser may call, or that belongs to the deployment; a layer
// outside the fence's check, also where a layer inside it
// hands back the handler it is handed (passReads); the stops; the allowed functions; the shared
// pool's transactions on the request's context; the Replay a declaration names that writes in a
// transaction; the AuthorizeRequestKey and AuthorizeStoredSuccess callbacks that write in
// transactions (authorizeFencedClaim, authorizeFencedStoredIssue); a callback held in a variable of
// the same name that fills a field no route runs
// (startMentionLog); and one handed to an interface method whose one implementation stores it in
// the field a route runs (startLater), since a call of an interface method fills no
// implementation's field.
func TestEachBareWriteADaemonRouteReachesIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), func(line string) bool { return !census(line) && !contextual(line) && !unread(line) })
	want := []string{
		at("api/settings.go", 8, "api.server.putDefaultAssignee", "a bare write: update projects set default_assignee = $1"),
		at("api/handlers.go", 17, "api.server.postComment", "a bare write: insert into comments (id) values ($1)"),
		at("api/handlers.go", 20, "the function literal at internal/dispatch/api/handlers.go:20 in api.server.postComment", "a bare write: update issues set seen = true"),
		at("api/handlers.go", 47, "api.server.postStatus", "a bare write: insert into statuses (id) values ($1)"),
		at("api/handlers.go", 109, "api.server.postDevice", "a bare write: insert into devices (id) values ($1)"),
		at("api/handlers.go", 61, "api.server.replayComment", "a bare write: update comments set replayed = true"),
		at("api/handlers.go", 67, "api.server.claimQueuedMention", "a bare write: update mention_deliveries set claimed_at = now()"),
		at("api/handlers.go", 84, "the function literal at internal/dispatch/api/handlers.go:83 in api.server.goingSearch", "a bare write: insert into search_records (q) values ($1)"),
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
		at("api/server.go", 47, "the function literal at internal/dispatch/api/server.go:45 in api.server.nameWriteRecipients", "a bare write: insert into write_recipients (id) values ($1)"),
		at("api/server.go", 104, "the function literal at internal/dispatch/api/server.go:102 in api.server.timesHandler", "a bare write: update handler_times set seen = true"),
		at("api/server.go", 111, "the function literal at internal/dispatch/api/server.go:109 in api.server.reportsContextEnd", "a bare write: update context_ends set seen = true"),
		at("api/coordination.go", 16, "api.server.postCoordination", "a bare write: insert into going_requests (id) values ('business-write')"),
		at("duty/hold.go", 29, "duty.Hold.Lapse", "a bare write: update duty_holds set expired = true"),
		at("duty/hold.go", 33, "duty.Hold.SetToken", "a bare write: update duty_holds set token = 'changed'"),
		at("api/saved_methods.go", 87, "api.server.postSavedMethods", "a bare write: update saved_methods set cross_package = true"),
		at("api/saved_methods.go", 90, "api.server.postSavedMethods", "a bare write: update saved_methods set interface_bound = true"),
		at("api/saved_methods.go", 93, "api.server.postSavedMethods", "a bare write: update saved_methods set interface_expression = true"),
		at("api/saved_methods.go", 98, "api.server.postSavedMethods", "a transaction on github.com/jackc/pgx/v5/pgxpool.Pool, which the commit step never joins"),
		at("api/saved_methods.go", 107, "api.server.savedStatements", "a bare write: update saved_methods set bound_exec = true"),
		at("api/saved_methods.go", 108, "api.server.savedStatements", "a bare write: update saved_methods set bound_query = true"),
		at("api/saved_methods.go", 109, "api.server.savedStatements", "a bare write: update saved_methods set bound_row = true"),
		at("api/saved_methods.go", 110, "api.server.savedStatements", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_methods.go", 111, "api.server.savedStatements", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
		at("api/saved_methods.go", 120, "api.server.savedStatements", "a bare write: update saved_methods set expressed_exec = true"),
		at("api/saved_methods.go", 121, "api.server.savedStatements", "a bare write: update saved_methods set expressed_query = true"),
		at("api/saved_methods.go", 122, "api.server.savedStatements", "a bare write: update saved_methods set expressed_row = true"),
		at("api/saved_methods.go", 123, "api.server.savedStatements", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_methods.go", 124, "api.server.savedStatements", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
		at("api/saved_methods.go", 130, "api.server.savedStatements", "a bare write: update saved_methods set aliased_exec = true"),
		at("api/saved_methods.go", 140, "api.server.savedStatements", "a bare write: update saved_methods set possible_exec = true"),
		at("api/saved_methods.go", 142, "api.server.savedStatements", "a bare write: update saved_methods set direct_exec = true"),
		at("api/saved_methods.go", 144, "api.server.savedStatements", "a bare write: update saved_methods set direct_query = true"),
		at("api/saved_methods.go", 146, "api.server.savedStatements", "a bare write: update saved_methods set direct_row = true"),
		at("api/saved_values.go", 18, "api.server.postSavedValues", "a bare write: update saved_values set returned = true"),
		at("api/saved_values.go", 28, "api.server.postSavedValues", "a bare write: update saved_values set field = true"),
		at("api/saved_values.go", 32, "api.server.postSavedValues", "a bare write: update saved_values set parameter = true"),
		at("api/saved_flows.go", 33, "api.server.postSavedFlows", "a bare write: update saved_flows set copied_parameter = true"),
		at("api/saved_flows.go", 39, "api.server.postSavedFlows", "a bare write: update saved_flows set returned_local = true"),
		at("api/saved_flows.go", 43, "api.server.postSavedFlows", "a bare write: update saved_flows set immediate = true"),
		at("api/saved_flows.go", 51, "api.server.postSavedFlows", "a bare write: update saved_flows set tuple_result = true"),
		at("api/saved_flows.go", 61, "api.server.postSavedFlows", "a bare write: update saved_flows set converted = true"),
		at("api/saved_flows.go", 69, "api.server.postSavedFlows", "a bare write: update saved_flows set asserted = true"),
		at("api/saved_flows.go", 73, "api.server.postSavedFlows", "a bare write: update saved_flows set copied_return = true"),
		at("api/saved_flows.go", 75, "api.server.postSavedFlows", "a bare write: update saved_flows set carried = true"),
		at("api/saved_flows.go", 135, "api.server.runSavedMethods", "a bare write: update saved_flows set stale_callers = true"),
		at("api/saved_escapes.go", 24, "api.server.postSavedEscapes", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_escapes.go", 30, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_escapes.go", 33, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
		at("api/saved_escapes.go", 40, "api.server.postSavedEscapes", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_escapes.go", 50, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_escapes.go", 52, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
		at("api/saved_escapes.go", 56, "api.server.postSavedEscapes", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_escapes.go", 61, "api.server.postSavedEscapes", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_escapes.go", 63, "api.server.postSavedEscapes", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_escapes.go", 64, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_escapes.go", 65, "api.server.postSavedEscapes", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
		at("api/saved_escapes.go", 74, "api.savedForwardEscape", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_edge_cases.go", 78, "api.server.postSavedEdgeCases", "a bare write: update saved_edge_cases set package_direct = true"),
		at("api/saved_edge_cases.go", 81, "api.server.postSavedEdgeCases", "a bare write: update saved_edge_cases set package_saved = true"),
		at("api/saved_edge_cases.go", 92, "api.server.postSavedEdgeCases", "a bare write: update saved_edge_cases set pointer_call = true"),
		at("api/saved_edge_cases.go", 103, "api.server.postSavedEdgeCases", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_edge_cases.go", 104, "api.server.postSavedEdgeCases", "github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
		at("api/saved_edge_cases.go", 118, "api.server.postSavedEdgeCases", "a bare write: update saved_edge_cases set receiver_method = true"),
		at("api/saved_edge_cases.go", 120, "api.server.postSavedEdgeCases", "a bare write: update saved_edge_cases set receiver_conversion = true"),
		at("api/saved_boundary.go", 33, "api.rangeSavedBoundary", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read"),
		at("api/saved_boundary.go", 58, "api.server.postSavedAppendBoundary", "a bare write: update saved_append_boundary set retained = true"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// Each transaction of the shared pool a daemon route's walk reaches is reported where its context
// is not the request's: one begun on context.Background(), through a method value of the pool or a
// method expression handed it; on store.WithFenceStep with a nil step and with the step of a
// context made from nothing; on a context a function of another package returns made from nothing
// (docs.Service.Detach); pgx's BeginFunc and BeginTxFunc handed the pool and context.Background();
// a transaction of another package whose context parameter a daemon route hands
// context.Background() (docs.Service.Apply); a retry whose write, held in a variable, runs on the
// server's lifetime, a field no reached function fills (retryRecord); the mention sender's lane,
// whose context is such a field (mentionSender.serve's), in each callback a constructor's parameter
// fills its field with; a struct literal whose embedded context is made from nothing; a function
// handed a context made in a function fencewrite.Allowed names and one made in another, which is
// judged by the other (refreshStats); context.Background() handed through a method expression,
// whose receiver is its first argument, to a method that begins a transaction on it (server.begin)
// and to a function of another package that derives the context it returns (docs.Service.Derive);
// context.Background() in the reread keyedRereads names for a /api/v1 route (rereadMessageReply);
// context.Background() in a goroutine's literal of a function Allowed does not name
// (docs.Service.closeElsewhere); and context.Background() handed to a clock's WithTimeout through
// the clock interface. Not reported: the request's context, through a method value or a method
// expression, one derived from it in another package (docs.Service.Derive), through
// store.WithoutBeforeCommit or by a struct literal that embeds it, store.WithFenceStep with
// legion.TransactionStep's step or with the step store.FenceStepOf reads off the request's context
// (retryRecordFenced), a function only an allowed function hands its context (refreshTerms), one
// handed only the context a goroutine's literal of an allowed function makes
// (docs.Service.closeRoom), and the context a clock's WithTimeout or WithDeadline derives from the
// request's, through the clock interface and through a function of package clock that takes a
// narrower interface of its own (postClocked): the clock the server holds is the fake, whose
// contexts embed no context, and the clock's contract, not the fake, decides what the context
// derives from.
func TestEachTransactionOnAContextThatIsNotTheRequestsIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), contextual)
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
		tx("api/sessions.go", 49, "api.server.refreshStats", "the parameter ctx, which api.server.postSession's call at internal/dispatch/api/sessions.go:28, which hands it "+background("api/sessions.go", 28)),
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
		tx("api/saved_methods.go", 25, "api.server.postSavedMethods", background("api/saved_methods.go", 25)),
		tx("api/saved_methods.go", 27, "api.server.postSavedMethods", background("api/saved_methods.go", 27)),
		tx("api/saved_methods.go", 31, "api.server.postSavedMethods", background("api/saved_methods.go", 31)),
		tx("api/saved_methods.go", 33, "api.server.postSavedMethods", background("api/saved_methods.go", 33)),
		tx("api/saved_methods.go", 37, "api.server.postSavedMethods", background("api/saved_methods.go", 37)),
		tx("api/saved_methods.go", 42, "api.server.postSavedMethods", background("api/saved_methods.go", 42)),
		tx("api/saved_methods.go", 44, "api.server.postSavedMethods", background("api/saved_methods.go", 44)),
		tx("api/saved_methods.go", 49, "api.server.postSavedMethods", background("api/saved_methods.go", 49)),
		tx("api/saved_methods.go", 51, "api.server.postSavedMethods", background("api/saved_methods.go", 51)),
		tx("api/saved_methods.go", 58, "api.server.postSavedMethods", background("api/saved_methods.go", 58)),
		tx("api/saved_methods.go", 60, "api.server.postSavedMethods", background("api/saved_methods.go", 60)),
		tx("api/saved_methods.go", 62, "api.server.postSavedMethods", background("api/saved_methods.go", 62)),
		tx("api/saved_methods.go", 64, "api.server.postSavedMethods", background("api/saved_methods.go", 64)),
		tx("api/saved_methods.go", 75, "api.server.postSavedMethods", background("api/saved_methods.go", 75)),
		tx("docs/saved_methods.go", 13, "docs.Service.SavedMethods", "the parameter ctx, which api.server.postSavedMethods's call at internal/dispatch/api/saved_methods.go:87, which hands it "+background("api/saved_methods.go", 87)),
		tx("docs/saved_methods.go", 16, "docs.Service.SavedMethods", "the parameter ctx, which api.server.postSavedMethods's call at internal/dispatch/api/saved_methods.go:87, which hands it "+background("api/saved_methods.go", 87)),
		tx("api/saved_values.go", 15, "api.server.postSavedValues", background("api/saved_values.go", 15)),
		tx("api/saved_values.go", 23, "api.server.postSavedValues", background("api/saved_values.go", 23)),
		tx("api/saved_values.go", 36, "api.savedParameterBegin", "the parameter ctx, which api.server.postSavedValues's call at internal/dispatch/api/saved_values.go:30, which hands it "+background("api/saved_values.go", 30)),
		tx("api/saved_flows.go", 36, "api.server.postSavedFlows", background("api/saved_flows.go", 36)),
		tx("api/saved_flows.go", 41, "api.server.postSavedFlows", background("api/saved_flows.go", 41)),
		tx("api/saved_flows.go", 46, "api.server.postSavedFlows", background("api/saved_flows.go", 46)),
		tx("api/saved_flows.go", 54, "api.server.postSavedFlows", background("api/saved_flows.go", 54)),
		tx("api/saved_flows.go", 58, "api.server.postSavedFlows", background("api/saved_flows.go", 58)),
		tx("api/saved_flows.go", 65, "api.server.postSavedFlows", background("api/saved_flows.go", 65)),
		tx("api/saved_flows.go", 71, "api.server.postSavedFlows", background("api/saved_flows.go", 71)),
		tx("api/saved_flows.go", 83, "api.copiedParameterBegin", "the parameter ctx, which api.server.postSavedFlows's call at internal/dispatch/api/saved_flows.go:31, which hands it "+background("api/saved_flows.go", 31)),
		tx("api/saved_flows.go", 133, "api.server.runSavedMethods", "the parameter ctx, which api.server.postSavedFlows's call at internal/dispatch/api/saved_flows.go:78, which hands it "+background("api/saved_flows.go", 78)),
		tx("api/saved_escapes.go", 35, "api.server.postSavedEscapes", "a database method handed where the summary cannot follow its invocation at internal/dispatch/api/saved_escapes.go:35"),
		tx("api/saved_escapes.go", 43, "api.server.postSavedEscapes", "a database method handed where the summary cannot follow its invocation at internal/dispatch/api/saved_escapes.go:43"),
		tx("api/saved_escapes.go", 59, "api.server.postSavedEscapes", "a database method handed where the summary cannot follow its invocation at internal/dispatch/api/saved_escapes.go:59"),
		tx("api/saved_escapes.go", 62, "api.server.postSavedEscapes", "a database method handed where the summary cannot follow its invocation at internal/dispatch/api/saved_escapes.go:62"),
		tx("api/saved_edge_cases.go", 43, "api.savedBeginMethod.call", "the parameter ctx, which api.server.postSavedEdgeCases's call at internal/dispatch/api/saved_edge_cases.go:112, which hands it "+background("api/saved_edge_cases.go", 112)),
		tx("api/saved_edge_cases.go", 76, "api.server.postSavedEdgeCases", background("api/saved_edge_cases.go", 76)),
		tx("api/saved_edge_cases.go", 88, "api.server.postSavedEdgeCases", background("api/saved_edge_cases.go", 88)),
		tx("api/saved_edge_cases.go", 101, "api.server.postSavedEdgeCases", "a database method handed where the summary cannot follow its invocation at internal/dispatch/api/saved_edge_cases.go:101"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// Keyed callbacks the route reader cannot read are reported at their values: function literals
// and interface method values in each executable callback field, rather than concrete methods.
func TestEachKeyedCallbackTheRouteReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), unread)
	want := []string{
		"cmd/tool: internal/dispatch/api/rereads.go:16: fencewrite: the route reader cannot read the Reread of a route of package api " +
			"(a keyedRereads value for POST /api/v1/comments/{id}/reply that is no method of package api, as (*server).name or s.name writes one), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
		"cmd/tool: internal/dispatch/api/routes_table.go:179: fencewrite: the route reader cannot read the AuthorizeRequestKey of a route of package api " +
			"(a AuthorizeRequestKey that is no method of package api, as (*server).name or s.name writes one), " +
			"so the rule cannot tell whether a Legion daemon's write reaches the route or what it runs",
		"cmd/tool: internal/dispatch/api/routes_table.go:180: fencewrite: the route reader cannot read the AuthorizeStoredSuccess of a route of package api " +
			"(a AuthorizeStoredSuccess that is no method of package api, as (*server).name or s.name writes one), " +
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
