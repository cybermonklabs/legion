//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

var captureCallerAnswers = flag.Bool("capture-caller-answers", false,
	"write the files of testdata/caller_answers from this tree's answers, in place of holding the tree to them")

var captureCallerModule = flag.String("capture-caller-module", "",
	"with -capture-caller-answers, the one module whose file is written, <module>.json; every other file keeps its bytes")

var captureCallerMounts = flag.String("capture-caller-mounts", "",
	"with -capture-caller-answers, the only mounts that are sent and whose rows are written, as 'METHOD /pattern,METHOD /pattern'")

const (
	callerReaderSession   = "ses_caller_reader01"
	callerCutSession      = "ses_caller_cut0001"
	callerApproverSession = "ses_caller_approve1"
	callerMachineSession  = "ses_caller_machine1"
	callerJobSession      = "ses_caller_job00001"
	callerAccountSession  = "ses_caller_account1"
	callerCreatorSession  = "ses_caller_creator1"
	callerPodSession      = "ses_caller_pod0001"
	callerOutsiderPod     = "ses_caller_podout1"
	callerElsewherePod    = "ses_caller_podels1"
	callerElsewhere       = "ses_caller_named01"
)

const callerResultsRepo = apitest.SpecResultsRepository

var callerUnkeyedMounts = []string{"POST /api/v1/comments/{id}/reply", "POST /api/v1/messages/{id}/reply", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept"}

var callerIssueCreateMounts = []string{"POST /api/v1/issues", "POST /api/v2/issues"}

var callerPersonDecisionMounts = []string{"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/decline", "PUT /api/v1/asks/{id}/asked-of"}

type callerSend struct {
	method, target string
	body           any
	raw            []byte
	contentType    string
	header         http.Header
	bearerActor    bool
	at             *mountedCase
}

func (s callerSend) withBearerActor(session string) callerSend {
	body, isMap := s.body.(map[string]any)
	if !s.bearerActor || s.raw != nil || !isMap || body["actor"] != nil {
		return s
	}
	named := maps.Clone(body)
	named["actor"] = map[string]any{"kind": "session", "id": session}
	s.body = named
	return s
}

func (s callerSend) Request(t *testing.T, authorization, dpop string) *http.Request {
	t.Helper()
	s = s.atItsCase(t)
	payload, contentType := s.raw, s.contentType
	if s.raw == nil && s.body != nil {
		encoded, err := json.Marshal(s.body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.method, s.target, err)
		}
		payload, contentType = encoded, "application/json"
	}
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	request := httptest.NewRequest(s.method, s.target, body)
	request.RemoteAddr = apitest.BrokerTestAddress
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	for name, values := range s.header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request
}

func (s callerSend) rekeyed() callerSend {
	if s.header.Get(contracts.IdempotencyKeyHeader) == "" {
		return s
	}
	s.header = s.header.Clone()
	s.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return s
}

type capturedCaller struct {
	id, what   string
	credential core.AuthCredentialForTest
	only       []string
	present    func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request
}

var capturedCallers = []capturedCaller{
	{id: "none", credential: core.AuthNoneForTest, what: "no credential",
		present: func(t *testing.T, _ *callerWorld, send callerSend, _ callerTarget) *http.Request {
			return send.Request(t, "", "")
		}},
	{id: "none-unkeyed", credential: core.AuthNoneForTest, what: "no credential and no Idempotency-Key", only: callerUnkeyedMounts,
		present: func(t *testing.T, _ *callerWorld, send callerSend, _ callerTarget) *http.Request {
			request := send.Request(t, "", "")
			request.Header.Del(contracts.IdempotencyKeyHeader)
			return request
		}},
	{id: "cookie", credential: core.AuthCookieForTest, what: "alice's sign-in cookie", present: callerCookie("alice")},
	{id: "cookie-changed-login", credential: core.AuthCookieForTest, what: "alice's sign-in cookie, sending the Dispatch-Login " + callerOutsider + ": a press another person made, " +
		"retried after alice signed in in that tab",
		present: callerPressed(callerCookie("alice"), callerOutsider)},
	{id: "iap", credential: core.AuthIAPForTest, what: "alice's assertion behind the Identity-Aware Proxy, which names her " + callerIAPEmail + ", and no cookie",
		present: func(t *testing.T, w *callerWorld, send callerSend, _ callerTarget) *http.Request {
			request := send.Request(t, "", "")
			request.Header.Set(identity.IAPAssertionHeader, w.iapAssertion)
			return request
		}},
	{id: "shared", credential: core.AuthSharedTokenForTest, what: "the deployment's shared token", present: callerPresentsBearer(func(*testing.T, *callerWorld, callerTarget) string { return "agent-token" })},
	{id: "personal-person", credential: core.AuthPersonalTokenForTest, what: "alice's personal token that holds person; a personal token lists no project",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson)
		})},
	{id: "personal-person-login", credential: core.AuthPersonalTokenForTest, what: "the same personal token, sending the Dispatch-Login alice, its owner: a write that names who pressed it runs only for that person, at a browser or as the owner of a personal token that holds person",
		present: callerPressed(callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson)
		}), "alice")},
	{id: "personal-noscope", credential: core.AuthPersonalTokenForTest, what: "alice's personal token that holds no scope",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t)
		})},
	{id: "personal-person-approve", credential: core.AuthPersonalTokenForTest, what: "alice's personal token that holds person and approve",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson, model.ScopeApprove)
		})},
	{id: "session-own", credential: core.AuthBrokerTokenForTest, what: "the broker token of the session the request names: the {session_id} of its path, else the session its body names " +
		"as its writer, else the one session every request of its world is made for; acting for alice, under the project scope person listing " +
		"the request's projects on a route that needs the person scope, and named for the request's one project elsewhere",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionCaller(cmp.Or(target.session, w.session), target)
		})},
	{id: "session-other", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerOtherSession + ", a session no request names, in session-own's shape",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionCaller(callerOtherSession, target)
		})},
	{id: "session-none", credential: core.AuthBrokerTokenForTest, what: "a live broker token that names no session: a machine login's own access token",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.says(apitest.MachineLoginToken(w.key.Jkt))
		})},
	{id: "service-only", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerMachineSession + ", a machine nobody has signed in on: it names the session and the service " +
		apitest.BrokerTestService + ", no person and no project, under the project scope person (serviceOnlyToken)",
		present: callerServiceOnly},
	{id: "service-only-login", credential: core.AuthBrokerTokenForTest, what: "the same broker token, sending the Dispatch-Login alice: a press alice made, sent from a machine nobody has signed in on",
		present: callerPressed(callerServiceOnly, "alice")},
	{id: "job", credential: core.AuthBrokerTokenForTest, what: "a job's broker token of " + callerJobSession + ": it names the job's identity " + apitest.BrokerTestJob + " as its service, " +
		"no person and no OAuth scope, under the project scope named for the request's one project (liveJobNamedToken)",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			answer := apitest.LiveJobNamedToken(w.key.Jkt)
			answer.Session, answer.Projects, answer.ExpiresAt = callerJobSession, []string{target.project}, time.Now().Add(apitest.PastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "account-entry", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerAccountSession + " minted from an account entry that names no person and no project: " +
		"it names the account " + apitest.BrokerTestAccount + " as its service, under the project scope named (personlessAccountToken)",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := apitest.PersonlessAccountToken(w.key.Jkt)
			answer.Session, answer.ExpiresAt = callerAccountSession, time.Now().Add(apitest.PastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "read-only", credential: core.AuthBrokerTokenForTest, what: "a read-only broker token with no cut: a machine login's token narrowed to reading, acting for alice and listing the request's projects",
		present: callerBrokered(func(t *testing.T, w *callerWorld, target callerTarget) string {
			answer := callerNarrowed(t, w, "machine-login")
			answer.Session, answer.Person, answer.Projects = callerReaderSession, "alice", target.projects
			return w.says(answer)
		})},
	{id: "read-only-cut", credential: core.AuthBrokerTokenForTest, what: "the same read-only broker token with a cut: the database's clock once its world was made, after every row its seed made",
		present: callerBrokered(func(t *testing.T, w *callerWorld, target callerTarget) string {
			answer := callerNarrowed(t, w, "machine-login-with-a-cut")
			answer.Session, answer.Person, answer.Projects, answer.AsOf = callerCutSession, "alice", target.projects, w.cut
			return w.says(answer)
		})},
	{id: "results", credential: core.AuthBrokerTokenForTest, what: "a CI job's results token for the request's project, of a run on " + callerResultsRepo,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			workflowRef := callerResultsRepo + "/" + apitest.SpecResultsWorkflowPath + "@refs/heads/main"
			return w.says(ciphertoken.Introspection{
				Active: true, Session: fmt.Sprintf("ci-run:%s#%d", callerResultsRepo, apitest.SpecResultsCheckRun), Person: "alice",
				ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{target.project},
				Scope: ciphertoken.ScopeResults, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
				ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.Jkt,
				CI: &ciphertoken.CIRun{
					Repository: callerResultsRepo, WorkflowRef: workflowRef, Ref: "refs/heads/main", SHA: apitest.SpecResultsCommit,
					JobWorkflowSHA: apitest.SpecResultsCommit, EventName: "push", RunID: "42", RunAttempt: "1",
					RunnerEnvironment: "github-hosted", CheckRunID: fmt.Sprint(apitest.SpecResultsCheckRun),
				},
			})
		})},
	{id: "approve-only", credential: core.AuthBrokerTokenForTest, what: "alice's approve-only broker token, which lists no project by its shape",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := apitest.ApproveOnlyAnswer(w.key.Jkt)
			answer.Session, answer.Person, answer.ExpiresAt = callerApproverSession, "alice", time.Now().Add(apitest.PastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "daemon-other", credential: core.AuthBrokerTokenForTest, what: "the broker token of another project's Legion daemon: session " + core.LegionDaemonSessionPrefixForTest + callerOtherProject +
		", legion-status, acting for alice, named scope [" + callerOtherProject + "]",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.sessionToken(core.LegionDaemonSessionPrefixForTest+callerOtherProject, ciphertoken.ScopeLegionStatus, []string{callerOtherProject})
		})},
	{id: "service-account-listed", credential: core.AuthServiceTokenForTest, what: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers list, which names a service and no person",
		present: callerPresentsBearer(func(_ *testing.T, w *callerWorld, _ callerTarget) string { return w.serviceListed })},
	{id: "service-account-unlisted", credential: core.AuthServiceTokenForTest, what: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers do not list",
		present: callerPresentsBearer(func(_ *testing.T, w *callerWorld, _ callerTarget) string { return w.serviceUnlisted })},
	{id: "roster-reader", credential: core.AuthBrokerTokenForTest, what: "the read-only broker token of " + callerRosterService + ", the service Deps.ExclusionRosterReaders lists for " +
		apitest.DriveProject + ": it names that service as its session and its service, no person, under the project scope none",
		only: []string{http.MethodGet + " /api/v2/projects/{key}/exclusion-roster"},
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := apitest.ReadOnlyToken(w.key.Jkt)
			answer.Session, answer.Service, answer.ExpiresAt = callerRosterService, callerRosterService, time.Now().Add(apitest.PastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "restricted", credential: core.AuthCookieForTest, what: "the sign-in cookie of " + callerRestricted + ", a restricted member whom only " + callerOtherProject + "'s list names",
		present: callerCookie(callerRestricted)},
	{id: "outsider", credential: core.AuthCookieForTest, what: "the sign-in cookie of " + callerOutsider + ", a full member whom no list names, who does not see the private projects the request's rows are in",
		present: callerCookie(callerOutsider)},
	{id: "issue-creator", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerCreatorSession + ", a marked project controller's: acting for alice, named for " + callerOtherProject +
		" alone and holding issue-create, while the body names the request's project",
		only: callerIssueCreateMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.sessionToken(callerCreatorSession, model.ScopeIssueCreate, []string{callerOtherProject})
		})},
	{id: "person-pod", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerPodSession + ", the session of a person's pod: acting for alice under the project " +
		"scope person, listing the request's projects, and minted for her pod (PersonPod), so it holds person and is not her",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.personSessionToken(callerPodSession, "alice", target.projects, true)
		})},
	{id: "person-pod-hidden", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerOutsiderPod + ", the session of " + callerOutsider + "'s pod, in person-pod's " +
		"shape: the person it acts for does not see the private projects the request's rows are in",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.personSessionToken(callerOutsiderPod, callerOutsider, target.projects, true)
		})},
	{id: "person-pod-elsewhere", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerElsewherePod + ", alice's pod's session, in person-pod's shape " +
		"but listing " + callerOtherProject + " alone, another project than the request's",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personSessionToken(callerElsewherePod, "alice", []string{callerOtherProject}, true)
		})},
	{id: "person-elsewhere", credential: core.AuthBrokerTokenForTest, what: "the broker token of " + callerElsewhere + ", acting for alice under the project scope person and listing " +
		callerOtherProject + " alone: it holds person and names another project than the request's, sent on the Legion daemons' writes",
		only: slices.Concat(callerDaemonMounts, callerIssuePlanMounts),
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personSessionToken(callerElsewhere, "alice", []string{callerOtherProject}, false)
		})},
	{id: "daemon", credential: core.AuthBrokerTokenForTest, what: "the broker token of the Legion daemon of the request's project: session " + core.LegionDaemonSessionPrefixForTest +
		"<project>, legion-status, acting for alice, named scope [<project>]",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionToken(core.LegionDaemonSessionPrefixForTest+target.project, ciphertoken.ScopeLegionStatus, []string{target.project})
		})},
}

var callerServiceOnly = callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
	answer := apitest.ServiceOnlyToken(w.key.Jkt)
	answer.Session, answer.ExpiresAt = callerMachineSession, time.Now().Add(apitest.PastTheRun).Unix()
	return w.says(answer)
})

func callerCookie(login string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, _ callerTarget) *http.Request {
		request := send.Request(t, "", "")
		request.AddCookie(w.cookies[login])
		return request
	}
}

func callerPressed(present func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request, pressed string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		request := present(t, w, send, target)
		request.Header.Set(contracts.DispatchLoginHeader, pressed)
		return request
	}
}

func callerPresentsBearer(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return send.withBearerActor(w.session).Request(t, "Bearer "+token(t, w, target), "")
	}
}

func callerBrokered(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return w.brokered(t, send, token(t, w, target))
	}
}

func callerNarrowed(t *testing.T, w *callerWorld, kind string) ciphertoken.Introspection {
	t.Helper()
	answer, ok := ciphertokentest.NarrowedAnswers(t, w.key.Jkt, callerReaderSession, time.Now().Add(apitest.PastTheRun).Unix())[kind]
	if !ok || (kind == "machine-login-with-a-cut") != (answer.AsOf != "") {
		t.Fatalf("the golden narrowed answers hold no %s answer of the shape this caller needs: %+v", kind, answer)
	}
	return answer
}

func (mount callerMount) Writes() bool {
	return !mount.socket && (mount.method != http.MethodGet || mount.route.Read.Writes != core.ReadWritesNothingForTest)
}

// alone says that the mount shares no world. What a write leaves behind, such as a session's tie to a
// person, its place in a project or a project's fence, decides what the callers of another mount are
// answered. So does a session's own read, which makes the session known, for the reads that name one.
// A route that comes or goes would give each of them new neighbours.
func (mount callerMount) alone() bool {
	return mount.method != http.MethodGet || strings.Contains(mount.pattern, "/{session_id}")
}

func (mount callerMount) needsPerson() bool {
	return !mount.socket && slices.Contains(api.RouteIndexEntriesForTest([]core.ApiRouteForTest{mount.route})[0].Scopes, model.ScopePerson)
}

func (mount callerMount) sessionOf(target string) string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if segment == "{session_id}" && at < len(values) {
			if session, err := url.PathUnescape(values[at]); err == nil {
				return session
			}
		}
	}
	return ""
}

func (mount callerMount) pathValue(target, wildcard string) string {
	return mount.pathValues(target)[strings.Trim(wildcard, "{}")]
}

func (mount callerMount) pathValues(target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(mount.pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || at >= len(values) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[at]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			name, value = rest, strings.Join(values[at:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			named[name] = unescaped
		}
	}
	return named
}

type callerRuleCheck struct {
	observed  func(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, send func() callerReply) callerReply
	judge     func(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply)
	witnesses func() []callerWitness
	unreached func(run *callerRun, witness callerWitness)
	passes    []string
}

var callerRuleChecks *callerRuleCheck

const passBase = "pass (a): each answer is the base's"

type callerRun struct {
	capture  bool
	rules    []core.CallerRuleForTest
	moved    func(callerSend) callerSend
	bodies   map[string]string
	beside   map[string]string
	switched bool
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

type callerBuilt struct {
	send    callerSend
	target  callerTarget
	sentKey string
}

func (run *callerRun) Answers(t *testing.T, w *callerWorld, mount callerMount, build func(t *testing.T) callerBuilt) {
	t.Helper()
	var built callerBuilt
	untouched := false
	for _, kind := range capturedCallers {
		_, beside := run.beside[kind.id]
		sent := kind.sentTo(w.server, mount)
		if !sent && !beside {
			continue
		}
		if untouched {
			built.send = built.send.rekeyed()
		} else {
			built = build(t)
		}
		selected, bound := w.forCaller(t, mount, kind)
		call := built
		call.send = callerReleaseProof(t, mount, kind, built.send)
		if run.moved != nil {
			call.send = run.moved(call.send)
		}
		request := kind.present(t, selected, call.send, call.target)
		call.sentKey = request.Header.Get(contracts.IdempotencyKeyHeader)
		var body string
		send := func() (reply callerReply) {
			reply, body = selected.SendForBody(t, bound, request)
			return reply
		}
		var reply callerReply
		if run.capture || callerRuleChecks == nil {
			reply = send()
		} else {
			reply = callerRuleChecks.observed(t, run, selected, bound, kind, send)
		}
		if run.bodies != nil && reply.status < http.StatusBadRequest {
			run.bodies[kind.id] = body
		}
		untouched = !mount.Writes() || reply.leavesItsTarget()
		if !sent {
			run.beside[kind.id] = reply.String()
			continue
		}
		answer := mount.answer(w.server, kind.id)
		answer.Status, answer.Code, answer.WWWAuthenticate, answer.Connection = reply.status, reply.code, reply.challenge, reply.connection
		answer.CacheControl, answer.NamesKey, answer.NamesExpiry, answer.NamedCaller = reply.cacheControl, reply.namesKey, reply.namesExpiry, reply.caller
		if want, ok := run.Take(answer); ok && callerRuleChecks != nil && run.moved == nil && !run.switched {
			callerRuleChecks.judge(t, run, selected, bound, kind, call, want)
		}
	}
	if run.rules != nil && !mount.whole && w.server == (callerServer{}) {
		// The probes come last: each makes the session it names known, and the sends above hold what an unknown one is answered.
		run.tellsTheRule(t, w, mount, build(t))
	}
}

func (run *callerRun) Take(got callerAnswer) (callerReply, bool) {
	run.mu.Lock()
	if run.capture {
		run.got = append(run.got, got)
		run.mu.Unlock()
		return callerReply{}, false
	}
	want, ok := run.want[got.row()]
	if ok {
		run.held[got.row()] = true
	}
	run.mu.Unlock()
	where := got.where()
	if !ok {
		run.Fail(passBase, "%s answered %s, and %s holds no row for it: a mount or a caller the table was not captured with", where, got.Reply(), callerAnswersPath)
		return callerReply{}, false
	}
	want = want.naming(got)
	if got.Reply() != want.Reply() {
		run.Fail(passBase, "%s answered %s, and the base answered %s", where, got.Reply(), want.Reply())
		return callerReply{}, false
	} else {
		run.Count(passBase, "the base's answer")
	}
	return want.Reply(), true
}

func (w *callerWorld) Send(t *testing.T, mount callerMount, request *http.Request) callerReply {
	t.Helper()
	reply, _ := w.SendForBody(t, mount, request)
	return reply
}

func (w *callerWorld) SendForBody(t *testing.T, mount callerMount, request *http.Request) (reply callerReply, body string) {
	t.Helper()
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	if !mount.socket {
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		body = response.Body.String()
		return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key), body
	}
	conn, response, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(w.listener.URL, "http")+request.URL.RequestURI(), request.Header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		t.Fatalf("the upgrade of %s got no answer: %v", mount.Name(), err)
	}
	testwait.Receive(t, "the handler of "+mount.Name()+" to return", w.upgradeDone)
	if w.socketServed != nil {
		w.socketServed(t)
	}
	return callerReplyOf(t, sent, response.StatusCode, response.Header, response.Body, key), ""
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
// share a world, and each other mount has one of its own (callerMount.alone). Each pass is then a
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
// For each kind of rule, callerKindMounts chooses one mount that is sent every caller. The choice is
// written down, so a route that comes or goes asks for no row of another one. Only when the chosen
// mount goes is another one named, a route of routes/v2/final where the kind has one, and the failure
// says which (callerKindProblems). No test judges the rows of a route that is gone.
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
// code which that commit does not hold. A capture of one module sends every mount too.
// A capture has worlds of its own, which are not the parts': one of the reads for each server setting,
// and one of each mount that is alone.
//
// With -capture-caller-mounts too, a capture sends the mounts that it names and no other, and writes
// their rows. Every other row stays, and so do the commit and the command that each file names, but
// the rows of a route that is gone leave their files. The run without the flags judges the rest.
func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	began := time.Now()
	mounts := deployedCallerMounts(callerMounts(t))
	if !*captureCallerAnswers {
		if *captureCallerModule != "" || *captureCallerMounts != "" {
			t.Fatal("-capture-caller-module and -capture-caller-mounts select rows for -capture-caller-answers, which is not set")
		}
		holdCallerPartition(t, mounts)
		return
	}
	if *captureCallerModule != "" && *captureCallerMounts != "" {
		t.Fatal("-capture-caller-module and -capture-caller-mounts are both set, want one")
	}
	sent, err := namedCallerMounts(mounts, *captureCallerMounts)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := callerSourceCommit(t.Context(), testcheckout.Dir(t))
	if err != nil {
		t.Fatalf("the capture is not started: %v", err)
	}
	recording, err := callerFragments(callerAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callerOwed(sent).divided(recording, *captureCallerModule); err != nil {
		t.Fatalf("the capture is not started: %v", err)
	}
	requests := callerRequests(t, callerMounts(t))
	run := &callerRun{capture: true}
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	t.Run("worlds", func(t *testing.T) {
		for _, server := range callerServers {
			var reads []callerMount
			for _, mount := range sent {
				if !server.sends(mount) {
					continue
				}
				if !mount.alone() {
					reads = append(reads, mount)
					continue
				}
				t.Run(mount.Name()+", "+server.String(), func(t *testing.T) {
					t.Parallel()
					world := newCallerWorld(t, server, mount, service, iap)
					run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
				})
			}
			if len(reads) == 0 {
				continue
			}
			t.Run("reads, "+server.String(), func(t *testing.T) {
				t.Parallel()
				world := newCallerReads(t, server, service, iap, callerQuiet)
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
	t.Logf("%s", callerTally(run.got, sent, time.Since(began)))
	table := callerTableOf(run.got)
	if *captureCallerMounts != "" {
		table.BaseCommit, table.Command = commit, callerMountsCommand([]string{*captureCallerMounts})
		table.recorded(recording, callerOwed(mounts)).Write(t)
		return
	}
	if problems := callerUnadmittedProblems(run.got, mounts); len(problems) > 0 {
		t.Errorf("the table is not written: %s", strings.Join(problems, "\n"))
		return
	}
	table.BaseCommit, table.Command = commit, callerCaptureCommand(*captureCallerModule)
	table.Write(t, recording, *captureCallerModule)
}

func (mount callerMount) answer(server callerServer, caller string) callerAnswer {
	method, pattern, caseName := mount.address()
	return callerAnswer{Method: method, Pattern: pattern, Case: caseName, Hooks: callerSetting(server.hooks),
		IssueCreateScope: server.issueCreateScopeSetting(), Projects: server.projectsSetting(), Caller: caller}
}

// namedCallerMounts compares whole names: that of a dry run holds a comma.
func namedCallerMounts(mounts []callerMount, names string) ([]callerMount, error) {
	if names == "" {
		return mounts, nil
	}
	var named []callerMount
	for rest := names; rest != ""; {
		at := slices.IndexFunc(mounts, func(mount callerMount) bool {
			after, held := strings.CutPrefix(rest, mount.Name())
			return held && (after == "" || after[0] == ',')
		})
		if at < 0 {
			name, _, _ := strings.Cut(rest, ",")
			return nil, fmt.Errorf("-capture-caller-mounts names %q, which no deployed route has", name)
		}
		named = append(named, mounts[at])
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, mounts[at].Name()), ",")
	}
	return named, nil
}

func callerOwed(mounts []callerMount) callerAnswers {
	var owed callerAnswers
	for _, server := range callerServers {
		for _, mount := range mounts {
			if server.sends(mount) {
				answer := mount.answer(server, "")
				owed.Mounts = append(owed.Mounts, callerMountAnswers{
					Method: answer.Method, Pattern: answer.Pattern, Case: answer.Case, Hooks: answer.Hooks,
					IssueCreateScope: answer.IssueCreateScope, Projects: answer.Projects,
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

func callerUnadmittedOf(rows []callerAnswer, mounts []callerMount) []string {
	admitted := map[string]bool{}
	for _, row := range rows {
		if row.Status < http.StatusBadRequest {
			admitted[callerMountName(row.Method, row.Pattern, row.Case)] = true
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

func callerUnadmittedProblems(rows []callerAnswer, mounts []callerMount) []string {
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

func callerTally(rows []callerAnswer, mounts []callerMount, took time.Duration) string {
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
	for _, kind := range capturedCallers {
		callers = append(callers, fmt.Sprintf("%s %d", kind.id, byCaller[kind.id]))
	}
	refused := callerUnadmittedOf(rows, mounts)
	return fmt.Sprintf("%d rows of %d mounts and %d callers in %s; answered below 400, by caller: %s; "+
		"a session's broker token resolves on %d of %d GET mounts (GET %s among them: %t); %d mounts no caller was answered below 400 on:\n\t%s",
		len(rows), len(mounts), len(capturedCallers), took.Round(time.Second), strings.Join(callers, ", "),
		resolved, gets, core.LiveSocketPatternForTest, live, len(refused), strings.Join(refused, "\n\t"))
}
