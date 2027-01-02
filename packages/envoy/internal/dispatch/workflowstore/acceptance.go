package workflowstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AcceptanceNamespace is the namespace of the id a person's acceptance of one pull request at one
// head may take instead of a random one (AcceptanceStepID): the version 5 uuid of the name
// "dispatch-acceptance" in the OID namespace, defc261e-1c99-5eb3-8b55-0df00d117e45. It is not the
// namespace of the Legion daemon's run ids, so no acceptance id is a daemon run's id but by a SHA-1
// collision.
var AcceptanceNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("dispatch-acceptance"))

// AcceptanceStepID is the id of a person's acceptance of pull request pullRequest of repo, as
// owner/name, at head, a commit, on issue: the version 5 uuid in AcceptanceNamespace of the name
// "<issue>/<repo>/<pullRequest>/<head>", each part as the record holds it (the issue's key, the
// repo and number its pull request pair holds, and its end_commit). A client that writes an
// acceptance under it writes the same record again on a retry, and two writes of one acceptance
// make one record; PutOwnAcceptance admits a version 5 id only where it is this id of the record's
// own values.
func AcceptanceStepID(issue, repo string, pullRequest int, head string) string {
	return uuid.NewSHA1(AcceptanceNamespace, fmt.Appendf(nil, "%s/%s/%d/%s", issue, repo, pullRequest, head)).String()
}

// TaskAcceptanceSteps answers each acceptance:owner step of task in plan, the newest plan of issue
// (NewestPlan), in plan order, with its newest run in plan's generation, matched by task, place,
// kind and role as the steps route does. A step that has not run has its planned identity and no
// result or commit. A task without that step, no task of that id, or no plan, answers none.
// Default and owner plans are read alike. EndCommit is the accepted head only when Result is
// passed; an absent commit proves no head. It selects the newest daemon-named run before judging
// the writer's proof, since dropping an unproven run here would expose an older result:
// OwnAcceptedCommits judges that proof. A person's run does not fill a daemon's plan position.
func TaskAcceptanceSteps(ctx context.Context, q store.Queryer, issue string, plan *Plan, task string) ([]StepRead, error) {
	if plan == nil {
		return nil, nil
	}
	var acceptance []StepRead
	positions := map[int]int{}
	for _, planned := range plan.Tasks {
		if planned.ID != task {
			continue
		}
		for index, name := range planned.Steps {
			if name == "acceptance:owner" {
				positions[index+1] = len(acceptance)
				acceptance = append(acceptance, StepRead{Step: Step{Task: task, Place: index + 1,
					Generation: plan.Generation, Kind: StepKindStep, Role: RoleAcceptance}})
			}
		}
	}
	if len(acceptance) == 0 {
		return nil, nil
	}
	steps, err := IssueSteps(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		step := &steps[i]
		if step.Task != task || step.Generation != plan.Generation || step.Kind != StepKindStep || step.Role != RoleAcceptance || !step.madeByDaemonSession() {
			continue
		}
		if index, held := positions[step.Place]; held {
			acceptance[index] = *step
		}
	}
	return acceptance, nil
}

// OwnAcceptedCommits answers the commit that each of steps, the acceptance:owner steps of a pull
// request's own task as TaskAcceptanceSteps answers them, accepted, in their order. It answers
// true only where the run of each step is a daemon's run with proof (MadeByDaemon) that passed at
// a whole commit (AcceptedCommit) and names repo#number as its pull request. No step answers none
// and true: a task without an acceptance:owner step asks no acceptance of its pull request.
func OwnAcceptedCommits(steps []StepRead, repo string, number int) ([]string, bool) {
	commits := make([]string, 0, len(steps))
	for i := range steps {
		run := &steps[i].Step
		commit, accepted := AcceptedCommit(*run)
		if !accepted || !run.madeByDaemonSession() || !namesPullRequest(run.PullRequest, repo, number) {
			return nil, false
		}
		commits = append(commits, commit)
	}
	return commits, true
}
