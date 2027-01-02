package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type projectUpdateBody struct {
	Actor             *issues.Actor   `json:"actor"`
	DefaultAssignee   *string         `json:"default_assignee,omitempty"`
	DefaultRepository json.RawMessage `json:"default_repository,omitempty"`
	ProvenSessions    *bool           `json:"proven_sessions,omitempty"`
}

func runProjectUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	key := args[0]
	assignee, hasAssignee := projectFlag(x, "default-assignee")
	repository, hasRepository := projectFlag(x, "default-repository")
	proven, hasProven := projectFlag(x, "proven-sessions")
	if !hasAssignee && !hasRepository && !hasProven {
		return clikit.Usage("Give --default-assignee, --default-repository or --proven-sessions: project update changes only the settings it names.")
	}
	var on bool
	if hasProven {
		switch proven {
		case "on":
			on = true
		case "off":
		default:
			return clikit.Usage(fmt.Sprintf("--proven-sessions takes on or off, not %q.", proven))
		}
	}
	if hasAssignee && strings.TrimSpace(assignee) == "" {
		return clikit.Usage("--default-assignee cannot be empty: a project keeps a default assignee, so give the email of the person who takes its unowned work.")
	}
	if x.DryRun() {
		return projectArgsPreview(x, append([]projectArg{{name: "project", value: key}}, projectGivenArgs(x, "default-assignee", "default-repository", "proven-sessions")...)...)
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	body := projectUpdateBody{Actor: actor}
	if hasAssignee {
		body.DefaultAssignee = &assignee
	}
	if hasRepository {
		body.DefaultRepository = json.RawMessage("null")
		if repository = strings.TrimSpace(repository); repository != "" {
			body.DefaultRepository, _ = json.Marshal(repository)
		}
	}
	if hasProven {
		body.ProvenSessions = &on
	}
	var query url.Values
	if hasAssignee || hasProven && !on {
		query = url.Values{"session": {actor.ID}}
	}
	answer, err := x.Step(ctx, "update-project", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: query, Body: body}, nil)
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := json.Indent(&text, bytes.TrimSpace(answer.Body), "", "  "); err != nil {
		return err
	}
	text.WriteString("\n")
	return x.Print(clikit.Resource, answer.Body, text.String())
}
