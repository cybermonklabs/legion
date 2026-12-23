package api

import (
	"github.com/google/uuid"
)

// attestationWriteOf is the issue's daemon's write of the attestation step 3 of task default gives
// on that task's work in the issue's first run, on the shared token naming the daemon's session.
func attestationWriteOf(issue tourIssue) tourRequest {
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "generation": "1", "task": "default", "attester": "default", "place": "3"},
		Body: map[string]any{
			"actor": map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
			"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": headX, "read_head": headX, "verdict": "pass",
		},
		As: tourBearer("agent-token"),
	}
}

// tourStepStart is the start of the implementing step of an issue's first run, as the daemon writes
// it: the run's identity, which makes its record, and when it started.
func tourStepStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "started_at": "2026-11-16T10:00:00Z",
	}
}

// tourStepEnd is that run's end as the daemon writes it when its start has landed: how it ended
// and when, and no identity.
func tourStepEnd() map[string]any {
	return map[string]any{"result": "passed", "ended_at": "2026-11-16T10:25:00Z"}
}

// tourRetroStart is the start of the retro of an issue's first run, as the daemon writes it: the
// run's identity, which makes its record, and when it started.
func tourRetroStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": 1,
		"started_at": "2026-11-16T11:00:00Z",
	}
}

// tourRating is the rating that retro gave the plan, as the daemon writes it when the retro's start
// has landed: the rating and its reason, and no identity.
func tourRating() map[string]any {
	return map[string]any{"rating": 4, "rating_reason": "The plan put the tests before the review."}
}

// tourExperiment is the experiment a draw put an issue in and the variant it drew there, as the
// daemon writes them once the run's start has landed: the pair, and no identity.
func tourExperiment() map[string]any {
	return map[string]any{"experiment": "planning", "variant": "b"}
}

// tourCommits is the commits a run's task's head was at when the run started and when it ended,
// with the check the run fixes, as the daemon writes them once the run's start has landed: the
// three, and no identity.
func tourCommits() map[string]any {
	return map[string]any{"start_commit": headX, "end_commit": headY, "fix_check": "k-ci"}
}

// tourDefaultPlan is the plan of an issue's first run whose owner gave none, in the shape the
// daemon writes it: the source default and the one task default, whose steps are the
// daemon's default steps of a project that names none (config.Project.RunsByDefault), all
// but acceptance:owner.
func tourDefaultPlan() map[string]any {
	return map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	}
}

// tourTwoTaskPlan is the plan of an issue's first run that its owner gave in document, at version
// 1, in the shape the daemon writes it: task a, an implementer then a reviewer, which needs no
// task, and task b, a tester, which needs a.
func tourTwoTaskPlan(document string) map[string]any {
	return map[string]any{
		"generation": 1, "source": "owner", "artifact_id": document, "version": 1,
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
		},
	}
}

// tourTaskStart is the start of step place of task in an issue's first run, an implementer's, as
// the daemon writes it (tourStepStart).
func tourTaskStart(task string, place int) map[string]any {
	start := tourStepStart()
	start["task"], start["step"] = task, place
	return start
}

// stepWriteOf is the write of body as run of issue, as its project's Legion daemon sends it: the
// shared token, naming the daemon's session in actor.
func stepWriteOf(issue tourIssue, run string, body map[string]any) tourRequest {
	body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)}
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "id": run},
		Body: body,
		As:   tourBearer("agent-token"),
	}
}
