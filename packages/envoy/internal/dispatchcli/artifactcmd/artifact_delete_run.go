package artifactcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

func runDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printRefInput(x, args[0])
	}
	target, err := resolveWritten(ctx, x, "delete", args[0], docref.Steps{}, docref.Options{Deleted: true})
	if err != nil {
		return err
	}
	reply, err := x.Step(ctx, "delete-artifact", dispatchcli.StepInput{Path: map[string]string{"id": target.ID}, Body: &documents.ArtifactActorInput[*issues.Actor]{Actor: actor}}, nil)
	if err != nil {
		return err
	}
	names := documentNames(target.Name, target.Slug, target)
	fields := map[string]any{"artifact": target.ID}
	text := fmt.Sprintf("Removed %s permanently. Dispatch deletes its artifact row. Its name takes a new upload. No restore brings it back.", names)
	if target.Deleted {
		at, by := deletedMark(target)
		fields["changed"] = false
		deleted := ""
		if by != nil {
			deleted += " by " + actorText(*by)
			fields["deleted_by"] = by
		}
		if at != "" {
			deleted += " at " + at
			fields["deleted_at"] = at
		}
		text = fmt.Sprintf("%s was already deleted%s; this delete changed nothing, and this Dispatch does not restore documents yet.", names, deleted)
	}
	x.Written(text)
	body, err := json.Marshal(writeDetails(target, target.Slug, fields))
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(text, reply.Body))
}

func deletedMark(target docref.Target) (string, *documents.ArtifactActor) {
	if target.DeletedAt == nil {
		return "", nil
	}
	return target.DeletedAt.Format(time.RFC3339Nano), nil
}

func printRefInput(x dispatchcli.Exec, ref string, more ...[2]string) error {
	input := map[string]string{"artifact": ref}
	for _, pair := range more {
		input[pair[0]] = pair[1]
	}
	body, err := json.MarshalIndent(input, "", "  ")
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, string(body))
}
