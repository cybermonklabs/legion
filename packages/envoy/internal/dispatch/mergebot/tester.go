package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The testers of a staging. A staging keeps the tester that started it, so a restart of the
// staging tests the same commit under that tester, and a change of tester affects only the next
// staging (spec R3, "The life of a group", step 2).
const (
	TesterGitHub = "github"
	TesterBuild  = "build"
)

// GroupTester tests a staging commit and advances the staging when it has a result.
type GroupTester interface {
	Kind() string
	step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error)
}

func (b *Bot) newStagingTester() (string, error) {
	switch b.NewStagingTester {
	case TesterBuild:
		if b.BuildTester == nil {
			return "", errBuildTesterMissing
		}
		return TesterBuild, nil
	case "", TesterGitHub:
		return TesterGitHub, nil
	}
	return "", fmt.Errorf("dispatch: merge bot: no tester %q", b.NewStagingTester)
}

func (b *Bot) testerOf(s Staging) GroupTester {
	if s.Tester != TesterBuild {
		return githubGroupTester{}
	}
	if b.BuildTester == nil {
		return missingBuildTester{}
	}
	return b.BuildTester
}

type missingBuildTester struct{}

func (missingBuildTester) Kind() string { return TesterBuild }
func (missingBuildTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, _ time.Time, _ *causeCache) (bool, error) {
	events, err := b.buildEvents(ctx, s, push.N)
	if err != nil {
		return false, &testUnreadError{errors.Join(errBuildTesterMissing, err)}
	}
	if read, ok := replayResult(events); ok && read.State == BuildNoResult && read.ServiceFull {
		return b.endFullBuildService(ctx, s, push)
	}
	return false, &testUnreadError{errBuildTesterMissing}
}

type githubGroupTester struct{}

func (githubGroupTester) Kind() string { return TesterGitHub }
