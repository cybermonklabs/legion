package projectcmd

import (
	"context"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

func runProjectCreate(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	key, _ := flags.GetString("key")
	name, _ := flags.GetString("name")
	assignee, _ := flags.GetString("default-assignee")
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "key", "name", "default-assignee")...)
	}
	body := projects.CreateInput{Key: key, Name: name, DefaultAssignee: assignee, Actor: actor}
	var project projects.Project
	answer, err := x.Step(ctx, "create-project", dispatchcli.StepInput{Body: body}, &project)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Created project %s (%s) at %s: %s", project.Key, project.Name, project.CreatedAt, x.Link("/projects/"+url.PathEscape(project.Key)))
	if project.DefaultAssignee != nil && *project.DefaultAssignee != "" {
		text += fmt.Sprintf("\nIts unowned work lands on %s: a question without an explicit recipient on an issue nobody holds reaches them.", *project.DefaultAssignee)
	}
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body)+"\n")
}
