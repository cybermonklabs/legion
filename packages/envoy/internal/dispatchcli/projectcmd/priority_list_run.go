package projectcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/issuetext"
)

const priorityPageSize = 200

func runPriorityList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	projects, _ := x.Command().Flags().GetStringArray("project")
	all, err := projectWantsAll(x)
	if err != nil {
		return err
	}
	page, err := projectPageQuery(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		var named any
		if len(projects) > 0 {
			named = projects
		}
		inputs := []readsInput{{"project", named}}
		for _, arg := range projectGivenArgs(x, "limit", "offset", "all") {
			inputs = append(inputs, readsInput{arg.name, arg.value})
		}
		return readsDryRun(x, inputs...)
	}
	query := issues.PrioritiesQuery{PageQuery: page, Project: projects, Include: []string{"fault_issues"}}
	var answer issues.Priorities[json.RawMessage]
	var body []byte
	if all {
		answer, body, err = readEveryPriority(ctx, x, query)
	} else {
		var read dispatchclient.Answer
		read, err = x.Step(ctx, "list-priority", dispatchcli.StepInput{Query: query.Values()}, &answer)
		body = read.Body
	}
	if err != nil {
		return err
	}
	rows := make([]issues.Priority, 0, len(answer.Items))
	for _, item := range answer.Items {
		var row issues.Priority
		if err := json.Unmarshal(item, &row); err != nil {
			return invalidAnswer("the priority list")
		}
		rows = append(rows, row)
	}
	faulted := slices.Concat(priorityFaultRows(answer.WorkUnderNoPriority), priorityFaultRows(answer.PriorityWorkParked))
	var claimers, movers []*issues.Actor
	for _, issue := range faulted {
		if issue.Claim != nil {
			claimers = append(claimers, &issue.Claim.Actor)
		}
		movers = append(movers, issue.MovedBy)
	}
	var sessions []string
	if holders := issuetext.SessionsOf(claimers...); len(holders) > 0 {
		sessions = append(holders, issuetext.SessionsOf(movers...)...)
	}
	agents := issuetext.LiveAgents(ctx, x, sessions)
	text := formatPriorities(answer, rows, agents)
	if !all {
		text += projectNextPage(answer.Offset, len(answer.Items), answer.Total)
	}
	return x.Print(clikit.List, body, text+"\n")
}

func readEveryPriority(ctx context.Context, x dispatchcli.Exec, query issues.PrioritiesQuery) (issues.Priorities[json.RawMessage], []byte, error) {
	query.PageQuery = dispatchwire.PageQuery{Limit: priorityPageSize}
	var first issues.Priorities[json.RawMessage]
	read, err := x.Step(ctx, "list-priority", dispatchcli.StepInput{Query: query.Values()}, &first)
	if err != nil {
		return first, nil, err
	}
	pages := 1
	for len(first.Items) < first.Total {
		query.Offset = len(first.Items)
		var next issues.Priorities[json.RawMessage]
		if _, err := x.Step(ctx, "list-priority", dispatchcli.StepInput{Query: query.Values()}, &next); err != nil {
			return first, nil, err
		}
		if len(next.Items) == 0 {
			break
		}
		first.Items = append(first.Items, next.Items...)
		pages++
	}
	if pages == 1 {
		return first, read.Body, nil
	}
	body, err := json.Marshal(first)
	return first, body, err
}

func priorityFaultRows(fault issues.PriorityFault) []issues.PriorityIssue {
	if fault.Issues == nil {
		return nil
	}
	return *fault.Issues
}

func invalidAnswer(what string) error {
	return clikit.Failure(clikit.Problem{Code: "INVALID_ANSWER", Applied: clikit.AppliedNo, Detail: fmt.Sprintf("Dispatch returned an answer for %s that this command cannot read.", what)})
}

func formatPriorities(page issues.Priorities[json.RawMessage], rows []issues.Priority, agents *issuetext.Agents) string {
	if page.Empty != nil {
		return *page.Empty
	}
	noun := "priorities"
	if len(rows) == 1 {
		noun = "priority"
	}
	lines := []string{fmt.Sprintf("%d %s.", len(rows), noun)}
	for _, priority := range rows {
		owner := priority.Owner
		if owner == "" {
			owner = "nobody"
		}
		lines = append(lines, fmt.Sprintf("%s · %s · owner %s", priority.ID, priority.Title, owner), "  "+priorityWorkLine(priority.Work))
	}
	unplaced, parked := page.WorkUnderNoPriority, page.PriorityWorkParked
	lines = append(lines, "")
	lines = append(lines, priorityFaultLines("Work under no priority", unplaced, unplaced.ByProject, agents)...)
	lines = append(lines, "")
	lines = append(lines, priorityFaultLines("Priority work in backlog or icebox", parked, parked.ByPriority, agents)...)
	return strings.Join(lines, "\n")
}

func priorityWorkLine(work issues.PriorityWork) string {
	statuses := contracts.IssueStatuses()
	place := func(status string) int {
		if at := slices.Index(statuses, status); at >= 0 {
			return at
		}
		return len(statuses)
	}
	var standing []string
	for status, count := range work.ByStatus {
		if count > 0 {
			standing = append(standing, status)
		}
	}
	slices.SortFunc(standing, func(a, b string) int {
		if d := place(a) - place(b); d != 0 {
			return d
		}
		switch {
		case readsLocaleLess(a, b):
			return -1
		case readsLocaleLess(b, a):
			return 1
		}
		return 0
	})
	open := 0
	var counts []string
	for _, status := range standing {
		open += work.ByStatus[status]
		counts = append(counts, fmt.Sprintf("%s %d", status, work.ByStatus[status]))
	}
	parts := make([]string, 0, 5)
	if open == 0 {
		parts = append(parts, "no open issues")
	} else {
		parts = append(parts, fmt.Sprintf("%d open (%s)", open, strings.Join(counts, ", ")))
	}
	asks := "asks"
	if work.OpenAsks == 1 {
		asks = "ask"
	}
	parts = append(parts, fmt.Sprintf("%d claimed", work.Claimed), fmt.Sprintf("%d open %s", work.OpenAsks, asks),
		fmt.Sprintf("%d closed in the last 7 days", work.ClosedLast7Days))
	if work.NewestEventAt == nil {
		parts = append(parts, "no events")
	} else {
		parts = append(parts, "newest event "+*work.NewestEventAt)
	}
	return strings.Join(parts, " · ")
}

func priorityFaultLines(heading string, fault issues.PriorityFault, counts *map[string]int, agents *issuetext.Agents) []string {
	count, rows := fault.Count, priorityFaultRows(fault)
	if count == 0 {
		return []string{heading + ": none"}
	}
	var by map[string]int
	if counts != nil {
		by = *counts
	}
	names := make([]string, 0, len(by))
	for name := range by {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if d := by[b] - by[a]; d != 0 {
			return d
		}
		switch {
		case readsLocaleLess(a, b):
			return -1
		case readsLocaleLess(b, a):
			return 1
		}
		return 0
	})
	counted := make([]string, 0, len(names))
	for _, name := range names {
		counted = append(counted, fmt.Sprintf("%s %d", name, by[name]))
	}
	head := fmt.Sprintf("%s (%d", heading, count)
	if len(counted) > 0 {
		head += ": " + strings.Join(counted, ", ")
	}
	if len(rows) < count {
		head += fmt.Sprintf("; showing the newest %d", len(rows))
	}
	lines := []string{head + "):"}
	for _, row := range rows {
		lines = append(lines, priorityIssueLine(row, agents))
	}
	return lines
}

func priorityIssueLine(issue issues.PriorityIssue, agents *issuetext.Agents) string {
	var titles map[string]string
	if agents != nil {
		titles = agents.Titles
	}
	line := fmt.Sprintf("- %s [%s] %s · %s", issue.Key, issue.Status, issue.Title, issue.Project)
	if issue.Assignee != nil {
		line += " · " + *issue.Assignee
	}
	if issue.Claim != nil {
		line += " · claimed by " + issuetext.ClaimText(*issue.Claim, agents, issuetext.ClaimOptions{})
	}
	if len(issue.Advances) > 0 {
		advances := make([]string, 0, len(issue.Advances))
		for _, advance := range issue.Advances {
			advances = append(advances, issuetext.AdvanceText(advance))
		}
		line += " · advances " + strings.Join(advances, ", ")
	}
	if issue.MovedAt != nil {
		line += fmt.Sprintf(" · moved to %s %s", issue.Status, *issue.MovedAt)
		if issue.MovedBy != nil {
			line += " by " + issuetext.ActorLabel(*issue.MovedBy, titles)
		}
	}
	return line + " · changed " + issue.ChangedAt
}
