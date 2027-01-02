package projectcmd

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runProjectList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	all, err := projectWantsAll(x)
	if err != nil {
		return err
	}
	query, err := projectPageQuery(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "limit", "offset", "all")...)
	}
	if all {
		raw, body, err := projectReadAll(ctx, x, "list-project", nil, "key")
		if err != nil {
			return err
		}
		rows, err := projectRowsOf[projectRow](raw)
		if err != nil {
			return err
		}
		return x.Print(clikit.List, body, projectListText(projectPage[projectRow]{Items: rows, Total: len(rows)}))
	}
	var page projectPage[projectRow]
	answer, err := x.Step(ctx, "list-project", dispatchcli.StepInput{Query: query}, &page)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, answer.Body, projectListText(page))
}

func projectListText(page projectPage[projectRow]) string {
	if len(page.Items) == 0 {
		if page.Total > 0 {
			return "No projects on this page.\n"
		}
		return "No projects.\n"
	}
	lines := make([]string, 0, len(page.Items))
	for _, project := range page.Items {
		line := project.Key + " " + project.Name
		if project.ProvenSessions {
			line += " proven sessions on"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + projectNextPage(page.Offset, len(page.Items), page.Total) + "\n"
}
