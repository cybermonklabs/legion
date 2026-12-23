package fencewrite_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/fencewrite"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// reported is what the rule reports in the root cmd/tool of the tree at dir, each line that keep
// picks.
func reported(t *testing.T, dir string, keep func(line string) bool) []string {
	t.Helper()
	got := linttest.Reported(t, dir, fencewrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	return slices.DeleteFunc(got, func(line string) bool { return !keep(line) })
}

// census is whether line reports a census entry the rule no longer sees as it says.
func census(line string) bool {
	return strings.Contains(line, "a census of fencewrite names") || strings.Contains(line, "(fencewrite.")
}

// client is whether line is a report about the daemon's client.
func client(line string) bool {
	return strings.Contains(line, "the Legion daemon's client")
}

// clientRoute is whether line reports a write route the daemon's client calls that the walk does
// not reach.
func clientRoute(line string) bool {
	return strings.Contains(line, "the Legion daemon's client writes through")
}

// unreadClient is whether line is a problem of the daemon's client the rule reports at api's
// package clause: a write it cannot read, or a call it read that no one mounted route serves.
func unreadClient(line string) bool {
	return strings.Contains(line, "the rule cannot read a write of the Legion daemon's client")
}

// contextual is whether line reports a transaction begun on a context that is not the request's.
func contextual(line string) bool {
	return strings.Contains(line, "on a context that is not the request's")
}

// at is a report of the main tree's root at file:line, in function, of what.
func at(file string, line int, function, what string) string {
	return fmt.Sprintf("cmd/tool: internal/dispatch/%s:%d: fencewrite: a route a Legion daemon's write reaches runs, in %s, %s", file, line, function, what)
}

// From the write routes a Legion daemon's credential reaches the fence's wrapper on (a POST of a
// route file, one that needs the legion-status scope the daemon holds, a row of the settings scope
// that names the controller rule, and the rows of /api/v1 and /api/v2), each bare write is
// reported where it is made: in a handler; in the work a handler hands
// the server's background tracker; in the Replay a call in a row's declaration builds; in a layer
// routeLayers puts inside fenceDaemonWrites, in one whose call's result is only handed to such a
// layer (reportsContextEnd), and in one handed in turn to that one (routeOwnHandler's
// timesHandler); in a function a call returns that a struct field of another package holds
// (going.Request's Search); and in a function reached only through the field a constructor's
// parameter fills, handed on from the constructor that names it (newMentionSender to
// newMentionSenderOn). What the rule leaves is not: a read; a GET; the raise; a route whose OAuth
// scopes the daemon lacks or that belongs to the deployment; a layer outside the fence's check; the
// stops; the allowed functions; the shared pool's transactions on the request's context; and the
// Replay a declaration names that writes in a transaction.
func TestEachBareWriteADaemonRouteReachesIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), func(line string) bool { return !census(line) && !client(line) && !contextual(line) })
	want := []string{
		at("api/settings.go", 8, "api.server.putDefaultAssignee", "a bare write: update projects set default_assignee = $1"),
		at("api/handlers.go", 17, "api.server.postComment", "a bare write: insert into comments (id) values ($1)"),
		at("api/handlers.go", 20, "the function literal at internal/dispatch/api/handlers.go:20 in api.server.postComment", "a bare write: update issues set seen = true"),
		at("api/handlers.go", 47, "api.server.postStatus", "a bare write: insert into statuses (id) values ($1)"),
		at("api/handlers.go", 61, "api.server.replayComment", "a bare write: update comments set replayed = true"),
		at("api/handlers.go", 67, "api.server.claimQueuedMention", "a bare write: update mention_deliveries set claimed_at = now()"),
		at("api/handlers.go", 84, "the function literal at internal/dispatch/api/handlers.go:83 in api.server.goingSearch", "a bare write: insert into search_records (q) values ($1)"),
		at("api/mentions.go", 47, "api.server.sendCommentMention", "a bare write: update mention_attempts set sent = true"),
		at("api/mentions.go", 58, "api.server.releaseMentionClaims", "a bare write: update mention_attempts set claimed_at = null"),
		at("api/server.go", 46, "the function literal at internal/dispatch/api/server.go:44 in api.server.nameWriteRecipients", "a bare write: insert into write_recipients (id) values ($1)"),
		at("api/server.go", 103, "the function literal at internal/dispatch/api/server.go:101 in api.server.timesHandler", "a bare write: update handler_times set seen = true"),
		at("api/server.go", 110, "the function literal at internal/dispatch/api/server.go:108 in api.server.reportsContextEnd", "a bare write: update context_ends set seen = true"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// Each transaction of the shared pool a daemon route's walk reaches is reported where its context
// is not the request's: one begun on context.Background(); on store.WithFenceStep with a nil step
// and with the step of a context made from nothing; on a context a function of another package
// returns made from nothing (docs.Service.Detach); pgx's BeginFunc handed the pool and
// context.Background(); a transaction of another package whose context parameter a daemon route
// hands context.Background() (docs.Service.Apply); a retry whose write, held in a variable, runs
// on the server's lifetime, a field no reached function fills (retryRecord); the mention sender's
// lane, whose context is such a field (mentionSender.serve's); a struct literal whose embedded
// context is made from nothing; and a function handed a context made in a function
// fencewrite.Allowed names and one made in another, which is judged by the other (refreshStats).
// Not reported: the request's context, one derived from it in another package
// (docs.Service.Derive), through store.WithoutBeforeCommit or by a struct literal that embeds it,
// store.WithFenceStep with legion.TransactionStep's step or with the step store.FenceStepOf reads
// off the request's context (retryRecordFenced), and a function only an allowed function hands its
// context (refreshTerms).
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
		tx("api/mentions.go", 48, "api.server.sendCommentMention", "the parameter ctx, which api.mentionSender.serve's call at internal/dispatch/api/mentions.go:42, "+
			"which hands it the field ctx, which no reached function fills at internal/dispatch/api/mentions.go:42"),
		tx("api/records.go", 31, "api.server.insertRelated", "the parameter ctx, which the function literal at internal/dispatch/api/records.go:19 in api.server.recordRelated's call at internal/dispatch/api/records.go:19, "+
			"which hands it the parameter ctx, which the function literal at internal/dispatch/api/records.go:25 in api.server.retryRecord's call at internal/dispatch/api/records.go:26, "+
			"which hands it the field lifetime, which no reached function fills at internal/dispatch/api/records.go:26"),
		tx("api/sessions.go", 15, "api.server.postSession", background("api/sessions.go", 15)),
		tx("api/sessions.go", 17, "api.server.postSession", "store.WithFenceStep with a step that is not the request's at internal/dispatch/api/sessions.go:17"),
		tx("api/sessions.go", 18, "api.server.postSession", "store.WithFenceStep with a step that is not the request's at internal/dispatch/api/sessions.go:18"),
		tx("api/sessions.go", 21, "api.server.postSession", background("docs/docs.go", 39)),
		tx("api/sessions.go", 24, "api.server.postSession", background("api/sessions.go", 24)),
		tx("api/sessions.go", 45, "api.server.refreshStats", "the parameter ctx, which api.server.postSession's call at internal/dispatch/api/sessions.go:27, which hands it "+background("api/sessions.go", 27)),
		tx("docs/docs.go", 16, "docs.Service.Apply", "the parameter ctx, which api.server.postSession's call at internal/dispatch/api/sessions.go:22, which hands it "+background("api/sessions.go", 22)),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// A write route the Legion daemon's client calls that the walk does not reach (the raise, and a
// route whose OAuth scopes a daemon lacks) is reported at its declaration, naming the route and the
// client's call, in any non-test file of the client and through any receiver, a variable or a
// field, with a path a function of the client's package returns or a fmt.Sprintf of a literal
// format builds, and through each of its six transports, the two that take an *http.Client before
// the method (requestThrough, callThrough) among them; one the walk reaches, a GET and a call in a
// test file of the client are not.
func TestAClientWriteRouteTheWalkDoesNotReachIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), clientRoute)
	want := []string{
		"cmd/tool: internal/dispatch/api/routes_table.go:65: fencewrite: the Legion daemon's client writes through PUT /api/v2/projects/{key}/legion/fence (packages/daemon/internal/dispatch/client.go:31), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:65: fencewrite: the Legion daemon's client writes through PUT /api/v2/projects/{key}/legion/fence (packages/daemon/internal/dispatch/client.go:53), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:65: fencewrite: the Legion daemon's client writes through PUT /api/v2/projects/{key}/legion/fence (packages/daemon/internal/dispatch/client.go:74), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:65: fencewrite: the Legion daemon's client writes through PUT /api/v2/projects/{key}/legion/fence (packages/daemon/internal/dispatch/client.go:85), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:65: fencewrite: the Legion daemon's client writes through PUT /api/v2/projects/{key}/legion/fence (packages/daemon/internal/dispatch/replies.go:24), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:73: fencewrite: the Legion daemon's client writes through POST /api/v1/tokens (packages/daemon/internal/dispatch/client.go:36), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:73: fencewrite: the Legion daemon's client writes through POST /api/v1/tokens (packages/daemon/internal/dispatch/client.go:57), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:73: fencewrite: the Legion daemon's client writes through POST /api/v1/tokens (packages/daemon/internal/dispatch/client.go:79), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:73: fencewrite: the Legion daemon's client writes through POST /api/v1/tokens (packages/daemon/internal/dispatch/replies.go:10), which the rule does not walk",
		"cmd/tool: internal/dispatch/api/routes_table.go:73: fencewrite: the Legion daemon's client writes through POST /api/v1/tokens (packages/daemon/internal/dispatch/replies.go:16), which the rule does not walk",
	}
	linttest.Expect(t, got, want...)
}

// Each write of the daemon's client the rule cannot read is reported at api's package clause,
// naming its file and line. So is each of these shapes of a send that no transport call shows: a
// method named like a transport on another type than HTTPClient (retry's call), and the request it
// builds and sends; a transport used as a value; a method of HTTPClient that builds and sends its
// own request; a send through a method of *http.Client other than Do (Post); a send of *http.Client
// or of net/http used as a value (client.Post and http.Post stored and called); a request a
// RoundTripper builds as a literal, which its RoundTrip hands on (poster's); a send in a file of a
// subdirectory of the client's package; a method value of a variable named http in a file that
// imports no net/http, the variable declared in another file of its package (names/send.go); and a
// request built through the first of two names a file imports net/http under (names/twice.go). A
// transport call whose fmt.Sprintf path holds a % the rule cannot read as a verb (an [n] index) is
// one it cannot read.
// The sends in a transport's own body (callThrough's), a RoundTrip call in a RoundTrip method
// (bearer's), a call in a transport's body, and a file under testdata, which the go command
// ignores, are not.
func TestAWriteOfTheClientTheRuleCannotReadIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, analysistest.TestData(), unreadClient)
	want := []string{
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/client.go:89: c.request's POST path is no concatenation of string literals and operands, starting with a literal, nor a fmt.Sprintf of a literal format whose every % starts a verb the rule reads, one for each argument, that builds a path starting with /",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/names/send.go:4: the send http.Do is used other than as the function of a call, so the rule cannot read the method and path it sends",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/names/twice.go:10: g.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/names/twice.go:14: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sender/sender.go:13: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sender/sender.go:9: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:13: the method call of retry is named like a transport of the client, which only HTTPClient of packages/daemon/internal/dispatch declares: the rule reads a call of that name as a call of the client's transport, and this method's body as no transport's",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:14: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:18: r.client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:23: the transport c.requestKeyed is used other than as the function of a call, so the rule cannot read the method and path it sends",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:28: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:32: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:41: client.Post builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:58: an http.Request built outside the bodies of the client's transports, so the rule cannot read its method and path",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:62: the send client.Post is used other than as the function of a call, so the rule cannot read the method and path it sends",
		"cmd/tool: internal/dispatch/api/derived.go:1: fencewrite: the rule cannot read a write of the Legion daemon's client: packages/daemon/internal/dispatch/sends.go:68: the send http.Post is used other than as the function of a call, so the rule cannot read the method and path it sends",
	}
	linttest.Expect(t, got, want...)
}

// The rule's censuses in a tree that keeps little of what they say: an entry whose function is
// gone is reported at its package's clause, once for each census that names it; a stop no walk
// meets, an allowed function no walk reaches, and a function of fencewrite.Reached no walk reaches
// at its declaration; a walk that sees no bare pool statement, a program with no routeLayers, and a
// daemon's client the rule cannot read at api's clause; and a route whose write class, Replay or
// fence mark the route reader cannot read at that field.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), fencewrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	api := func(line int, message string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/api/api.go:%d: fencewrite: %s", line, message)
	}
	gone := func(name string) string {
		return api(3, "the rule finds no function "+name+", which a census of fencewrite names")
	}
	want := []string{
		api(3, "the rule cannot read the Legion daemon's client packages/daemon/internal/dispatch, so cannot tell the write routes it calls"),
		gone("api.server.claimRequestKey"),
		gone("api.server.createStoredMessage"),
		gone("api.server.insertSearchRecord"),
		gone("api.server.recordGoingPosts"),
		gone("api.server.releaseRequestKey"),
		gone("api.server.renewRequestKey"),
		gone("api.server.settleRequestKey"),
		gone("api.server.storeArtifact"),
		gone("api.server.versionAtTheCut"),
		api(3, "the rule reads no layer inside the fence's check off api.server.routeLayers"),
		api(3, "the rule sees no bare pool statement behind the daemon's routes"),
		api(31, "the route reader cannot read the Scope of a route of package api"),
		api(31, "the route reader cannot read the RaisesFence of a route of package api"),
		api(31, "the route reader cannot read the Replay of a route of package api"),
		api(52, "fencewrite.Stops names api.server.optionalActor, which no daemon route's walk meets"),
		api(57, "the rule does not follow a daemon route's handler to api.server.claimWrite (fencewrite.Reached)"),
		api(60, "fencewrite.Allowed names api.server.ensureSearchTermStats, which no daemon route's walk reaches"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// Each function the censuses name is in a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than in no root at all.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	entries := slices.Clone(fencewrite.Reached)
	for _, exception := range slices.Concat(fencewrite.Stops, fencewrite.Allowed, keyedwrite.PoolStops) {
		entries = append(entries, exception.Function)
	}
	for _, entry := range entries {
		linttest.RequireFiles(t, entry.Name, entry.File)
	}
}
