//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routetour"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

const checkInPatch = "PATCH /api/v2/issues/{key}"

var checkInAddressAnswers = map[string]map[string]map[string]string{
	"PUT /api/v2/issues/{key}/check-in": {
		"": {
			"account-entry": "403 OAUTH_SCOPE_REQUIRED", "approve-only": "403 APPROVE_ONLY_TOKEN", "cookie": "201",
			"daemon": "403 OAUTH_SCOPE_REQUIRED", "daemon-other": "403 OAUTH_SCOPE_REQUIRED", "none": "401 NO_IDENTITY",
			"personal-person-approve": "404 ISSUE_NOT_FOUND", "restricted": "404 ISSUE_NOT_FOUND",
			"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
			"service-only": "403 OAUTH_SCOPE_REQUIRED", "session-none": "401 BROKER_TOKEN_NOT_A_SESSION",
			"shared": "403 OAUTH_SCOPE_REQUIRED",
		},
		"public": {
			"account-entry": "403 OAUTH_SCOPE_REQUIRED", "job": "403 OAUTH_SCOPE_REQUIRED", "personal-person": "201",
			"restricted": "404 ISSUE_NOT_FOUND", "shared": "403 OAUTH_SCOPE_REQUIRED",
		},
	},
	"DELETE /api/v2/issues/{key}/check-in": {
		"": {
			"account-entry": "403 OAUTH_SCOPE_REQUIRED", "approve-only": "403 APPROVE_ONLY_TOKEN", "cookie": "200",
			"cookie-changed-login": "409 LOGIN_CHANGED", "daemon": "403 OAUTH_SCOPE_REQUIRED",
			"daemon-other": "403 OAUTH_SCOPE_REQUIRED", "iap": "200", "job": "403 OAUTH_SCOPE_REQUIRED",
			"none": "401 NO_IDENTITY", "outsider": "404 ISSUE_NOT_FOUND", "personal-noscope": "403 OAUTH_SCOPE_REQUIRED",
			"personal-person": "404 ISSUE_NOT_FOUND", "personal-person-approve": "404 ISSUE_NOT_FOUND",
			"personal-person-login": "404 ISSUE_NOT_FOUND", "read-only": "403 READ_ONLY_TOKEN",
			"read-only-cut": "403 READ_ONLY_TOKEN", "restricted": "404 ISSUE_NOT_FOUND", "results": "403 RESULTS_ONLY_TOKEN",
			"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
			"service-only": "403 OAUTH_SCOPE_REQUIRED", "service-only-login": "403 OAUTH_SCOPE_REQUIRED",
			"session-none": "401 BROKER_TOKEN_NOT_A_SESSION", "session-other": "200", "session-own": "200",
			"shared": "403 OAUTH_SCOPE_REQUIRED",
		},
		"public": {
			"account-entry": "403 OAUTH_SCOPE_REQUIRED", "approve-only": "403 APPROVE_ONLY_TOKEN", "cookie": "200",
			"cookie-changed-login": "409 LOGIN_CHANGED", "daemon": "403 OAUTH_SCOPE_REQUIRED",
			"daemon-other": "403 OAUTH_SCOPE_REQUIRED", "iap": "200", "job": "403 OAUTH_SCOPE_REQUIRED",
			"none": "401 NO_IDENTITY", "outsider": "403 CHECK_IN_NOT_OWNER", "personal-noscope": "403 OAUTH_SCOPE_REQUIRED",
			"personal-person": "200", "personal-person-approve": "200", "personal-person-login": "200",
			"read-only": "403 READ_ONLY_TOKEN", "read-only-cut": "403 READ_ONLY_TOKEN", "restricted": "404 ISSUE_NOT_FOUND",
			"results": "403 RESULTS_ONLY_TOKEN", "service-account-listed": "401 UNAUTHORIZED",
			"service-account-unlisted": "401 UNAUTHORIZED", "service-only": "403 OAUTH_SCOPE_REQUIRED",
			"service-only-login": "403 OAUTH_SCOPE_REQUIRED", "session-none": "401 BROKER_TOKEN_NOT_A_SESSION",
			"session-other": "200", "session-own": "200", "shared": "403 OAUTH_SCOPE_REQUIRED",
		},
	},
}

var milestoneAddressAnswers = map[string]map[string]string{
	"": {
		"account-entry": "404 ISSUE_NOT_FOUND", "approve-only": "403 APPROVE_ONLY_TOKEN",
		"cookie": "200", "daemon": "200", "daemon-other": "403 PROJECT_SCOPE", "none": "401 NO_IDENTITY",
		"personal-person-approve": "404 ISSUE_NOT_FOUND", "restricted": "404 ISSUE_NOT_FOUND",
		"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
		"service-only": "403 SIGN_IN_REQUIRED", "session-none": "401 BROKER_TOKEN_NOT_A_SESSION",
		"shared": "404 ISSUE_NOT_FOUND",
	},
	"public": {
		"account-entry": "200", "job": "200", "personal-person": "400 ACTOR_KIND",
		"restricted": "404 ISSUE_NOT_FOUND", "shared": "400 ACTOR_KIND",
	},
}

const (
	checkInUnseen = "(a) the caller may not read the issue, which its GET answers 404 ISSUE_NOT_FOUND, and a PATCH of " +
		"an issue answers such a caller as for an issue that does not exist whatever its body holds"
	checkInProjectBound = "(D) a PATCH of an issue writes in the project class, so a credential that names one project, not " +
		"the issue's, is 403 PROJECT_SCOPE where the address said 404 ISSUE_NOT_FOUND or refused the credential with 403"
	checkInOwnGate = "(b) the caller is refused either way: the PATCH refuses it as it refuses this caller's PATCH of the " +
		"issue with any other body, since its own gate comes before the part, and the address checked the credential's " +
		"scope first; neither refusal depends on the issue"
	checkInCreated = "(c) a PATCH of an issue answers 200 where the PUT answered 201 for a check-in it turned on"
)

// TestTheIssuePartWritesAnswerEachCallerAsTheAddressesTheyReplaced sends each part of a PATCH
// of the issue as each caller class of callerfixture.CapturedCallers() that every mount may be sent, with the
// request and the caller setup of the address that it replaced, on a server whose projects are
// private and on one whose projects are public. Each answer's status and code must be the
// address's, but for the differences named above. A class that the address was not sent is logged
// with its answer and judged by nothing.
func TestTheIssuePartWritesAnswerEachCallerAsTheAddressesTheyReplaced(t *testing.T) {
	t.Parallel()
	mount := checkInPatchMount(t)
	steps := map[string]testserver.TourStep{}
	for _, step := range routetour.TourSteps() {
		steps[step.NameMethod()] = step
	}
	step := func(name string) testserver.TourStep {
		t.Helper()
		found, ok := steps[checkInPatch+": "+name]
		if !ok {
			t.Fatalf("the tour holds no step %s: %s", checkInPatch, name)
		}
		return found
	}
	writes := []struct {
		address string
		person  bool
		build   callerfixture.CallerRequest
		answers map[string]map[string]string
	}{
		{address: "PUT /api/v2/issues/{key}/check-in", person: true, build: callerfixture.CallerTourWrite(step("a check-in turned on"), checkInPatch)},
		{address: "DELETE /api/v2/issues/{key}/check-in", person: true, build: callerfixture.CallerTourWrite(step("a check-in removed"), checkInPatch)},
		{address: "PUT /api/v2/issues/{key}/milestones/{id}", build: callerfixture.CallerTourWrite(step("a milestone recorded"), checkInPatch), answers: milestoneAddressAnswers},
		{address: "DELETE /api/v2/issues/{key}/milestones/{id}", build: callerfixture.CallerTourWrite(step("a milestone removed"), checkInPatch), answers: milestoneAddressAnswers},
	}
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, write := range writes {
		for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
			t.Run(write.address+", "+server.String(), func(t *testing.T) {
				t.Parallel()
				w := callerfixture.NewCallerWorld(t, server, mount, service, iap)
				made := write.build(t, w, mount)
				build := func(t *testing.T) callerfixture.CallerBuilt {
					built := made(t)
					built.Target.Person = write.person
					return built
				}
				answersByVisibility := write.answers
				if answersByVisibility == nil {
					answersByVisibility = checkInAddressAnswers[write.address]
				}
				answers := answersByVisibility[callerServerProjectsSetting(server)]
				compared := 0
				for _, sent := range checkInSends(t, w, mount, build) {
					now, sight := checkInStatusCode(sent.reply), checkInStatusCode(sent.sight)
					where := fmt.Sprintf("%s as %s on a server with %s", write.address, sent.kind.Id, server)
					was, held := answers[sent.kind.Id]
					if !held {
						t.Logf("%s: the PATCH answered %s and the GET of the issue %s; the address was not sent this caller, so nothing judges this answer",
							where, now, sight)
						continue
					}
					compared++
					line := fmt.Sprintf("%s: the address answered %s, the PATCH %s and the GET of the issue %s", where, was, now, sight)
					if difference, taken := checkInDifference(write.address, was, now, sent); taken {
						t.Logf("%s: %s", line, difference)
					} else {
						t.Errorf("%s: %s", line, difference)
					}
				}
				if compared == 0 || write.answers != nil && compared != len(answers) {
					t.Errorf("compared %d of %d captured caller answers", compared, len(answers))
				}
			})
		}
	}
}

func checkInDifference(address, was, now string, sent checkInSent) (string, bool) {
	unseen := checkInStatusCode(sent.sight) == "404 ISSUE_NOT_FOUND"
	switch {
	case now == was:
		return "the same", true
	case was == "201" && now == "200":
		return checkInCreated, true
	case strings.HasPrefix(was, "403 ") && now == "404 ISSUE_NOT_FOUND" && unseen:
		return checkInUnseen, true
	case strings.HasPrefix(was, "403 ") && now == "404 ISSUE_NOT_FOUND":
		return "the caller reads the issue, and the address refused its kind with 403: a write refuses it with that 403 still", false
	case now == "403 PROJECT_SCOPE" && sent.bound && (was == "404 ISSUE_NOT_FOUND" || strings.HasPrefix(was, "403 ")):
		return checkInProjectBound, true
	case strings.HasPrefix(was, "404 ") && (strings.HasPrefix(now, "403 ") || callerReplySucceeded(sent.reply)):
		return "the address told this caller that the issue does not exist, and the PATCH tells it more: no difference allows that", false
	case (strings.HasPrefix(was, "403 ") || strings.HasPrefix(was, "409 ")) && sent.reply.Status >= http.StatusBadRequest &&
		now == checkInStatusCode(sent.other):
		return checkInOwnGate, true
	}
	return "no difference allows this answer", false
}

func checkInPatchMount(t *testing.T) callerfixture.CallerMount {
	t.Helper()
	for _, mount := range callerfixture.CallerMounts(t) {
		if mount.Name() == checkInPatch {
			return mount
		}
	}
	t.Fatalf("no route of the table is %s", checkInPatch)
	return callerfixture.CallerMount{}
}

type checkInSent struct {
	kind                callerfixture.CapturedCaller
	built               callerfixture.CallerBuilt
	reply, sight, other callerfixture.CallerReply
	bound               bool
}

func checkInSends(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, build func(*testing.T) callerfixture.CallerBuilt) []checkInSent {
	t.Helper()
	var sent []checkInSent
	var built callerfixture.CallerBuilt
	untouched := false
	for _, kind := range callerfixture.CapturedCallers() {
		if kind.Only != nil {
			continue
		}
		if untouched {
			built.Send = callerSendRekeyed(built.Send)
		} else {
			built = build(t)
		}
		reply := w.Send(t, mount, kind.Present(t, w, built.Send, built.Target))
		untouched = callerReplyLeavesItsTarget(reply)
		sent = append(sent, checkInSent{kind: kind, built: built, reply: reply})
	}
	for at, one := range sent {
		key := mount.PathValue(one.built.Send.Target, "{key}")
		read := callerfixture.CallerSend{Method: http.MethodGet, Target: "/api/v2/issues/" + key}
		sent[at].sight = w.Send(t, mount, one.kind.Present(t, w, read, one.built.Target))
		other := callerfixture.CallerSend{Method: mount.Method, Target: one.built.Send.Target, BearerActor: one.built.Send.BearerActor,
			Body: map[string]any{"title": "A title that a caller sets"}}
		sent[at].other = w.Send(t, mount, one.kind.Present(t, w, other, one.built.Target))
		actor, _, err := api.ServerOptionalActorForTest(w.Served, one.kind.Present(t, w, read, one.built.Target))
		if err == nil && actor.Credential != nil {
			projects := actor.Credential.Projects
			sent[at].bound = actor.Credential.ProjectScope == cipheroauth.ProjectScopeNamed && len(projects) == 1 && projects[0] != callerfixture.CallerPathProject(read.Target)
		}
	}
	return sent
}

func checkInStatusCode(reply callerfixture.CallerReply) string {
	if reply.Status == 0 {
		return ""
	}
	text := strconv.Itoa(reply.Status)
	if reply.Code != "" {
		text += " " + reply.Code
	}
	return text
}
