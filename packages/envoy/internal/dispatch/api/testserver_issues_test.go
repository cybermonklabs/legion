package api

import (
	"context"
	"time"
)

type issuesTestOptions struct {
	// newIssueLabel and newIssueSession are the two settings the dashboard's search bar reads
	// before it files a person's typed words as an issue (GET /api/v1/settings/new-issue); both
	// empty is the deployment that configured neither.
	newIssueLabel   string
	newIssueSession string
	// duplicateBound is the near-copy gate's bound (server.duplicateBound); zero keeps
	// production's duplicateGateTimeout. A case that reads the gate's verdict passes
	// nearCopyVerdictBound, so whether the machine met duplicateGateTimeout is not what it measures.
	duplicateBound time.Duration
	// issueMapWalkLimit replaces the issue map's 10,000-descendant bound on this server.
	issueMapWalkLimit int
	// claimWalkStatement is the statement the claim's Legion-managed walk runs
	// (server.claimWalkStatement); empty keeps production's legionManagedStatusSQL. A case that
	// stands in for a walk Postgres refuses, or for one that hangs, passes its own.
	claimWalkStatement string
	// claimWalkBound is the claim's Legion-managed walk's statement_timeout
	// (server.claimWalkBound); zero keeps production's claimWalkTimeout. A case that asserts the
	// walk's answer passes pastTheRun (claimHandler); a case whose walk hangs passes a short bound
	// its stand-in never finishes inside.
	claimWalkBound time.Duration
	// afterIssueLoad is the hold writeIssue runs once it has read the issue it writes under that
	// issue's owner lock (server.afterIssueLoad); nil holds nothing, as every server the
	// deployment builds does.
	afterIssueLoad func(ctx context.Context, key string)
	// issueCreateScope is Deps.IssueCreateScope; false keeps the default create behavior.
	issueCreateScope bool
	// parentStatusRule turns DISPATCH_PARENT_STATUS_RULE on for the server (Deps.ParentStatusRule).
	parentStatusRule bool
}

func issuesTestInput(options issuesTestOptions) IssuesDepsInput {
	return IssuesDepsInput{
		NewIssueLabel:    options.newIssueLabel,
		NewIssueSession:  options.newIssueSession,
		IssueCreateScope: options.issueCreateScope,
		ParentStatusRule: ParentStatusRule{on: options.parentStatusRule},
	}
}

func issuesTestServed(options issuesTestOptions, served *server) {
	served.duplicateBound = options.duplicateBound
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
