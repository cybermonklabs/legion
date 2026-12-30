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

// VerificationReader reads the records verification.Decide decides from. It reads the checks with
// the merge gate's own rules at the head, with no carry of a manual check's pass, reads the task
// workflow as the merge gate reads it, and makes no conflict worker read and no write.
type VerificationReader struct {
	gate *GateReader
}

// NewVerificationReader reads through deps.
func NewVerificationReader(deps core.Deps) *VerificationReader {
	return &VerificationReader{gate: NewGateReader(deps, nil)}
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
// gate's rules read a standing pass at pr.Head. The stored head row, open or merged, places pr,
// with no merge bot claim filter: the issue that the row or a link names owns pr here. CI is read
// at pr.Head alone, so no order of the issue's merges holds it. A failed read of a check's
// evidence, which leaves the gate's results unread, answers an error.
func (v *VerificationReader) Checks(ctx context.Context, issueKey string, pr verification.PR) ([]verification.Check, error) {
	body, gate, err := v.gate.verificationChecksAt(ctx, issueKey, pr.Head, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	row, err := v.gate.storedGateHead(ctx, issueKey, pr.Repo, pr.Number, nil)
	if err != nil {
		return nil, err
	}
	head := headChecksAt(row, pr.Head, true, body.Checks)
	results, unread := gateResultsOf(body.Checks, head.applicable, head.known, gate.CiOKAbsent)
	if len(unread) > 0 {
		return nil, fmt.Errorf("read check %s of %s at %s: %s", unread[0].Check, issueKey, pr.Head, unread[0].Cause())
	}
	checks := []verification.Check{}
	for _, block := range body.Checks {
		if block.When != docs.CheckWhenBeforeMerge || !slices.Contains(head.applicable, block.BlockID) {
			continue
		}
		check := verification.Check{ID: block.BlockID, Pass: !slices.Contains(results.Failing, block.BlockID),
			State: string(block.PassStands.Answer), Reason: string(block.PassStands.Reason)}
		if !head.known {
			check.Reason = "the stored head is " + orNoHead(head.row.HeadSHA)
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

// standingResults names each result a check's pass stands on. A CI result names its own runs, its
// id, the repository of the commit it read and its App; the check's CI answer gives its URL only
// where that answer is this result.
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
			item.Source = ciResultSource(block, result)
			if block.CI != nil && block.CI.Result == result.ID && block.CI.URL != "" {
				item.Detail += " " + block.CI.URL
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

func ciResultSource(block displaymodel.CheckBlock, result displaymodel.CheckResult) string {
	source := "ci job " + block.CICheck + ": run " + result.Run + " (" + result.ID + ")"
	repo := ""
	if result.CommitRepo != nil {
		repo = *result.CommitRepo
	} else if block.CI != nil && block.CI.Result == result.ID {
		repo = block.CI.Repo
	}
	if repo != "" {
		source += " in " + repo
	}
	if result.Actor.ID != "" {
		source += ", App " + result.Actor.ID
	}
	return source
}

// Plan answers the issue's newest plan.
func (v *VerificationReader) Plan(ctx context.Context, issueKey string) (*workflowstore.Plan, error) {
	return workflowstore.NewestPlan(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// Steps answers the issue's step records.
func (v *VerificationReader) Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error) {
	return workflowstore.IssueSteps(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// Attestations answers the issue's attestation records.
func (v *VerificationReader) Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error) {
	return workflowstore.IssueAttestations(ctx, v.gate.s.Deps.Store.Pool, issueKey)
}

// TaskWorkflow answers the issue's task workflow from the snapshot the merge gate reads
// (readIssueWorkflow).
func (v *VerificationReader) TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error) {
	snapshot, err := v.gate.s.readIssueWorkflow(ctx, issueKey)
	return snapshot.TaskWorkflow, err
}
