package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addCommentSuggest(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "suggest", Short: "Suggest an exact replacement for quoted document text.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("artifact", "", "Document REF: KEY, KEY/spec, KEY/plan, KEY/artifact/SLUG, PROJECT/artifact/SLUG, a document ID or owner/repo#n")
	flags.String("quote", "", "Exact document text to replace")
	flags.String("quote-file", "", "Read the quote from FILE, or - for stdin")
	flags.String("replace-with", "", "The replacement, in Markdown; empty removes the quoted text")
	flags.String("replace-with-file", "", "Read the replacement from FILE, or - for stdin")
	flags.String("body", "", "Optional rationale")
	flags.String("body-file", "", "Read the rationale from FILE, or - for stdin")
	flags.Int("occurrence", 0, "Zero-based occurrence of the quote in the document")
	_ = cmd.MarkFlagRequired("artifact")
	cmd.MarkFlagsMutuallyExclusive("quote", "quote-file")
	cmd.MarkFlagsMutuallyExclusive("replace-with", "replace-with-file")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_suggest", Run: runCommentSuggest, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Suggest an exact replacement for quoted text of the live document that --artifact REF names. Dispatch posts it for acceptance or rejection. Use comment create for review feedback.",
		Input:       noStdin,
		Flags: map[string]clikit.FlagDetails{
			"quote":        {FileForm: "--quote-file"},
			"replace-with": {FileForm: "--replace-with-file"},
			"body":         {FileForm: "--body-file"},
		},
		Output:    "The suggestion, whether the session follows the issue or document that owns it, and the thread it joined; then the Recipients line.",
		Fields:    []string{"id", "issue_key", "artifact_id", "anchor", "/anchor/artifact_id", "body", "suggestion", "/suggestion/replace_with", "author", "created_at", "joined_thread", "deliveries", "write_recipients"},
		Errors:    "Exit 2 names a missing or invalid flag, a malformed REF, a REF with @vN or a session's file before any request. Exit 1 gives Dispatch's refusal, such as a quote the document does not hold.",
		Authority: authority,
		Examples:  []clikit.Example{{Command: "dispatch comment suggest --artifact INFRA-3469/plan --quote 'all replicas' --replace-with 'each production replica'", Class: "fake"}},
		Marks:     clikit.Marks{Writes: true},
	}})
}
