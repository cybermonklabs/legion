package artifactcmd

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

func runUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return nil
	name, ok := stringFlag(x.Command(), "name")
	if !ok || name == "" {
		return clikit.Usage("dispatch artifact update REF needs --name NAME, the document's new name.")
	}
	if x.DryRun() {
		return printRefInput(x, args[0], [2]string{"name", name})
	}
	target, err := resolveWritten(ctx, x, "update", args[0], docref.Steps{Artifact: "read-removed-artifact"}, docref.Options{Canonical: true})
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var renamed documents.ArtifactRow
	reply, err := x.Step(ctx, "update-artifact", dispatchcli.StepInput{Path: map[string]string{"id": target.ID}, Body: &documents.ArtifactRenameInput[*issues.Actor]{Name: name, Actor: actor}}, &renamed)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Renamed %s (document id %s) to %s on %s; its slug stays %s, so every reference to it still reads it.%s",
		target.Name, renamed.ID, renamed.Name, ownerLabel(target), renamed.Slug, notSubscribed(ctx, x, uploadOwner{issue: target.Issue, project: target.Project}, renamed))
	x.Written(text)
	body, err := json.Marshal(writeDetails(target, target.Slug, map[string]any{"artifact": renamed.ID, "name": renamed.Name}))
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(text, reply.Body))
}
