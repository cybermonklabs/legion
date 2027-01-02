package projectcmd

import (
	"context"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

type projectCreateBody struct {
	Key             string        `json:"key"`
	Name            string        `json:"name"`
	DefaultAssignee string        `json:"default_assignee,omitempty"`
	Actor           *issues.Actor `json:"actor"`
}

func runProjectCreate(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	key, _ := flags.GetString("key")
	name, _ := flags.GetString("name")
	assignee, _ := flags.GetString("default-assignee")
	if x.DryRun() {
		return projectArgsPreview(x, projectGivenArgs(x, "key", "name", "default-assignee")...)
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	body := projectCreateBody{Key: key, Name: name, DefaultAssignee: assignee, Actor: actor}
	var project projectRow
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
