package issuecmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func closedIssueGuard(ctx context.Context, x dispatchcli.Exec, in dispatchcli.StepInput) error {
	change, ok := in.Body.(issues.StateInput)
	if !ok || change.State != "done" {
		return nil
	}
	key := in.Path["key"]
	var read issues.UpdateBasis
	if _, err := x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: issues.IssueReadV2Query{Exclude: []string{"artifacts"}}.Values()}, &read); err != nil {
		return err
	}
	if read.ClosedAt == nil {
		return nil
	}
	return closedRefusal(key, *read.ClosedAt)
}

func closedRefusal(key, closedAt string) error {
	return clikit.Failure(clikit.Problem{
		Code: "ISSUE_CLOSED", Status: 409, Applied: clikit.AppliedNo,
		Detail: fmt.Sprintf("issue is closed; %s closed at %s, so the close and its reason were not sent", key, closedAt),
	})
}

func endedClose(ctx context.Context, x dispatchcli.Exec, key string, a updateArgs) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "Could not create the request_id of the close.", Applied: clikit.AppliedNo})
	}
	var record issues.CloseRecord
	answer, err := x.Step(ctx, "close-issue", dispatchcli.StepInput{
		Path: map[string]string{"key": key},
		Body: issues.CloseInput{RequestID: id.String(), ExpectedRevision: *a.expectedSequence, Reason: *a.reason},
	}, &record)
	if err != nil {
		var remote *dispatchclient.Error
		if errors.As(err, &remote) && remote.Outcome == dispatchclient.Unknown {
			return withClause(err, fmt.Sprintf("the close of %s may already have taken effect. Read the issue: if it is not closed, run the command again, which sends a new request_id", key))
		}
		return withClause(err, key+" was not closed")
	}
	told := "was already closed, so this close changed nothing"
	switch {
	case record.Outcome == "closed" && record.Reason != "":
		told = "closed as cancelled: Dispatch recorded the reason on the cancelled close, recorded no pass, and kept the check results"
	case record.Outcome == "closed":
		told = "closed as verified: nothing blocked a verified close, so Dispatch recorded a verified close and kept the reason on the close request"
	}
	return x.Print(clikit.Resource, answer.Body, fmt.Sprintf("%s %s (request %s, revision %d).", key, told, record.RequestID, record.Revision))
}
