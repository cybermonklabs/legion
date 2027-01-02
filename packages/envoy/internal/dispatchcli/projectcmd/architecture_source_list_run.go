package projectcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runArchitectureSourceList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	project, _ := x.Command().Flags().GetString("project")
	all, err := projectWantsAll(x)
	if err != nil {
		return err
	}
	pageQuery, err := projectPageQuery(x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "project", "limit", "offset", "all")...)
	}
	if all {
		rows, body, err := projectReadAll(ctx, x, "list-architecture-source", map[string]string{"key": project}, func(source projects.ArchitectureSource) string { return source.Repo })
		if err != nil {
			return err
		}
		return x.Print(clikit.List, body, architectureSourceText(project, dispatchwire.Page[projects.ArchitectureSource]{Items: rows, Total: len(rows)}))
	}
	var page dispatchwire.Page[projects.ArchitectureSource]
	query := projects.ArchitectureSourceListQuery{PageQuery: pageQuery}.Values()
	answer, err := x.Step(ctx, "list-architecture-source", dispatchcli.StepInput{Path: map[string]string{"key": project}, Query: query}, &page)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, answer.Body, architectureSourceText(project, page))
}

func architectureSourceText(project string, page dispatchwire.Page[projects.ArchitectureSource]) string {
	if len(page.Items) == 0 {
		if page.Total > 0 {
			return fmt.Sprintf("No architecture sources of %s on this page.\n", project)
		}
		return project + " has no architecture source.\n"
	}
	lines := []string{"Architecture sources of " + project + ":"}
	for _, source := range page.Items {
		lines = append(lines, "- "+architectureSourceLine(source))
	}
	return strings.Join(lines, "\n") + projectNextPage(page.Offset, len(page.Items), page.Total) + "\n"
}

func architectureSourceLine(source projects.ArchitectureSource) string {
	commit := "no commit imported"
	if source.LastCommit != nil {
		commit = "commit " + *source.LastCommit
	}
	line := fmt.Sprintf("%s@%s: %s, %s", source.Repo, source.Branch, commit, architectureComponents(source.Components))
	if source.LastError != nil {
		line += ", last error: " + *source.LastError
	}
	return line
}
