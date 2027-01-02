package projectcmd

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runProjectList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	all, err := projectWantsAll(x)
	if err != nil {
		return err
	}
	pageQuery, err := projectPageQuery(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "limit", "offset", "all")...)
	}
	if all {
		rows, body, err := projectReadAll(ctx, x, "list-project", nil, func(project projects.Project) string { return project.Key })
		if err != nil {
			return err
		}
		return x.Print(clikit.List, body, projectListText(dispatchwire.Page[projects.Project]{Items: rows, Total: len(rows)}))
	}
	var page dispatchwire.Page[projects.Project]
	answer, err := x.Step(ctx, "list-project", dispatchcli.StepInput{Query: projects.ListQuery{PageQuery: pageQuery}.Values()}, &page)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, answer.Body, projectListText(page))
}

func projectListText(page dispatchwire.Page[projects.Project]) string {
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
