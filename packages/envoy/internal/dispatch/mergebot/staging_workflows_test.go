package mergebot_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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

func tellsOf(t *testing.T, r *stagingRig, staging uuid.UUID) int {
	t.Helper()
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where staging=$1`, staging).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func endReason(t *testing.T, r *stagingRig, staging uuid.UUID) string {
	t.Helper()
	var reason *string
	if err := r.p.QueryRow(t.Context(), `select unknown_reason from merge_bot_stagings where id=$1`, staging).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason == nil {
		return ""
	}
	return *reason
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

// TestMergeBotStagingPushRefusedWithWorkflowsWaitsOutTheCooldown: where GitHub refuses a staging
// push also with the workflows permission, the staging ends at once as workflows_refused, in the
// same step, and does not wait out the 30 minutes of a stall. Its members then wait out the
// infrastructure cooldown at their heads, 30 minutes for a first such end, as after a stall, so the
// bot does not stage the same members again at each step while GitHub keeps refusing. The end tells
// no issue. Once the cooldown is over, the bot stages the same members on the same base again, and
// the push GitHub now takes is sent.
//
// It fails where the refusal leaves the staging in flight to stall, where the bot stages the members
// again before 30 minutes, or where the end tells an issue.
func TestMergeBotStagingPushRefusedWithWorkflowsWaitsOutTheCooldown(t *testing.T) {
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
			if reason := endReason(t, r, first.ID); !strings.Contains(reason, stagingWorkflowsRefusal) {
				t.Fatalf("the end's reason = %q; want GitHub's refusal in it", reason)
			}
			cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), stagingRepo, first.Members)
			if err != nil || len(cooldowns) != len(first.Members) {
				t.Fatalf("cooldowns = %v, %v; want one for each of the %d members", cooldowns, err, len(first.Members))
			}
			for number, cooldown := range cooldowns {
				if !cooldown.Active || !cooldown.Until.Equal(first.EndedAt.Add(30*time.Minute)) {
					t.Fatalf("the cooldown of #%d = %+v; want it active until 30 minutes after the end at %s", number, cooldown, first.EndedAt)
				}
			}
			if told := tellsOf(t, r, first.ID); told != 0 {
				t.Fatalf("the end told %d issues; want none", told)
			}
			untold, err := r.s.UntoldLeft(t.Context(), stagingRepo, 10)
			if err != nil || len(untold) != 0 {
				t.Fatalf("untold departures = %+v, %v; want none", untold, err)
			}

			r.builder.mu.Lock()
			r.builder.refused = nil
			r.builder.mu.Unlock()
			for range 3 {
				r.step(t)
			}
			ageStagingEndings(t, r, 29*time.Minute)
			r.step(t)
			if got := stagingCount(t, r); got != 1 {
				t.Fatalf("%d stagings within the cooldown; want the refused one alone", got)
			}
			ageStagingEndings(t, r, 2*time.Minute)
			r.step(t)
			all := r.all(t)
			if len(all) != 2 {
				t.Fatalf("stagings = %+v; want the ended one and a new one after the cooldown", all)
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

// TestMergeBotStagingPushRefusedWithNoWorkflowsTokenEndsAtOnce: where GitHub refuses a staging push
// without the workflows permission and the broker gives the bot no _WORKFLOWS token, the bot sends
// the push no more and ends the staging workflows_refused in the same step, and says why. It does not
// leave the push unsent until the staging stalls and its end tells the members' issues.
//
// It fails where the staging stays in flight after the broker's refusal, or where the bot says it
// sent the push again.
func TestMergeBotStagingPushRefusedWithNoWorkflowsTokenEndsAtOnce(t *testing.T) {
	r := workflowsRig(t)
	r.builder.refused = map[string]bool{"test-token": true}
	r.tokens.workflowsErr = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE_WORKFLOWS")
	r.step(t)
	s := r.first(t)
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token"}) {
		t.Fatalf("the push went with tokens %q; want the plain one alone: %s", got, r.logs.String())
	}
	if s.Verdict != mergebot.StagingVerdict("workflows_refused") || s.EndedAt.IsZero() {
		t.Fatalf("staging = %+v; want it ended workflows_refused in the step of the refusal: %s", s, r.logs.String())
	}
	logs := r.logs.String()
	if !strings.Contains(logs, "Contents: write and Workflows: write") || strings.Contains(logs, "sending it again") {
		t.Fatalf("logs = %s; want the broker's refusal of the workflows profile and no claim of a second send", logs)
	}
	if reason := endReason(t, r, s.ID); !strings.Contains(reason, stagingWorkflowsRefusal) || !strings.Contains(reason, "_WORKFLOWS") {
		t.Fatalf("the end's reason = %q; want GitHub's refusal and the missing _WORKFLOWS token in it", reason)
	}
	if told := tellsOf(t, r, s.ID); told != 0 {
		t.Fatalf("the end told %d issues; want none", told)
	}
}

// TestMergeBotStagingWorkflowsRefusalEndsNoPushAnotherPodSent: two pods can send the same staging
// push. Where GitHub refuses one pod's send after the other pod recorded its own send of that push
// as done, the refused pod ends nothing: the push stays sent and the staging goes on.
//
// It fails where a late refusal ends a staging whose push is recorded as sent.
func TestMergeBotStagingWorkflowsRefusalEndsNoPushAnotherPodSent(t *testing.T) {
	r := workflowsRig(t)
	r.builder.refused = map[string]bool{"test-token": true, "test-token-workflows": true}
	r.builder.onRefuse = func() {
		s, _, found, err := r.s.InFlightStaging(t.Context(), stagingRepo)
		if err == nil && found && len(s.Pushes) > 0 && s.Pushes[len(s.Pushes)-1].SentAt.IsZero() {
			_, err = r.s.MarkPushSent(t.Context(), stagingRepo, s.ID, s.Pushes[len(s.Pushes)-1].N)
		}
		if err != nil {
			t.Error(err)
		}
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict != "" || !s.EndedAt.IsZero() || len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("staging = %+v; want it in flight with the other pod's send of its push: %s", s, r.logs.String())
	}
}
