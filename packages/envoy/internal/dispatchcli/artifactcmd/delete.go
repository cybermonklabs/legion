package artifactcmd

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

var removedSteps = docref.Steps{Artifact: "read-artifact"}

func artifactDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete REF", Short: "Remove an untouched document of an open issue permanently.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_artifact_delete", Run: runDelete, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Remove an untouched document of an open issue permanently: one made by typing a title and never written in. " +
			"Dispatch deletes its artifact row, and its name takes a new upload. No restore brings it back. " +
			"A document that holds writing, a later version, a comment, an ask, a review or a link, the issue's spec, a document " +
			"that plays a role, a project's document and a closed issue's document are refused. " +
			"A document already marked deleted is left as it is. Only a person's own sign-in may remove a document.",
		Arguments: []clikit.Argument{refArgument},
		Input:     noInput,
		Output: "A line that names the removed document, its slug and its issue, then the Recipients line when Dispatch " +
			"gives one. With --json, the issue or project and the artifact id, and deleted_at and changed: false for a " +
			"document that was already deleted.",
		Errors: "The reference does not parse (exit 2); no document matches it; Dispatch refuses the removal " +
			"(ARTIFACT_NOT_UNTOUCHED, ARTIFACT_PROJECT_DOCUMENT, ISSUE_CLOSED, OAUTH_SCOPE_REQUIRED); or Dispatch did not answer.",
		Authority: "Needs a person's own sign-in with the person scope; an agent's credential is refused.",
		Marks:     clikit.Marks{Writes: true},
		Examples:  fakeExamples("dispatch artifact delete INFRA-3469/artifact/empty-notes-md"),
	}}
}

func runDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	ref, err := docref.Parse(args[0])
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"artifact", args[0]})
	}
	t, err := docref.ResolveRef(ctx, x, ref, "", removedSteps, docref.Options{Deleted: true})
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	answer, err := x.Step(ctx, "delete-artifact", dispatchcli.StepInput{
		Path: map[string]string{"id": t.ID},
		Body: struct {
			Actor *issues.Actor `json:"actor,omitempty"`
		}{actor},
	}, nil)
	if err != nil {
		return err
	}
	names := documentNames(t, t.Name, t.Slug)
	text := "Removed " + names + " permanently. Dispatch deletes its artifact row. Its name takes a new upload. No restore brings it back."
	fields := ownerFields(t, field{"artifact", t.ID})
	if t.Deleted {
		text = names + " was already deleted"
		if t.DeletedAt != nil {
			at := t.DeletedAt.UTC().Format(time.RFC3339Nano)
			text += " at " + at
			fields = append(fields, field{"deleted_at", at})
		}
		text += "; this delete changed nothing, and this Dispatch does not restore documents yet."
		fields = append(fields, field{"changed", false})
	}
	body, err := object(fields...)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(text, answer.Body))
}
