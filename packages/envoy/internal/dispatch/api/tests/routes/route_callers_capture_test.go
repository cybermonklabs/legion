//go:build testhooks

package routes_test

import (
	"flag"
	"fmt"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/testcheckout"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var captureCallerAnswers = flag.Bool("capture-caller-answers", false,
	"write the files of testdata/caller_answers from this tree's answers, in place of holding the tree to them")

var captureCallerModule = flag.String("capture-caller-module", "",
	"with -capture-caller-answers, the one module whose file is written, <module>.json; every other file keeps its bytes")

func callerSendRekeyed(s callerfixture.CallerSend) callerfixture.CallerSend {
	if s.Header.Get(contracts.IdempotencyKeyHeader) == "" {
		return s
	}
	s.Header = s.Header.Clone()
	s.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return s
}

type callerRuleCheck struct {
	observed  func(t *testing.T, run *callerRun, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, send func() callerfixture.CallerReply) callerfixture.CallerReply
	judge     func(t *testing.T, run *callerRun, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, built callerfixture.CallerBuilt, want callerfixture.CallerReply)
	witnesses func() []callerWitness
	unreached func(run *callerRun, witness callerWitness)
	passes    []string
}

var callerRuleChecks *callerRuleCheck

const passBase = "pass (a): each answer is the base's"

type callerRun struct {
	capture  bool
	rules    []routing.Caller
	moved    func(callerfixture.CallerSend) callerfixture.CallerSend
	mu       sync.Mutex
	got      []callerAnswer
	want     map[callerRow]callerAnswer
	held     map[callerRow]bool
	failures map[string][]string
	counts   map[string]map[string]int
	reached  map[callerReach]bool
	told     map[callerKinds]string
}

func (run *callerRun) Fail(pass, format string, args ...any) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.failures[pass] = append(run.failures[pass], fmt.Sprintf(format, args...))
}

func (run *callerRun) Count(pass, label string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.counts[pass] == nil {
		run.counts[pass] = map[string]int{}
	}
	run.counts[pass][label]++
}

func (run *callerRun) Answers(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, build func(t *testing.T) callerfixture.CallerBuilt) {
	t.Helper()
	var built callerfixture.CallerBuilt
	untouched := false
	for _, kind := range callerfixture.CapturedCallers {
		if !callerSentTo(kind, w.Server, mount) {
			continue
		}
		if untouched {
			built.Send = callerSendRekeyed(built.Send)
		} else {
			built = build(t)
		}
		selected, bound := w.ForCaller(t, mount, kind)
		call := built
		call.Send = callerReleaseProof(t, mount, kind, built.Send)
		if run.moved != nil {
			call.Send = run.moved(call.Send)
		}
		request := kind.Present(t, selected, call.Send, call.Target)
		call.SentKey = request.Header.Get(contracts.IdempotencyKeyHeader)
		send := func() callerfixture.CallerReply { return selected.Send(t, bound, request) }
		var reply callerfixture.CallerReply
		if run.capture || callerRuleChecks == nil {
			reply = send()
		} else {
			reply = callerRuleChecks.observed(t, run, selected, bound, kind, send)
		}
		untouched = !mount.Writes() || callerReplyLeavesItsTarget(reply)
		answer := callerAnswer{
			Method: mount.Method, Pattern: mount.Pattern, Hooks: callerfixture.CallerSetting(w.Server.Hooks), IssueCreateScope: callerServerIssueCreateScopeSetting(w.Server),
			Projects: callerServerProjectsSetting(w.Server), Caller: kind.Id, Status: reply.Status, Code: reply.Code, WWWAuthenticate: reply.Challenge,
			Connection: reply.Connection, CacheControl: reply.CacheControl, NamesKey: reply.NamesKey, NamesExpiry: reply.NamesExpiry,
			NamedCaller: reply.Caller,
		}
		if want, ok := run.Take(answer); ok && callerRuleChecks != nil && run.moved == nil {
			callerRuleChecks.judge(t, run, selected, bound, kind, call, want)
		}
	}
	if run.rules != nil && !mount.Whole && w.Server == (callerfixture.CallerServer{}) {
		// The probes come last: each makes the session it names known, and the sends above hold what an unknown one is answered.
		run.tellsTheRule(t, w, mount, build(t))
	}
}

func (run *callerRun) Take(got callerAnswer) (callerfixture.CallerReply, bool) {
	run.mu.Lock()
	if run.capture {
		run.got = append(run.got, got)
		run.mu.Unlock()
		return callerfixture.CallerReply{}, false
	}
	want, ok := run.want[got.row()]
	if ok {
		run.held[got.row()] = true
	}
	run.mu.Unlock()
	where := got.where()
	if !ok {
		run.Fail(passBase, "%s answered %s, and %s holds no row for it: a mount or a caller the table was not captured with", where, got.Reply(), callerAnswersPath)
		return callerfixture.CallerReply{}, false
	}
	want = want.naming(got)
	if got.Reply() != want.Reply() {
		run.Fail(passBase, "%s answered %s, and the base answered %s", where, got.Reply(), want.Reply())
		return callerfixture.CallerReply{}, false
	} else {
		run.Count(passBase, "the base's answer")
	}
	return want.Reply(), true
}

// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit and its parts, the tests callerParts lists,
// hold every mount to the answer the base gives the kinds of caller it is sent. The mounts are read
// from the code (callerMounts): each row of the route table that a deployment mounts, and the two
// sockets. Each is sent its valid request (callerRequests) as each caller sentTo names of
// capturedCallers, on a server whose projects are private and on one whose projects are public; the
// two issue-create mounts and the outage join also on one with Deps.IssueCreateScope on.
//
// This test starts no server. It holds the parts to a partition of those sends
// (callerPartitionProblems), so that each row of the files of testdata/caller_answers is one part's
// to answer. The mounts no caller is answered below 400 on must be the ones callerUnadmitted names.
//
// Each part (compareCallerPart) sends its own mounts, in the table's order. The reads of a part
// share a world, and each other mount has one of its own (callerfixture.CallerMount.alone). Each pass is then a
// subtest of the part:
//
//   - (a) Each answer's status, code, WWW-Authenticate, Connection and Cache-Control, whether it
//     names the request's Idempotency-Key back and whether it names a personal token's expiry
//     (Dispatch-Token-Expires), must be its row's of the table; a mount or a caller with no row
//     fails, and so does a row of the part's mounts no answer was held to.
//   - (b), (c), (d) and (e), on a tree whose routes declare who may call them, are
//     route_callers_db_test.go's (callerRuleChecks). An answer that names its caller carries the
//     cache policy of that name (NameCaller) where its row holds none stricter, and (e) judges
//     which answers name one.
//   - (f) holds each mount to the callers it is sent telling its rule from every other kind's
//     (tellsTheRule), so a route whose rule only a caller outside the lists tells fails here with
//     that caller's name.
//
// Such a tree also holds each request to one observation (passObserved). A route that takes no
// credential still resolves the tokens it may have to refuse there, a personal, a broker-issued and
// a service account's, so each of the three counts on it. The worlds' own sign-in is of no type
// that envoy_dispatch_auth_duration_seconds names, so an IAP assertion it reads counts as none;
// auth_series_test.go holds an assertion's label.
//
// With -capture-caller-answers this test alone runs. It writes the answers it gets to the files of
// testdata/caller_answers, or with -capture-caller-module to that module's file alone, and judges
// only the mounts no caller is answered below 400 on, which must be callerUnadmitted's for it to
// write. A file names the command and the checkout's commit, and no capture starts over product
// code which that commit does not hold. A capture of one module sends every mount too, since a
// read's answer depends on the mounts that share its world. A capture has worlds of its own, which
// are not the parts': one of the reads for each server setting, and one of each mount that is alone.
func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	began := time.Now()
	mounts := deployedCallerMounts(callerfixture.CallerMounts(t))
	if !*captureCallerAnswers {
		if *captureCallerModule != "" {
			t.Fatal("-capture-caller-module selects a file for -capture-caller-answers, which is not set")
		}
		holdCallerPartition(t, mounts)
		return
	}
	commit, err := callerSourceCommit(t.Context(), testcheckout.Dir(t))
	if err != nil {
		t.Fatalf("the capture is not started: %v", err)
	}
	recording, err := callerFragments(callerAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callerOwed(mounts).divided(recording, *captureCallerModule); err != nil {
		t.Fatalf("the capture is not started: %v", err)
	}
	requests := callerfixture.CallerRequests(t, callerfixture.CallerMounts(t))
	run := &callerRun{capture: true}
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	t.Run("worlds", func(t *testing.T) {
		for _, server := range callerServers {
			var reads []callerfixture.CallerMount
			for _, mount := range mounts {
				if !callerServerSends(server, mount) {
					continue
				}
				if !mount.Alone() {
					reads = append(reads, mount)
					continue
				}
				t.Run(mount.Name()+", "+server.String(), func(t *testing.T) {
					t.Parallel()
					world := callerfixture.NewCallerWorld(t, server, mount, service, iap)
					run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
				})
			}
			if len(reads) == 0 {
				continue
			}
			t.Run("reads, "+server.String(), func(t *testing.T) {
				t.Parallel()
				world := callerfixture.NewCallerReads(t, server, service, iap, callerfixture.CallerQuiet)
				for _, mount := range reads {
					t.Run(mount.Name(), func(t *testing.T) {
						run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
					})
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	t.Logf("%s", callerTally(run.got, mounts, time.Since(began)))
	if problems := callerUnadmittedProblems(run.got, mounts); len(problems) > 0 {
		t.Errorf("the table is not written: %s", strings.Join(problems, "\n"))
		return
	}
	table := callerTableOf(run.got)
	table.BaseCommit, table.Command = commit, callerCaptureCommand(*captureCallerModule)
	table.Write(t, recording, *captureCallerModule)
}

func callerOwed(mounts []callerfixture.CallerMount) callerAnswers {
	var owed callerAnswers
	for _, server := range callerServers {
		for _, mount := range mounts {
			if callerServerSends(server, mount) {
				owed.Mounts = append(owed.Mounts, callerMountAnswers{
					Method: mount.Method, Pattern: mount.Pattern, Hooks: callerfixture.CallerSetting(server.Hooks),
					IssueCreateScope: callerServerIssueCreateScopeSetting(server), Projects: callerServerProjectsSetting(server),
				})
			}
		}
	}
	return owed
}

var callerUnadmitted = map[string]string{
	"POST /api/v1/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/session-moves":           callerNoBoxSession,
	"POST /api/v2/session-moves/consume":   callerNoBoxSession,
	"POST /api/v2/session-moves/assign":    "an assignment reads the session's owner from the Envoy listener's registration of the session (sessionMoveRegistryOwner), which no world's listener serves",
}

const callerNoRestore = "no build of Dispatch restores a document yet: restoreArtifact answers 409 RESTORE_NOT_AVAILABLE once it has read the document"

const callerNoBoxSession = "a session move is reserved by a session's own box sign-in token alone, the reservation a consumption needs, and no caller of these worlds presents one"

func callerUnadmittedOf(rows []callerAnswer, mounts []callerfixture.CallerMount) []string {
	admitted := map[string]bool{}
	for _, row := range rows {
		if row.Status < http.StatusBadRequest {
			admitted[row.Method+" "+row.Pattern] = true
		}
	}
	var unadmitted []string
	for _, mount := range mounts {
		if !admitted[mount.Name()] {
			unadmitted = append(unadmitted, mount.Name())
		}
	}
	return unadmitted
}

func callerUnadmittedProblems(rows []callerAnswer, mounts []callerfixture.CallerMount) []string {
	var problems []string
	unadmitted := callerUnadmittedOf(rows, mounts)
	for _, name := range unadmitted {
		if _, listed := callerUnadmitted[name]; !listed {
			problems = append(problems, fmt.Sprintf("no caller was answered below 400 on %s, which callerUnadmitted does not name: "+
				"give its request the state a caller its rule admits succeeds on, name the mount in callerWholeMounts if its rule admits no caller it is sent, "+
				"or name it in callerUnadmitted with the reason no request to it is valid", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(callerUnadmitted)) {
		if !slices.Contains(unadmitted, name) {
			problems = append(problems, fmt.Sprintf("callerUnadmitted names %s, on which a caller was answered below 400 or which no server mounts: "+
				"take it off the list", name))
		}
	}
	return problems
}

func callerTally(rows []callerAnswer, mounts []callerfixture.CallerMount, took time.Duration) string {
	byCaller := map[string]int{}
	gets, resolved, live := 0, 0, false
	for _, row := range rows {
		if row.Status < http.StatusBadRequest {
			byCaller[row.Caller]++
		}
		if row.Method != http.MethodGet || row.Caller != "session-own" {
			continue
		}
		gets++
		if row.Status != http.StatusUnauthorized {
			resolved++
			live = live || row.Pattern == core.LiveSocketPatternForTest
		}
	}
	var callers []string
	for _, kind := range callerfixture.CapturedCallers {
		callers = append(callers, fmt.Sprintf("%s %d", kind.Id, byCaller[kind.Id]))
	}
	refused := callerUnadmittedOf(rows, mounts)
	return fmt.Sprintf("%d rows of %d mounts and %d callers in %s; answered below 400, by caller: %s; "+
		"a session's broker token resolves on %d of %d GET mounts (GET %s among them: %t); %d mounts no caller was answered below 400 on:\n\t%s",
		len(rows), len(mounts), len(callerfixture.CapturedCallers), took.Round(time.Second), strings.Join(callers, ", "),
		resolved, gets, core.LiveSocketPatternForTest, live, len(refused), strings.Join(refused, "\n\t"))
}
