package api

import (
	"context"
	"slices"
	"time"
)

type issuesTestOptions struct {
	newIssueLabel            string
	newIssueSession          string
	controllerHolders        func(context.Context) (map[string]struct{}, error)
	controllerFeedHolder     func(context.Context, string) (string, error)
	duplicateBound           time.Duration
	adviceBound              time.Duration
	issueMapWalkLimit        int
	claimWalkStatement       string
	claimWalkBound           time.Duration
	afterIssueLoad           func(ctx context.Context, key string)
	issueCreateScope         bool
	outageIssueProjects      []string
	parentStatusRuleProjects []string
}

func issuesTestInput(options issuesTestOptions) IssuesDepsInput {
	return IssuesDepsInput{
		NewIssueLabel:        options.newIssueLabel,
		NewIssueSession:      options.newIssueSession,
		ControllerHolders:    options.controllerHolders,
		ControllerFeedHolder: options.controllerFeedHolder,
		IssueCreateScope:     options.issueCreateScope,
		OutageIssueProjects:  options.outageIssueProjects,
		ParentStatusRule:     ParentStatusRule{projects: slices.Sorted(slices.Values(options.parentStatusRuleProjects))},
	}
}

func issuesTestServed(options issuesTestOptions, served *server) {
	served.duplicateBound = options.duplicateBound
	served.deps.AdviceBound = options.adviceBound
}

func issuesTestIssueMapLimit(options issuesTestOptions, served *server) {
	if options.issueMapWalkLimit > 0 {
		served.issueMapWalkLimit = options.issueMapWalkLimit
	}
}

func issuesTestClaimWalk(options issuesTestOptions, served *server) {
	served.claimWalkStatement = options.claimWalkStatement
	served.claimWalkBound = options.claimWalkBound
}

func issuesTestIssueLoad(options issuesTestOptions, served *server) {
	served.afterIssueLoad = options.afterIssueLoad
}
