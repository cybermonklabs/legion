//go:build testhooks

package api

import (
	"github.com/google/uuid"
)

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

func tourStepStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "started_at": "2026-11-16T10:00:00Z",
	}
}

func tourStepEnd() map[string]any {
	return map[string]any{"result": "passed", "ended_at": "2026-11-16T10:25:00Z"}
}

func tourRetroStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": 1,
		"started_at": "2026-11-16T11:00:00Z",
	}
}

func tourRating() map[string]any {
	return map[string]any{"rating": 4, "rating_reason": "The plan put the tests before the review."}
}

func tourExperiment() map[string]any {
	return map[string]any{"experiment": "planning", "variant": "b"}
}

func tourCommits() map[string]any {
	return map[string]any{"start_commit": headX, "end_commit": headY, "fix_check": "k-ci"}
}

func tourDefaultPlan() map[string]any {
	return map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	}
}

func tourTwoTaskPlan(document string) map[string]any {
	return map[string]any{
		"generation": 1, "source": "owner", "artifact_id": document, "version": 1,
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
		},
	}
}

func tourTaskStart(task string, place int) map[string]any {
	start := tourStepStart()
	start["task"], start["step"] = task, place
	return start
}

func stepWriteOf(issue tourIssue, run string, body map[string]any) tourRequest {
	body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)}
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "id": run},
		Body: body,
		As:   tourBearer("agent-token"),
	}
}
