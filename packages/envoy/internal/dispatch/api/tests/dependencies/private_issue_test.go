//go:build testhooks

package dependencies_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type privateIssueRoles struct{ roles, hidden, moved dependencyRoles }

type privateIssueWrite struct {
	name, secret string
	visible      []int
	naming       func(visible []string, guess string) *http.Request
}

func plantPrivateIssues(t *testing.T, seed dependencySeed) privateIssueRoles {
	t.Helper()
	rig := newDependencyRig(t)
	roles := seed(t, rig, "LIMIT")
	hidden := planting("secret", "held").then(func(roles dependencyRoles) { roles.plant("child", "") })(t, rig, "HUSH")
	moved := planting("issue")(t, rig, "MOVED")
	apitest.SeedExec(t, rig.Database, "the child in the other project", `update issues set parent_key = $2 where key = $1`, hidden.key("child"), moved.key("issue"))
	moved.selects("issue", apitest.GraphTask("first", "dispatch://"+hidden.key("held")), delegating("bound", hidden.key("child")))
	apitest.SeedExec(t, rig.Database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = $1`, hidden.project)
	return privateIssueRoles{roles, hidden, moved}
}

func delegating(id, issue string) map[string]any {
	return map[string]any{"id": id, "role": "implementer", "child_issue": issue}
}

func needingEach(issues []string) (map[string]any, []any) {
	var needs []string
	var qualified []any
	for _, issue := range issues {
		needs = append(needs, "dispatch://"+issue)
		qualified = append(qualified, map[string]any{"reference": "dispatch://" + issue, "issue": issue})
	}
	return apitest.GraphTask("work", needs...), qualified
}

func (planted privateIssueRoles) answerAsMissingOnes(t *testing.T, writes []privateIssueWrite) {
	t.Helper()
	for _, write := range writes {
		for _, count := range write.visible {
			t.Run(fmt.Sprintf("%s, with %d more issues, tells no private issue from a missing one", write.name, count), func(t *testing.T) {
				visible := make([]string, count)
				for i := range visible {
					visible[i] = fmt.Sprintf("%s-%d", planted.roles.project, 101+i)
				}
				var answers []string
				for _, guess := range []string{write.secret, planted.hidden.project + "-999"} {
					answer := planted.roles.rig.Serve(write.naming(slices.Clone(visible), guess))
					if answer.Code != http.StatusBadRequest || strings.Contains(answer.Body.String(), overTheTreeLimit) {
						t.Errorf("the write that names %s answered %d %s", guess, answer.Code, answer.Body)
					}
					answers = append(answers, strings.ReplaceAll(answer.Body.String(), guess, "the guess"))
				}
				if answers[0] != answers[1] {
					t.Errorf("a private issue answers\n%s\na missing one\n%s", answers[0], answers[1])
				}
			})
		}
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAPrivateIssueAtTheTreeLimitAnswersAsAMissingOne(t *testing.T) {
	planted := plantPrivateIssues(t, planting("issue").then(func(roles dependencyRoles) { roles.plantMany(101, "") }))
	roles, hidden, moved := planted.roles, planted.hidden, planted.moved
	planted.answerAsMissingOnes(t, []privateIssueWrite{
		{"a plan", hidden.key("secret"), []int{1023, 1024}, func(visible []string, guess string) *http.Request {
			task, _ := needingEach(append(visible, guess))
			return roles.planRequest("issue", 1, task)
		}},
		{"a plan whose new task takes a need over", hidden.key("held"), []int{1024}, func(visible []string, guess string) *http.Request {
			task, _ := needingEach(append(visible, guess))
			return moved.planRequest("issue", 2, task)
		}},
		{"a plan whose new task takes a child over", hidden.key("child"), []int{1024}, func(visible []string, guess string) *http.Request {
			task, _ := needingEach(visible)
			return moved.planRequest("issue", 2, task, delegating("second", guess))
		}},
	})
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAPrivateIssueInALinkOrAnImportAtTheTreeLimitAnswersAsAMissingOne(t *testing.T) {
	planted := plantPrivateIssues(t, planting("issue", "blocker").then(func(roles dependencyRoles) { roles.waitsOnTooManyTrees("blocker") }))
	roles, hidden, moved := planted.roles, planted.hidden, planted.moved
	planted.answerAsMissingOnes(t, []privateIssueWrite{
		{"a link beside a blocker that waits on 1,024 trees", hidden.key("secret"), []int{0}, func(visible []string, guess string) *http.Request {
			return roles.as(roles.daemon(), http.MethodPatch, "/api/v1/issues/"+roles.key("issue"), map[string]any{"blocked_by": []string{roles.key("blocker"), guess}})
		}},
		{"a link by a person beside a blocker that waits on 1,024 trees", hidden.key("secret"), []int{0}, func(visible []string, guess string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+roles.key("issue"), map[string]any{"blocked_by": []string{roles.key("blocker"), guess}}, "bob")
		}},
		{"a plan that also delegates", hidden.key("secret"), []int{1023, 1024}, func(visible []string, guess string) *http.Request {
			task, _ := needingEach(visible)
			return roles.planRequest("issue", 1, task, delegating("child", guess))
		}},
		{"an import", hidden.key("secret"), []int{1023, 1024}, func(visible []string, guess string) *http.Request {
			task, qualified := needingEach(append(visible, guess))
			task["qualified_needs"] = qualified
			return roles.importRequest("issue", task)
		}},
		{"an import that resolves no need", hidden.key("secret"), []int{0}, func(visible []string, guess string) *http.Request {
			task, _ := needingEach(append(visible, guess))
			return roles.importRequest("issue", task)
		}},
	})
	t.Run("an import by the daemon of another project", func(t *testing.T) {
		task, _ := needingEach([]string{roles.key("blocker")})
		apitest.WantCode(t, roles.rig.Serve(roles.importRequestBy(moved.daemon(), "issue", task)), "RUN_REPORT_FORBIDDEN")
	})
}
