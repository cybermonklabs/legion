package resultcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/results"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/issueref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

const retractRule = "Pass retract with the id of a result recorded before, and reason with why that result is wrong, to retract it."

const carryReasonRule = "One nonblank line of at most 300 characters."

type recordArgs struct {
	Issue           *string  `json:"issue,omitempty"`
	Project         *string  `json:"project,omitempty"`
	Check           *string  `json:"check,omitempty"`
	Role            *string  `json:"role,omitempty"`
	Verdict         *string  `json:"verdict,omitempty"`
	Commit          *string  `json:"commit,omitempty"`
	CarriedFrom     *string  `json:"carried_from,omitempty"`
	Surface         *string  `json:"surface,omitempty"`
	Run             *string  `json:"run,omitempty"`
	Observed        *string  `json:"observed,omitempty"`
	NegativeControl *string  `json:"negative_control,omitempty"`
	Failed          *int     `json:"failed,omitempty"`
	Skipped         *int     `json:"skipped,omitempty"`
	Excluded        *int     `json:"excluded,omitempty"`
	Screenshots     []string `json:"screenshots,omitzero"`
	RequestID       *string  `json:"request_id,omitempty"`
	Ran             *bool    `json:"ran,omitempty"`
	Reason          *string  `json:"reason,omitempty"`
}

func (a recordArgs) given() map[string]bool {
	return map[string]bool{
		"issue": a.Issue != nil, "project": a.Project != nil, "check": a.Check != nil, "role": a.Role != nil,
		"verdict": a.Verdict != nil, "commit": a.Commit != nil, "carried_from": a.CarriedFrom != nil,
		"surface": a.Surface != nil, "run": a.Run != nil, "observed": a.Observed != nil,
		"negative_control": a.NegativeControl != nil, "failed": a.Failed != nil, "skipped": a.Skipped != nil,
		"excluded": a.Excluded != nil, "screenshots": a.Screenshots != nil, "request_id": a.RequestID != nil,
		"ran": a.Ran != nil, "reason": a.Reason != nil,
	}
}

func readRecordArgs(x dispatchcli.Exec) (recordArgs, error) {
	flags := x.Command().Flags()
	text := func(name string) *string {
		if flag := flags.Lookup(name); flag != nil && flag.Changed {
			value := flag.Value.String()
			return &value
		}
		return nil
	}
	number := func(name string) *int {
		if flag := flags.Lookup(name); flag != nil && flag.Changed {
			value, _ := flags.GetInt(name)
			return &value
		}
		return nil
	}
	freeText := func(name string) (*string, error) {
		inline, file := text(name), text(name+"-file")
		if inline == nil && file == nil {
			return nil, nil
		}
		value, err := x.ReadText(name, deref(inline), deref(file))
		return &value, err
	}
	a := recordArgs{
		Issue: text("issue"), Project: text("project"), Check: text("check"), Role: text("role"),
		Verdict: text("verdict"), Commit: text("commit"), CarriedFrom: text("carried-from"),
		Surface: text("surface"), Run: text("run"), Failed: number("failed"), Skipped: number("skipped"),
		Excluded: number("excluded"), RequestID: text("request-id"),
	}
	if flag := flags.Lookup("ran"); flag != nil && flag.Changed {
		ran, _ := flags.GetBool("ran")
		a.Ran = &ran
	}
	if flag := flags.Lookup("screenshot"); flag != nil && flag.Changed {
		a.Screenshots, _ = flags.GetStringArray("screenshot")
	} else if cleared, _ := flags.GetBool("clear-screenshots"); cleared {
		a.Screenshots = []string{}
	}
	var err error
	if a.Observed, err = freeText("observed"); err != nil {
		return a, err
	}
	if a.NegativeControl, err = freeText("negative-control"); err != nil {
		return a, err
	}
	if a.Reason, err = freeText("reason"); err != nil {
		return a, err
	}
	return a, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func typeProblems(a recordArgs) []string {
	var problems []string
	if a.Role != nil && utf8.RuneCountInString(*a.Role) > 32 {
		problems = append(problems, "role: Too big: expected string to have <=32 characters")
	}
	if a.Verdict != nil && !slices.Contains([]string{"pass", "fail", "could_not_run"}, *a.Verdict) {
		problems = append(problems, `verdict: Invalid option: expected one of "pass"|"fail"|"could_not_run"`)
	}
	for _, count := range []struct {
		name  string
		value *int
	}{{"failed", a.Failed}, {"skipped", a.Skipped}, {"excluded", a.Excluded}} {
		if count.value != nil && *count.value < 0 {
			problems = append(problems, count.name+": Too small: expected number to be >=0")
		}
	}
	return problems
}

func present(given map[string]bool, fields ...string) []string {
	var out []string
	for _, field := range fields {
		if given[field] {
			out = append(out, field)
		}
	}
	return out
}

func absent(given map[string]bool, fields ...string) []string {
	var out []string
	for _, field := range fields {
		if !given[field] {
			out = append(out, field)
		}
	}
	return out
}

func recordProblem(a recordArgs) string {
	given := a.given()
	if a.CarriedFrom != nil {
		var refused []string
		for _, field := range []string{"verdict", "run", "surface", "observed", "negative_control", "failed", "skipped", "excluded", "request_id", "ran"} {
			if given[field] {
				refused = append(refused, "--"+strings.ReplaceAll(field, "_", "-"))
			}
		}
		if len(refused) > 0 {
			return "--carried-from cannot be used with " + strings.Join(refused, ", ") + "."
		}
		if a.Reason == nil || strings.TrimSpace(*a.Reason) == "" || strings.ContainsAny(*a.Reason, "\r\n\u0085\u2028\u2029") || utf8.RuneCountInString(*a.Reason) > carryReasonMax {
			return "--carried-from needs --reason. " + carryReasonRule
		}
		missing := absent(given, "issue", "check", "commit")
		if len(missing) == 0 {
			return ""
		}
		for i, field := range missing {
			missing[i] = "--" + field
		}
		return "--carried-from needs " + strings.Join(missing, ", ") + "."
	}
	switch {
	case a.Verdict != nil && *a.Verdict == "could_not_run":
		return "verdict could_not_run goes with project alone: a role's result of a check of a Verification document is pass or fail."
	case a.Ran != nil && !*a.Ran && a.Verdict != nil && *a.Verdict == "pass":
		return "ran false records an attempt that did not run, which proves nothing: its verdict is fail."
	case a.Reason != nil:
		return "Use --reason with --retract or --carried-from. Otherwise omit --reason."
	}
	if missing := absent(given, "issue", "check", "verdict", "commit"); len(missing) > 0 {
		return "recording a result needs " + strings.Join(missing, ", ") + ". " + retractRule
	}
	return ""
}

func printParsed(x dispatchcli.Exec, args any) error {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(args); err != nil {
		return err
	}
	text, err := jsonText(out.Bytes())
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, bytes.TrimSpace(out.Bytes()), text+"\n")
}

func runResultRecord(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	a, err := readRecordArgs(x)
	if err != nil {
		return err
	}
	if problems := typeProblems(a); len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	if a.Project != nil {
		return runProjectResult(ctx, x, a)
	}
	if problem := recordProblem(a); problem != "" {
		return clikit.Usage(problem)
	}
	issue := *a.Issue
	warnRole := func() {
		if a.Role != nil {
			x.Warn("dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on " + issue + ". Record results without --role.")
		}
	}
	if x.DryRun() {
		warnRole()
		return printParsed(x, a)
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	key, err := issueref.Key(ctx, x, "resolve-issue", issue)
	if err != nil {
		return err
	}
	path := map[string]string{"key": key}
	unconfirmed := clikit.Failure(clikit.Problem{Detail: "Dispatch did not confirm the requested carry. Read the results with `dispatch result list --issue " + issue + "` before retrying."})
	var recorded results.Recorded
	var answer dispatchclient.Answer
	if a.CarriedFrom != nil {
		body := &results.CarryInput{Actor: actor, Check: *a.Check, Commit: *a.Commit, Screenshots: a.Screenshots, CarriedFrom: *a.CarriedFrom, Reason: *a.Reason}
		answer, err = x.Step(ctx, "create-result-carry", dispatchcli.StepInput{Path: path, Body: body}, &recorded)
	} else {
		body := &results.Input{
			Actor: actor, Check: *a.Check, Commit: *a.Commit, Screenshots: a.Screenshots, Verdict: *a.Verdict,
			Surface: a.Surface, Run: a.Run, Observed: a.Observed, NegativeControl: a.NegativeControl,
			Failed: a.Failed, Skipped: a.Skipped, Excluded: a.Excluded, RequestID: a.RequestID, Ran: a.Ran,
		}
		answer, err = x.Step(ctx, "create-result", dispatchcli.StepInput{Path: path, Body: body}, &recorded)
	}
	if err != nil {
		var failed *dispatchclient.Error
		if a.CarriedFrom != nil && errors.As(err, &failed) && failed.Outcome == dispatchclient.AnswerLost {
			return unconfirmed
		}
		if errors.As(err, &failed) && failed.Problem.Status == http.StatusConflict && failed.Problem.Code == "CHECK_CONTENDED" {
			return withClause(failed, "the check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again")
		}
		return err
	}
	stored := recorded.Result
	if a.CarriedFrom != nil && (stored.CarriedFrom == nil || *stored.CarriedFrom != *a.CarriedFrom) {
		return unconfirmed
	}
	notice := ""
	if recorded.RoleNotice != "" {
		notice = "\n\n" + printableLine(recorded.RoleNotice)
	}
	text := fmt.Sprintf("Recorded %s for check %s of %s at %s, as %s. Result %s.%s\n\nResult line:\n%s\n\n%s",
		printable(stored.Verdict), printable(stored.CheckBlockID), printable(stored.CheckIssueKey), printable(stored.CommitSHA),
		recorderPhrase(stored), printable(stored.ID), notice, printableLine(recorded.Line), bodyNote(issue))
	warnRole()
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body)+"\n")
}

func recorderPhrase(result results.Result) string {
	switch {
	case result.Role != "":
		return printable(result.Role)
	case result.Session == "":
		return actorText(result.Actor) + ", with no role of " + printable(result.IssueKey)
	}
	return "session " + printable(result.Session) + ", with no role of " + printable(result.IssueKey)
}

func bodyNote(issue string) string {
	return "The pull request body holds no result line: its one `Checks:` line names `dispatch result list --issue " + issue + "` and the head, and the role that owns the body writes it at its handoff."
}

func withClause(failed *dispatchclient.Error, clause string) *dispatchclient.Error {
	changed := *failed
	detail := failed.Problem.Detail
	if strings.HasSuffix(detail, ".") || strings.HasSuffix(detail, "!") || strings.HasSuffix(detail, "?") {
		changed.Problem.Detail = detail + " " + strings.ToUpper(clause[:1]) + clause[1:]
	} else {
		changed.Problem.Detail = detail + "; " + clause
	}
	return &changed
}
