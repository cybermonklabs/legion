package mergebot_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
// GitHub's words. The second send is the first one with the _WORKFLOWS token and proxy in place of
// the plain ones. The push is sent and the staging goes on.
//
// It fails where such a refusal leaves the push unsent until the staging stalls, or where the
// second send pushes anything else or through the plain grant's proxy.
func TestMergeBotStagingPushRefusedWithoutWorkflowsGoesAgainWithThem(t *testing.T) {
	r := workflowsRig(t)
	r.tokens.workflowsProxy = &conflicts.Proxy{URL: "http://workflows-proxy.test:3128", CA: "workflows-ca"}
	r.builder.refused = map[string]bool{"test-token": true}
	r.step(t)
	s := r.first(t)
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows"}) {
		t.Fatalf("the push went with tokens %q; want the plain one, then the workflows one: %s", got, r.logs.String())
	}
	r.builder.mu.Lock()
	first, second := r.builder.sent[0], r.builder.sent[1]
	r.builder.mu.Unlock()
	if first.Proxy != nil || second.Proxy != r.tokens.workflowsProxy {
		t.Fatalf("the sends went through proxies %+v, then %+v; want none, then the _WORKFLOWS grant's", first.Proxy, second.Proxy)
	}
	second.Token, second.Proxy = first.Token, first.Proxy
	if second.Repo != first.Repo || second.Base != first.Base || second.Ref != first.Ref || second.ExpectSHA != first.ExpectSHA || !second.Push ||
		!slices.Equal(second.Members, first.Members) {
		t.Fatalf("the second send = %+v; want the first, %+v, with the _WORKFLOWS grant", second, first)
	}
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("staging = %+v; want its one push sent and the staging in flight", s)
	}
	if !warnedOfTheRefusal(r) {
		t.Fatalf("the bot did not warn of GitHub's refusal: %s", r.logs.String())
	}
}

// TestMergeBotStagingPushWhoseWorkflowsSendFailsGoesOn: where the send with the _WORKFLOWS profile
// fails for another reason than a workflows refusal, the bot cannot tell whether GitHub took the
// push. The staging stays in flight with the push unsent and ends no staging as workflows_refused,
// and the next step sends the push again, which GitHub now takes with the _WORKFLOWS profile.
//
// It fails where such a failure ends the staging or records the push as sent, or where the next
// step does not send the push again.
func TestMergeBotStagingPushWhoseWorkflowsSendFailsGoesOn(t *testing.T) {
	r := workflowsRig(t)
	r.builder.refused = map[string]bool{"test-token": true}
	r.builder.failed = map[string]error{"test-token-workflows": errors.New("the conflict worker answered 502")}
	r.step(t)
	s := r.first(t)
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows"}) {
		t.Fatalf("the push went with tokens %q; want the plain one, then the workflows one: %s", got, r.logs.String())
	}
	if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("staging = %+v; want its one push unsent and the staging in flight", s)
	}
	if tellsOf(t, r, s.ID) != 0 {
		t.Fatalf("a failed send told an issue: %s", r.logs.String())
	}
	r.builder.mu.Lock()
	r.builder.failed = nil
	r.builder.mu.Unlock()
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("staging = %+v; want the next step to send the push and the staging in flight: %s", s, r.logs.String())
	}
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows", "test-token", "test-token-workflows"}) {
		t.Fatalf("the push went with tokens %q; want the failed pair, then the pair GitHub took", got)
	}
}

func ageUnsentStaging(t *testing.T, r *stagingRig, staging uuid.UUID) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where id=$1`, staging); err != nil {
		t.Fatal(err)
	}
}

func unsentWorkflowsStaging(t *testing.T, r *stagingRig) mergebot.Staging {
	t.Helper()
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, refSuffix: "/1", err: conflicts.ErrUnanswered}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("expected an unsent staging push, got %+v", s)
	}
	r.b.Builder = r.builder
	return s
}

// TestMergeBotStagingPushWhoseWorkflowsSendFailsPastItsBudgetWaitsOutTheCooldown: a push can still
// be unsent when its 30-minute send budget ends, as after a worker outage. Where GitHub then refuses
// it without the workflows permission and the send with the _WORKFLOWS profile fails for another
// reason, the staging ends workflows_refused, not stalled. Its end tells no issue, and its reason
// says first that the push was not sent within its budget, with the failed send, and then GitHub's
// refusal. Its members wait out the infrastructure cooldown.
//
// It fails where the staging ends stalled, tells an issue, reads as GitHub's refusal alone, or
// leaves no cooldown.
func TestMergeBotStagingPushWhoseWorkflowsSendFailsPastItsBudgetWaitsOutTheCooldown(t *testing.T) {
	r := workflowsRig(t)
	pending := unsentWorkflowsStaging(t, r)
	ageUnsentStaging(t, r, pending.ID)
	r.builder.refused = map[string]bool{"test-token": true}
	r.builder.failed = map[string]error{"test-token-workflows": errors.New("the conflict worker answered 502")}
	r.step(t)
	s := r.first(t)
	if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows"}) {
		t.Fatalf("the push went with tokens %q; want the plain one, then the workflows one: %s", got, r.logs.String())
	}
	if s.Verdict != mergebot.StagingWorkflowsRefused || s.EndedAt.IsZero() || !s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("staging = %+v; want it ended workflows_refused with its push unsent: %s", s, r.logs.String())
	}
	if reason := endReason(t, r, s.ID); !strings.HasPrefix(reason, "workflows push not sent within its 30-minute send budget: the send with the workflows profile failed: the conflict worker answered 502") ||
		!strings.Contains(reason, stagingWorkflowsRefusal) {
		t.Fatalf("the end's reason = %q; want the unsent push and the failed send first, then GitHub's refusal", reason)
	}
	if told := tellsOf(t, r, s.ID); told != 0 {
		t.Fatalf("the end told %d issues; want none", told)
	}
	cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), s.Repo, s.Members)
	if err != nil || len(cooldowns) != len(s.Members) {
		t.Fatalf("cooldowns = %v, %v; want one for each of the %d members", cooldowns, err, len(s.Members))
	}
	for number, cooldown := range cooldowns {
		if !cooldown.Active {
			t.Fatalf("member #%d's cooldown = %+v; want it active", number, cooldown)
		}
	}
}

type unconfirmingStagingWork struct {
	mergebot.StagingBuilder
	token string
}

func (w unconfirmingStagingWork) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	answer, err := w.StagingBuilder.Stage(ctx, req)
	if err == nil && req.Push && req.Token == w.token {
		answer.Pushed = false
	}
	return answer, err
}

// TestMergeBotStagingPushPastItsBudgetEndsOnAnyFailedWorkflowsSend: past the push's send budget,
// after GitHub refused the plain push, the staging ends workflows_refused, tells no issue and says
// why, whatever way the send with the _WORKFLOWS profile fails: an error whose text holds a NUL byte
// and bytes that are not UTF-8, which the database cannot store as they are, or an answer that does
// not confirm the push.
//
// It fails where such a failure leaves the staging in flight or ends it stalled.
func TestMergeBotStagingPushPastItsBudgetEndsOnAnyFailedWorkflowsSend(t *testing.T) {
	for _, row := range []struct {
		name, want string
		fail       func(r *stagingRig)
	}{
		{"an error that is not text", "worker failed", func(r *stagingRig) {
			r.builder.failed = map[string]error{"test-token-workflows": errors.New("worker failed\x00 \xff")}
		}},
		{"an answer that confirms no push", "did not confirm", func(r *stagingRig) {
			r.b.Builder = unconfirmingStagingWork{StagingBuilder: r.builder, token: "test-token-workflows"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := workflowsRig(t)
			pending := unsentWorkflowsStaging(t, r)
			ageUnsentStaging(t, r, pending.ID)
			r.builder.refused = map[string]bool{"test-token": true}
			row.fail(r)
			r.step(t)
			s := r.first(t)
			if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token-workflows"}) {
				t.Fatalf("the push went with tokens %q; want the plain one, then the workflows one: %s", got, r.logs.String())
			}
			if s.Verdict != mergebot.StagingWorkflowsRefused || s.EndedAt.IsZero() || tellsOf(t, r, s.ID) != 0 {
				t.Fatalf("staging = %+v; want it ended workflows_refused with no issue told: %s", s, r.logs.String())
			}
			reason := endReason(t, r, s.ID)
			if !strings.HasPrefix(reason, "workflows push not sent within its 30-minute send budget: ") || !strings.Contains(reason, row.want) ||
				strings.ContainsRune(reason, 0) || !utf8.ValidString(reason) {
				t.Fatalf("the end's reason = %q; want the unsent push and %q, as valid text", reason, row.want)
			}
		})
	}
}

// TestMergeBotStagingPushWhoseWorkflowsGrantTheBrokerDidNotAnswerGoesOn: the broker can fail to
// answer for a grant, as in an outage of the airlock proxy, and the same ask can succeed later. Where
// it does not answer for the _WORKFLOWS grant of a push GitHub refused without the workflows
// permission, or of a push that needs the _WORKFLOWS profile from the start, the push stays unsent,
// the staging stays in flight, and its members wait out no cooldown. The next step that gets the
// grant sends the push with it. Once the push's send budget has ended, such a failure after GitHub's
// refusal ends the staging workflows_refused and tells no issue.
//
// It fails where a broker that did not answer ends the staging within its budget, or where the
// next step does not send the push.
func TestMergeBotStagingPushWhoseWorkflowsGrantTheBrokerDidNotAnswerGoesOn(t *testing.T) {
	outage := &brokertokens.TunnelRefused{Status: http.StatusServiceUnavailable}
	t.Run("after GitHub's refusal", func(t *testing.T) {
		r := workflowsRig(t)
		r.builder.refused = map[string]bool{"test-token": true}
		r.tokens.workflowsErr = outage
		r.step(t)
		s := r.first(t)
		if got := sentTokens(r); !slices.Equal(got, []string{"test-token"}) {
			t.Fatalf("the push went with tokens %q; want the plain one alone: %s", got, r.logs.String())
		}
		if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || s.Verdict != "" || !s.EndedAt.IsZero() {
			t.Fatalf("staging = %+v; want its push unsent and the staging in flight: %s", s, r.logs.String())
		}
		r.tokens.workflowsErr = nil
		r.step(t)
		if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
			t.Fatalf("staging = %+v; want the next step to send the push: %s", s, r.logs.String())
		}
		if got := sentTokens(r); !slices.Equal(got, []string{"test-token", "test-token", "test-token-workflows"}) {
			t.Fatalf("the push went with tokens %q; want the refused plain one twice, then the workflows one", got)
		}
	})
	t.Run("from the start", func(t *testing.T) {
		r := workflowsRig(t)
		unsentWorkflowsStaging(t, r)
		r.g.mainHead = "main-2"
		r.g.workflowsTrees = map[string]string{"base": "workflows-1", "main-2": "workflows-2"}
		r.tokens.workflowsErr = outage
		r.step(t)
		if s := r.first(t); len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || s.Verdict != "" || !s.EndedAt.IsZero() || len(sentTokens(r)) != 0 {
			t.Fatalf("staging = %+v after sends %q; want its push unsent and the staging in flight: %s", s, sentTokens(r), r.logs.String())
		}
		r.tokens.workflowsErr = nil
		r.step(t)
		if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" || !slices.Equal(sentTokens(r), []string{"test-token-workflows"}) {
			t.Fatalf("staging = %+v after sends %q; want the next step to send the push with the workflows token", s, sentTokens(r))
		}
	})
	t.Run("past the send budget", func(t *testing.T) {
		r := workflowsRig(t)
		pending := unsentWorkflowsStaging(t, r)
		ageUnsentStaging(t, r, pending.ID)
		r.builder.refused = map[string]bool{"test-token": true}
		r.tokens.workflowsErr = outage
		r.step(t)
		s := r.first(t)
		if s.Verdict != mergebot.StagingWorkflowsRefused || s.EndedAt.IsZero() || tellsOf(t, r, s.ID) != 0 {
			t.Fatalf("staging = %+v; want it ended workflows_refused with no issue told: %s", s, r.logs.String())
		}
		if reason := endReason(t, r, s.ID); !strings.HasPrefix(reason, "workflows push not sent within its 30-minute send budget: the broker did not answer for the _WORKFLOWS grant") {
			t.Fatalf("the end's reason = %q; want the unsent push and the broker's silence first", reason)
		}
	})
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
// without the workflows permission and the broker refuses the bot the _WORKFLOWS grant, the bot sends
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
		t.Fatalf("the end's reason = %q; want GitHub's refusal and the refused _WORKFLOWS grant in it", reason)
	}
	if told := tellsOf(t, r, s.ID); told != 0 {
		t.Fatalf("the end told %d issues; want none", told)
	}
}

// TestMergeBotStagingPushLosesTheRequiredWorkflowsGrant: a push left unsent can come to need the
// _WORKFLOWS profile, as where main moves past a workflow change before the bot sends it again.
// Where the broker then refuses the _WORKFLOWS grant, the staging ends workflows_refused in that
// step, with the refused grant as its reason, sends nothing and tells no issue.
//
// It fails where the push waits unsent for the staging to stall.
func TestMergeBotStagingPushLosesTheRequiredWorkflowsGrant(t *testing.T) {
	r := workflowsRig(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, refSuffix: "/1", err: errors.New("worker unavailable")}
	r.step(t)
	pending := r.first(t)
	if len(pending.Pushes) != 1 || !pending.Pushes[0].SentAt.IsZero() || pending.Verdict != "" {
		t.Fatalf("expected an unsent staging push, got %+v", pending)
	}
	r.g.mainHead = "main-2"
	r.g.workflowsTrees = map[string]string{"base": "workflows-1", "main-2": "workflows-2"}
	r.tokens.workflowsErr = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE_WORKFLOWS")
	r.b.Builder = r.builder
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingWorkflowsRefused || s.EndedAt.IsZero() || !s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("staging = %+v, want workflows_refused without a send", s)
	}
	if len(sentTokens(r)) != 0 || tellsOf(t, r, s.ID) != 0 || !strings.Contains(endReason(t, r, s.ID), "_WORKFLOWS") {
		t.Fatalf("a missing grant should record its reason without a push or an issue notice: %s", r.logs.String())
	}
}

type stagingWorkflowEndFailure struct {
	mergebot.StagingStore
}

func (stagingWorkflowEndFailure) EndWorkflowsRefusedStaging(context.Context, string, uuid.UUID, mergebot.StagingProgress, string, string) (bool, error) {
	return false, errors.New("cannot store workflow refusal")
}

// TestMergeBotStagingWorkflowRefusalWriteFailureDoesNotBecomeAStall: where the store cannot write a
// workflows_refused end of a staging whose stall time has passed, the bot logs the failure and ends
// nothing in that step, so the stall check does not end it stalled and tell its issues. The next
// step ends it workflows_refused.
//
// It fails where a failed write of the refusal lets the staging end stalled.
func TestMergeBotStagingWorkflowRefusalWriteFailureDoesNotBecomeAStall(t *testing.T) {
	r := workflowsRig(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, refSuffix: "/1", err: conflicts.ErrUnanswered}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("expected an unsent staging push, got %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where id=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.b.Builder = r.builder
	r.builder.refused = map[string]bool{"test-token": true, "test-token-workflows": true}
	r.b.Stagings = stagingWorkflowEndFailure{r.s}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("the workflow-refusal write failed, but staging ended as %q", s.Verdict)
	}
	if !strings.Contains(r.logs.String(), "cannot store workflow refusal") {
		t.Fatalf("the bot did not log the failed verdict write: %s", r.logs.String())
	}
	r.b.Stagings = r.s
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingWorkflowsRefused || s.EndedAt.IsZero() {
		t.Fatalf("the next step did not record the refusal: %+v", s)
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
