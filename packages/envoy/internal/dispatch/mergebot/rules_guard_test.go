package mergebot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// A build tester the configuration cannot build is an error the operator must see, also while the
// rules of the default branch are not read: startStaging checks the tester before the rules.
//
// Fails where the rules guard returns first and hides the missing tester.
func TestMergeBotRefusesAMissingBuildTesterWithTheRulesUnread(t *testing.T) {
	t.Parallel()
	b := &Bot{Modes: Modes{"acme/widgets": ModeStage}, Stagings: &buildStagings{}, NewStagingTester: TesterBuild}
	complete := time.Now()
	StagingEvaluationForTest(b, "acme/widgets", mergewindow.Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base",
		GitHubReadinessCompleteAt: &complete}, mergewindow.Evaluation{})
	if seen := b.latest["acme/widgets"]; !seen.readinessCurrent() || seen.snapshot.Rules.Read {
		t.Fatalf("the evaluation has current readiness %t and rules read %t; want current readiness with the rules unread",
			seen.readinessCurrent(), seen.snapshot.Rules.Read)
	}
	moved, err := b.startStaging(context.Background(), "acme/widgets", &outcomeState{})
	if moved || !errors.Is(err, errBuildTesterMissing) {
		t.Fatalf("startStaging with the rules unread = %v, %v; want no staging and the missing tester's reason", moved, err)
	}
}
