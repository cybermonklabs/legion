package projectcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/issuetext"
)

const priorityPageSize = 200

type priorityPage struct {
	Items               []priorityRow `json:"items"`
	Total               int           `json:"total"`
	WorkUnderNoPriority priorityFault `json:"work_under_no_priority"`
	PriorityWorkParked  priorityFault `json:"priority_work_parked"`
	Empty               *string       `json:"empty"`
}

type priorityRow struct {
	ID    string       `json:"id"`
	Title string       `json:"title"`
	Owner string       `json:"owner"`
	Work  priorityWork `json:"work"`
}

type priorityWork struct {
	ByStatus        map[string]int `json:"by_status"`
	Claimed         int            `json:"claimed"`
	OpenAsks        int            `json:"open_asks"`
	ClosedLast7Days int            `json:"closed_last_7_days"`
	NewestEventAt   *string        `json:"newest_event_at"`
}

type priorityFault struct {
	Count      int             `json:"count"`
	ByProject  map[string]int  `json:"by_project"`
	ByPriority map[string]int  `json:"by_priority"`
	Issues     []priorityIssue `json:"issues"`
}

type priorityIssue struct {
	Key       string           `json:"key"`
	Title     string           `json:"title"`
	Project   string           `json:"project"`
	Status    string           `json:"status"`
	Assignee  *string          `json:"assignee"`
	Claim     *issues.Claim    `json:"claim"`
	ChangedAt string           `json:"changed_at"`
	Advances  []issues.Advance `json:"advances"`
	MovedAt   *string          `json:"moved_at"`
	MovedBy   *issues.Actor    `json:"moved_by"`
}

func runPriorityList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	projects, _ := x.Command().Flags().GetStringArray("project")
	if x.DryRun() {
		var named any
		if len(projects) > 0 {
			named = projects
		}
		return readsDryRun(x, readsInput{"project", named})
	}
	page, body, err := readPriorities(ctx, x, projects)
	if err != nil {
		return err
	}
	faulted := slices.Concat(page.WorkUnderNoPriority.Issues, page.PriorityWorkParked.Issues)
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
	return x.Print(clikit.List, body, formatPriorities(page, agents)+"\n")
}

func readPriorities(ctx context.Context, x dispatchcli.Exec, projects []string) (priorityPage, []byte, error) {
	query := func(offset int) url.Values {
		q := url.Values{"include": {"fault_issues"}, "limit": {strconv.Itoa(priorityPageSize)}}
		if len(projects) > 0 {
			q["project"] = slices.Clone(projects)
		}
		if offset > 0 {
			q.Set("offset", strconv.Itoa(offset))
		}
		return q
	}
	var first priorityPage
	answer, err := x.Step(ctx, "list-priority", dispatchcli.StepInput{Query: query(0)}, &first)
	if err != nil {
		return priorityPage{}, nil, err
	}
	bodies := [][]byte{answer.Body}
	for len(first.Items) < first.Total {
		var next priorityPage
		more, err := x.Step(ctx, "list-priority", dispatchcli.StepInput{Query: query(len(first.Items))}, &next)
		if err != nil {
			return priorityPage{}, nil, err
		}
		if len(next.Items) == 0 {
			break
		}
		first.Items = append(first.Items, next.Items...)
		bodies = append(bodies, more.Body)
	}
	body, err := priorityBody(bodies)
	return first, body, err
}

func priorityBody(bodies [][]byte) ([]byte, error) {
	if len(bodies) == 1 {
		return bodies[0], nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(bodies[0], &envelope); err != nil {
		return nil, invalidAnswer("the priority list")
	}
	var items []json.RawMessage
	for _, body := range bodies {
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, invalidAnswer("the priority list")
		}
		items = append(items, page.Items...)
	}
	joined, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	envelope["items"] = joined
	return json.Marshal(envelope)
}

func invalidAnswer(what string) error {
	return clikit.Failure(clikit.Problem{Code: "INVALID_ANSWER", Applied: clikit.AppliedNo, Detail: fmt.Sprintf("Dispatch returned an answer for %s that this command cannot read.", what)})
}

func formatPriorities(page priorityPage, agents *issuetext.Agents) string {
	if page.Empty != nil {
		return *page.Empty
	}
	noun := "priorities"
	if len(page.Items) == 1 {
		noun = "priority"
	}
	lines := []string{fmt.Sprintf("%d %s.", len(page.Items), noun)}
	for _, priority := range page.Items {
		owner := priority.Owner
		if owner == "" {
			owner = "nobody"
		}
		lines = append(lines, fmt.Sprintf("%s · %s · owner %s", priority.ID, priority.Title, owner), "  "+priorityWorkLine(priority.Work))
	}
	unplaced, parked := page.WorkUnderNoPriority, page.PriorityWorkParked
	lines = append(lines, "")
	lines = append(lines, priorityFaultLines("Work under no priority", unplaced.Count, unplaced.Issues, unplaced.ByProject, agents)...)
	lines = append(lines, "")
	lines = append(lines, priorityFaultLines("Priority work in backlog or icebox", parked.Count, parked.Issues, parked.ByPriority, agents)...)
	return strings.Join(lines, "\n")
}

func priorityWorkLine(work priorityWork) string {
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

func priorityFaultLines(heading string, count int, rows []priorityIssue, by map[string]int, agents *issuetext.Agents) []string {
	if count == 0 {
		return []string{heading + ": none"}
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

func priorityIssueLine(issue priorityIssue, agents *issuetext.Agents) string {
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
