package mergebot_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

// A staging pushes under the prefix of the tester that started it: its first push at n = 1, and a
// restart or a retry at the next n under the same prefix. The store refuses a push of the staging
// under another tester's prefix.
func TestMergeBotStagingPushesUnderItsTestersPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tester, prefix, other string }{
		{mergebot.TesterGitHub, "automation/merge-bot/", "automation/merge-bot-build/"},
		{mergebot.TesterBuild, "automation/merge-bot-build/", "automation/merge-bot/"},
	} {
		t.Run(tc.tester, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			gate := &stagingStop{at: "after_record_build"}
			built := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: &stoppingStagingStore{StagingStore: r.s, stop: gate}, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log, Rules: r.b.Rules}
			r.evaluate(t, built)
			mergebot.StagingStepForTest(t.Context(), built, stagingRepo)
			s := r.first(t)
			if s.SHA == "" || len(s.Pushes) != 0 {
				t.Fatalf("staging after its build = %+v, want a built staging with no push", s)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tester=$3 where repo=$1 and id=$2`, stagingRepo, s.ID, tc.tester); err != nil {
				t.Fatal(err)
			}
			for n, reason := range []string{mergebot.PushFirst, mergebot.PushRunsAgain} {
				s = r.first(t)
				if s.Tester != tc.tester {
					t.Fatalf("staging's tester = %q, want %q", s.Tester, tc.tester)
				}
				if ok, err := mergebot.IntendStagingPushForTest(t.Context(), r.b, s, n, 0, reason); err != nil || !ok {
					t.Fatalf("push %d of the staging = %t, %v", n+1, ok, err)
				}
			}
			s = r.first(t)
			if len(s.Pushes) != 2 {
				t.Fatalf("pushes = %+v, want 2", s.Pushes)
			}
			for i, push := range s.Pushes {
				if want := tc.prefix + s.ID.String() + "/" + strconv.Itoa(i+1); push.N != i+1 || push.Ref != want {
					t.Fatalf("push %d = %d %q, want %d %q", i+1, push.N, push.Ref, i+1, want)
				}
			}
			other := mergebot.StagingPush{N: 3, Ref: tc.other + s.ID.String() + "/3", Reason: mergebot.PushOutsideCancel}
			if ok, err := r.s.IntendPush(t.Context(), stagingRepo, s.ID, 2, 0, other); ok || err == nil || !strings.Contains(err.Error(), "another number or ref") {
				t.Fatalf("a push under %s = %t, %v; want the store's refusal", tc.other, ok, err)
			}
		})
	}
}

// The bot set to start each staging with the build-service tester records its first push under that
// tester's prefix, and the worker gets that ref with the staging commit.
func TestMergeBotStagingConfiguredBuildTesterSendsUnderItsPrefix(t *testing.T) {
	requireDatabaseInCI(t)
	r, _, _, _ := testerBuildStaging(t)
	r.step(t)
	s := r.first(t)
	want := "automation/merge-bot-build/" + s.ID.String() + "/1"
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	if s.Tester != mergebot.TesterBuild || len(s.Pushes) != 1 || s.Pushes[0].Ref != want ||
		len(r.builder.sent) != 1 || r.builder.sent[0].Ref != want || r.builder.sent[0].ExpectSHA != s.SHA {
		t.Fatalf("staging %+v, sent %+v; want one push of %s to %s", s, r.builder.sent, s.SHA, want)
	}
}
