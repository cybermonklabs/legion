package mergebot

import (
	"context"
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

// GroupTester tests the commit of a staging that the bot pushed and moves the staging on from its
// result. The GitHub tester reads the push's run of ci.yaml; its step is the run-reading code of
// tryStagingTransition, which stays in place there. The build-service tester is BuildTester.
type GroupTester interface {
	Kind() string
	step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error)
}

// newStagingTester is the tester of a staging that starts now. A bot set to the build-service
// tester with no build-service tester starts no staging: a staging of that tester never runs on
// GitHub's.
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
		return nil
	}
	if b.BuildTester == nil {
		return missingBuildTester{}
	}
	return b.BuildTester
}

type missingBuildTester struct{}

func (missingBuildTester) Kind() string { return TesterBuild }
func (missingBuildTester) step(context.Context, *Bot, Staging, StagingPush, time.Time, *causeCache) (bool, error) {
	return false, errBuildTesterMissing
}
