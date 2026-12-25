package mergebot

import (
	"context"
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

func (b *Bot) newStagingTester() string {
	if b.NewStagingTester == TesterBuild && b.BuildTester != nil {
		return TesterBuild
	}
	return TesterGitHub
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
