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

func runRestore(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return nil
	if x.DryRun() {
		return printRefInput(x, args[0])
	}
	target, err := resolveWritten(ctx, x, "restore", args[0], docref.Steps{}, docref.Options{Deleted: true})
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var answered documents.ArtifactRow
	reply, err := x.Step(ctx, "restore-artifact", dispatchcli.StepInput{Path: map[string]string{"id": target.ID}, Body: &documents.ArtifactActorInput[*issues.Actor]{Actor: actor}}, &answered)
	if err != nil {
		return err
	}
	name, slug, id := answered.Name, answered.Slug, answered.ID
	if slug == "" {
		name, slug, id = target.Name, target.Slug, target.ID
	}
	text := fmt.Sprintf("Dispatch answered the restore of %s.", documentNames(name, slug, target))
	x.Written(text)
	target.ID = id
	body, err := json.Marshal(writeDetails(target, slug, map[string]any{"artifact": id}))
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(text, reply.Body))
}
