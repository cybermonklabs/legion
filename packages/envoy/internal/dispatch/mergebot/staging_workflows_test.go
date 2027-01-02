package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const stagingWorkflowsRefusal = "Unable to determine if workflow can be created or updated due to timeout; `workflows` scope may be required."

func workflowsRig(t *testing.T) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.tokens.workflowsToken = "test-token-workflows"
	return r
}

func sentTokens(r *stagingRig) []string {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	tokens := make([]string, 0, len(r.builder.sent))
	for _, sent := range r.builder.sent {
		tokens = append(tokens, sent.Token)
	}
	return tokens
}

func warnedOfTheRefusal(r *stagingRig) bool {
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "workflow can be created or updated due to timeout") {
			return true
		}
	}
	return false
}

// TestMergeBotStagingPushOnABaseBehindMainsWorkflowsTakesTheWorkflowsProfile: a staging on a base
// that main left by a change under .github/workflows holds other workflow files than main's head,
// though no member changes one, and GitHub refuses its push without the workflows permission. The
// bot sends that push once, with the _WORKFLOWS profile. A base whose workflows directory main
// still holds, and a base at main's head, take the plain profile.
//
// It fails where the bot sends the push of a base behind main's workflows with the plain profile.
func TestMergeBotStagingPushOnABaseBehindMainsWorkflowsTakesTheWorkflowsProfile(t *testing.T) {
	for _, row := range []struct {
		name  string
		main  string
		trees map[string]string
		want  string
	}{
		{"main moved past a workflow change", "main-2", map[string]string{"base": "workflows-1", "main-2": "workflows-2"}, "test-token-workflows"},
		{"main moved with the same workflows", "main-2", map[string]string{"base": "workflows-1", "main-2": "workflows-1"}, "test-token"},
		{"main at the base", "", nil, "test-token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := workflowsRig(t)
			r.g.mainHead, r.g.workflowsTrees = row.main, row.trees
			if row.want == "test-token-workflows" {
				r.builder.refused = map[string]bool{"test-token": true}
			}
			r.step(t)
			s := r.first(t)
			if got := sentTokens(r); !slices.Equal(got, []string{row.want}) {
				t.Fatalf("the push went with tokens %q; want once with %q: %s", got, row.want, r.logs.String())
			}
			if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
				t.Fatalf("staging = %+v; want its one push sent and the staging in flight", s)
			}
		})
	}
}

// TestMergeBotStagingPushRefusedWithoutWorkflowsGoesAgainWithThem: GitHub can refuse a staging
// push without the workflows permission also where the bot finds no workflow change against main,
// as where GitHub cannot tell in time whether the push changes a workflow. The bot then sends the
// same push again at once with the _WORKFLOWS profile, in the same step, and says so at WARN with
// GitHub's words. The push is sent and the staging goes on.
//
// It fails where such a refusal leaves the push unsent until the staging stalls.
func TestMergeBotStagingPushRefusedWithoutWorkflowsGoesAgainWithThem(t *testing.T) {
	r := workflowsRig(t)
	r.builder.refused = map[string]bool{"test-token": true}
	r.step(t)
	s := r.first(t)
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows"}) {
		t.Fatalf("the push went with tokens %q; want the plain one, then the workflows one: %s", got, r.logs.String())
	}
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("staging = %+v; want its one push sent and the staging in flight", s)
	}
	if !warnedOfTheRefusal(r) {
		t.Fatalf("the bot did not warn of GitHub's refusal: %s", r.logs.String())
	}
}

// TestMergeBotStagingPushRefusedWithWorkflowsEndsWithNoPause: where GitHub refuses a staging push
// also with the workflows permission, the staging ends at once as workflows_refused, in the same
// step, and does not wait out the 30 minutes of a stall. That end holds no member back and tells no
// issue: no member starts a cooldown. The next step stages the same members again, and once GitHub
// takes the push, it is sent.
//
// It fails where the refusal leaves the staging in flight to stall, or pauses or tells its members.
func TestMergeBotStagingPushRefusedWithWorkflowsEndsWithNoPause(t *testing.T) {
	for _, row := range []struct {
		name  string
		trees map[string]string
		sent  []string
	}{
		{"no workflow change found", nil, []string{"test-token", "test-token-workflows"}},
		{"a base behind main's workflows", map[string]string{"base": "workflows-1", "main-2": "workflows-2"}, []string{"test-token-workflows"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := workflowsRig(t)
			r.g.mainHead, r.g.workflowsTrees = "main-2", row.trees
			r.builder.refused = map[string]bool{"test-token": true, "test-token-workflows": true}
			r.step(t)
			first := r.first(t)
			if got := sentTokens(r); !slices.Equal(got, row.sent) {
				t.Fatalf("the push went with tokens %q; want %q: %s", got, row.sent, r.logs.String())
			}
			if first.Verdict != mergebot.StagingVerdict("workflows_refused") || first.EndedAt.IsZero() {
				t.Fatalf("staging = %+v; want it ended workflows_refused in the step of the refusal: %s", first, r.logs.String())
			}
			if !warnedOfTheRefusal(r) {
				t.Fatalf("the bot did not warn of GitHub's refusal: %s", r.logs.String())
			}
			cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), stagingRepo, first.Members)
			if err != nil || len(cooldowns) != 0 {
				t.Fatalf("cooldowns = %v, %v; want none", cooldowns, err)
			}
			untold, err := r.s.UntoldLeft(t.Context(), stagingRepo, 10)
			if err != nil || len(untold) != 0 {
				t.Fatalf("untold departures = %+v, %v; want none", untold, err)
			}

			r.builder.mu.Lock()
			r.builder.refused = nil
			r.builder.mu.Unlock()
			r.step(t)
			all := r.all(t)
			if len(all) != 2 {
				t.Fatalf("stagings = %+v; want the ended one and a new one", all)
			}
			next := all[1]
			if next.ID == first.ID || next.BaseSHA != first.BaseSHA || !slices.Equal(stagedNumbers(next), stagedNumbers(first)) {
				t.Fatalf("the next staging = %+v; want the same members on the same base as %+v", next, first)
			}
			if len(next.Pushes) != 1 || next.Pushes[0].SentAt.IsZero() || next.Verdict != "" {
				t.Fatalf("the next staging = %+v; want its push sent", next)
			}
		})
	}
}
