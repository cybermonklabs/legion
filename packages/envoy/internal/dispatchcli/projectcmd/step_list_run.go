package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

type stepTask struct {
	Task    string        `json:"task"`
	Needs   *[]string     `json:"needs"`
	Planned []plannedStep `json:"planned"`
	Steps   []stepRecord  `json:"steps"`
	raw     json.RawMessage
}

func (t *stepTask) UnmarshalJSON(b []byte) error {
	type plain struct {
		Task    string        `json:"task"`
		Needs   *[]string     `json:"needs"`
		Planned []plannedStep `json:"planned"`
		Steps   []stepRecord  `json:"steps"`
	}
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*t = stepTask{Task: p.Task, Needs: p.Needs, Planned: p.Planned, Steps: p.Steps, raw: bytes.Clone(b)}
	return nil
}

type plannedStep struct {
	Step  int    `json:"step"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type stepRecord struct {
	Task        *string       `json:"task"`
	Step        int           `json:"step"`
	Kind        string        `json:"kind"`
	Role        *string       `json:"role"`
	Type        *string       `json:"type"`
	Attempt     int           `json:"attempt"`
	Agent       *string       `json:"agent"`
	Model       *string       `json:"model"`
	StartedAt   *string       `json:"started_at"`
	EndedAt     *string       `json:"ended_at"`
	Result      *string       `json:"result"`
	SetModel    *string       `json:"set_model"`
	Answers     *[]stepAnswer `json:"answers"`
	Profile     *string       `json:"profile"`
	Repo        *string       `json:"repo"`
	PullRequest *int64        `json:"pull_request"`
	StartCommit *string       `json:"start_commit"`
	EndCommit   *string       `json:"end_commit"`
	FixCheck    *string       `json:"fix_check"`
	Generation  int64         `json:"generation"`
	Experiment  *string       `json:"experiment"`
	Variant     *string       `json:"variant"`
}

type stepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

func runStepList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	issue, _ := x.Command().Flags().GetString("issue")
	ref, err := readsIssueRef(x, issue)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return readsDryRun(x, readsInput{"issue", readsIssueName(ref)})
	}
	key, err := readsIssueKey(ctx, x, ref)
	if err != nil {
		return err
	}
	path := map[string]string{"key": key}
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[stepTask], error) {
		q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
		var page wholelist.Page[stepTask]
		_, err := x.Step(ctx, "list-step-task", dispatchcli.StepInput{Path: path, Query: q}, &page)
		return page, err
	}
	tasks, err := wholelist.Read(ctx, read, func(t stepTask) string { return t.Task }, wholelist.Moved("/api/v2/issues/"+key+"/step-tasks"))
	if err != nil {
		return err
	}
	out := struct {
		Issue string            `json:"issue"`
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}{Issue: key, Items: make([]json.RawMessage, 0, len(tasks)), Total: len(tasks)}
	for _, task := range tasks {
		out.Items = append(out.Items, task.raw)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, body, formatSteps(key, tasks))
}

func formatSteps(key string, tasks []stepTask) string {
	var records []stepRecord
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
	return strings.Join(out, "\n") + "\n"
}

func stepTaskLine(task stepTask) string {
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

func stepVariantLines(records []stepRecord) []string {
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

func stepLine(record stepRecord) string {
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

func stepAnswered(record stepRecord) string {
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
