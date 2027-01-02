package projectcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

func runArchitectureSync(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	project, _ := flags.GetString("project")
	repo, hasRepo := projectFlag(x, "repo")
	in := dispatchcli.StepInput{Path: map[string]string{"key": project}}
	if hasRepo {
		if err := architectureRepoProblem(repo); err != nil {
			return err
		}
		in.Body = projects.ArchitectureSyncInput{Repos: []string{repo}}
	}
	if _, err := x.Session(ctx); err != nil {
		return err
	}
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "project", "repo")...)
	}
	var page dispatchwire.Page[projects.ArchitectureSource]
	answer, err := x.Step(ctx, "sync-architecture-source", in, &page)
	if err != nil {
		return err
	}
	lines := make([]string, 0, len(page.Items))
	failed := 0
	for _, source := range page.Items {
		if source.LastError != nil {
			failed++
		}
		lines = append(lines, architectureSyncLines(project, source)...)
	}
	if len(page.Items) == 0 {
		lines = append(lines, project+" has no architecture source.")
	}
	recipientLine, held := recipients.Line(answer.Body)
	if failed > 0 {
		if held {
			lines = append(lines, recipientLine)
		}
		return clikit.Failure(clikit.Problem{
			Code: "ARCHITECTURE_SYNC_FAILED", Title: "An architecture source failed to import", Applied: clikit.AppliedYes,
			Detail:   fmt.Sprintf("%d of the %d architecture sources of %s failed to import.", failed, len(page.Items), project),
			Problems: lines,
		})
	}
	text := strings.Join(lines, "\n")
	if held {
		text += "\n" + recipientLine
	}
	return x.Print(clikit.List, answer.Body, text+"\n")
}

func architectureSyncLines(project string, source projects.ArchitectureSource) []string {
	if source.LastError == nil {
		return []string{fmt.Sprintf("Synced %s architecture from %s@%s: commit %s (%s).", project, source.Repo, source.Branch, projectValueOr(source.LastCommit, "unknown"), projectValueOr(source.LastSyncAt, "unknown time"))}
	}
	kept := fmt.Sprintf("No model has ever imported from %s.", source.Repo)
	switch {
	case source.LastCommit != nil:
		kept = fmt.Sprintf("The previous model of %s stays up (commit %s).", source.Repo, *source.LastCommit)
	case source.Components > 0:
		kept = fmt.Sprintf("The previous model of %s stays up (%s).", source.Repo, architectureComponents(source.Components))
	}
	return []string{fmt.Sprintf("Sync failed for %s (%s@%s): %s", project, source.Repo, source.Branch, *source.LastError), kept}
}
