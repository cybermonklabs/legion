package artifactcmd

import (
	"cmp"
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

func artifactRestore() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "restore REF", Short: "Ask Dispatch to restore a deleted document.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_artifact_restore", Run: runRestore, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Ask Dispatch to restore a deleted document. This Dispatch does not restore documents yet: it refuses " +
			"every restore with RESTORE_NOT_AVAILABLE and changes nothing. A file, a picture and an agent's file are refused " +
			"with ARTIFACT_KIND_MISMATCH.",
		Arguments: []clikit.Argument{refArgument},
		Input:     noInput,
		Output:    "A line that names the document, its slug and its issue or project, then the Recipients line when Dispatch gives one. With --json, the document as Dispatch answers it.",
		Errors:    "The reference does not parse (exit 2); no document matches it; Dispatch refuses the restore (RESTORE_NOT_AVAILABLE, ARTIFACT_KIND_MISMATCH, READ_ONLY_TOKEN, PROJECT_SCOPE); or Dispatch did not answer.",
		Authority: writeAuthority,
		Marks:     clikit.Marks{Writes: true},
		Examples:  fakeExamples("dispatch artifact restore INFRA-3469/artifact/old-notes-md"),
	}}
}

func runRestore(ctx context.Context, x dispatchcli.Exec, args []string) error {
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
	var restored documents.ArtifactAddress
	answer, err := x.Step(ctx, "restore-artifact", dispatchcli.StepInput{
		Path: map[string]string{"id": t.ID},
		Body: struct {
			Actor *issues.Actor `json:"actor,omitempty"`
		}{actor},
	}, &restored)
	if err != nil {
		return err
	}
	text := "Dispatch answered the restore of " + documentNames(t, cmp.Or(restored.Name, t.Name), cmp.Or(restored.Slug, t.Slug)) + "."
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body))
}
