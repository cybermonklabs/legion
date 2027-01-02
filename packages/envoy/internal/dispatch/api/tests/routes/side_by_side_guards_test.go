//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/generate"
)

type guarding struct {
	w      *callerfixture.CallerWorld
	mount  callerfixture.CallerMount
	as     callerfixture.CapturedCaller
	built  callerfixture.CallerBuilt
	record string
	tasks  testserver.TaskWorkflowRig
	body   map[string]any
	last   func(t *testing.T)
}

type sideBySideGuard struct {
	at     []string
	caller string
	ready  func(t *testing.T, g *guarding)
	read   func(t *testing.T, g *guarding) map[string]any
	later  func(t *testing.T, g *guarding)
}

func declaredBodies(mount callerfixture.CallerMount) []*generate.Object {
	if mount.Socket {
		return nil
	}
	if arms := mount.Route.Body.Arms; len(arms) > 0 {
		var bodies []*generate.Object
		for _, arm := range slices.Sorted(maps.Keys(arms)) {
			bodies = append(bodies, generate.ObjectOf(reflect.TypeOf(arms[arm])))
		}
		return bodies
	}
	if body := core.ApiRouteShapeForTest(mount.Route).Request; body != nil {
		return []*generate.Object{generate.ObjectOf(reflect.TypeOf(body))}
	}
	return nil
}

func callerMountUnversioned(mount callerfixture.CallerMount) string {
	return mount.Method + " " + strings.TrimPrefix(strings.TrimPrefix(mount.Pattern, "/api/v1"), "/api/v2")
}

func (rec *sideBySideRecording) guarded(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, valid callerfixture.CapturedCaller, template generate.Template, build func(t *testing.T) callerfixture.CallerBuilt) {
	t.Helper()
	cannot := func(guard, why string) {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindGuard, Detail: guard, Reason: why})
	}
	if mount.Method == http.MethodGet {
		cannot("", "a read writes nothing")
		return
	}
	guards := generate.GuardsOf(template, declaredBodies(mount)...)
	if len(guards) == 0 {
		cannot("", "it declares no member that names a state its caller read")
		return
	}
	at := callerMountUnversioned(mount)
	for _, name := range guards {
		if why := cmp.Or(sideBySideUnguarding[mount.Name()+" "+name], sideBySideUnguarding[at+" "+name]); why != "" {
			cannot(name, why)
			continue
		}
		reads := sideBySideGuards[name]
		k := slices.IndexFunc(reads, func(guard sideBySideGuard) bool { return slices.Contains(guard.at, at) })
		if k < 0 {
			cannot(name, "a gap: the recorder has no read of what it names")
			continue
		}
		for _, stale := range []bool{false, true} {
			rec.guard(t, w, mount, valid, name, reads[k], stale, build)
		}
	}
}

func (rec *sideBySideRecording) guard(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, as callerfixture.CapturedCaller, name string, guard sideBySideGuard, stale bool, build func(t *testing.T) callerfixture.CallerBuilt) {
	t.Helper()
	rec.kind, rec.detail = sidebyside.KindGuard, name+sidebyside.GuardHeld
	if stale {
		rec.detail = name + sidebyside.GuardStale
	}
	if guard.caller != "" {
		as = sideBySideCaller(t, guard.caller)
	}
	rec.Setup(as.Id)
	g := &guarding{w: w, mount: mount, as: as, built: build(t)}
	if strings.HasPrefix(as.Id, "personal-") || as.Id == "shared" {
		g.built.Send = g.built.Send.WithBearerActor(w.Session)
	}
	guard.ready(t, g)
	members := guard.read(t, g)
	if stale {
		guard.later(t, g)
	}
	if g.last != nil {
		g.last(t)
	}
	g.changes(t, func(valid generate.Template) generate.Template {
		if g.body != nil {
			encoded, err := json.Marshal(g.body)
			if err != nil {
				t.Fatalf("encode the body of a guarded write: %v", err)
			}
			valid.Body, valid.Type = encoded, "application/json"
		}
		if tag, isTag := members[generate.GuardIfMatch].(string); isTag {
			valid.Header.Set(generate.GuardIfMatch, tag)
			return valid
		}
		return valid.WithMembers(members)
	})
	selected, bound := w.ForCaller(t, mount, as)
	presented := as.Present(t, selected, callerSendRekeyed(g.built.Send), g.built.Target)
	rec.sends(as.Id)
	selected.Send(t, bound, presented)
}

// The two halves of a guard differ in one thing: whether another write came between the read and the write.
// A guard with the read taken out, or with no later write, fails here. The routes are in three tests, each
// with a world of its own.
func TestTheRecorderGuardsADocumentOrResultWriteByWhatItJustRead(t *testing.T) {
	t.Parallel()
	const (
		edits, uploads, rebuilds     = "POST /api/v2/artifacts/{id}/edits", "POST /api/v2/projects/{key}/artifacts", "POST /api/v1/artifacts/{id}/rebuild"
		retracts, deliveries, unread = "POST /api/v1/results/{id}/retract", "PUT /api/v2/issues/{key}/plans/{id}", "/unread"
	)
	got := requireGuardsByWhatWasJustRead(t, []string{edits, uploads, rebuilds, retracts, deliveries}, map[string]int{
		edits + ": precondition.document":   http.StatusConflict,
		edits + ": precondition.blocks":     http.StatusConflict,
		edits + ": delete_count":            http.StatusConflict,
		uploads + ": precondition.document": http.StatusConflict,
		uploads + ": delete_count":          http.StatusConflict,
		rebuilds + ": delete_count":         http.StatusConflict,
	})
	if why := got[retracts+": "]; why != "it declares no member that names a state its caller read" {
		t.Errorf("%s: %q, want that it declares no guard", retracts, why)
	}
	if why := got[deliveries+unread+": version"]; !strings.HasPrefix(why, "a gap: ") {
		t.Errorf("%s: its guard with no read says %q, want a gap", deliveries+unread, why)
	}
}

func TestTheRecorderGuardsAnAskOrItsAnswerByWhatItJustRead(t *testing.T) {
	t.Parallel()
	const answers, asks = "POST /api/v1/asks/{id}/answer", "PATCH /api/v1/asks/{id}"
	requireGuardsByWhatWasJustRead(t, []string{answers, asks}, map[string]int{
		asks + ": delete_count":          http.StatusConflict,
		answers + ": expected_edited_at": http.StatusConflict,
		answers + ": expected_answer_at": http.StatusConflict,
	})
}

func TestTheRecorderGuardsAStatusCommentOrControllerWriteByWhatItJustRead(t *testing.T) {
	t.Parallel()
	const (
		moves, comments = "POST /api/v2/issues/{key}/status-writes", "PUT /api/v2/comments/{id}/body"
		controllers     = "PUT /api/v2/projects/{key}/controller"
	)
	requireGuardsByWhatWasJustRead(t, []string{moves, comments, controllers}, map[string]int{
		moves + ": expected_sequence": http.StatusConflict,
		comments + ": If-Match":       http.StatusConflict,
		controllers + ": revision":    http.StatusOK,
	})
}

// requireGuardsByWhatWasJustRead records the guards of mounts in a world of its own. Each guard of refused
// is answered 2xx held and its status stale. It answers what each guard was answered, or why it is not made.
func requireGuardsByWhatWasJustRead(t *testing.T, mounts []string, refused map[string]int) map[string]string {
	t.Helper()
	const deliveries, unread = "PUT /api/v2/issues/{key}/plans/{id}", "/unread"
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	lines, unmade := recordMounts(t, w, mounts,
		func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, request callerfixture.CallerRequest) {
			build := callerWorldBuilds(w, request(t, w, mount))
			if mount.Name() == deliveries {
				mount.Pattern += unread
			}
			built := build(t)
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, built.Send), builtFirst(built, build))
		})
	got := map[string]string{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = fmt.Sprint(line.Answer.Status)
		}
	}
	for _, missing := range unmade {
		got[missing.Mount+": "+missing.Detail] = missing.Reason
	}
	for at, refused := range refused {
		if held := got[at+sidebyside.GuardHeld]; !strings.HasPrefix(held, "2") {
			t.Errorf("%s: a write that names what was just read is answered %q, want a 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != fmt.Sprint(refused) {
			t.Errorf("%s: a write that names what another write changed is answered %q, want %d", at, stale, refused)
		}
	}
	return got
}

func TestTheRecorderReadsTheGuardsOfAV2PlanAndADeploy(t *testing.T) {
	t.Parallel()
	const plans, deploys = "PUT /api/v2/issues/{key}/plans/{id}", "POST /api/v2/deploys"
	requireWriteGuards(t, []string{plans, deploys}, map[string]string{
		plans + ": previous_version": "RUN_REPORT_CONFLICT",
		deploys + ": generation":     "DEPLOY_NOT_NEWEST",
	}, map[string]standing{
		plans + ": generation":          {"source", "owner"},
		plans + ": version":             {"version", "3"},
		plans + ": passes_over_version": {"source", "owner"},
	})
}

func TestTheRecorderReadsTheGuardsOfAV1PlanAndAPreparedPullCheck(t *testing.T) {
	t.Parallel()
	const plansV1, prepared = "PUT /api/v1/issues/{key}/plans/{id}", "POST /api/v2/issues/{key}/workflow/prepared-pull-check"
	requireWriteGuards(t, []string{plansV1, prepared}, nil, map[string]standing{
		plansV1 + ": generation":          {"source", "owner"},
		plansV1 + ": version":             {"version", "3"},
		plansV1 + ": passes_over_version": {"source", "owner"},
		prepared + ": generation":         {"reason", "plan_mismatch"},
	})
}

func TestTheRecorderReadsTheGuardsOfARunAndItsTasks(t *testing.T) {
	t.Parallel()
	const (
		launch, take              = "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}", "POST /api/v2/issues/{key}/tasks/{task}/take"
		assignments, continuation = "POST /api/v2/session-moves/assign", "PUT /api/v2/issues/{key}/workflow/import/continuation"
	)
	requireWriteGuards(t, []string{launch, take, assignments, continuation}, map[string]string{
		launch + ": readiness_revision": "RUN_REPORT_CONFLICT",
		launch + ": revision":           "RUN_REPORT_CONFLICT",
		take + ": readiness_revision":   "RUN_REPORT_CONFLICT",
		continuation + ": generation":   "RUN_REPORT_CONFLICT",
		assignments + ": generation":    "ALREADY_ACTIONED",
	}, nil)
}

func TestTheRecorderReadsTheGuardsOfTheReviewsOfARun(t *testing.T) {
	t.Parallel()
	const (
		close, review    = "POST /api/v2/issues/{key}/close", "PUT /api/v2/going-runs/{id}/plan-review"
		waits, approvals = "PUT /api/v2/issues/{key}/workflow/waits/{id}", "POST /api/v2/issues/{key}/parent-approvals"
	)
	requireWriteGuards(t, []string{close, review, waits, approvals}, map[string]string{
		close + ": expected_revision":        "CLOSE_REVISION_STALE",
		review + ": version":                 "GOING_PLAN_CHANGED",
		waits + ": ask_revision":             "ASK_EDITED",
		approvals + ": spec_version":         "REVIEW_VERSION_MOVED",
		approvals + ": verification_version": "REVIEW_VERSION_MOVED",
	}, nil)
}

// A standing is the member and its value that the answer to a stale write has where the server answers what stands.
type standing struct{ member, value string }

func requireWriteGuards(t *testing.T, mounts []string, refusedAs map[string]string, standsAs map[string]standing) {
	t.Helper()
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	lines, unmade := recordMounts(t, w, mounts,
		func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, request callerfixture.CallerRequest) {
			if mount.Name() == "PUT /api/v2/going-runs/{id}/plan-review" {
				for _, name := range []string{generate.SignInCookie, generate.SignInIAP} {
					signIn, _ := w.ForCaller(t, mount, callerfixture.CapturedCaller{Id: name})
					signIn.Handler = rec.Handler(signIn.Handler, name)
				}
			}
			build := callerWorldBuilds(w, request(t, w, mount))
			built := build(t)
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, built.Send), builtFirst(built, build))
		})
	got := map[string]int{}
	codes := map[string]string{}
	answers := map[string]map[string]any{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = line.Answer.Status
			t.Logf("%s: %s %s body=%s: %d %s", line.Detail, line.Method, line.Target, line.Body, line.Answer.Status, line.Answer.Body)
			if len(line.Answer.Body) > 0 {
				var body map[string]any
				if err := json.Unmarshal(line.Answer.Body, &body); err != nil {
					t.Errorf("%s: read the answer: %v", line.Mount, err)
				}
				answers[line.Mount+": "+line.Detail] = body
			}
			if strings.HasSuffix(line.Detail, sidebyside.GuardStale) {
				var answer struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(line.Answer.Body, &answer); err != nil {
					t.Errorf("%s: read the refusal: %v", line.Mount, err)
				}
				codes[line.Mount+": "+line.Detail] = answer.Code
			}
		}
	}
	for _, missing := range unmade {
		t.Logf("%s %s: %s", missing.Mount, missing.Detail, missing.Reason)
		if strings.HasPrefix(missing.Reason, "a gap: ") {
			t.Errorf("%s: its guard %s is %s", missing.Mount, missing.Detail, missing.Reason)
		}
	}
	for at, code := range refusedAs {
		if held := got[at+sidebyside.GuardHeld]; held/100 != 2 {
			t.Errorf("%s: held answered %d, want 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != http.StatusConflict {
			t.Errorf("%s: stale answered %d, want 409 %s", at, stale, code)
		}
		if actual := codes[at+sidebyside.GuardStale]; actual != code {
			t.Errorf("%s: stale code is %q, want %q", at, actual, code)
		}
	}
	for at, stands := range standsAs {
		held, stale := at+sidebyside.GuardHeld, at+sidebyside.GuardStale
		if got[held]/100 != 2 || fmt.Sprint(answers[held][stands.member]) == stands.value {
			t.Errorf("%s: held answered %d with the %s %v, want a 2xx with another than %s", at, got[held], stands.member, answers[held][stands.member], stands.value)
		}
		if got[stale] != http.StatusOK || fmt.Sprint(answers[stale][stands.member]) != stands.value {
			t.Errorf("%s: stale answered %d with the %s %v, want 200 with %s", at, got[stale], stands.member, answers[stale][stands.member], stands.value)
		}
	}
}

func builtFirst(built callerfixture.CallerBuilt, build func(t *testing.T) callerfixture.CallerBuilt) func(t *testing.T) callerfixture.CallerBuilt {
	used := false
	return func(t *testing.T) callerfixture.CallerBuilt {
		if used {
			return build(t)
		}
		used = true
		return built
	}
}

func TestTheListNamesTheOptionalPartsOfARequest(t *testing.T) {
	t.Parallel()
	const edits, comments, uploads = "POST /api/v1/artifacts/{id}/edits", "GET /api/v2/issues/{key}/comments", "POST /api/v1/projects/{key}/artifacts"
	optional := map[string][]string{}
	for _, mount := range callerfixture.CallerMounts(t) {
		optional[mount.Name()] = sideBySideOptional(mount)
	}
	for mount, parts := range map[string][]string{
		edits:    {"body delete_count", "body precondition.blocks.token", "body precondition.document", "header Idempotency-Key", "query session"},
		comments: {"query limit", "query session"},
		uploads:  {"body content"},
	} {
		for _, part := range parts {
			if !slices.Contains(optional[mount], part) {
				t.Errorf("%s: the optional parts %q hold no %q", mount, optional[mount], part)
			}
		}
	}
	if slices.Contains(optional[uploads], "body name") {
		t.Errorf("%s: the required member name is listed as optional", uploads)
	}
}
