//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type leftOutDrive struct {
	route   string
	class   string
	values  core.StepPathForTest
	body    map[string]any
	defers  []string
	prose   []string
	refused string
}

func TestEveryJudgedRouteDefersARuleOnAMemberItsRequestLeavesOut(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "asks", "comments", "documents", "messages", "records")
	t.Parallel()
	rig, session := newHiddenPairRig(t, fixture, "person-broker")
	covered := map[string][]string{}
	for _, drive := range leftOutDrives(t, rig) {
		method, pattern, _ := strings.Cut(drive.route, " ")
		route := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), method, pattern)
		state, _ := drive.body["state"].(string)
		covered[drive.route+" "+state] = append(append(covered[drive.route+" "+state], drive.defers...), drive.prose...)
		class := session
		if drive.class != "" {
			class = rig.Class(t, drive.class)
		}
		step := func(t *testing.T, leftOut string) api.PlannedStepForTest {
			whole, err := json.Marshal(drive.body)
			if err != nil {
				t.Fatal(err)
			}
			path := pattern
			for name, value := range drive.values {
				path = strings.ReplaceAll(path, "{"+name+"}", value)
			}
			return *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{Route: route, Path: path, Values: drive.values, Body: apitest.WithoutMembers(t, whole, strings.Fields(leftOut))})
		}
		t.Run(drive.route+"/"+state+"/whole", func(t *testing.T) {
			whole := testserver.DirectStepAdvice(t, rig.Check, class, step(t, "")).Step
			if whole.Code != drive.refused && whole.Verdict == "denied" || drive.refused != "" && whole.Verdict != "denied" {
				t.Errorf("the whole request answered %+v, want it denied only for %q", whole, drive.refused)
			}
		})
		for _, member := range drive.defers {
			t.Run(drive.route+"/"+state+"/"+member, func(t *testing.T) {
				without := step(t, member)
				advice := testserver.DirectStepAdvice(t, rig.Check, class, without).Step
				call := testserver.ServeRawPairCall(t, rig.Call, class, without)
				if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError {
					t.Fatalf("the call without %s answered %d %s, want a refusal", member, call.Status, call.Body)
				}
				if advice.Verdict != "at-call" || advice.Reason != "RULE_AT_CALL" || advice.Code != call.Code || advice.Message != call.Message {
					t.Errorf("the check without %s answered %+v, want at-call with the rule its call answers: %d %s", member, advice, call.Status, call.Body)
				}
				var wire map[string]any
				if err := json.Unmarshal([]byte(call.Body), &wire); err != nil {
					t.Fatalf("decode call refusal %q: %v", call.Body, err)
				}
				if _, leaked := wire["input"]; leaked {
					t.Errorf("the call refusal leaked input on the wire: %s", call.Body)
				}
			})
		}
		for _, member := range drive.prose {
			t.Run(drive.route+"/"+state+"/"+member, func(t *testing.T) {
				if advice := testserver.DirectStepAdvice(t, rig.Check, class, step(t, member)).Step; advice.Verdict == "denied" {
					t.Errorf("the check without the prose %s answered %+v, want no denial for the prose it leaves out", member, advice)
				}
			})
		}
	}
	for name := range core.JudgedRoutesForTest {
		method, pattern, _ := strings.Cut(name, " ")
		body := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), method, pattern).Body
		arms := body.Arms
		if arms == nil {
			arms = map[string]any{"": body.Type}
		}
		for state, decoded := range arms {
			for _, member := range requiredMembers(decoded) {
				if body.Kind == core.BodyStateUnionForTest && member == "state" {
					continue
				}
				if !slices.Contains(covered[name+" "+state], member) {
					t.Errorf("%s %s requires %s, and no drive leaves it out", name, state, member)
				}
			}
		}
	}
	t.Run("caller-refusal-without-attempt-stays-denied", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			class apitest.CredentialClass
			code  string
		}{
			{name: "browser", class: rig.Class(t, "browser"), code: "REPLY_FORBIDDEN"},
			{name: "personal-without-actor", class: rig.Class(t, "writing-personal"), code: "ACTOR_KIND"},
		} {
			t.Run(row.name, func(t *testing.T) {
				class := row.class
				class.Acting = false
				answer := rig.Ask(t, class, "dispatch_message", map[string]string{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)}, nil).Answer
				step := apitest.OneStep(t, row.name, answer)
				if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != row.code {
					t.Errorf("%s reply without attempt answered %+v, want denied %s", row.name, answer, row.code)
				}
			})
		}
	})
}

func TestTheCheckOfAReplyRefusesTheWordsOfAReplacedAttemptAsItsCallDoes(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig, session := newHiddenPairRig(t, fixture, "person-broker")
	const pattern = "/api/v2/messages/{id}/replies"
	message := matrixMessageID(matrixTargetedIssueMessage)
	route := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), http.MethodPost, pattern)
	step := func(t *testing.T, words string) api.PlannedStepForTest {
		body, err := json.Marshal(map[string]any{"attempt": 1, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		return *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{Route: route, Path: strings.ReplaceAll(pattern, "{id}", message),
			Values: core.StepPathForTest{"id": message}, Body: body})
	}
	for _, words := range sessionanswers.MessageReplacedErrors {
		t.Run(words, func(t *testing.T) {
			report := step(t, words)
			advice := testserver.DirectStepAdvice(t, rig.Check, session, report).Step
			call := testserver.ServeRawPairCall(t, rig.Call, session, report)
			if call.Status != http.StatusBadRequest || call.Code != "INVALID_MESSAGE" {
				t.Fatalf("the call answered %d %s, want 400 INVALID_MESSAGE", call.Status, call.Body)
			}
			if advice.Verdict != "denied" || advice.Code != call.Code || advice.Message != call.Message {
				t.Errorf("the check answered %+v, want denied as its call: %d %s", advice, call.Status, call.Body)
			}
		})
	}
	t.Run("other words", func(t *testing.T) {
		if advice := testserver.DirectStepAdvice(t, rig.Check, session, step(t, "The build broke.")).Step; advice.Verdict == "denied" {
			t.Errorf("the check answered %+v, want no denial", advice)
		}
	})
}

// heldRoles is Envoy's role service as a test tells it: the holder of each role, or that nobody can say.
type heldRoles map[string]heldRole

type heldRole struct {
	session string
	epoch   uint64
	unread  bool
}

func (held heldRoles) Holder(_ context.Context, role string) (envoy.RoleHolder, error) {
	switch told := held[role]; {
	case told.unread:
		return envoy.RoleHolder{}, fmt.Errorf("%w: the test tells no holder of %s", errors.Join(envoy.ErrUnavailable, envoy.ErrUnreachable), role)
	case told.session == "":
		return envoy.RoleHolder{}, envoy.ErrNoRoleHolder
	default:
		return envoy.RoleHolder{SessionID: told.session, State: envoy.StateLive, Epoch: told.epoch}, nil
	}
}

func (heldRoles) Holders(context.Context) ([]envoy.HeldRole, error) { return nil, nil }

func TestTheCheckOfAReplyForARoleAnswersAsItsCallDoes(t *testing.T) {
	t.Parallel()
	const own, other = apitest.BrokerTestSession, "ses_other_holder"
	rows := []struct {
		name string
		// session and epoch are those of attempt 1, and acted is the highest epoch that acted for the role.
		session      string
		epoch, acted uint64
		kept         bool
		deleted      bool
		attempt      int
		now          heldRole
		verdict      string
		status       int
		code         string
	}{
		{name: "the holder answers its own attempt", session: own, epoch: 5, acted: 5, now: heldRole{session: own, epoch: 5},
			verdict: "allowed", status: http.StatusCreated},
		{name: "the holder answers after its restart", session: own, epoch: 5, acted: 7, now: heldRole{session: own, epoch: 7},
			verdict: "allowed", status: http.StatusCreated},
		{name: "the holder answers another session's attempt", session: other, epoch: 5, acted: 5, now: heldRole{session: own, epoch: 6},
			verdict: "allowed", status: http.StatusCreated},
		{name: "the holder takes an attempt kept for nobody", kept: true, now: heldRole{session: own, epoch: 6},
			verdict: "allowed", status: http.StatusCreated},
		{name: "a former holder", session: own, epoch: 5, acted: 6, now: heldRole{session: other, epoch: 6},
			verdict: "denied", status: http.StatusConflict, code: "ROLE_HOLDER_SUPERSEDED"},
		{name: "a former holder of a role that nobody holds", session: own, epoch: 5, acted: 6,
			verdict: "denied", status: http.StatusConflict, code: "ROLE_HOLDER_SUPERSEDED"},
		{name: "a former holder that Envoy still names at its old epoch", session: own, epoch: 5, acted: 6, now: heldRole{session: own, epoch: 5},
			verdict: "denied", status: http.StatusConflict, code: "ROLE_HOLDER_SUPERSEDED"},
		{name: "a session that holds nothing", session: other, epoch: 5, acted: 5, now: heldRole{session: other, epoch: 5},
			verdict: "denied", status: http.StatusForbidden, code: "REPLY_FORBIDDEN"},
		{name: "a former holder, and nobody can say who holds the role", session: own, epoch: 5, acted: 6, now: heldRole{unread: true},
			verdict: "at-call", status: http.StatusServiceUnavailable, code: "ENVOY_UNAVAILABLE"},
		{name: "another session's attempt, and nobody can say who holds the role", session: other, epoch: 5, acted: 5, now: heldRole{unread: true},
			verdict: "at-call", status: http.StatusServiceUnavailable, code: "ENVOY_UNAVAILABLE"},
		{name: "a deleted message, and nobody can say who holds the role", session: other, epoch: 5, acted: 5, deleted: true, now: heldRole{unread: true},
			verdict: "at-call", status: http.StatusServiceUnavailable, code: "ENVOY_UNAVAILABLE"},
		{name: "an attempt that nobody made, and nobody can say who holds the role", session: other, epoch: 5, acted: 5, attempt: 2, now: heldRole{unread: true},
			verdict: "at-call", status: http.StatusServiceUnavailable, code: "ENVOY_UNAVAILABLE"},
	}
	roleOf := func(index int) string { return fmt.Sprintf("check-%d", index+1) }
	held := heldRoles{}
	for index, row := range rows {
		held[roleOf(index)] = row.now
	}
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL, RoleHolders: held})
	class := rig.Class(t, "person-broker")
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			role, message, attempt := roleOf(index), apitest.ChosenID("e55a6e01", index+1), max(row.attempt, 1)
			state := model.DeliveryStateSent
			if row.kept {
				state = model.DeliveryStateQueued
			}
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				apitest.SeedExec(t, twin.Database, "a message for the role", `insert into messages (id, issue_key, author, body, target, deleted_at)
					values ($1::uuid, $2, $3::jsonb, 'Is the build green?', $4, case when $5 then now() end)`,
					message, apitest.CapabilityTitled, apitest.IdPrefixAuthor, "role:"+role, row.deleted)
				apitest.SeedExec(t, twin.Database, "its first attempt", `insert into message_deliveries (message_id, attempt, delivery, session_id, state, holder_epoch, requested_by)
					values ($1::uuid, 1, 'steer', $2, $3, nullif($4::bigint, 0), $5::jsonb)`,
					message, row.session, state, row.epoch, apitest.IdPrefixAuthor)
				if row.acted != 0 {
					if err := pgx.BeginFunc(t.Context(), twin.Database.Pool, func(tx pgx.Tx) error {
						return rolefence.Raise(t.Context(), tx, role, row.acted)
					}); err != nil {
						t.Fatalf("let epoch %d act for the role: %v", row.acted, err)
					}
				}
			}

			advice := apitest.OneStep(t, row.name, rig.Ask(t, class, "dispatch_message", map[string]string{"in_reply_to": message},
				map[string]any{"attempt": attempt, "body": "It is."}).Answer)
			response := rig.Call.Serve(class.Request(t, http.MethodPost, "/api/v2/messages/"+message+"/replies", map[string]any{"attempt": attempt, "body": "It is."}))
			var refusal apitest.RefusalAnswer
			if response.Code >= http.StatusBadRequest {
				refusal = apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			}

			if response.Code != row.status || refusal.Code != row.code {
				t.Errorf("the call answered %d %s, want %d %s", response.Code, response.Body, row.status, row.code)
			}
			if advice.Verdict != row.verdict || advice.Code != refusal.Code || advice.Message != refusal.Error {
				t.Errorf("the check answered %+v, want %s with the words of its call: %d %s", advice, row.verdict, response.Code, response.Body)
			}
			var stored uint64
			if err := rig.Check.Database.Pool.QueryRow(t.Context(), `select coalesce(max(holder_epoch), 0) from role_epochs where role = $1`, role).Scan(&stored); err != nil {
				t.Fatalf("read the role's epoch: %v", err)
			}
			if stored != row.acted {
				t.Errorf("the check left the role at epoch %d, want %d", stored, row.acted)
			}
		})
	}
}

var assumedArguments = map[string][]string{
	"dispatch_ask":              {"question"},
	"dispatch_comment":          {"body"},
	"dispatch_edit_comment":     {"body"},
	"dispatch_edit_message":     {"body"},
	"dispatch_handoff_write":    {"body"},
	"dispatch_issue":            {"title"},
	"dispatch_message":          {"body"},
	"dispatch_plan_approve":     {"issue"},
	"dispatch_project":          {"name"},
	"dispatch_request_approval": {"summary"},
	"dispatch_resolve_ask":      {"reason"},
	"dispatch_send_to_agent":    {"body"},
}

func requiredArgumentTests() []func(*testing.T) {
	return []func(*testing.T){
		TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires1,
		TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires2,
		TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires3,
		TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires4,
	}
}

func TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires1(t *testing.T) {
	families := requiredArgumentFamilies(t)
	fixture := fillCapabilityMatrixAlone(t, families...)
	t.Parallel()
	requireNoCommandAllowedWithoutARequiredArgument(t, fixture, families)
}

func TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires2(t *testing.T) {
	families := requiredArgumentFamilies(t)
	fixture := fillCapabilityMatrixAlone(t, families...)
	t.Parallel()
	requireNoCommandAllowedWithoutARequiredArgument(t, fixture, families)
}

func TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires3(t *testing.T) {
	families := requiredArgumentFamilies(t)
	fixture := fillCapabilityMatrixAlone(t, families...)
	t.Parallel()
	requireNoCommandAllowedWithoutARequiredArgument(t, fixture, families)
}

func TestNoCommandIsAllowedWithoutAnArgumentItsToolRequires4(t *testing.T) {
	families := requiredArgumentFamilies(t)
	fixture := fillCapabilityMatrixAlone(t, families...)
	t.Parallel()
	requireNoCommandAllowedWithoutARequiredArgument(t, fixture, families)
}

func requiredArgumentFamilies(t *testing.T) []string {
	t.Helper()
	tests := requiredArgumentTests()
	lane := laneOf(t, tests)
	var asked []string
	for index, name := range slices.Sorted(maps.Keys(capabilityMatrixFamilies)) {
		if index%len(tests) == lane {
			asked = append(asked, name)
		}
	}
	return asked
}

// Each test asks about the cases of its own families, and wants each required argument left out by
// some case of all the families.
func requireNoCommandAllowedWithoutARequiredArgument(t *testing.T, fixture storetest.Filled, asked []string) {
	t.Helper()
	rig, session := newHiddenPairRig(t, fixture, "person-broker")
	leftOut := map[string]map[string]bool{}
	for _, action := range api.ServerGoingV2ForTest(rig.Check.Served).Actions() {
		var inPath []string
		judged := false
		for _, route := range action.Routes {
			if _, held := core.JudgedRoutesForTest[route.Method+" "+route.Pattern]; held {
				judged = true
				inPath = slices.AppendSeq(inPath, maps.Values(core.GoingRoutePathForTest(&route)))
			}
		}
		for _, field := range action.Request {
			if !judged || !field.Required || slices.Contains(inPath, field.Name) || slices.Contains(assumedArguments[action.Action], field.Name) {
				continue
			}
			if leftOut[action.Action] == nil {
				leftOut[action.Action] = map[string]bool{}
			}
			leftOut[action.Action][field.Name] = false
		}
	}
	classes := []apitest.CredentialClass{session, rig.Class(t, "browser")}
	for _, name := range slices.Sorted(maps.Keys(capabilityMatrixFamilies)) {
		asks := slices.Contains(asked, name)
		for _, each := range capabilityMatrixFamilies[name].cases {
			if len(leftOut[each.tool]) == 0 {
				continue
			}
			whole := each.targets
			if asks {
				whole = matrixTargets(t, rig.Check, each)
			}
			for _, argument := range slices.Sorted(maps.Keys(leftOut[each.tool])) {
				_, targeted := each.targets[argument]
				_, looked := each.lookup[argument]
				if _, given := each.policy[argument]; !targeted && !looked && !given {
					continue
				}
				targets, policy := maps.Clone(whole), maps.Clone(each.policy)
				delete(targets, argument)
				delete(policy, argument)
				for _, class := range classes {
					if matrixWantOf(each, class).Verdict == "denied" {
						continue
					}
					leftOut[each.tool][argument] = true
					if !asks {
						continue
					}
					for _, step := range rig.Ask(t, class, each.tool, targets, policy).Answer.Steps {
						if step.Verdict == "allowed" {
							t.Errorf("%s on %s as %s is allowed without %s, which its tool requires: %+v", each.tool, each.state, class.Name, argument, step)
						}
					}
				}
			}
		}
	}
	for _, tool := range slices.Sorted(maps.Keys(leftOut)) {
		for _, argument := range slices.Sorted(maps.Keys(leftOut[tool])) {
			if !leftOut[tool][argument] {
				t.Errorf("%s requires %s, and no matrix case that its call can pass leaves it out", tool, argument)
			}
		}
	}
}

func requiredMembers(body any) []string {
	if body == nil {
		return nil
	}
	var required []string
	for _, field := range reflect.VisibleFields(reflect.TypeOf(body)) {
		if field.Tag.Get("required") == "true" {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			required = append(required, name)
		}
	}
	return required
}

func leftOutDrives(t *testing.T, rig testserver.CapabilityRig) []leftOutDrive {
	t.Helper()
	read := func(sql string) string {
		t.Helper()
		var id string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	issue := core.StepPathForTest{"key": apitest.CapabilityTitled}
	ask := core.StepPathForTest{"id": read(matrixAskBy(matrixAskReword)["ask"])}
	document := core.StepPathForTest{"id": read(matrixProjectDocumentID)}
	recorded := core.StepPathForTest{"key": matrixUnlinked(matrixUnlinkedChecks)}
	upload := map[string]any{"name": "left-out.md", "content": ""}
	return []leftOutDrive{
		{route: "POST /api/v2/issues/{key}/asks", values: issue, body: map[string]any{"question": "Which one?"}, prose: []string{"question"}},
		{route: "POST /api/v2/artifacts/{id}/asks", values: document, body: map[string]any{"question": "Which one?"}, prose: []string{"question"}},
		{route: "PATCH /api/v2/asks/{id}", values: ask, body: map[string]any{"question": "Which one, then?"}, defers: []string{"question"}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, defers: []string{"expected_edited_at"},
			body: map[string]any{"state": "answered", "text": "This one.", "expected_edited_at": nil}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, body: map[string]any{"state": "resolved", "reason": "Settled."}, prose: []string{"reason"}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, body: map[string]any{"state": "retracted", "reason": "Settled."}, prose: []string{"reason"}},
		{route: "PATCH /api/v2/comments/{id}", class: "browser", values: core.StepPathForTest{"id": matrixPersonsComment},
			body: map[string]any{"body": "Reworded."}, prose: []string{"body"}},
		{route: "POST /api/v2/artifacts/{id}/plan-reviews", values: core.StepPathForTest{"id": read(matrixDocument(matrixPlan)["artifact"])},
			body: map[string]any{"version": 1}, defers: []string{"version"}},
		{route: "POST /api/v2/issues", body: map[string]any{"project": apitest.BrokerTestProject, "title": "Left out", "force": true},
			defers: []string{"project", "title"}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, body: map[string]any{"status": "in_progress", "include_children": true},
			defers: []string{"status"}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, defers: []string{"advances_revision"}, refused: "ADVANCES_INPUT",
			body: map[string]any{"advances": []any{capabilityMissingID, apitest.CapabilityPrivateComment}, "advances_revision": 0}},
		{route: "POST /api/v2/issues", defers: []string{"components.reason"},
			body: map[string]any{"project": apitest.BrokerTestProject, "title": "Left out", "force": true,
				"components": map[string]any{"mode": "none", "reason": "A chore."}}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, defers: []string{"components.ids"}, refused: "COMPONENTS_INPUT",
			body: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []any{"left-out-no-such-component"}}}},
		{route: "POST /api/v2/issues/{key}/comments", class: "delegated", values: issue, defers: []string{"anchor.artifact"}, refused: "DELEGATION_ONLY_TOKEN",
			body: map[string]any{"body": "A comment.", "anchor": map[string]any{"artifact": "left-out-no-such-document", "quote": "A passage."}}},
		{route: "POST /api/v2/issues/{key}/comments", values: core.StepPathForTest{"key": matrixCommentsIssue(matrixAnchorIssue)}, defers: []string{"anchor.quote"},
			body: map[string]any{"body": "A comment.", "anchor": map[string]any{"artifact": read(matrixIssueDocumentID), "quote": matrixPendingQuote}}},
		{route: "POST /api/v2/artifacts/{id}/edits", values: core.StepPathForTest{"id": read(matrixDocument(matrixEdited)["artifact"])},
			defers: []string{"ops.*.with", "precondition.document"},
			body: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "with": "beta"}},
				"precondition": map[string]any{"document": matrixStaleToken}}},
		{route: "POST /api/v2/issues/{key}/messages", values: issue, body: map[string]any{"body": "A message."}, prose: []string{"body"}},
		{route: "POST /api/v2/agents/{session_id}/messages", values: core.StepPathForTest{"session_id": apitest.UnreadableRowRecipient},
			body: map[string]any{"body": "A message.", "delivery": "btw"}, defers: []string{"delivery"}, prose: []string{"body"}},
		{route: "POST /api/v2/messages/{id}/replies", values: core.StepPathForTest{"id": matrixMessageID(matrixTargetedIssueMessage)},
			body: map[string]any{"attempt": 1, "body": "A reply."}, defers: []string{"attempt"}},
		{route: "PATCH /api/v2/messages/{id}", values: core.StepPathForTest{"id": matrixMessageID(matrixSessionMessage)},
			body: map[string]any{"body": "Reworded."}, prose: []string{"body"}},
		{route: "PUT /api/v2/results/{id}/state", class: "browser", values: core.StepPathForTest{"id": read(matrixRetractedResult)},
			body: map[string]any{"state": "retracted", "reason": matrixRetractedReason}, prose: []string{"reason"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, defers: []string{"check", "commit", "verdict"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "fail"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, defers: []string{"negative_control"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": apitest.HeadCommit, "verdict": "pass", "negative_control": "The rule removed."}},
		{route: "POST /api/v2/issues/{key}/result-carries", values: core.StepPathForTest{"key": matrixRecord(matrixCarryResults)},
			defers: []string{"check", "commit", "carried_from", "reason"},
			body:   map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}},
		{route: "POST /api/v2/deploys", body: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
			defers: []string{"repo", "program", "commit"}},
		{route: "POST /api/v2/projects", body: map[string]any{"key": "LEFTOUT", "name": "Left out"}, defers: []string{"key"}, prose: []string{"name"}},
		{route: "POST /api/v2/projects", class: "shared-agent", defers: []string{"default_assignee"},
			body: map[string]any{"key": "LEFTOWNER", "name": "Left out", "default_assignee": matrixRecordsAssignee,
				"actor": map[string]any{"kind": "session", "id": apitest.CapabilityActingSession}}},
		{route: "POST /api/v2/issues/{key}/handoffs", values: issue, body: map[string]any{"phase": "implement", "body": `{"note":"done"}`},
			defers: []string{"phase"}, prose: []string{"body"}},
		{route: "POST /api/v2/issues/{key}/lenses", values: core.StepPathForTest{"key": matrixRecord(matrixLenses)},
			body: map[string]any{"on": matrixLensSpec, "kind": "trade-off"}, defers: []string{"on", "kind"}},
		{route: "POST /api/v2/issues/{key}/artifacts", values: issue, body: upload, defers: []string{"name"}},
		{route: "POST /api/v2/projects/{key}/artifacts", values: core.StepPathForTest{"key": apitest.BrokerTestProject}, body: upload, defers: []string{"name"}},
	}
}
