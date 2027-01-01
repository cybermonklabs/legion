//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
	"POST /api/v2/issues/{key}/check-in/reminders": {
		"": {
			"account-entry": "404 ISSUE_NOT_FOUND", "approve-only": "403 APPROVE_ONLY_TOKEN",
			"cookie": "403 CHECK_IN_OTHER_SESSION", "cookie-changed-login": "409 LOGIN_CHANGED",
			"daemon": "403 CHECK_IN_OTHER_SESSION", "daemon-other": "404 ISSUE_NOT_FOUND", "iap": "403 CHECK_IN_OTHER_SESSION",
			"job": "403 CHECK_IN_OTHER_SESSION", "none": "401 NO_IDENTITY", "outsider": "403 CHECK_IN_OTHER_SESSION",
			"personal-noscope": "404 ISSUE_NOT_FOUND", "personal-person": "404 ISSUE_NOT_FOUND",
			"personal-person-approve": "404 ISSUE_NOT_FOUND", "personal-person-login": "404 ISSUE_NOT_FOUND",
			"read-only": "403 READ_ONLY_TOKEN", "read-only-cut": "403 READ_ONLY_TOKEN",
			"restricted": "403 CHECK_IN_OTHER_SESSION", "results": "403 RESULTS_ONLY_TOKEN",
			"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
			"service-only": "403 SIGN_IN_REQUIRED", "service-only-login": "409 LOGIN_CHANGED",
			"session-none": "401 BROKER_TOKEN_NOT_A_SESSION", "session-other": "403 CHECK_IN_OTHER_SESSION",
			"session-own": "201", "shared": "404 ISSUE_NOT_FOUND",
		},
		"public": {
			"account-entry": "403 CHECK_IN_OTHER_SESSION", "approve-only": "403 APPROVE_ONLY_TOKEN",
			"cookie": "403 CHECK_IN_OTHER_SESSION", "cookie-changed-login": "409 LOGIN_CHANGED",
			"daemon": "403 CHECK_IN_OTHER_SESSION", "daemon-other": "403 CHECK_IN_OTHER_SESSION",
			"iap": "403 CHECK_IN_OTHER_SESSION", "job": "403 CHECK_IN_OTHER_SESSION", "none": "401 NO_IDENTITY",
			"outsider": "403 CHECK_IN_OTHER_SESSION", "personal-noscope": "400 ACTOR_KIND", "personal-person": "400 ACTOR_KIND",
			"personal-person-approve": "400 ACTOR_KIND", "personal-person-login": "400 ACTOR_KIND",
			"read-only": "403 READ_ONLY_TOKEN", "read-only-cut": "403 READ_ONLY_TOKEN",
			"restricted": "403 CHECK_IN_OTHER_SESSION", "results": "403 RESULTS_ONLY_TOKEN",
			"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
			"service-only": "403 SIGN_IN_REQUIRED", "service-only-login": "409 LOGIN_CHANGED",
			"session-none": "401 BROKER_TOKEN_NOT_A_SESSION", "session-other": "403 CHECK_IN_OTHER_SESSION",
			"session-own": "201", "shared": "400 ACTOR_KIND",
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
	checkInCreated = "(c) a PATCH of an issue answers 200 where the address answered 201: the PUT for a check-in it turned on, the POST for a reminder it recorded"
)

// TestTheIssuePartWritesAnswerEachCallerAsTheAddressesTheyReplaced sends each part of a PATCH
// of the issue as each caller class of capturedCallers() that every mount may be sent, with the
// request and the caller setup of the address that it replaced, on a server whose projects are
// private and on one whose projects are public. Each answer's status and code must be the
// address's, but for the differences named above. A class that the address was not sent is logged
// with its answer and judged by nothing.
func TestTheIssuePartWritesAnswerEachCallerAsTheAddressesTheyReplaced(t *testing.T) {
	t.Parallel()
	mount := checkInPatchMount(t)
	steps := map[string]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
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
		build   callerRequest
		answers map[string]map[string]string
	}{
		{address: "PUT /api/v2/issues/{key}/check-in", person: true, build: callerTourWrite(step("a check-in turned on"), checkInPatch)},
		{address: "DELETE /api/v2/issues/{key}/check-in", person: true, build: callerTourWrite(step("a check-in removed"), checkInPatch)},
		{address: "POST /api/v2/issues/{key}/check-in/reminders", build: checkInReminderWrite},
		{address: "PUT /api/v2/issues/{key}/milestones/{id}", build: callerTourWrite(step("a milestone recorded"), checkInPatch), answers: milestoneAddressAnswers},
		{address: "DELETE /api/v2/issues/{key}/milestones/{id}", build: callerTourWrite(step("a milestone removed"), checkInPatch), answers: milestoneAddressAnswers},
	}
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for _, write := range writes {
		for _, server := range []callerServer{{}, {public: true}} {
			t.Run(write.address+", "+server.String(), func(t *testing.T) {
				t.Parallel()
				w := newCallerWorld(t, server, mount, service, iap)
				made := write.build(t, w, mount)
				build := func(t *testing.T) callerBuilt {
					built := made(t)
					built.target.person = write.person
					return built
				}
				answersByVisibility := write.answers
				if answersByVisibility == nil {
					answersByVisibility = checkInAddressAnswers[write.address]
				}
				answers := answersByVisibility[server.projectsSetting()]
				compared := 0
				for _, sent := range w.checkInSends(t, mount, build) {
					now, sight := checkInStatusCode(sent.reply), checkInStatusCode(sent.sight)
					where := fmt.Sprintf("%s as %s on a server with %s", write.address, sent.kind.id, server)
					was, held := answers[sent.kind.id]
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
	case strings.HasPrefix(was, "404 ") && (strings.HasPrefix(now, "403 ") || sent.reply.succeeded()):
		return "the address told this caller that the issue does not exist, and the PATCH tells it more: no difference allows that", false
	case (strings.HasPrefix(was, "403 ") || strings.HasPrefix(was, "409 ")) && sent.reply.status >= http.StatusBadRequest &&
		now == checkInStatusCode(sent.other):
		return checkInOwnGate, true
	}
	return "no difference allows this answer", false
}

func checkInPatchMount(t *testing.T) callerMount {
	t.Helper()
	for _, mount := range callerMounts(t) {
		if mount.Name() == checkInPatch {
			return mount
		}
	}
	t.Fatalf("no route of the table is %s", checkInPatch)
	return callerMount{}
}

func checkInReminderWrite(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		key, id := testserver.TourDueCheckInOf(t, w.tour, apitest.TourSession)
		var due time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select anchor_at + interval_hours * interval '1 hour' from check_ins where id = $1::uuid`,
			id).Scan(&due); err != nil {
			t.Fatalf("read the due time of the check-in %s: %v", id, err)
		}
		return callerSend{method: mount.method, target: "/api/v2/issues/" + key,
			body: map[string]any{"check_in_reminder": map[string]any{"check_in_id": id, "due_at": due}}}
	})
}

type checkInSent struct {
	kind                capturedCaller
	built               callerBuilt
	reply, sight, other callerReply
	bound               bool
}

func (w *callerWorld) checkInSends(t *testing.T, mount callerMount, build func(*testing.T) callerBuilt) []checkInSent {
	t.Helper()
	var sent []checkInSent
	var built callerBuilt
	untouched := false
	for _, kind := range capturedCallers() {
		if kind.only != nil {
			continue
		}
		if untouched {
			built.send = built.send.rekeyed()
		} else {
			built = build(t)
		}
		reply := w.Send(t, mount, kind.present(t, w, built.send, built.target))
		untouched = reply.leavesItsTarget()
		sent = append(sent, checkInSent{kind: kind, built: built, reply: reply})
	}
	for at, one := range sent {
		key := mount.pathValue(one.built.send.target, "{key}")
		read := callerSend{method: http.MethodGet, target: "/api/v2/issues/" + key}
		sent[at].sight = w.Send(t, mount, one.kind.present(t, w, read, one.built.target))
		other := callerSend{method: mount.method, target: one.built.send.target, bearerActor: one.built.send.bearerActor,
			body: map[string]any{"title": "A title that a caller sets"}}
		sent[at].other = w.Send(t, mount, one.kind.present(t, w, other, one.built.target))
		actor, _, err := api.ServerOptionalActorForTest(w.served, one.kind.present(t, w, read, one.built.target))
		if err == nil && actor.Credential != nil {
			projects := actor.Credential.Projects
			sent[at].bound = actor.Credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(projects) == 1 && projects[0] != callerPathProject(read.target)
		}
	}
	return sent
}

func checkInStatusCode(reply callerReply) string {
	if reply.status == 0 {
		return ""
	}
	text := strconv.Itoa(reply.status)
	if reply.code != "" {
		text += " " + reply.code
	}
	return text
}
