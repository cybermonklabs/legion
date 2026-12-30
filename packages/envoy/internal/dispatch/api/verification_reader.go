package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// VerificationReader reads the records verification.Decide decides from. It reads the checks through
// the merge gate's own read at the head, with no carry of a manual check's pass, and makes no
// GitHub read and no conflict worker read.
type VerificationReader struct {
	gate *GateReader
}

// NewVerificationReader reads through deps.
func NewVerificationReader(deps core.Deps) *VerificationReader {
	return &VerificationReader{gate: NewGateReader(deps, nil)}
}

// LegionPR reports whether pr is a Legion pull request of the issue (workflowstore.IsLegionPR).
func (v *VerificationReader) LegionPR(ctx context.Context, issueKey string, pr verification.PR) (bool, error) {
	return workflowstore.IsLegionPR(ctx, v.gate.s.Deps.Store.Pool, issueKey, pr.Repo, pr.Number, pr.HeadRef)
}

// DesignGateOpen applies the merge bot's design gate rule (mergebot.DesignGateOpen) to the stored
// publication.
func (v *VerificationReader) DesignGateOpen(ctx context.Context, issueKey string) (bool, error) {
	open, published, openPresent, err := mergebotstore.New(v.gate.s.Deps.Store.Pool).DesignGate(ctx, issueKey)
	if err != nil {
		return false, err
	}
	return mergebot.DesignGateOpen(open, published, openPresent), nil
}

// Checks answers the issue's before-merge checks that apply to pr, each passing where the merge
// gate reads a standing pass at pr.Head.
func (v *VerificationReader) Checks(ctx context.Context, issueKey string, pr verification.PR) ([]verification.Check, error) {
	body, gate, err := v.gate.checksAt(ctx, issueKey, pr.Head, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	head, err := v.gate.headChecksOf(ctx, issueKey, pr.Head, pr.Repo, pr.Number, body.Checks, gate.Heads)
	if err != nil {
		return nil, err
	}
	results, _ := gateResultsOf(body.Checks, head.applicable, head.known, gate.CiOKAbsent)
	checks := []verification.Check{}
	for _, block := range body.Checks {
		if block.When != docs.CheckWhenBeforeMerge || !slices.Contains(head.applicable, block.BlockID) {
			continue
		}
		check := verification.Check{ID: block.BlockID, Pass: !slices.Contains(results.Failing, block.BlockID),
			State: string(block.PassStands.Answer), Reason: string(block.PassStands.Reason)}
		if !head.known {
			check.Reason = "the stored open head is " + orNoHead(head.row.HeadSHA)
		}
		if check.Pass {
			check.Results = standingResults(block)
		}
		checks = append(checks, check)
	}
	return checks, nil
}

func orNoHead(sha string) string {
	if sha == "" {
		return "not known"
	}
	return sha
}

func standingResults(block displaymodel.CheckBlock) []verification.CheckResult {
	var standing []verification.CheckResult
	for _, id := range block.PassStands.Results {
		index := slices.IndexFunc(block.Results, func(result displaymodel.CheckResult) bool { return result.ID == id })
		if index < 0 {
			continue
		}
		result := block.Results[index]
		item := verification.CheckResult{ID: result.ID, Commit: result.CommitSHA, Detail: string(result.Verdict)}
		switch {
		case strings.HasPrefix(result.ID, core.CiResultIDPrefix):
			item.Source = "ci job " + block.CICheck
			if block.CI != nil {
				item.Detail = strings.TrimSpace(fmt.Sprintf("%s run %v %s", item.Detail, block.CI.Run, block.CI.URL))
			}
		case result.Session != "":
			item.Source = "session " + result.Session + " (" + result.Role + ")"
		default:
			item.Source = result.Actor.Kind + " " + result.Actor.ID
		}
		if result.CarriedFrom != nil {
			item.CarriedFrom = *result.CarriedFrom
		}
		standing = append(standing, item)
	}
	return standing
}

// Plan answers the issue's newest plan.
func (v *VerificationReader) Plan(ctx context.Context, issueKey string) (*workflowstore.Plan, error) {
	return workflowstore.NewestPlan(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// TaskEvidence answers the merge gate's decision on a task-form plan's evidence for pr at pr.Head,
// where a report at another commit carries nothing.
func (v *VerificationReader) TaskEvidence(ctx context.Context, issueKey string, pr verification.PR) (verification.TaskEvidence, error) {
	snapshot, err := v.gate.s.readIssueWorkflow(ctx, issueKey)
	if err != nil {
		return verification.TaskEvidence{}, err
	}
	if snapshot.TaskWorkflow == nil {
		return verification.TaskEvidence{}, fmt.Errorf("read the task workflow of %s: the issue holds none", issueKey)
	}
	evidence, err := snapshot.TaskWorkflow.MergeEvidence(ctx, headOnlyReads{}, pr.Head, pr.Repo, "", pr.Number)
	if err != nil {
		return verification.TaskEvidence{}, err
	}
	return verification.TaskEvidence{Accepted: evidence.Accepted, Reports: evidence.Basis.Reports, Missing: evidence.Missing}, nil
}

type headOnlyReads struct{}

func (headOnlyReads) Carries(context.Context, string, string) (bool, error) {
	return false, nil
}

func (headOnlyReads) JoinedContains(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (headOnlyReads) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

// Steps answers the issue's step records.
func (v *VerificationReader) Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error) {
	return workflowstore.IssueSteps(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// Attestations answers the issue's attestation records.
func (v *VerificationReader) Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error) {
	return workflowstore.IssueAttestations(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// Acceptance answers the newest acceptance of the kind pr requires, by its stored head branch.
func (v *VerificationReader) Acceptance(ctx context.Context, issueKey string, pr verification.PR) (workflowstore.Step, bool, error) {
	return workflowstore.AcceptanceForPR(ctx, v.gate.s.Deps.Store.Pool, issueKey, pr.Repo, pr.Number, pr.HeadRef)
}
