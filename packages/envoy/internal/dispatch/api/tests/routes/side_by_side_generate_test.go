//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/generate"
)

const callerSessionOfPerson = "session-person"

var sideBySideCallers = sync.OnceValue(func() []capturedCaller {
	return []capturedCaller{
		{id: sidebyside.CallerElsewhere, what: "the broker token of the request's own session, named for " + callerOtherProject + " alone",
			present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
				session := cmp.Or(target.session, w.session)
				if target.person {
					return w.personSessionToken(session, "alice", []string{callerOtherProject}, false)
				}
				return w.sessionToken(session, "dispatch.write", []string{callerOtherProject})
			})},
		{id: callerSessionOfPerson, what: "the broker token of the request's own session, acting for alice under the project scope person",
			only: []string{"PATCH /api/v1/priorities/{id}", "PATCH /api/v2/priorities/{id}"},
			present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
				return w.personSessionToken(cmp.Or(target.session, w.session), "alice", target.projects, false)
			})},
		{id: "personal-unknown", what: "a personal token no row holds",
			present: callerPresentsBearer(func(*testing.T, *callerWorld, callerTarget) string {
				return access.PersonalAgentTokenPrefix + strings.Repeat("A", 43)
			})},
		{id: "personal-revoked", what: "alice's personal token that she revoked",
			present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string { return w.endedTokens(t)["revoked_at"] })},
		{id: "personal-expired", what: "alice's personal token that expired",
			present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string { return w.endedTokens(t)["expires_at"] })},
		{id: "service-account-forged", what: "a service-account token whose signature does not verify",
			present: callerPresentsBearer(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
				return w.serviceListed[:strings.LastIndex(w.serviceListed, ".")+1] + strings.Repeat("A", 342)
			})},
		{id: "broker-no-proof", what: "the broker token of the request's session, with no DPoP proof",
			present: func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
				request := w.brokered(t, send, w.sessionCaller(cmp.Or(target.session, w.session), target))
				request.Header.Del("DPoP")
				return request
			}},
		{id: "broker-other-key", what: "the broker token of the request's session, bound to another key than the one that signs its proof",
			present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
				return w.says(ciphertoken.Introspection{
					Active: true, Session: cmp.Or(target.session, w.session), Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed,
					Projects: []string{target.project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
					ClientID: ciphertoken.ExchangeClientID, Thumbprint: strings.Repeat("A", 43),
				})
			})},
		{id: "broker-unknown", what: "a broker token the broker does not know",
			present: callerBrokered(func(*testing.T, *callerWorld, callerTarget) string { return "caller-token-nobody-minted" })},
		{id: "deploys-only", what: "a deploys-only broker token",
			present: callerAnswering(func(w *callerWorld, _ callerTarget) ciphertoken.Introspection {
				return apitest.DeploysOnlyToken(w.key.Jkt)
			})},
		{id: "delegation-only", what: "a delegated broker token: the Legion daemon of the request's project acting for alice's session",
			present: callerBrokered(func(t *testing.T, w *callerWorld, target callerTarget) string {
				var answer ciphertoken.Introspection
				if err := json.Unmarshal([]byte(apitest.DelegationWireAnswer(t, w.key.Jkt, cmp.Or(target.session, w.session))), &answer); err != nil {
					t.Fatalf("decode the delegated answer: %v", err)
				}
				answer.Projects, answer.Act.Subject = []string{target.project}, core.LegionDaemonSessionPrefixForTest+target.project
				answer.ExpiresAt = time.Now().Add(apitest.PastTheRun).Unix()
				return w.says(answer)
			})},
		{id: "judge", what: "the Dispatch judge's read-only broker token",
			present: callerAnswering(func(w *callerWorld, _ callerTarget) ciphertoken.Introspection {
				answer := apitest.ReadOnlyToken(w.key.Jkt)
				answer.Session, answer.Service = "dispatch-judge", "dispatch-judge"
				return answer
			})},
		{id: "legion-publisher", what: "the Legion publisher's read-only broker token",
			present: callerAnswering(func(w *callerWorld, _ callerTarget) ciphertoken.Introspection {
				answer := apitest.ReadOnlyToken(w.key.Jkt)
				answer.Session, answer.Service = "legion-full-suite-publisher", "legion-full-suite-publisher"
				return answer
			})},
		{id: "box-approve", what: "alice's box sign-in token that holds person and approve, on the routes that create a credential",
			only: credentialMounts(),
			present: callerAnswering(func(w *callerWorld, _ callerTarget) ciphertoken.Introspection {
				answer := apitest.SignInApproveAnswer(w.key.Jkt)
				answer.Session, answer.Machine = "ses_caller_box00001", "callers-box"
				return answer
			})},
	}
})

func credentialMounts() []string {
	var mounts []string
	for _, route := range apptest.ReadOnlyTable() {
		if route.CreatesCredential || len(route.CreatesCredentialStates) > 0 {
			mounts = append(mounts, route.Method+" "+route.Pattern)
		}
	}
	return mounts
}

func callerAnswering(answer func(w *callerWorld, target callerTarget) ciphertoken.Introspection) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
		answered := answer(w, target)
		answered.ExpiresAt = time.Now().Add(apitest.PastTheRun).Unix()
		return w.says(answered)
	})
}

func sideBySideCaller(t *testing.T, id string) capturedCaller {
	t.Helper()
	for _, kind := range slices.Concat(capturedCallers, sideBySideCallers()) {
		if kind.id == id {
			return kind
		}
	}
	t.Fatalf("no caller is named %q", id)
	return capturedCaller{}
}

type admittedCaller struct {
	kind   capturedCaller
	answer sidebyside.Answer
}

var admittedFirst = []string{"cookie", "iap", "personal-person-approve", "personal-person", "session-own", "daemon", "shared"}

func admittedOf(answers map[string]sidebyside.Answer) (string, bool) {
	order := slices.Clone(admittedFirst)
	for _, kind := range capturedCallers {
		if kind.id != sidebyside.CallerNone {
			order = append(order, kind.id)
		}
	}
	for _, id := range append(order, sidebyside.CallerNone) {
		if answer, sent := answers[id]; sent && (answer.Status/100 == 2 || answer.Status == http.StatusSwitchingProtocols) {
			return id, true
		}
	}
	return admittedFirst[0], false
}

func (w sideBySideWorld) generates() bool { return !w.server.public && !w.server.issueCreateScope }

func (w *callerWorld) endedTokens(t *testing.T) map[string]string {
	t.Helper()
	if w.ended == nil {
		w.ended = map[string]string{}
		for _, column := range []string{"revoked_at", "expires_at"} {
			token := testserver.PersonalTokenOwnedBy(t, w.database, "alice", model.ScopePerson)
			w.ended[column] = token
			apitest.SeedExec(t, w.database, "the end of a personal token", `update agent_tokens set `+column+` = now() - interval '1 hour' where prefix = $1`,
				token[len(access.PersonalAgentTokenPrefix):len(access.PersonalAgentTokenPrefix)+access.AgentTokenPrefixLengthForTest])
		}
	}
	return w.ended
}

var sideBySideHeaders = map[string]map[string][]string{
	"GET /api/v1/agents/{session_id}/stream/history": {contracts.DispatchAgentHistoryProbeHeader: {"true"}},
	"GET /api/v2/agents/{session_id}/stream/history": {contracts.DispatchAgentHistoryProbeHeader: {"true"}},
	"POST /api/v1/agents/{session_id}/messages":      sendHeaders,
	"POST /api/v2/agents/{session_id}/messages":      sendHeaders,
	"POST /api/v1/me/push-subscriptions":             {"Origin": {"https://elsewhere.example.com"}},
	"POST /api/v2/me/push-subscriptions":             {"Origin": {"https://elsewhere.example.com"}},
	"POST /api/v2/asks/{id}/rewrites":                {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v1/asks/{id}/instructed-rewrites":     {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v2/asks/{id}/instructed-rewrites":     {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v1/definitions":                       {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v2/definitions":                       {graphkit.TestModelHeader: {"tour"}},
}

var sendHeaders = map[string][]string{
	contracts.DispatchMessageSourceHeader:   {contracts.DispatchLiveViewMessageSource},
	contracts.DispatchWebCapabilitiesHeader: {contracts.WebCapabilitySendAtCommit},
}

func sideBySideOptional(mount callerMount) []string {
	if mount.socket {
		return nil
	}
	headers := slices.Collect(maps.Keys(sideBySideHeaders[mount.Name()]))
	if usecases.KeyedMethodForTest(mount.route) {
		headers = append(headers, contracts.IdempotencyKeyHeader)
	}
	if mount.method != http.MethodGet {
		headers = append(headers, contracts.GoingRunHeader)
	}
	var query []generate.QueryKey
	if !mount.route.NoSession {
		query = append(query, generate.QueryKey{Name: "session"})
	}
	if params := core.ApiRouteShapeForTest(mount.route).Params; params != nil {
		query = append(query, generate.QueryKeys(reflect.TypeOf(params))...)
	}
	return generate.OptionalOf(query, headers, declaredBodies(mount)...)
}

var sideBySideSessionMounts = []string{"GET /api/v2/issues/{key}", "POST /api/v1/issues/{key}/comments"}

var noItem = map[string]string{
	"q": "zzqxnothingholdsthis", "text": "zzqxnothingholdsthis", "title": "zzqxnothingholdsthis",
	"author": "nobody@example.com", "person": "nobody@example.com", "label": "zz-none", "project": "NOPE", "parent": "NOPE-9",
	"since": "2099-01-01T00:00:00Z", "updated_since": "2099-01-01T00:00:00Z", "from": "2099-01-01T00:00:00Z", "offset": "1000000",
	"waiting_on": "nobody@example.com", "author_session": "ses_side_by_side_none", "issue": "NOPE-9", "id": generate.MissingID,
	"approver": "nobody@example.com", "ref": "dispatch://NOPE-9/spec", "on": "dispatch://NOPE-9/spec", "check": "zz-none",
	"commit": strings.Repeat("0", 40), "repository": "zz-none/zz-none", "delivery_session": "ses_side_by_side_none",
	"repo": "zz-none/zz-none", "day": "2001-01-01",
}

var oddTexts = map[string]string{
	"no Proof document":                         tourMarkdownRefused,
	"a question block":                          ":::ask{#zz_odd urgency=\"med\" multiple=\"false\"}\nWhich way?\n:::\n",
	"a question block that breaks its rule":     tourAskBlockBroken,
	"a check that breaks a rule of CI's":        tourCICheckBroken,
	"a check whose branches name no Git branch": apitest.CheckStatesBlock("zz_odd", `when="before_merge" branches="no branch"`, "The part passes."),
}

func sideBySideDeclared(mount callerMount, target callerTarget, cut string, valid generate.Template) generate.Declared {
	route := mount.route
	declared := generate.Declared{
		Pattern: mount.pattern, Socket: mount.socket, Headers: maps.Clone(sideBySideHeaders[mount.Name()]),
		Samples: map[string]string{
			"as_of": cut, "project": target.project, "number_project": target.project, "author": "alice", "person": "alice", "assignee": "alice",
			"q": "tour", "text": "tour", "title": "tour", "status": "open", "since": cut, "until": cut, "updated_since": cut,
			"from": "2026-01-01T00:00:00Z", "to": cut, "wait": "false",
		},
	}
	if mount.socket {
		return declared
	}
	shape := core.ApiRouteShapeForTest(route)
	declared.Decoded, declared.Keyed, declared.BodyLimit = core.ApiRouteDecodedForTest(route), usecases.KeyedMethodForTest(route), core.ApiRouteBodyLimitForTest(route).Bytes
	if mount.method != http.MethodGet {
		// Every write asks whether it is made for a run of the command bar (WithinGoingRun).
		if declared.Headers == nil {
			declared.Headers = map[string][]string{}
		}
		declared.Headers[contracts.GoingRunHeader] = []string{generate.MissingID}
	}
	declared.OddTexts = oddTexts
	declared.NoItem = maps.Clone(noItem)
	declared.NoItem["ids"] = generate.MissingID
	if strings.HasSuffix(mount.pattern, "/events") {
		declared.NoItem["ids"] = "999999999"
	}
	switch mount.Name() {
	case "GET /api/v1/artifacts/{id}/asks":
		declared.NoItem["state"] = "answered"
	case "GET /api/v1/projects/{key}/artifacts":
		declared.NoItem["unlinked"] = "true"
	case "GET /api/v2/issues/{key}/tree":
		declared.NoItem["kind"] = "issue"
	case apitest.TaskLaunchReadRow:
		declared.NoItemReason = "getTaskLaunch checks one exact launch and returns TaskLaunchEligibility; authorizeTaskLaunch uses task to select its slot and returns errReportMissing when it does not match, never an empty list"
	}
	declared.Session = !route.NoSession
	declared.AnswersAsOf = mount.method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForTest
	if shape.Params != nil {
		declared.Query = generate.QueryKeys(reflect.TypeOf(shape.Params))
	}
	body := shape.Request
	switch {
	case len(route.Body.Arms) > 0:
		declared.Body, body = generate.BodyJSON, unionArm(route, valid)
	case shape.OpaqueRequest != "":
		declared.Body = generate.BodyBytes
	case shape.Multipart:
		declared.Body = generate.BodyForm
	case shape.Request != nil || shape.OptionalRequest:
		declared.Body = generate.BodyJSON
	}
	if body != nil {
		declared.Members = generate.ObjectOf(reflect.TypeOf(body))
	}
	return declared
}

func unionArm(route core.ApiRouteForTest, valid generate.Template) any {
	var head struct{ State, Kind string }
	if json.Unmarshal(valid.Body, &head) != nil {
		return nil
	}
	if route.Body.Kind == core.BodyStateUnionForTest {
		return route.Body.Arms[head.State]
	}
	kind := head.Kind
	if named := (callerMount{pattern: route.Pattern}).pathValues(valid.Target)["kind"]; named != "" {
		kind = named
	}
	return route.Body.Arms[kind]
}

func sideBySideTemplate(t *testing.T, send callerSend) generate.Template {
	t.Helper()
	template := generate.Template{Method: send.method, Target: send.target, Header: send.header.Clone(), Type: send.contentType, Body: send.raw}
	if send.raw == nil && send.body != nil {
		encoded, err := json.Marshal(send.body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", send.method, send.target, err)
		}
		template.Body, template.Type = encoded, "application/json"
	}
	return template
}

func (rec *sideBySideRecording) cannot(mount string, unmade ...sidebyside.Unmade) {
	for _, missing := range unmade {
		rec.unmade = append(rec.unmade, sidebyside.UnmadeFor{Mount: mount, Unmade: missing})
	}
}

func noItemTarget(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, bool) {
	t.Helper()
	switch mount.Name() {
	case "GET /api/v1/artifacts/{id}/asks":
		owner := w.artifactOwner(t, mount, built)
		named, artifact := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.handler, http.MethodPost, owner+"/artifacts", map[string]string{
			"name": "narrow-" + uuid.NewString()[:8] + ".md", "content": "# Narrowed asks\n\nA document with an open question.\n",
		}, "alice"))
		opened := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/asks", map[string]string{
			"question": "Which way does this document go?",
		}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the narrowing document's ask: %d %s", opened.Code, opened.Body)
		}
		return named, true
	case "GET /api/v1/projects/{key}/artifacts":
		project := "NR" + strings.ToUpper(uuid.NewString()[:6])
		apitest.CreateTestProject(t, w.handler, project)
		created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "An issue with a linked document", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the narrowing document's issue: %d %s", created.Code, created.Body)
		}
		issue := apitest.DecodeBody[model.Issue](t, created)
		apitest.UploadDocument(t, w.handler, "/api/v1/issues/"+issue.Key, "linked.md", "# Linked document\n\nThis document belongs to its issue.\n")
		w.privatize(t)
		named := renamed(t, mount, built, func(values map[string]string) { values["key"] = project })
		named.target.project = project
		named.target.projects = append(slices.Clone(built.target.projects), project)
		return named, true
	case "GET /api/v2/issues/{key}/tree":
		var leaf string
		if err := w.database.Pool.QueryRow(t.Context(), `
			select child.key from issues child
			where child.parent_key = $1
				and not exists (select 1 from issues grandchild where grandchild.parent_key = child.key)
			order by child.key limit 1`, mount.pathValues(built.send.target)["key"]).Scan(&leaf); err != nil {
			t.Fatalf("read a leaf child of the seeded issue: %v", err)
		}
		return renamed(t, mount, built, func(values map[string]string) { values["key"] = leaf }), true
	}
	return built, false
}

func (rec *sideBySideRecording) generate(t *testing.T, w *callerWorld, mount callerMount, request callerRequest, answers map[string]sidebyside.Answer) {
	t.Helper()
	id, admitted := admittedOf(answers)
	if !admitted {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindCaller, Detail: "a request answered 2xx, so its generated requests go as " + id,
			Reason: cmp.Or(callerUnadmitted[mount.Name()], "the recorder answered no caller's valid request 2xx")})
	}
	valid := admittedCaller{kind: sideBySideCaller(t, id), answer: answers[id]}
	build := w.builds(request(t, w, mount))
	var built callerBuilt
	spent := true
	send := func(variant generate.Variant) {
		if slices.Contains(rec.leaves, variant.Kind) {
			return
		}
		rec.kind, rec.detail = variant.Kind, variant.Detail
		switch {
		case variant.Follows:
		case spent:
			rec.Setup(valid.kind.id)
			built, spent = build(t), false
		default:
			built.send = built.send.rekeyed()
		}
		as := valid.kind
		if variant.As != "" {
			as = sideBySideCaller(t, variant.As)
		}
		named, narrowing := built, false
		if variant.Kind == sidebyside.KindNoItem {
			rec.Setup(as.id)
			named, narrowing = noItemTarget(t, w, mount, built)
		}
		sending := callerReleaseProof(t, mount, as, named.send)
		if strings.HasPrefix(as.id, "personal-") || as.id == "shared" {
			sending = sending.withBearerActor(w.session)
		}
		if narrowing {
			selected, bound := w.forCaller(t, mount, as)
			rec.kind, rec.detail = sidebyside.KindOptionalKey, variant.Detail+" absent"
			rec.sends(as.id)
			selected.Send(t, bound, as.present(t, selected, sending, named.target))
			rec.kind, rec.detail = variant.Kind, variant.Detail
		}
		changed := variant.Make(sideBySideTemplate(t, sending))
		sending.target, sending.header, sending.raw, sending.contentType, sending.body = changed.Target, changed.Header, changed.Body, changed.Type, nil
		if changed.Pad != nil {
			sending.raw, rec.pad, rec.short = changed.Pad.Of(changed.Body), changed.Pad, changed.Body
			defer func() { rec.pad, rec.short = nil, nil }()
		}
		selected, bound := w.forCaller(t, mount, as)
		presented := as.present(t, selected, sending, named.target)
		rec.sends(as.id)
		reply := selected.Send(t, bound, presented)
		spent = spent || mount.Writes() && !reply.leavesItsTarget()
	}
	rec.kind = sidebyside.KindSession
	rec.Setup(valid.kind.id)
	built, spent = build(t), false
	template := sideBySideTemplate(t, callerReleaseProof(t, mount, valid.kind, built.send))
	variants, unmade := generate.Variants(sideBySideDeclared(mount, built.target, w.cut, template), template, valid.answer)
	rec.cannot(mount.Name(), unmade...)
	for _, variant := range variants {
		send(variant)
	}
	for _, kind := range sideBySideCallers() {
		if kind.only == nil || slices.Contains(kind.only, mount.Name()) {
			send(generate.Variant{Kind: sidebyside.KindCredential, Detail: kind.what, As: kind.id, Make: func(valid generate.Template) generate.Template { return valid }})
		}
	}
	if slices.Contains(sideBySideSessionMounts, mount.Name()) {
		for _, kind := range capturedCallers {
			if kind.only == nil || slices.Contains(kind.only, mount.Name()) {
				send(generate.SessionAs(kind.id))
			}
		}
	}
	target := func(t *testing.T) callerBuilt {
		if spent {
			built, spent = build(t), false
		}
		return built
	}
	if !slices.Contains(rec.leaves, sidebyside.KindRefusal) {
		for _, state := range sideBySideStates {
			if rec.inState(t, w, mount, valid.kind, state, target) {
				spent = true
			}
		}
	}
	if !slices.Contains(rec.leaves, sidebyside.KindGuard) {
		rec.guarded(t, w, mount, valid.kind, template, build)
	}
}

func ownSteps(steps map[string][]testserver.TourStep) map[string][]testserver.TourStep {
	own := map[string][]testserver.TourStep{}
	for route, sent := range steps {
		if kept := slices.DeleteFunc(slices.Clone(sent), func(step testserver.TourStep) bool { return step.Outside }); len(kept) > 0 {
			own[route] = kept
		}
	}
	return own
}

func (rec *sideBySideRecording) recordRefusals(t *testing.T, tour *testserver.RouteTour, steps map[string][]testserver.TourStep, unsent []sidebyside.Unbuilt, note func(format string, args ...any)) {
	t.Helper()
	own := ownSteps(steps)
	for _, step := range unsent {
		if step.Failed || len(own[step.Mount]) > 0 {
			continue
		}
		for _, refusal := range tourRefusals[step.Mount] {
			rec.cannot(step.Mount, sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: refusal.Name, Reason: "a gap: " + step.Reason})
		}
	}
	for _, route := range slices.Sorted(maps.Keys(own)) {
		step := own[route][0]
		for _, refusal := range tourRefusals[route] {
			note("%s refusal %s", route, refusal.Name)
			if !t.Run(route+": "+refusal.Name, func(t *testing.T) {
				rec.drive(t, route, step.Name, step.Method != http.MethodGet)
				rec.Refusal(t, tour, route, step, refusal)
			}) {
				rec.cannot(route, sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: refusal.Name, Reason: "its Setup failed: the recorder's log names the failure"})
			}
			rec.End(t)
		}
	}
}

// Refusal sends one request of tourRefusals, and names it where it got another answer than the
// refusal it is made for.
func (rec *sideBySideRecording) Refusal(t *testing.T, tour *testserver.RouteTour, route string, step testserver.TourStep, refusal testserver.TourRefusal) {
	t.Helper()
	rec.kind, rec.detail = sidebyside.KindRefusal, refusal.Name
	mounted := tour.StepRoute(t, step)
	rec.Setup("")
	request := refusal.Change(t, tour, step.Setup(t, tour))
	rec.sends(tourCallerName(request.As))
	response := tour.Send(t, mounted, request, "")
	if code, _ := testserver.RefusalOf(t, response); code != refusal.Code.Name() || response.Code != refusal.Code.Status() {
		rec.cannot(route, sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: refusal.Name, Reason: fmt.Sprintf("the recorder answered it %d %s, not %d %s, on the world whose projects are public",
			response.Code, code, refusal.Code.Status(), refusal.Code.Name())})
	}
}

func sideBySideRefusals(mount callerMount) []sidebyside.Refusal {
	if mount.socket {
		return nil
	}
	route := mount.route
	refusals := map[string]sidebyside.Refusal{}
	add := func(code apicode.Code) {
		name, status, answers := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), code)
		if answers && !code.StatusFromCall() {
			refusals[name] = sidebyside.Refusal{Status: status, Code: name}
		}
	}
	for _, refusal := range route.Refusals {
		add(refusal.Code)
	}
	if core.ApiRouteDecodedForTest(route) {
		listed := api.RefusalCodes(api.MountedPolicyForTest(route), api.RouteFactsOfForTest(route))
		for _, code := range apicode.All() {
			if _, declares := listed[code.Name()]; declares && code.InV2() {
				add(code)
			}
		}
	}
	for _, answer := range core.ApiRouteShapeForTest(route).Refusals {
		shape := reflect.TypeOf(answer.Body)
		refusals[fmt.Sprintf("%d %s", answer.Status, shape.Name())] = sidebyside.Refusal{Status: answer.Status, Shape: shape.Name(), Members: alwaysHeld(shape)}
	}
	var declared []sidebyside.Refusal
	for _, name := range slices.Sorted(maps.Keys(refusals)) {
		declared = append(declared, refusals[name])
	}
	return declared
}

func alwaysHeld(typ reflect.Type) []string {
	var held []string
	for k := range typ.NumField() {
		field := typ.Field(k)
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			held = append(held, alwaysHeld(field.Type)...)
		case field.IsExported() && name != "" && name != "-" && !strings.Contains(options, "omit"):
			held = append(held, name)
		}
	}
	return held
}

// Each query key the generator varies is one the route's decoder reads, each one the list names
// optional is sent empty, and each route of the table gives a declaration.
func TestTheGeneratorReadsEachRoutesDeclaration(t *testing.T) {
	t.Parallel()
	bodies := 0
	for _, mount := range callerMounts(t) {
		valid := generate.Template{Method: mount.method, Target: mount.pattern}
		declared := sideBySideDeclared(mount, callerTarget{}, "2026-12-20T09:00:00Z", valid)
		keys := []string{}
		if !mount.route.NoSession {
			keys = append(keys, "session")
		}
		for _, key := range declared.Query {
			keys = append(keys, key.Name)
		}
		slices.Sort(keys)
		route := mount.route
		if route.Query == nil {
			route.Query = core.ApiRouteShapeForTest(route).Params
		}
		if want := testserver.DeclaredQueryKeys(route); !slices.Equal(keys, want) {
			t.Errorf("%s: the generator reads the query keys %q, want %q", mount.Name(), keys, want)
		}
		if declared.Body == generate.BodyJSON && declared.Members != nil && len(declared.Members.Members) > 0 {
			bodies++
		}
		if declared.Body != generate.BodyNone && declared.BodyLimit == 0 {
			t.Errorf("%s takes a body and names no limit", mount.Name())
		}
		variants, unmade := generate.Variants(declared, valid, sidebyside.Answer{Status: http.StatusOK})
		for _, missing := range unmade {
			if missing.Reason == "" {
				t.Errorf("%s: the kind %q is not made and names no reason", mount.Name(), missing.Kind)
			}
		}
		for _, part := range sideBySideOptional(mount) {
			key, inQuery := strings.CutPrefix(part, "query ")
			if inQuery && !slices.ContainsFunc(variants, func(variant generate.Variant) bool {
				return variant.Kind == sidebyside.KindOptionalKey && variant.Detail == key+" empty" || variant.Kind == sidebyside.KindSort && variant.Detail == key+"="
			}) {
				t.Errorf("%s: the list names the query key %q optional, and no request sends it empty", mount.Name(), key)
			}
		}
	}
	if bodies < 100 {
		t.Errorf("the generator reads the members of %d bodies, want those of every write that declares a JSON body", bodies)
	}
}

// Here and in the two tests after it, the recorder sends a route a request of every kind its
// declaration gives, and each gets the answer its kind is for: a repeated key the first answer
// again, a key with another body a refusal, a key a refused body named the valid request's own
// answer, a deleted document 410, and a target in another state that a refusal answers that refusal.
func TestTheRecorderSendsEachKindOfRequestADocumentEditDeclares(t *testing.T) {
	t.Parallel()
	const edits = "POST /api/v2/artifacts/{id}/edits"
	requireRecordedAnswers(t, recordEachKindInTwoWorlds(t, edits), map[string]int{
		edits + ": " + string(sidebyside.KindKeyRepeated) + ": first":                                             http.StatusOK,
		edits + ": " + string(sidebyside.KindKeyRepeated) + ": again":                                             http.StatusOK,
		edits + ": " + string(sidebyside.KindKeyReused) + ": ":                                                    http.StatusUnprocessableEntity,
		edits + ": " + string(sidebyside.KindUnknownKey) + ": ":                                                   http.StatusBadRequest,
		edits + ": " + string(sidebyside.KindOptionalKey) + ": session empty":                                     http.StatusOK,
		edits + ": " + string(sidebyside.KindMissingRecord) + ": {id}":                                            http.StatusNotFound,
		edits + ": " + string(sidebyside.KindPastLimit) + ": ":                                                    http.StatusRequestEntityTooLarge,
		edits + ": " + string(sidebyside.KindTwoRefusals) + ": a refused body with an Idempotency-Key":            http.StatusBadRequest,
		edits + ": " + string(sidebyside.KindTwoRefusals) + ": the valid body under the key a refused body named": http.StatusOK,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedDocument:                    http.StatusGone,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateSharedPrefix:                       http.StatusConflict,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateClosedIssue:                        http.StatusConflict,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateUnloadable:                         http.StatusConflict,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateNewerContent:                       http.StatusConflict,
		edits + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateOutsideSchema:                      http.StatusConflict,
		edits + ": " + string(sidebyside.KindStale) + ": from an earlier page":                                    http.StatusConflict,
	})
}

func TestTheRecorderSendsEachKindOfRequestAnAskDeclares(t *testing.T) {
	t.Parallel()
	const asks = "POST /api/v1/issues/{key}/asks"
	world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	requireRecordedAnswers(t, recordEachKind(t, world, asks), map[string]int{
		asks + ": " + string(sidebyside.KindMissingRecord) + ": {key}": http.StatusNotFound,
	})
}

func TestTheRecorderSendsEachKindOfRequestACommentEditDeclares(t *testing.T) {
	t.Parallel()
	const comment = "PATCH /api/v2/comments/{id}"
	world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	requireRecordedAnswers(t, recordEachKind(t, world, comment), map[string]int{
		comment + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateSharedPrefix: http.StatusConflict,
		comment + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost:  http.StatusConflict,
	})
}

// A person who releases a task says that its processes have stopped, and is refused without it; a daemon's
// release does not say it. The recorder says it in each release a person sends: the valid one, and those
// made out of it.
func TestTheRecorderSendsAPersonsReleaseOfATaskWithItsProof(t *testing.T) {
	t.Parallel()
	const release, proof = "POST /api/v2/issues/{key}/tasks/{task}/release/open", `"verified_team_stop":true`
	persons := []string{"cookie", "cookie-changed-login", "iap", "outsider", "restricted"}
	world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	valid, made := map[string]int{}, 0
	for _, line := range recordEachKind(t, world, release) {
		if line.Setup > 0 || !line.Sent() || !strings.Contains(string(line.Body), `"release_id":`) {
			continue
		}
		if person, holds := slices.Contains(persons, line.Caller), strings.Contains(string(line.Body), proof); person != holds {
			t.Errorf("%s, sent as %s, has the body %s; want the proof in a person's release, and in no other", line.Kind, line.Caller, line.Body)
		}
		switch {
		case line.Kind == sidebyside.KindCaller:
			valid[line.Caller] = line.Answer.Status
		case line.Caller == "cookie":
			made++
		}
	}
	for _, caller := range []string{"cookie", "iap", "daemon"} {
		if valid[caller] != http.StatusOK {
			t.Errorf("the valid release sent as %s is answered %d, want 200", caller, valid[caller])
		}
	}
	if made == 0 {
		t.Error("no request made out of the valid release goes as the cookie, which the route admits")
	}
}

func TestTheRecorderSendsEachKindOfRequestADeleteAndARunDeclare(t *testing.T) {
	t.Parallel()
	const runs, deletes = "POST /api/v2/going-runs", "DELETE /api/v2/artifacts/{id}"
	world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	requireRecordedAnswers(t, recordEachKind(t, world, runs, deletes), map[string]int{
		deletes + ": " + string(sidebyside.KindKeyRepeated) + ": first":            http.StatusNoContent,
		deletes + ": " + string(sidebyside.KindHeader) + ": Accept-Encoding: gzip": http.StatusNoContent,
	})
}

func TestTheRecorderSendsEachKindOfRequestAReadDeclares(t *testing.T) {
	t.Parallel()
	const comments, remark, message = "GET /api/v2/issues/{key}/comments", "GET /api/v2/comments/{id}", "GET /api/v1/issues/{key}/messages/{id}"
	world := newCallerReads(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines := recordEachKind(t, world, comments, remark, message)
	requireRecordedAnswers(t, lines, map[string]int{
		comments + ": " + string(sidebyside.KindHeader) + ": If-None-Match, matching":        http.StatusNotModified,
		comments + ": " + string(sidebyside.KindHeader) + ": If-None-Match, stale":           http.StatusOK,
		remark + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost:  http.StatusOK,
		message + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost: http.StatusOK,
	})
	for _, line := range lines {
		if (line.Mount == remark || line.Mount == message) && line.Sent() && line.Setup == 0 && line.Detail == sidebyside.StateDeletedPost &&
			!strings.Contains(string(line.Answer.Body), `"deleted_at":"`) {
			t.Errorf("%s: the read of a deleted post names no time of its delete: %s", line.Mount, line.Answer.Body)
		}
	}
}

func recordEachKind(t *testing.T, w *callerWorld, mounts ...string) []sidebyside.Request {
	t.Helper()
	lines, unmade := recordMounts(t, w, mounts, func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
		rec.generate(t, w, mount, request, rec.Callers(t, w, mount, request, capturedCallers))
	})
	requireEachKind(t, lines, unmade, mounts)
	return lines
}

// recordEachKindInTwoWorlds is recordEachKind for one write that takes long to prepare. Each world sends its
// own half of the kinds, and the second sends the valid request only as the caller that the generated ones go as.
func recordEachKindInTwoWorlds(t *testing.T, name string) []sidebyside.Request {
	t.Helper()
	variants := sidebyside.DeclaredKinds
	half := len(variants) / 2
	parts := []struct {
		callers []capturedCaller
		leaves  []sidebyside.Kind
	}{
		{capturedCallers, append(slices.Clone(variants[half:]), sidebyside.KindRefusal, sidebyside.KindGuard)},
		{[]capturedCaller{sideBySideCaller(t, admittedFirst[0])}, append(variants[:half:half], sidebyside.KindCredential)},
	}
	lines, unmade := make([][]sidebyside.Request, len(parts)), make([][]sidebyside.UnmadeFor, len(parts))
	t.Run("in two worlds", func(t *testing.T) {
		for part, sends := range parts {
			t.Run(strconv.Itoa(part), func(t *testing.T) {
				t.Parallel()
				world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
				lines[part], unmade[part] = recordMounts(t, world, []string{name}, func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
					rec.leaves = sends.leaves
					rec.generate(t, world, mount, request, rec.Callers(t, world, mount, request, sends.callers))
				})
			})
		}
	})
	all := slices.Concat(lines...)
	requireEachKind(t, all, slices.Concat(unmade...), []string{name})
	return all
}

func requireEachKind(t *testing.T, lines []sidebyside.Request, unmade []sidebyside.UnmadeFor, mounts []string) {
	t.Helper()
	type sent struct {
		mount string
		kind  sidebyside.Kind
	}
	kinds := map[sent]bool{}
	for _, missing := range unmade {
		kinds[sent{missing.Mount, missing.Kind}] = true
	}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			kinds[sent{line.Mount, line.Kind}] = true
		}
		if line.Sent() && line.Answer.Status == http.StatusTooManyRequests {
			t.Errorf("%s: %s %s is answered 429, want no run left queued by the requests before", line.Mount, line.Method, line.Target)
		}
		if len(line.Body) > 1<<20 {
			t.Errorf("%s %s is recorded with a body of %d bytes", line.Mount, line.Kind, len(line.Body))
		}
		taken := false
		for _, row := range line.Replay {
			if row.Depth != 1 || row.Op != "DELETE" {
				continue
			}
			taken = taken || row.Table == "comments"
			if taken && row.Table == "comment_block_state" {
				t.Errorf("%s: a replay deletes %s after the comment that held it, whose delete takes it on a side", line.Mount, row.Old)
			}
		}
	}
	for _, mount := range mounts {
		for _, kind := range append(slices.Clone(sidebyside.DeclaredKinds), sidebyside.KindCaller, sidebyside.KindCredential, sidebyside.KindRefusal, sidebyside.KindGuard) {
			if !kinds[sent{mount, kind}] {
				t.Errorf("%s: the recorder sent no request of the kind %q and named no reason", mount, kind)
			}
		}
	}
}

func requireRecordedAnswers(t *testing.T, lines []sidebyside.Request, want map[string]int) {
	t.Helper()
	statuses := map[string][]int{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			at := line.Mount + ": " + string(line.Kind) + ": " + line.Detail
			statuses[at] = append(statuses[at], line.Answer.Status)
		}
	}
	for at, status := range want {
		if got := statuses[at]; len(got) != 1 || got[0] != status {
			t.Errorf("%s: answered %v, want %d once", at, got, status)
		}
	}
}

func TestTheGeneratorNarrowsOnlyByAnAllowedQueryValue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, value, want string
		key               generate.QueryKey
	}{
		{name: "state", key: generate.QueryKey{Name: "state", Type: "string"}, value: "answered", want: "/items?state=answered"},
		{name: "boolean", key: generate.QueryKey{Name: "unlinked", Type: "boolean"}, value: "true", want: "/items?unlinked=true"},
		{name: "allowed enum", key: generate.QueryKey{Name: "kind", Type: "string", Enum: []string{"issue"}}, value: "issue", want: "/items?kind=issue"},
		{name: "unknown enum", key: generate.QueryKey{Name: "kind", Type: "string", Enum: []string{"issue"}}, value: "missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			declared := generate.Declared{Query: []generate.QueryKey{test.key}, NoItem: map[string]string{test.key.Name: test.value}}
			valid := generate.Template{Method: http.MethodGet, Target: "/items"}
			variants, unmade := generate.Variants(declared, valid, sidebyside.Answer{Status: http.StatusOK})
			var targets []string
			for _, variant := range variants {
				if variant.Kind == sidebyside.KindNoItem {
					targets = append(targets, variant.Make(valid).Target)
				}
			}
			if test.want != "" {
				if !slices.Equal(targets, []string{test.want}) {
					t.Errorf("no-item targets = %q, want %q", targets, test.want)
				}
				return
			}
			if len(targets) != 0 {
				t.Errorf("unknown enum value sent as a no-item read: %q", targets)
			}
			if !slices.ContainsFunc(unmade, func(missing sidebyside.Unmade) bool {
				return missing.Kind == sidebyside.KindNoItem && strings.HasPrefix(missing.Reason, "a gap:")
			}) {
				t.Error("an enum with no known narrowing value must remain a gap")
			}
		})
	}
}

func TestTheRecorderFiltersAListToNoItems(t *testing.T) {
	t.Parallel()
	const asks = "GET /api/v1/artifacts/{id}/asks"
	const artifacts = "GET /api/v1/projects/{key}/artifacts"
	const tree = "GET /api/v2/issues/{key}/tree"
	w := newCallerReads(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines, _ := recordMounts(t, w, []string{asks, artifacts, tree},
		func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			rec.generate(t, w, mount, request, rec.Callers(t, w, mount, request, capturedCallers))
		})
	filters := map[string]string{asks: "state=answered", artifacts: "unlinked=true", tree: "kind=issue"}
	got := map[string]int{}
	for i, line := range lines {
		if !line.Sent() || line.Setup != 0 || line.Kind != sidebyside.KindNoItem {
			continue
		}
		got[line.Mount]++
		t.Logf("%s: %s %s: %d %s", line.Detail, line.Method, line.Target, line.Answer.Status, line.Answer.Body)
		target, err := url.Parse(line.Target)
		if err != nil {
			t.Fatal(err)
		}
		if target.RawQuery != filters[line.Mount] {
			t.Errorf("%s: sent query %q, want %q", line.Mount, target.RawQuery, filters[line.Mount])
		}
		if line.Answer.Status != http.StatusOK {
			t.Errorf("%s: the empty read answered %d, want 200", line.Mount, line.Answer.Status)
			continue
		}
		items := func(body []byte) []json.RawMessage {
			t.Helper()
			if line.Mount == tree {
				var page struct {
					Nodes []json.RawMessage `json:"nodes"`
				}
				if err := json.Unmarshal(body, &page); err != nil || page.Nodes == nil {
					t.Fatalf("%s: read nodes from %s: %v", line.Mount, body, err)
				}
				return page.Nodes
			}
			var list []json.RawMessage
			if err := json.Unmarshal(body, &list); err != nil || list == nil {
				t.Fatalf("%s: read items from %s: %v", line.Mount, body, err)
			}
			return list
		}
		if len(items(line.Answer.Body)) != 0 {
			t.Errorf("%s: the filtered read answered %s, want no items", line.Mount, line.Answer.Body)
		}
		if i == 0 {
			t.Errorf("%s: no unfiltered read precedes the filtered read", line.Mount)
			continue
		}
		baseline := lines[i-1]
		target.RawQuery = ""
		if !baseline.Sent() || baseline.Setup != 0 || baseline.Mount != line.Mount || baseline.Caller != line.Caller ||
			baseline.Method != line.Method || baseline.Target != target.String() || baseline.Answer.Status != http.StatusOK {
			t.Errorf("%s: the preceding read is not the same caller's unfiltered 200 read of %s: %+v", line.Mount, target, baseline)
			continue
		}
		if len(items(baseline.Answer.Body)) == 0 {
			t.Errorf("%s: the unfiltered read answered %s, want at least one item before filtering", line.Mount, baseline.Answer.Body)
		}
	}
	for _, mount := range []string{asks, artifacts, tree} {
		if got[mount] != 1 {
			t.Errorf("%s: sent %d no-item reads, want one", mount, got[mount])
		}
	}
}

func recordInMemory(t *testing.T, w *callerWorld) (*sideBySideRecording, *bytes.Buffer) {
	t.Helper()
	written := &bytes.Buffer{}
	rec := &sideBySideRecording{world: sidebyside.World{Name: "recorded"}, lines: json.NewEncoder(written), database: w.database.Pool,
		settle: func(t *testing.T) { sideBySideSettle(t, w.served, w.database) }}
	if _, err := sidebyside.InstallChangeLog(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	w.handler, w.socketServed = rec.Handler(w.handler, ""), rec.socketServed
	if w.tour != nil {
		w.tour.Handler = w.handler
	}
	return rec, written
}

func recordMounts(t *testing.T, w *callerWorld, names []string, send func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest)) ([]sidebyside.Request, []sidebyside.UnmadeFor) {
	t.Helper()
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	rec, written := recordInMemory(t, w)
	for _, mount := range mounts {
		if slices.Contains(names, mount.Name()) {
			t.Run(mount.Name(), func(t *testing.T) {
				rec.drive(t, mount.Name(), "", mount.Writes())
				send(t, rec, mount, requests[mount.Name()])
			})
			rec.End(t)
		}
	}
	return decodeLines(t, written), rec.unmade
}

func decodeLines(t *testing.T, written *bytes.Buffer) []sidebyside.Request {
	t.Helper()
	var lines []sidebyside.Request
	for decoder := json.NewDecoder(written); decoder.More(); {
		var line sidebyside.Request
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode a recorded line: %v", err)
		}
		lines = append(lines, line)
	}
	return lines
}
