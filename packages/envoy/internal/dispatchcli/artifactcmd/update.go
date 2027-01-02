package artifactcmd

import (
	"cmp"
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/ownertopic"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

var liveSteps = docref.Steps{Artifact: "read-removed-artifact"}

func artifactUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update REF", Short: "Correct the name of a document.", Args: cobra.ExactArgs(1)}
	cmd.Flags().String("name", "", "The new name of the document. Its slug does not change.")
	return cmd, dispatchcli.Command{Tool: "dispatch_artifact_rename", Run: runUpdate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Correct the name of a document. Dispatch writes the name alone: the slug, the reference it gives and " +
			"the role the document plays do not change, so every reference to it still reads it. A name that another " +
			"document of the owner holds, the issue's spec, a file or picture, a removed document and a closed issue's " +
			"document are refused.",
		Arguments: []clikit.Argument{refArgument},
		Input:     noInput,
		Output:    "A line with the old name, the document id, the new name, the owner and the slug that stays, then the Recipients line when Dispatch gives one. With --json, the document as Dispatch answers it.",
		Errors:    "The reference does not parse or --name is missing (exit 2); no document matches it; Dispatch refuses the name (ARTIFACT_NAME_TAKEN, ARTIFACT_ROLE_NAME, ARTIFACT_PRIMARY, ARTIFACT_KIND_MISMATCH, INVALID_ARTIFACT, ISSUE_CLOSED, ARTIFACT_DELETED); or Dispatch did not answer.",
		Authority: writeAuthority,
		Marks:     clikit.Marks{Writes: true, Idempotent: true},
		Examples:  fakeExamples("dispatch artifact update INFRA-3469/artifact/notes-md --name 'Rollout notes.md'"),
	}}
}

func runUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	ref, err := docref.Parse(args[0])
	if err != nil {
		return err
	}
	name, _ := flagString(x, "name")
	if strings.TrimSpace(name) == "" {
		return clikit.Usage("dispatch artifact update needs --name NAME, the new name of the document.")
	}
	if x.DryRun() {
		return dryRun(x, field{"artifact", args[0]}, field{"name", name})
	}
	t, err := docref.ResolveRef(ctx, x, ref, "", liveSteps)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var renamed documents.ArtifactAddress
	answer, err := x.Step(ctx, "update-artifact", dispatchcli.StepInput{
		Path: map[string]string{"id": t.ID},
		Body: struct {
			Name  string        `json:"name"`
			Actor *issues.Actor `json:"actor,omitempty"`
		}{name, actor},
	}, &renamed)
	if err != nil {
		return err
	}
	owner := ownerOf(t)
	text := "Renamed " + t.Name + " (document id " + cmp.Or(renamed.ID, t.ID) + ") to " + cmp.Or(renamed.Name, name) +
		" on " + owner.Label + "; its slug stays " + cmp.Or(renamed.Slug, t.Slug) + ", so every reference to it still reads it." +
		ownertopic.NotSubscribed(ctx, x, owner)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body))
}
