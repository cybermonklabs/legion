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

// AcceptanceSteps answers each acceptance:owner step of the issue's newest plan, in plan order,
// with its newest run in that plan's generation, matched by task, place, kind and role as the
// steps route does. A step that has not run has its planned identity and no result or commit.
// No plan, or a plan without that step, answers none. Default and owner plans are read alike.
// EndCommit is the accepted head only when Result is passed; an absent commit proves no head.
// Select the newest daemon-named run before judging the writer's proof. Dropping an unproven run
// here would expose an older result. A person's run does not fill a daemon's plan position.
func AcceptanceSteps(ctx context.Context, q store.Queryer, issue string) ([]StepRead, error) {
	plan, err := NewestPlan(ctx, q, issue)
	if err != nil || plan == nil {
		return nil, err
	}
	acceptance := plannedAcceptance(plan)
	if len(acceptance) == 0 {
		return nil, nil
	}
	steps, err := IssueSteps(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	fillAcceptanceSlots(acceptance, steps, Step.madeByDaemonSession)
	return acceptance, nil
}

func plannedAcceptance(plan *Plan) []StepRead {
	if plan == nil {
		return nil
	}
	var acceptance []StepRead
	for _, task := range plan.Tasks {
		for index, name := range task.Steps {
			if name == "acceptance:owner" {
				acceptance = append(acceptance, StepRead{Step: Step{Task: task.ID, Place: index + 1,
					Generation: plan.Generation, Kind: StepKindStep, Role: RoleAcceptance}})
			}
		}
	}
	return acceptance
}

func fillAcceptanceSlots(acceptance, steps []StepRead, matchesDaemon func(Step) bool) {
	if len(acceptance) == 0 {
		return
	}
	generation := acceptance[0].Generation
	type place struct {
		task string
		step int
	}
	positions := make(map[place]int, len(acceptance))
	for i := range acceptance {
		positions[place{acceptance[i].Task, acceptance[i].Place}] = i
	}
	for i := range steps {
		step := &steps[i]
		if step.Generation != generation || step.Kind != StepKindStep || step.Role != RoleAcceptance || !matchesDaemon(step.Step) {
			continue
		}
		if index, held := positions[place{step.Task, step.Place}]; held {
			acceptance[index] = *step
		}
	}
}
