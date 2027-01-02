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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/generate"
)

const callerSessionOfPerson = "session-person"

var sideBySideCallers = sync.OnceValue(func() []callerfixture.CapturedCaller {
	return []callerfixture.CapturedCaller{
		{Id: sidebyside.CallerElsewhere, What: "the broker token of the request's own session, named for " + callerfixture.CallerOtherProject + " alone",
			Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
				session := cmp.Or(target.Session, w.Session)
				if target.Person {
					return w.PersonSessionToken(session, "alice", []string{callerfixture.CallerOtherProject}, false)
				}
				return w.SessionToken(session, "dispatch.write", []string{callerfixture.CallerOtherProject})
			})},
		{Id: callerSessionOfPerson, What: "the broker token of the request's own session, acting for alice under the project scope person",
			Only: []string{"PATCH /api/v1/priorities/{id}", "PATCH /api/v2/priorities/{id}"},
			Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
				return w.PersonSessionToken(cmp.Or(target.Session, w.Session), "alice", target.Projects, false)
			})},
		{Id: "personal-unknown", What: "a personal token no row holds",
			Present: callerfixture.CallerPresentsBearer(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string {
				return access.PersonalAgentTokenPrefix + strings.Repeat("A", 43)
			})},
		{Id: "personal-revoked", What: "alice's personal token that she revoked",
			Present: callerfixture.CallerPresentsBearer(func(t *testing.T, w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) string {
				return callerWorldEndedTokens(w, t)["revoked_at"]
			})},
		{Id: "personal-expired", What: "alice's personal token that expired",
			Present: callerfixture.CallerPresentsBearer(func(t *testing.T, w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) string {
				return callerWorldEndedTokens(w, t)["expires_at"]
			})},
		{Id: "service-account-forged", What: "a service-account token whose signature does not verify",
			Present: callerfixture.CallerPresentsBearer(func(_ *testing.T, w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) string {
				return w.ServiceListed[:strings.LastIndex(w.ServiceListed, ".")+1] + strings.Repeat("A", 342)
			})},
		{Id: "broker-no-proof", What: "the broker token of the request's session, with no DPoP proof",
			Present: func(t *testing.T, w *callerfixture.CallerWorld, send callerfixture.CallerSend, target callerfixture.CallerTarget) *http.Request {
				request := w.Brokered(t, send, w.SessionCaller(cmp.Or(target.Session, w.Session), target))
				request.Header.Del("DPoP")
				return request
			}},
		{Id: "broker-other-key", What: "the broker token of the request's session, bound to another key than the one that signs its proof",
			Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
				return w.Says(ciphertoken.Introspection{
					Active: true, Session: cmp.Or(target.Session, w.Session), Person: "alice", ProjectScope: cipheroauth.ProjectScopeNamed,
					Projects: []string{target.Project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
					ClientID: cipheroauth.ExchangeClientID, Thumbprint: strings.Repeat("A", 43),
				})
			})},
		{Id: "broker-unknown", What: "a broker token the broker does not know",
			Present: callerfixture.CallerBrokered(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string {
				return "caller-token-nobody-minted"
			})},
		{Id: "deploys-only", What: "a deploys-only broker token",
			Present: callerAnswering(func(w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) ciphertoken.Introspection {
				return apitest.DeploysOnlyToken(w.Key.Jkt)
			})},
		{Id: "delegation-only", What: "a delegated broker token: the Legion daemon of the request's project acting for alice's session",
			Present: callerfixture.CallerBrokered(func(t *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
				var answer ciphertoken.Introspection
				if err := json.Unmarshal([]byte(apitest.DelegationWireAnswer(t, w.Key.Jkt, cmp.Or(target.Session, w.Session))), &answer); err != nil {
					t.Fatalf("decode the delegated answer: %v", err)
				}
				answer.Projects, answer.Act.Subject = []string{target.Project}, core.LegionDaemonSessionPrefixForTest+target.Project
				answer.ExpiresAt = time.Now().Add(apitest.PastTheRun).Unix()
				return w.Says(answer)
			})},
		{Id: "judge", What: "the Dispatch judge's read-only broker token",
			Present: callerAnswering(func(w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) ciphertoken.Introspection {
				answer := apitest.ReadOnlyToken(w.Key.Jkt)
				answer.Session, answer.Service = "dispatch-judge", "dispatch-judge"
				return answer
			})},
		{Id: "legion-publisher", What: "the Legion publisher's read-only broker token",
			Present: callerAnswering(func(w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) ciphertoken.Introspection {
				answer := apitest.ReadOnlyToken(w.Key.Jkt)
				answer.Session, answer.Service = "legion-full-suite-publisher", "legion-full-suite-publisher"
				return answer
			})},
		{Id: "box-approve", What: "alice's box sign-in token that holds person and approve, on the routes that create a credential",
			Only: credentialMounts(),
			Present: callerAnswering(func(w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) ciphertoken.Introspection {
				answer := apitest.SignInApproveAnswer(w.Key.Jkt)
				answer.Session, answer.Machine = "ses_caller_box00001", "callers-box"
				return answer
			})},
	}
})

func credentialMounts() []string {
	var mounts []string
	for _, route := range apptest.ReadOnlyTable() {
		for _, mount := range callerfixture.CallerMountsOf(route) {
			if mount.Route.CreatesCredential || len(mount.Route.CreatesCredentialStates) > 0 {
				mounts = append(mounts, mount.Name())
			}
		}
	}
	return mounts
}

func callerAnswering(answer func(w *callerfixture.CallerWorld, target callerfixture.CallerTarget) ciphertoken.Introspection) func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerSend, callerfixture.CallerTarget) *http.Request {
	return callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
		answered := answer(w, target)
		answered.ExpiresAt = time.Now().Add(apitest.PastTheRun).Unix()
		return w.Says(answered)
	})
}

func sideBySideCaller(t *testing.T, id string) callerfixture.CapturedCaller {
	t.Helper()
	for _, kind := range slices.Concat(callerfixture.CapturedCallers(), sideBySideCallers()) {
		if kind.Id == id {
			return kind
		}
	}
	t.Fatalf("no caller is named %q", id)
	return callerfixture.CapturedCaller{}
}

type admittedCaller struct {
	kind   callerfixture.CapturedCaller
	answer sidebyside.Answer
}

var admittedFirst = []string{"cookie", "iap", "personal-person-approve", "personal-person", "session-own", "daemon", "shared"}

func admittedOf(answers map[string]sidebyside.Answer) (string, bool) {
	order := slices.Clone(admittedFirst)
	for _, kind := range callerfixture.CapturedCallers() {
		if kind.Id != sidebyside.CallerNone {
			order = append(order, kind.Id)
		}
	}
	for _, id := range append(order, sidebyside.CallerNone) {
		if answer, sent := answers[id]; sent && (answer.Status/100 == 2 || answer.Status == http.StatusSwitchingProtocols) {
			return id, true
		}
	}
	return admittedFirst[0], false
}

func (w sideBySideWorld) generates() bool { return !w.server.Public && !w.server.IssueCreateScope }

func callerWorldEndedTokens(w *callerfixture.CallerWorld, t *testing.T) map[string]string {
	t.Helper()
	if w.Ended == nil {
		w.Ended = map[string]string{}
		for _, column := range []string{"revoked_at", "expires_at"} {
			token := testserver.PersonalTokenOwnedBy(t, w.Database, "alice", model.ScopePerson)
			w.Ended[column] = token
			apitest.SeedExec(t, w.Database, "the end of a personal token", `update agent_tokens set `+column+` = now() - interval '1 hour' where prefix = $1`,
				token[len(access.PersonalAgentTokenPrefix):len(access.PersonalAgentTokenPrefix)+access.AgentTokenPrefixLengthForTest])
		}
	}
	return w.Ended
}

var sideBySideHeaders = map[string]map[string][]string{
	"GET /api/v1/agents/{session_id}/stream/history": {contracts.DispatchAgentHistoryProbeHeader: {"true"}},
	"GET /api/v2/agents/{session_id}/stream/history": {contracts.DispatchAgentHistoryProbeHeader: {"true"}},
	"POST /api/v1/agents/{session_id}/messages":      sendHeaders,
	"POST /api/v2/agents/{session_id}/messages":      sendHeaders,
	"POST /api/v1/me/push-subscriptions":             {"Origin": {"https://elsewhere.example.com"}},
	"POST /api/v2/me/push-subscriptions":             {"Origin": {"https://elsewhere.example.com"}},
	"PUT /api/v2/asks/{id}/rewrite":                  {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v2/asks/{id}/rewrites":                {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v2/asks/{id}/instructed-rewrites":     {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v1/definitions":                       {graphkit.TestModelHeader: {"tour"}},
	"POST /api/v2/definitions":                       {graphkit.TestModelHeader: {"tour"}},
}

var sendHeaders = map[string][]string{
	contracts.DispatchMessageSourceHeader:   {contracts.DispatchLiveViewMessageSource},
	contracts.DispatchWebCapabilitiesHeader: {contracts.WebCapabilitySendAtCommit},
}

func sideBySideOptional(mount callerfixture.CallerMount) []string {
	if mount.Socket {
		return nil
	}
	headers := slices.Collect(maps.Keys(sideBySideHeaders[mount.Name()]))
	if usecases.KeyedMethodForTest(mount.Route) {
		headers = append(headers, contracts.IdempotencyKeyHeader)
	}
	if mount.Method != http.MethodGet {
		headers = append(headers, contracts.GoingRunHeader)
	}
	var query []generate.QueryKey
	if !mount.Route.NoSession {
		query = append(query, generate.QueryKey{Name: "session"})
	}
	if params := core.ApiRouteShapeForTest(mount.Route).Params; params != nil {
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

func sideBySideDeclared(mount callerfixture.CallerMount, target callerfixture.CallerTarget, cut string, valid generate.Template) generate.Declared {
	route := mount.Route
	declared := generate.Declared{
		Pattern: mount.Pattern, Socket: mount.Socket, Headers: maps.Clone(sideBySideHeaders[mount.Name()]),
		Samples: map[string]string{
			"as_of": cut, "project": target.Project, "number_project": target.Project, "author": "alice", "person": "alice", "assignee": "alice",
			"q": "tour", "text": "tour", "title": "tour", "status": "open", "since": cut, "until": cut, "updated_since": cut,
			"from": "2026-01-01T00:00:00Z", "to": cut, "wait": "false",
		},
	}
	if mount.Socket {
		return declared
	}
	shape := core.ApiRouteShapeForTest(route)
	declared.Decoded, declared.Keyed, declared.BodyLimit = core.ApiRouteDecodedForTest(route), usecases.KeyedMethodForTest(route), core.ApiRouteBodyLimitForTest(route).Bytes
	if mount.Method != http.MethodGet {
		// Every write asks whether it is made for a run of the command bar (WithinGoingRun).
		if declared.Headers == nil {
			declared.Headers = map[string][]string{}
		}
		declared.Headers[contracts.GoingRunHeader] = []string{generate.MissingID}
	}
	declared.OddTexts = oddTexts
	declared.NoItem = maps.Clone(noItem)
	declared.NoItem["ids"] = generate.MissingID
	if strings.HasSuffix(mount.Pattern, "/events") {
		declared.NoItem["ids"] = "999999999"
	}
	switch mount.Name() {
	case "GET /api/v1/artifacts/{id}/asks":
		declared.NoItem["state"] = "answered"
	case "GET /api/v1/projects/{key}/artifacts":
		declared.NoItem["unlinked"] = "true"
	case "GET /api/v2/issues/{key}/tree":
		declared.NoItem["kind"] = "issue"
	case "GET /api/v2/merge-bot/shadow":
		declared.NoMatchReason = "the report of a day that is not over names the second at which it was read, so its ETag is another one a second later"
	case apitest.TaskLaunchReadRow, apitest.InternalLaunchReadRow:
		declared.NoItemReason = "getTaskLaunch checks one exact launch and returns TaskLaunchEligibility; authorizeTaskLaunch uses task to select its slot and returns errReportMissing when it does not match, never an empty list"
	}
	declared.Session = !route.NoSession
	declared.AnswersAsOf = mount.Method == http.MethodGet && route.Read.AsOf == routing.AsOfAnswers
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
	if route.Body.Kind == routing.BodyStateUnion {
		return route.Body.Arms[head.State]
	}
	kind := head.Kind
	if named := (callerfixture.CallerMount{Pattern: route.Pattern}).PathValues(valid.Target)["kind"]; named != "" {
		kind = named
	}
	return route.Body.Arms[kind]
}

func sideBySideTemplate(t *testing.T, send callerfixture.CallerSend) generate.Template {
	t.Helper()
	template := generate.Template{Method: send.Method, Target: send.Target, Header: send.Header.Clone(), Type: send.ContentType, Body: send.Raw}
	if send.Raw == nil && send.Body != nil {
		encoded, err := json.Marshal(send.Body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", send.Method, send.Target, err)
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

func noItemTarget(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, bool) {
	t.Helper()
	switch mount.Name() {
	case "GET /api/v1/artifacts/{id}/asks":
		owner := callerWorldArtifactOwner(w, t, mount, built)
		named, artifact := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.Handler, http.MethodPost, owner+"/artifacts", map[string]string{
			"name": "narrow-" + uuid.NewString()[:8] + ".md", "content": "# Narrowed asks\n\nA document with an open question.\n",
		}, "alice"))
		opened := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/asks", map[string]string{
			"question": "Which way does this document go?",
			"asked_of": "alice",
		}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the narrowing document's ask: %d %s", opened.Code, opened.Body)
		}
		return named, true
	case "GET /api/v1/projects/{key}/artifacts":
		project := "NR" + strings.ToUpper(uuid.NewString()[:6])
		apitest.CreateTestProject(t, w.Handler, project)
		created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "An issue with a linked document", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the narrowing document's issue: %d %s", created.Code, created.Body)
		}
		issue := apitest.DecodeBody[model.Issue](t, created)
		apitest.UploadDocument(t, w.Handler, "/api/v1/issues/"+issue.Key, "linked.md", "# Linked document\n\nThis document belongs to its issue.\n")
		w.Privatize(t)
		named := renamed(t, mount, built, func(values map[string]string) { values["key"] = project })
		named.Target.Project = project
		named.Target.Projects = append(slices.Clone(built.Target.Projects), project)
		return named, true
	case "GET /api/v2/issues/{key}/tree":
		var leaf string
		if err := w.Database.Pool.QueryRow(t.Context(), `
			select child.key from issues child
			where child.parent_key = $1
				and not exists (select 1 from issues grandchild where grandchild.parent_key = child.key)
			order by child.key limit 1`, mount.PathValues(built.Send.Target)["key"]).Scan(&leaf); err != nil {
			t.Fatalf("read a leaf child of the seeded issue: %v", err)
		}
		return renamed(t, mount, built, func(values map[string]string) { values["key"] = leaf }), true
	}
	return built, false
}

func (rec *sideBySideRecording) generate(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, request callerfixture.CallerRequest, answers map[string]sidebyside.Answer) {
	t.Helper()
	id, admitted := admittedOf(answers)
	if !admitted {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindCaller, Detail: "a request answered 2xx, so its generated requests go as " + id,
			Reason: cmp.Or(callerUnadmitted[mount.Name()], "the recorder answered no caller's valid request 2xx")})
	}
	valid := admittedCaller{kind: sideBySideCaller(t, id), answer: answers[id]}
	build := callerWorldBuilds(w, request(t, w, mount))
	var built callerfixture.CallerBuilt
	spent := true
	send := func(variant generate.Variant) {
		rec.kind, rec.detail = variant.Kind, variant.Detail
		switch {
		case variant.Follows:
		case spent:
			rec.Setup(valid.kind.Id)
			built, spent = build(t), false
		default:
			built.Send = callerSendRekeyed(built.Send)
		}
		as := valid.kind
		if variant.As != "" {
			as = sideBySideCaller(t, variant.As)
		}
		named, narrowing := built, false
		if variant.Kind == sidebyside.KindNoItem {
			rec.Setup(as.Id)
			named, narrowing = noItemTarget(t, w, mount, built)
		}
		sending := callerReleaseProof(t, mount, as, named.Send)
		if strings.HasPrefix(as.Id, "personal-") || as.Id == "shared" {
			sending = sending.WithBearerActor(w.Session)
		}
		if narrowing {
			selected, bound := w.ForCaller(t, mount, as)
			rec.kind, rec.detail = sidebyside.KindOptionalKey, variant.Detail+" absent"
			rec.sends(as.Id)
			selected.Send(t, bound, as.Present(t, selected, sending, named.Target))
			rec.kind, rec.detail = variant.Kind, variant.Detail
		}
		changed := variant.Make(sideBySideTemplate(t, sending))
		sending.Target, sending.Header, sending.Raw, sending.ContentType, sending.Body = changed.Target, changed.Header, changed.Body, changed.Type, nil
		if changed.Pad != nil {
			sending.Raw, rec.pad, rec.short = changed.Pad.Of(changed.Body), changed.Pad, changed.Body
			defer func() { rec.pad, rec.short = nil, nil }()
		}
		if changed.Form != nil {
			sending.Target, rec.form, rec.plain = changed.Form.Of(changed.Target), changed.Form, changed.Target
			defer func() { rec.form, rec.plain = nil, "" }()
		}
		selected, bound := w.ForCaller(t, mount, as)
		presented := as.Present(t, selected, sending, named.Target)
		rec.sends(as.Id)
		reply := selected.Send(t, bound, presented)
		spent = spent || mount.Writes() && !rec.leftItsTarget(reply)
	}
	rec.kind = sidebyside.KindSession
	rec.Setup(valid.kind.Id)
	built, spent = build(t), false
	template := sideBySideTemplate(t, callerReleaseProof(t, mount, valid.kind, built.Send))
	variants, unmade := generate.Variants(sideBySideDeclared(mount, built.Target, w.Cut, template), template, valid.answer)
	rec.cannot(mount.Name(), unmade...)
	for _, kind := range sideBySideCallers() {
		if kind.Only == nil || slices.Contains(kind.Only, mount.Name()) {
			variants = append(variants, generate.Variant{Kind: sidebyside.KindCredential, Detail: kind.What, As: kind.Id, Make: func(valid generate.Template) generate.Template { return valid }})
		}
	}
	if slices.Contains(sideBySideSessionMounts, mount.Name()) {
		for _, kind := range callerfixture.CapturedCallers() {
			if kind.Only == nil || slices.Contains(kind.Only, mount.Name()) {
				variants = append(variants, generate.SessionAs(kind.Id))
			}
		}
	}
	target := func(t *testing.T) callerfixture.CallerBuilt {
		if spent {
			built, spent = build(t), false
		}
		return built
	}
	type part struct {
		kind sidebyside.Kind
		send func()
	}
	var parts []part
	for _, variant := range variants {
		parts = append(parts, part{variant.Kind, func() { send(variant) }})
	}
	parts = append(parts, part{sidebyside.KindRefusal, func() {
		for _, state := range sideBySideStates {
			if rec.inState(t, w, mount, valid.kind, state, target) {
				spent = true
			}
		}
	}}, part{sidebyside.KindGuard, func() { rec.guarded(t, w, mount, valid.kind, template, build) }})
	for _, part := range parts {
		if !slices.Contains(rec.leaves, part.kind) {
			part.send()
		}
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

func sideBySideRefusals(mount callerfixture.CallerMount) []sidebyside.Refusal {
	if mount.Socket {
		return nil
	}
	route := mount.Route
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
	for _, mount := range callerfixture.CallerMounts(t) {
		valid := generate.Template{Method: mount.Method, Target: mount.Pattern}
		declared := sideBySideDeclared(mount, callerfixture.CallerTarget{}, "2026-12-20T09:00:00Z", valid)
		keys := []string{}
		if !mount.Route.NoSession {
			keys = append(keys, "session")
		}
		for _, key := range declared.Query {
			keys = append(keys, key.Name)
		}
		slices.Sort(keys)
		route := mount.Route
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

// Here and in the tests after it, the recorder sends a route a request of every kind its
// declaration gives, and each gets the answer its kind is for: a repeated key the first answer
// again, a key with another body a refusal, a key a refused body named the valid request's own
// answer, a deleted document 410, and a target in another state that a refusal answers that refusal.
func TestTheRecorderSendsEachKindOfRequestADocumentEditDeclares(t *testing.T) {
	t.Parallel()
	const edits = "POST /api/v2/artifacts/{id}/edits"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordEarlierKinds(t, world, edits), map[string]int{
		edits + ": " + string(sidebyside.KindKeyRepeated) + ": first":         http.StatusOK,
		edits + ": " + string(sidebyside.KindKeyRepeated) + ": again":         http.StatusOK,
		edits + ": " + string(sidebyside.KindKeyReused) + ": ":                http.StatusUnprocessableEntity,
		edits + ": " + string(sidebyside.KindUnknownKey) + ": ":               http.StatusBadRequest,
		edits + ": " + string(sidebyside.KindOptionalKey) + ": session empty": http.StatusOK,
		edits + ": " + string(sidebyside.KindMissingRecord) + ": {id}":        http.StatusNotFound,
		edits + ": " + string(sidebyside.KindPathForm) + ": {id} in braces":   http.StatusOK,
		edits + ": " + string(sidebyside.KindPastLimit) + ": ":                http.StatusRequestEntityTooLarge,
	})
}

// An edit takes long to prepare, so the kinds after the optional keys are a test of their own, with the
// valid request as one caller alone, and the odd values of its members are another.
func TestTheRecorderSendsTheLaterKindsOfRequestADocumentEditDeclares(t *testing.T) {
	t.Parallel()
	const edits = "POST /api/v2/artifacts/{id}/edits"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordLaterKinds(t, world, edits, sidebyside.KindOddValue), map[string]int{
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

// The odd values of an edit's members are a test of their own, with the valid request as one caller alone. So
// are those of an ask's members and of a comment's edit.
func TestTheRecorderSendsTheOddValuesADocumentEditDeclares(t *testing.T) {
	t.Parallel()
	const edits = "POST /api/v2/artifacts/{id}/edits"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordOneKind(t, world, edits, sidebyside.KindOddValue)
}

// An ask, a comment's edit and a delete each send many requests, so for each of them the kinds from
// the sort on, with the refusals and guards, are a test of their own, with the valid request as one
// caller alone. The odd values of an ask and of a comment's edit are a third test, and so are a delete's refusals.
func TestTheRecorderSendsEachKindOfRequestAnAskDeclares(t *testing.T) {
	t.Parallel()
	const asks = "POST /api/v1/issues/{key}/asks"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordEarlierKinds(t, world, asks), map[string]int{
		asks + ": " + string(sidebyside.KindMissingRecord) + ": {key}": http.StatusNotFound,
	})
}

func TestTheRecorderSendsTheLaterKindsOfRequestAnAskDeclares(t *testing.T) {
	t.Parallel()
	const asks = "POST /api/v1/issues/{key}/asks"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordLaterKinds(t, world, asks, sidebyside.KindOddValue)
}

func TestTheRecorderSendsTheOddValuesAnAskDeclares(t *testing.T) {
	t.Parallel()
	const asks = "POST /api/v1/issues/{key}/asks"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordOneKind(t, world, asks, sidebyside.KindOddValue)
}

func TestTheRecorderSendsEachKindOfRequestACommentEditDeclares(t *testing.T) {
	t.Parallel()
	const comment = "PATCH /api/v2/comments/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordEarlierKinds(t, world, comment)
}

func TestTheRecorderSendsTheLaterKindsOfRequestACommentEditDeclares(t *testing.T) {
	t.Parallel()
	const comment = "PATCH /api/v2/comments/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordLaterKinds(t, world, comment, sidebyside.KindOddValue), map[string]int{
		comment + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateSharedPrefix: http.StatusConflict,
		comment + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost:  http.StatusConflict,
	})
}

func TestTheRecorderSendsTheOddValuesACommentEditDeclares(t *testing.T) {
	t.Parallel()
	const comment = "PATCH /api/v2/comments/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordOneKind(t, world, comment, sidebyside.KindOddValue)
}

// A person who releases a task says that its processes have stopped, and is refused without it; a daemon's
// release does not say it. The recorder says it in each release a person sends: the valid one, and those
// made out of it. This test sends the kinds before the sort, as each caller; the two after it send the
// later kinds and the odd values, as the cookie alone.
func TestTheRecorderSendsAPersonsReleaseOfATaskWithItsProof(t *testing.T) {
	t.Parallel()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	valid := requireAPersonsReleaseProof(t, recordEarlierKinds(t, world, personsRelease))
	for _, caller := range []string{"cookie", "iap", "daemon"} {
		if valid[caller] != http.StatusOK {
			t.Errorf("the valid release sent as %s is answered %d, want 200", caller, valid[caller])
		}
	}
}

func TestTheRecorderSendsTheLaterKindsOfAPersonsReleaseWithItsProof(t *testing.T) {
	t.Parallel()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireAPersonsReleaseProof(t, recordLaterKinds(t, world, personsRelease, sidebyside.KindOddValue))
}

func TestTheRecorderSendsTheOddValuesOfAPersonsReleaseWithItsProof(t *testing.T) {
	t.Parallel()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireAPersonsReleaseProof(t, recordOneKind(t, world, personsRelease, sidebyside.KindOddValue))
}

const personsRelease = "POST /api/v2/issues/{key}/tasks/{task}/release/open"

// requireAPersonsReleaseProof requires the proof in each release a person sends, and in no other, and at
// least one request made out of the valid release sent as the cookie. It returns the answer to the valid
// release by caller.
func requireAPersonsReleaseProof(t *testing.T, lines []sidebyside.Request) map[string]int {
	t.Helper()
	const proof = `"verified_team_stop":true`
	persons := []string{"cookie", "cookie-changed-login", "iap", "outsider", "restricted"}
	valid, made := map[string]int{}, 0
	for _, line := range lines {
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
	if made == 0 {
		t.Error("no request made out of the valid release goes as the cookie, which the route admits")
	}
	return valid
}

func TestTheRecorderSendsEachKindOfRequestADeleteDeclares(t *testing.T) {
	t.Parallel()
	const deletes = "DELETE /api/v2/artifacts/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordEarlierKinds(t, world, deletes), map[string]int{
		deletes + ": " + string(sidebyside.KindKeyRepeated) + ": first": http.StatusNoContent,
	})
}

func TestTheRecorderSendsTheLaterKindsOfRequestADeleteDeclares(t *testing.T) {
	t.Parallel()
	const deletes = "DELETE /api/v2/artifacts/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordLaterKinds(t, world, deletes, sidebyside.KindRefusal), map[string]int{
		deletes + ": " + string(sidebyside.KindHeader) + ": Accept-Encoding: gzip": http.StatusNoContent,
	})
}

// A delete's refusals each need a document in another state, so they are a third test of the delete.
func TestTheRecorderSendsTheRefusalsADeleteDeclares(t *testing.T) {
	t.Parallel()
	const deletes = "DELETE /api/v2/artifacts/{id}"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	recordOneKind(t, world, deletes, sidebyside.KindRefusal)
}

func TestTheRecorderSendsEachKindOfRequestARunDeclares(t *testing.T) {
	t.Parallel()
	const runs = "POST /api/v2/going-runs"
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	requireRecordedAnswers(t, recordEachKind(t, world, runs), map[string]int{
		runs + ": " + string(sidebyside.KindKeyRepeated) + ": first": http.StatusCreated,
	})
}

func TestTheRecorderSendsEachKindOfRequestAReadDeclares(t *testing.T) {
	t.Parallel()
	const comments, remark, message = "GET /api/v2/issues/{key}/comments", "GET /api/v2/comments/{id}", "GET /api/v1/issues/{key}/messages/{id}"
	world := callerfixture.NewCallerReads(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	lines := recordEachKind(t, world, comments, remark, message)
	requireRecordedAnswers(t, lines, map[string]int{
		comments + ": " + string(sidebyside.KindHeader) + ": If-None-Match, matching":        http.StatusNotModified,
		comments + ": " + string(sidebyside.KindHeader) + ": If-None-Match, stale":           http.StatusOK,
		comments + ": " + string(sidebyside.KindWrongValue) + `: limit "x"`:                  http.StatusBadRequest,
		comments + ": " + string(sidebyside.KindWrongValue) + `: limit "10000"`:              http.StatusBadRequest,
		remark + ": " + string(sidebyside.KindPathForm) + ": {id} in upper case":             http.StatusOK,
		remark + ": " + string(sidebyside.KindPathForm) + ": {id} with no dashes":            http.StatusOK,
		remark + ": " + string(sidebyside.KindPathForm) + ": {id} with a slash in it":        http.StatusNotFound,
		remark + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost:  http.StatusOK,
		message + ": " + string(sidebyside.KindRefusal) + ": " + sidebyside.StateDeletedPost: http.StatusOK,
	})
	wholeID := regexp.MustCompile(`^/api/v2/comments/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\?include=blocks$`)
	for _, line := range lines {
		if line.Mount == remark && line.Kind == sidebyside.KindPathForm && line.Setup == 0 && (line.Form == nil || !wholeID.MatchString(line.Target)) {
			t.Errorf("%s: the form %q is recorded as %.200s with the form %+v, want the comment's own id beside the form", line.Mount, line.Detail, line.Target, line.Form)
		}
		if (line.Mount == remark || line.Mount == message) && line.Sent() && line.Setup == 0 && line.Detail == sidebyside.StateDeletedPost &&
			!strings.Contains(string(line.Answer.Body), `"deleted_at":"`) {
			t.Errorf("%s: the read of a deleted post names no time of its delete: %s", line.Mount, line.Answer.Body)
		}
	}
}

func recordEachKind(t *testing.T, w *callerfixture.CallerWorld, mounts ...string) []sidebyside.Request {
	t.Helper()
	return recordKindsExcept(t, w, callerfixture.CapturedCallers(), nil, mounts...)
}

// recordEarlierKinds sends mount the declared kinds before the sort, as each caller. recordLaterKinds sends it
// the kinds from the sort on, with the refusals and guards, as one caller alone, but for the kinds it leaves
// to a test of their own, and recordOneKind sends it such a kind alone, as that one caller.
func recordEarlierKinds(t *testing.T, w *callerfixture.CallerWorld, mount string) []sidebyside.Request {
	t.Helper()
	later := sidebyside.DeclaredKinds[slices.Index(sidebyside.DeclaredKinds, sidebyside.KindSort):]
	return recordKindsExcept(t, w, callerfixture.CapturedCallers(), append(slices.Clone(later), sidebyside.KindRefusal, sidebyside.KindGuard), mount)
}

func recordLaterKinds(t *testing.T, w *callerfixture.CallerWorld, mount string, leaves ...sidebyside.Kind) []sidebyside.Request {
	t.Helper()
	earlier := sidebyside.DeclaredKinds[:slices.Index(sidebyside.DeclaredKinds, sidebyside.KindSort)]
	return recordAsOneCaller(t, w, mount, slices.Concat(earlier, []sidebyside.Kind{sidebyside.KindCredential}, leaves))
}

func recordOneKind(t *testing.T, w *callerfixture.CallerWorld, mount string, kind sidebyside.Kind) []sidebyside.Request {
	t.Helper()
	others := slices.DeleteFunc(append(slices.Clone(sidebyside.DeclaredKinds), sidebyside.KindCredential, sidebyside.KindRefusal, sidebyside.KindGuard),
		func(other sidebyside.Kind) bool { return other == kind })
	return recordAsOneCaller(t, w, mount, others)
}

// recordAsOneCaller sends mount every kind but leaves, as the first caller of admittedFirst alone. With every
// caller, the recorder sends the kinds as the first that the route answers 2xx; with this one alone, a route
// that refused it would answer each kind with that refusal, so the test requires its 2xx.
func recordAsOneCaller(t *testing.T, w *callerfixture.CallerWorld, mount string, leaves []sidebyside.Kind) []sidebyside.Request {
	t.Helper()
	lines := recordKindsExcept(t, w, []callerfixture.CapturedCaller{sideBySideCaller(t, admittedFirst[0])}, leaves, mount)
	if !slices.ContainsFunc(lines, func(line sidebyside.Request) bool {
		return line.Mount == mount && line.Kind == sidebyside.KindCaller && line.Setup == 0 && line.Sent() && line.Answer.Status/100 == 2
	}) {
		t.Errorf("%s: its valid request as %s is answered no 2xx, so the kinds of this test would go as a caller it refuses", mount, admittedFirst[0])
	}
	return lines
}

// recordKindsExcept sends each route every kind of request but those that it leaves to another test of the route.
func recordKindsExcept(t *testing.T, w *callerfixture.CallerWorld, callers []callerfixture.CapturedCaller, leaves []sidebyside.Kind, mounts ...string) []sidebyside.Request {
	t.Helper()
	lines, unmade := recordMounts(t, w, mounts, func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, request callerfixture.CallerRequest) {
		rec.leaves = leaves
		rec.generate(t, w, mount, request, rec.Callers(t, w, mount, request, callers))
	})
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
			if !kinds[sent{mount, kind}] && !slices.Contains(leaves, kind) {
				t.Errorf("%s: the recorder sent no request of the kind %q and named no reason", mount, kind)
			}
		}
	}
	return lines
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
	w := callerfixture.NewCallerReads(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	lines, _ := recordMounts(t, w, []string{asks, artifacts, tree},
		func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, request callerfixture.CallerRequest) {
			rec.generate(t, w, mount, request, rec.Callers(t, w, mount, request, callerfixture.CapturedCallers()))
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

func recordInMemory(t *testing.T, w *callerfixture.CallerWorld) (*sideBySideRecording, *bytes.Buffer) {
	t.Helper()
	written := &bytes.Buffer{}
	rec := &sideBySideRecording{world: sidebyside.World{Name: "recorded"}, lines: json.NewEncoder(written), database: w.Database.Pool,
		settle: func(t *testing.T) { sideBySideSettle(t, w.Served, w.Database) }}
	if _, err := sidebyside.InstallChangeLog(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	w.Handler, w.SocketServed = rec.Handler(w.Handler, ""), rec.socketServed
	if w.Tour != nil {
		w.Tour.Handler = w.Handler
	}
	return rec, written
}

func recordMounts(t *testing.T, w *callerfixture.CallerWorld, names []string, send func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, request callerfixture.CallerRequest)) ([]sidebyside.Request, []sidebyside.UnmadeFor) {
	t.Helper()
	mounts := callerfixture.CallerMounts(t)
	requests := callerfixture.CallerRequests(t, mounts)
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
