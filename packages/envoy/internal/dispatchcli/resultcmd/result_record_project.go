package resultcmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/results"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const projectRule = "With project, the call records a CI job's result of a check of the spec files. It takes project, check, verdict, commit and observed, and no other argument."

const projectResultBound = 60 * time.Second

func projectProblem(a recordArgs) string {
	given := a.given()
	if others := present(given, "issue", "role", "surface", "run", "negative_control", "failed", "skipped", "excluded", "screenshots", "request_id", "ran", "carried_from", "reason"); len(others) > 0 {
		return projectRule + " This call also carries " + strings.Join(others, ", ") + "."
	}
	if missing := absent(given, "check", "verdict", "commit"); len(missing) > 0 {
		return "a CI job's result needs " + strings.Join(missing, ", ") + ". " + projectRule
	}
	return ""
}

func observedAsKept(observed string) string {
	text := []rune(strings.ReplaceAll(observed, "\x00", "\uFFFD"))
	if len(text) <= contracts.SpecCheckObservedMax {
		return string(text)
	}
	return string(text[:contracts.SpecCheckObservedStart]) + contracts.SpecCheckObservedCutNote + string(text[len(text)-contracts.SpecCheckObservedEnd:])
}

func runProjectResult(ctx context.Context, x dispatchcli.Exec, a recordArgs) error {
	if problem := projectProblem(a); problem != "" {
		return clikit.Usage(problem)
	}
	if x.DryRun() {
		return printParsed(x, a)
	}
	body := &results.ProjectInput{Commit: *a.Commit, Check: *a.Check, Verdict: *a.Verdict}
	if a.Observed != nil {
		kept := observedAsKept(*a.Observed)
		body.Observed = &kept
	}
	ctx, cancel := context.WithTimeout(ctx, projectResultBound)
	defer cancel()
	answer, err := x.Step(ctx, "create-project-result", dispatchcli.StepInput{Path: map[string]string{"key": *a.Project}, Body: body}, nil)
	if err != nil {
		var failed *dispatchclient.Error
		if !errors.As(err, &failed) {
			return err
		}
		switch failed.Outcome {
		case dispatchclient.AnswerLost:
			return printOutcome(x, "landed_without_answer", failed.Problem.Code, false)
		case dispatchclient.Unknown:
			code := failed.Problem.Code
			if code == "" {
				code = "Error"
			}
			return printOutcome(x, "write_outcome_unknown", code, true)
		}
		return err
	}
	text, err := jsonText(answer.Body)
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_ANSWER", Detail: "Dispatch stored the result, but its answer is not JSON: " + err.Error()})
	}
	return x.Print(clikit.Resource, answer.Body, printableJSON(text)+"\n")
}

func printOutcome(x dispatchcli.Exec, member, code string, failed bool) error {
	line, err := json.Marshal(map[string]string{member: code})
	if err != nil {
		return err
	}
	text := string(line)
	if failed {
		text = printableJSON(text)
	}
	if err := x.Print(clikit.Resource, line, text+"\n"); err != nil {
		return err
	}
	if failed {
		return dispatchcli.ExitCode(clikit.Failed)
	}
	return nil
}
