package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/issuetext"
)

const leftOutLiveness = "whether a session runs now"

type issueFieldPresence struct {
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	Advances         json.RawMessage `json:"advances"`
	ResolvedRepo     json.RawMessage `json:"resolved_repo"`
	DueDate          json.RawMessage `json:"due_date"`
}

func formatIssueSummary(ctx context.Context, x dispatchcli.Exec, text *strings.Builder, out *issueReadOutput, body []byte, asOf string) {
	issue := out.issueRead
	var claimActor *issues.Actor
	if issue.Claim != nil {
		claimActor = &issue.Claim.Actor
	}
	sessions := issuetext.SessionsOf(claimActor)
	var agents *issuetext.Agents
	if asOf == "" {
		if reach := issue.Reach; reach != nil && reach.RouteHolder != nil && (len(sessions) != 0 || roleRoute(issue.Route) && readValue(reach.RouteStatus) == "live") {
			sessions = append(sessions, *reach.RouteHolder)
		}
		agents = issuetext.LiveAgents(ctx, x, sessions)
	} else if len(sessions) != 0 {
		out.LeftOut = append(out.LeftOut, leftOutLiveness)
		fmt.Fprintf(text, "Left out at %s: %s\n", asOf, strings.Join(out.LeftOut, ", "))
	}

	var present issueFieldPresence
	_ = json.Unmarshal(body, &present)
	fmt.Fprintf(text, "Title: %s\nKey: %s\nLink: %s\nStatus: %s\n", issue.Title, issue.Key, x.Link("/issues/"+url.PathEscape(issue.Key)), issue.Status)
	fmt.Fprintf(text, "Assignee: %s\n", readOr(readValue(issue.Assignee), "unassigned"))
	fmt.Fprintf(text, "Claimed by: %s\n", readIssueClaimLine(issue, agents, asOf))
	priority := issue.ResolvedPriority
	if present.ResolvedPriority == nil {
		priority = issue.Priority
	}
	if priority != nil {
		fmt.Fprintf(text, "Priority: P%d", *priority)
		if issue.PriorityFrom != nil && present.ResolvedPriority != nil {
			fmt.Fprintf(text, " (from %s)", *issue.PriorityFrom)
		}
		text.WriteByte('\n')
	}
	fmt.Fprintf(text, "Labels: %s\n", readOr(strings.Join(issue.Labels, ", "), "none"))
	formatIssueStart(text, issue)
	fmt.Fprintf(text, "Components: %s\n", issueComponentsText(issue.Components, asOf))
	formatIssueAdvances(text, issue, present.Advances != nil)
	fmt.Fprintf(text, "Route: %s\n", issueRouteText(issue, agents, asOf))
	formatIssueRepoAndDueDate(text, issue, present)
	fmt.Fprintf(text, "Progress: %s\n", issueProgressText(issue.Progress))
	if issue.Parent != nil {
		fmt.Fprintf(text, "Parent: %s\n", *issue.Parent)
	}
	for _, row := range issue.Artifacts {
		if row.Primary && row.Approval != nil {
			formatDocumentApproval(text, row.Approval, "Spec approval")
			break
		}
	}
	formatIssueLists(text, issue, asOf)
}

func readIssueClaimLine(issue issueRead, agents *issuetext.Agents, asOf string) string {
	if issue.Claim == nil {
		return "nobody"
	}
	read := issue.ClaimLiveness
	if issue.Reach != nil {
		read = &issue.Reach.ClaimLiveness
	}
	return issuetext.ClaimText(*issue.Claim, agents, issuetext.ClaimOptions{Read: issuetext.LivenessOf(read), AsOf: asOf})
}

func issueComponentsText(components *issues.IssueComponents, asOf string) string {
	if components == nil || components.Mode == "inherit" {
		return "unassigned"
	}
	inherited := ""
	if components.InheritedFrom != nil {
		inherited = " (inherited from " + *components.InheritedFrom + ")"
	}
	retired := ""
	if asOf == "" && len(components.Unknown) != 0 {
		retired = " (retired: " + strings.Join(components.Unknown, ", ") + ")"
	}
	switch components.Mode {
	case "explicit":
		if asOf != "" {
			return "left out at " + asOf + inherited
		}
		return readOr(strings.Join(components.IDs, ", "), "none live") + inherited + retired
	case "none":
		return "none — " + readValue(components.Reason) + inherited
	default:
		return components.Mode + inherited + retired
	}
}

func formatIssueAdvances(text *strings.Builder, issue issueRead, present bool) {
	if !present {
		text.WriteString("Advances: unknown (this Dispatch server predates priorities; upgrade it)\n")
		return
	}
	advances := make([]string, 0, len(issue.Advances))
	for _, advance := range issue.Advances {
		advances = append(advances, issuetext.AdvanceText(advance))
	}
	fmt.Fprintf(text, "Advances: %s", readOr(strings.Join(advances, ", "), "no priority"))
	if issue.AdvancesRevision != nil {
		fmt.Fprintf(text, "; revision %d", *issue.AdvancesRevision)
	}
	text.WriteByte('\n')
}

func roleRoute(route *string) bool { return strings.HasPrefix(readValue(route), "role:") }

func issueRouteText(issue issueRead, agents *issuetext.Agents, asOf string) string {
	if issue.Route == nil {
		return "none"
	}
	route := *issue.Route
	if asOf != "" {
		return route + " (whether it reaches anyone is left out at " + asOf + ")"
	}
	if issue.Reach == nil {
		return route
	}
	reach := issue.Reach
	holder := readValue(reach.RouteHolder)
	if agents != nil {
		holder = readOr(agents.Titles[holder], holder)
	}
	switch readValue(reach.RouteStatus) {
	case "live":
		if roleRoute(issue.Route) && holder != "" {
			return route + " (held by " + holder + ")"
		}
	case "holder_unresponsive":
		if roleRoute(issue.Route) {
			if holder != "" {
				holder = " " + holder
			}
			return route + " (its holder" + holder + " is unresponsive: messages wait for it)"
		}
		return route + " (that session is unresponsive: messages wait for it)"
	case "no_holder":
		if roleRoute(issue.Route) {
			return route + " (nobody holds it right now)"
		}
		return route + " (that session is not running right now)"
	case "unknown":
		if readValue(reach.RouteStatusReason) == "refilling" {
			return route + " (the Envoy listener's agent list is refilling, so whether it reaches anyone is unknown; try again in a moment)"
		}
		return route + " (the Envoy listener did not answer, so whether it reaches anyone is unknown)"
	}
	return route
}

func formatIssueRepoAndDueDate(text *strings.Builder, issue issueRead, present issueFieldPresence) {
	switch {
	case present.ResolvedRepo == nil:
		text.WriteString("Repository: unknown (this Dispatch server predates repository fields; upgrade it)\n")
	case issue.ResolvedRepo == nil:
		text.WriteString("Repository: none\n")
	case issue.Repo != nil:
		fmt.Fprintf(text, "Repository: %s (own)\n", *issue.Repo)
	default:
		fmt.Fprintf(text, "Repository: %s (inherited or project default)\n", *issue.ResolvedRepo)
	}
	if present.DueDate == nil {
		text.WriteString("Due date: unknown (this Dispatch server predates due dates; upgrade it)\n")
	} else {
		fmt.Fprintf(text, "Due date: %s\n", readOr(readValue(issue.DueDate), "none"))
	}
}

func issueProgressText(progress *issues.IssueProgress) string {
	if progress == nil {
		return "none"
	}
	var parts []string
	if tasks := progress.Tasks; tasks != nil {
		parts = append(parts, fmt.Sprintf("tasks %d/%d", tasks.Done, tasks.Total))
	}
	if children := progress.Children; children != nil {
		parts = append(parts, fmt.Sprintf("children %d/%d", children.Done, children.Total))
	}
	return readOr(strings.Join(parts, ", "), "none")
}

func formatIssueLists(text *strings.Builder, issue issueRead, asOf string) {
	text.WriteString("External links:\n")
	if len(issue.ExternalLinks) == 0 {
		text.WriteString("- none\n")
	}
	for _, link := range issue.ExternalLinks {
		fmt.Fprintf(text, "- %s", link.URL)
		if link.Kind != "" {
			fmt.Fprintf(text, " (%s)", link.Kind)
		}
		text.WriteByte('\n')
	}
	text.WriteString("Documents:\n")
	if len(issue.Artifacts) == 0 {
		text.WriteString("- none\n")
	}
	for _, row := range issue.Artifacts {
		fmt.Fprintf(text, "- %s (%s, %s)\n", row.Slug, row.Name, readAtText(row.Kind, asOf))
	}
	text.WriteString("Open asks:\n")
	if issue.OpenAsks == nil || len(*issue.OpenAsks) == 0 {
		text.WriteString("- none\n")
		return
	}
	for _, ask := range *issue.OpenAsks {
		fmt.Fprintf(text, "- %s: %s\n", ask.ID, readAtText(ask.Question, asOf))
	}
}

func readAtText(value, asOf string) string {
	if value != "" {
		return value
	}
	if asOf == "" {
		return "left out by Dispatch"
	}
	return "left out at " + asOf
}

func formatIssueStart(text *strings.Builder, issue issueRead) {
	var state *legion.LegionReadState
	if issue.Legion != nil {
		state = issue.Legion.State
	}
	if issue.Status == "todo" && issue.Parent != nil && issue.StartWait != "" {
		fmt.Fprintf(text, "Legion: has not started it: %s\n", issueStartWait(issue, state))
		return
	}
	if state == nil || !issue.Legion.Configured {
		return
	}
	handedOver := slices.ContainsFunc(issue.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
	active := state.Slot != nil || state.WaitingLine != nil || slices.ContainsFunc(state.Roles, func(role legion.LegionIssueRole) bool { return role.State != "retired" })
	if !handedOver && !active {
		return
	}
	phase := "phase " + state.Phase
	if state.PhaseSince != "" {
		phase += " since " + state.PhaseSince
	}
	parts := []string{phase}
	if len(state.BlockedBy) != 0 {
		parts = append(parts, "it waits for "+strings.Join(state.BlockedBy, ", "))
	}
	if state.WaitingLine != nil {
		parts = append(parts, issueQueueText(state.WaitingLine))
	}
	if wait := state.WaitingOn; wait != nil {
		line := "it waits for " + wait.Kind
		if wait.Ask != "" {
			line += " (ask " + wait.Ask + ")"
		}
		parts = append(parts, line)
	}
	fmt.Fprintf(text, "Legion: %s\n", strings.Join(parts, "; "))
}

func issueStartWait(issue issueRead, state *legion.LegionReadState) string {
	switch issue.StartWait {
	case "daemon_not_configured":
		return "the project has no Legion daemon"
	case "daemon_unreachable":
		line := "Dispatch cannot read the project's Legion daemon"
		if issue.Legion != nil && issue.Legion.Read != nil && issue.Legion.Read.Error != "" {
			line += ": " + issue.Legion.Read.Error
		}
		return line
	case "dependency":
		blockers := issue.UnmetBlockers
		if len(blockers) == 0 {
			blockers = issue.BlockedBy
		}
		if state != nil && len(state.BlockedBy) != 0 {
			blockers = state.BlockedBy
		}
		return "it waits for " + readOr(strings.Join(blockers, ", "), "its blockers")
	case "capacity":
		if state != nil && state.WaitingLine != nil {
			return issueQueueText(state.WaitingLine)
		}
		return "it waits for a free place"
	case "approval":
		return "it waits for the approval of its tree's design"
	case "held":
		if issue.StartHoldReason != "" {
			return "the daemon holds it (" + issue.StartHoldReason + ")"
		}
		return "the daemon holds it"
	case "awaiting_daemon":
		return "the daemon has reported no start and no wait yet"
	default:
		return issue.StartWait
	}
}

func issueQueueText(line *legion.LegionIssueWaitingLine) string {
	return fmt.Sprintf("it waits for a free place, as number %d of %d in the line", line.Place, line.Length)
}
