package askcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

func addAskList(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List the unanswered asks of this session or of one project.", Args: cobra.NoArgs}
	cmd.Flags().String("project", "", "List the open asks of this project, whoever wrote them")
	cmd.Flags().String("as-of", "", "Read the open asks as they stood at this RFC 3339 time")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_open_asks", Run: runAskList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: source,
		Description: "List the unanswered asks this session wrote on open issues and project documents, or with --project KEY every open ask of that project, in two groups: waiting on a person and waiting on the agent.",
		Input:       noStdin,
		Output:      "A count line, then the asks waiting on a human and the asks waiting on the agent, one line each: `- <age> · [P<n> · ]<owner> · asked of <person> · <question> · <link>`.",
		Errors:      "Exit 2 when neither --project nor an agent session names whose asks to list. Exit 1 gives Dispatch's refusal.",
		Authority:   "Uses the caller's Dispatch credential; Dispatch lists only the asks the caller may read.",
		Examples:    []clikit.Example{{Command: "dispatch ask list", Class: "fake"}, {Command: "dispatch ask list --project DSP", Class: "fake"}},
	}})
}

func runAskList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	project, _ := flagValue(x, "project")
	asOf, _ := flagValue(x, "as-of")
	session := ""
	if project == "" {
		origin, err := x.Origin(ctx)
		if err != nil {
			return err
		}
		if session = strings.TrimSpace(origin.SessionID); session == "" {
			return clikit.Usage("ask list reads this session's asks, and no agent session is known here: give --project KEY")
		}
	}
	if x.DryRun() {
		return printDryRun(x, map[string]string{"project": project, "author_session": session, "as_of": asOf})
	}
	var open asks.OpenAsks
	if asOf != "" {
		if _, err := x.Step(ctx, "list-historical-open-ask", dispatchcli.StepInput{Query: asks.OpenQuery{AuthorSession: session, Project: project, AsOf: asOf}.Values()}, &open); err != nil {
			return err
		}
	} else {
		read := func(ctx context.Context, limit, offset int) (wholelist.Page[asks.Listed], error) {
			var page dispatchwire.Page[asks.Listed]
			in := dispatchcli.StepInput{Query: asks.ListQuery{State: "open", AuthorSession: session, Project: project, Limit: limit, Offset: offset}.Values()}
			if _, err := x.Step(ctx, "list-open-ask", in, &page); err != nil {
				return wholelist.Page[asks.Listed]{}, err
			}
			total := page.Total
			return wholelist.Page[asks.Listed]{Items: page.Items, Total: &total}, nil
		}
		rows, err := wholelist.Read(ctx, read, func(a asks.Listed) string { return a.ID }, wholelist.Moved("/api/v2/asks"))
		if err != nil {
			return err
		}
		now := x.Clock().Now()
		open = asks.OpenAsks{SessionID: session, Count: len(rows), Asks: []asks.OpenAsk{}}
		for _, row := range rows {
			item := openAsk(row, now)
			open.Asks = append(open.Asks, item)
			switch item.WaitingOn {
			case "human":
				open.WaitingOnHuman++
			case "agent":
				open.WaitingOnAgent++
			}
		}
	}
	body, err := json.Marshal(open)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, body, openAsksText(x, open, project, asOf))
}

func openAsk(row asks.Listed, now time.Time) asks.OpenAsk {
	age := int64(0)
	if created, err := time.Parse(time.RFC3339Nano, row.CreatedAt); err == nil {
		age = int64(now.Sub(created) / time.Second)
	}
	return asks.OpenAsk{
		ID: row.ID, Ref: row.Ref, Question: row.Question, Kind: row.Kind, Urgency: row.Urgency, AgeSeconds: age,
		Priority: row.Priority, Owner: asks.OpenAskOwner{Issue: row.Issue, Document: row.Document},
		WaitingOn: row.WaitingOn, WaitingOnPerson: row.WaitingOnPerson,
	}
}

func openAsksText(x dispatchcli.Exec, open asks.OpenAsks, project, asOf string) string {
	if open.Count == 0 {
		if project == "" {
			return "There are no unanswered asks for this session.\nScope: active open asks you authored on open issues and project documents."
		}
		return fmt.Sprintf("There are no unanswered asks in the %s project.\nScope: active open asks on the %s project's open issues and documents, whoever authored them.", project, project)
	}
	noun := "asks"
	if open.Count == 1 {
		noun = "ask"
	}
	head := fmt.Sprintf("%d unanswered %s you authored on active issues and project documents.", open.Count, noun)
	if project != "" {
		head = fmt.Sprintf("%d unanswered %s on the %s project's active issues and documents, whoever authored them.", open.Count, noun, project)
	}
	var human, agent []string
	for _, a := range open.Asks {
		switch a.WaitingOn {
		case "human":
			human = append(human, openAskLine(x, a, asOf))
		case "agent":
			agent = append(agent, openAskLine(x, a, asOf))
		}
	}
	lines := []string{head, "", fmt.Sprintf("Waiting on human (%d):", len(human))}
	lines = append(lines, human...)
	lines = append(lines, "", fmt.Sprintf("Waiting on agent (%d):", len(agent)))
	lines = append(lines, agent...)
	return strings.Join(lines, "\n")
}

func openAskLine(x dispatchcli.Exec, a asks.OpenAsk, asOf string) string {
	person := a.WaitingOnPerson
	if person == "" {
		person = "nobody"
		if asOf != "" {
			person = "(left out at " + asOf + ")"
		}
	}
	priority := ""
	switch {
	case a.ResolvedPriority != nil:
		priority = fmt.Sprintf("P%d", *a.ResolvedPriority)
		if a.PriorityFrom != nil {
			priority += " (from " + *a.PriorityFrom + ")"
		}
	case a.Priority != nil:
		priority = fmt.Sprintf("P%d", *a.Priority)
	}
	if priority != "" {
		priority += " · "
	}
	return "- " + openAskAge(a.AgeSeconds) + " · " + priority + ownerTitle(a.Owner) + " · asked of " + person + " · " + a.Question + " · " + x.Link(a.Ref)
}

func ownerTitle(o asks.OpenAskOwner) string {
	switch {
	case o.Issue != nil:
		return o.Issue.Key + ": " + o.Issue.Title
	case o.Document != nil:
		return o.Document.Project + " / " + o.Document.Name
	}
	return ""
}

func openAskAge(seconds int64) string {
	seconds = max(0, seconds)
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return unitAge(minutes, "m", seconds%60, "s")
	}
	hours := minutes / 60
	if hours < 24 {
		return unitAge(hours, "h", minutes%60, "m")
	}
	return unitAge(hours/24, "d", hours%24, "h")
}

func unitAge(whole int64, unit string, rest int64, restUnit string) string {
	if rest == 0 {
		return fmt.Sprintf("%d%s", whole, unit)
	}
	return fmt.Sprintf("%d%s %d%s", whole, unit, rest, restUnit)
}
