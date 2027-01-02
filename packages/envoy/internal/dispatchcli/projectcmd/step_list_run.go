package projectcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

type stepRow struct {
	task legion.StepTask
	raw  json.RawMessage
}

func runStepList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	issue, _ := x.Command().Flags().GetString("issue")
	ref, err := readsIssueRef(x, issue)
	if err != nil {
		return err
	}
	all, err := projectWantsAll(x)
	if err != nil {
		return err
	}
	page, err := projectPageQuery(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		inputs := []readsInput{{"issue", readsIssueName(ref)}}
		for _, arg := range projectGivenArgs(x, "limit", "offset", "all") {
			inputs = append(inputs, readsInput{arg.name, arg.value})
		}
		return readsDryRun(x, inputs...)
	}
	key, err := readsIssueKey(ctx, x, ref)
	if err != nil {
		return err
	}
	path := map[string]string{"key": key}
	var rows []stepRow
	total, next := 0, ""
	if all {
		read := func(ctx context.Context, limit, offset int) (wholelist.Page[stepRow], error) {
			got, items, err := readStepTasks(ctx, x, path, dispatchwire.PageQuery{Limit: limit, Offset: offset})
			return wholelist.Page[stepRow]{Items: items, Total: got.Total}, err
		}
		rows, err = wholelist.Read(ctx, read, func(row stepRow) string { return row.task.Task }, wholelist.Moved("/api/v2/issues/"+key+"/step-tasks"))
		total = len(rows)
	} else {
		var answer legion.StepTasks[json.RawMessage]
		answer, rows, err = readStepTasks(ctx, x, path, page)
		if answer.Total != nil {
			total = *answer.Total
		}
		next = projectNextPage(answer.Offset, len(rows), total)
	}
	if err != nil {
		return err
	}
	out := struct {
		Issue string            `json:"issue"`
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}{Issue: key, Items: make([]json.RawMessage, 0, len(rows)), Total: total}
	tasks := make([]legion.StepTask, 0, len(rows))
	for _, row := range rows {
		out.Items = append(out.Items, row.raw)
		tasks = append(tasks, row.task)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, body, formatSteps(key, tasks, next))
}

func readStepTasks(ctx context.Context, x dispatchcli.Exec, path map[string]string, page dispatchwire.PageQuery) (legion.StepTasks[json.RawMessage], []stepRow, error) {
	var answer legion.StepTasks[json.RawMessage]
	if _, err := x.Step(ctx, "list-step-task", dispatchcli.StepInput{Path: path, Query: legion.StepTasksQuery{PageQuery: page}.Values()}, &answer); err != nil {
		return answer, nil, err
	}
	rows := make([]stepRow, 0, len(answer.Items))
	for _, item := range answer.Items {
		row := stepRow{raw: item}
		if err := json.Unmarshal(item, &row.task); err != nil {
			return answer, nil, invalidAnswer("the step list")
		}
		rows = append(rows, row)
	}
	return answer, rows, nil
}

func formatSteps(key string, tasks []legion.StepTask, next string) string {
	var records []legion.StepRun
	var lines []string
	for _, task := range tasks {
		records = append(records, task.Steps...)
		if len(task.Planned) > 0 {
			lines = append(lines, stepTaskLine(task))
		}
		for _, record := range task.Steps {
			lines = append(lines, stepLine(record))
		}
	}
	out := []string{fmt.Sprintf("%s: %d steps in %d tasks", key, len(records), len(tasks))}
	out = append(out, stepVariantLines(records)...)
	out = append(out, lines...)
	return strings.Join(out, "\n") + next + "\n"
}

func stepTaskLine(task legion.StepTask) string {
	needed := "-"
	if task.Needs != nil {
		needed = "[" + strings.Join(*task.Needs, ",") + "]"
	}
	states := make([]string, 0, len(task.Planned))
	for _, step := range task.Planned {
		states = append(states, fmt.Sprintf("%d %s %s", step.Step, step.Name, step.State))
	}
	return fmt.Sprintf("task %s needs %s: %s", task.Task, needed, strings.Join(states, ", "))
}

func stepVariantLines(records []legion.StepRun) []string {
	if len(records) == 0 {
		return nil
	}
	newest := records[0].Generation
	for _, record := range records {
		newest = max(newest, record.Generation)
	}
	for _, record := range records {
		if record.Generation == newest && record.Experiment != nil && record.Variant != nil {
			return []string{fmt.Sprintf("Experiment %s: variant %s.", *record.Experiment, *record.Variant)}
		}
	}
	return nil
}

func orDash(value *string) string {
	if value == nil || *value == "" {
		return "-"
	}
	return *value
}

func stepLine(record legion.StepRun) string {
	words := []string{
		orDash(record.Task), strconv.Itoa(record.Step), record.Kind, orDash(record.Role), orDash(record.Type),
		"attempt", strconv.Itoa(record.Attempt), orDash(record.Agent), orDash(record.Model), orDash(record.StartedAt),
	}
	if record.EndedAt == nil {
		words = append(words, "running", "running")
	} else {
		words = append(words, *record.EndedAt, orDash(record.Result))
	}
	words = append(words, "set", orDash(record.SetModel), "answered", stepAnswered(record))
	if record.Profile != nil && *record.Profile != "" {
		words = append(words, "profile", *record.Profile)
	}
	if record.Repo != nil && *record.Repo != "" && record.PullRequest != nil {
		words = append(words, "pr", fmt.Sprintf("%s#%d", *record.Repo, *record.PullRequest))
	}
	start, end := orDash(record.StartCommit), orDash(record.EndCommit)
	if start != "-" || end != "-" {
		words = append(words, "at", stepCommit(record.StartCommit)+".."+stepCommit(record.EndCommit))
	}
	if record.FixCheck != nil && *record.FixCheck != "" {
		check := *record.FixCheck
		quoted := stepQuotedCheck(check)
		if strings.ContainsFunc(check, readsJSSpace) || quoted != `"`+check+`"` {
			check = quoted
		}
		words = append(words, "fix of", check)
	}
	return strings.Join(words, " ")
}

func stepCommit(commit *string) string {
	if commit == nil || *commit == "" {
		return "-"
	}
	return readsFirstUnits(*commit, 10)
}

func stepAnswered(record legion.StepRun) string {
	if record.EndedAt == nil {
		return "running"
	}
	if record.Answers == nil {
		return "unknown"
	}
	answers := *record.Answers
	if len(answers) == 0 {
		return "none"
	}
	var calls int64
	for _, answer := range answers {
		calls += answer.Calls
	}
	parts := make([]string, 0, len(answers))
	for _, answer := range answers {
		share := "NaN"
		if calls != 0 {
			share = strconv.FormatFloat(math.Floor(float64(100*answer.Calls)/float64(calls)+0.5), 'f', -1, 64)
		}
		parts = append(parts, fmt.Sprintf("%s=%d(%s%%)", answer.Model, answer.Calls, share))
	}
	return strings.Join(parts, ",")
}

func stepQuotedCheck(check string) string {
	var b strings.Builder
	for _, r := range readsPrintableJSON(readsJSString(check)) {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r) || r == 0x2800 {
			b.WriteString(readsUnitEscape(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
