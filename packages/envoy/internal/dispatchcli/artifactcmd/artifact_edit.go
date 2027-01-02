package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const editTool = "dispatch_doc_edit"

func addEdit(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "edit REF", Short: "Edit a live document in one ordered batch of operations.", Args: cobra.ExactArgs(1)}
	flags := cmd.Flags()
	flags.String("ops-json", "", `The operations as a JSON array, such as [{"op":"replace","find":"old","with":"new"}]`)
	flags.String("ops-json-file", "", "Read the operations JSON from FILE, or - for stdin")
	flags.String("precondition-json", "", `Tokens your read printed: {"document":"sha256:..."} or {"blocks":[{"id":"...","token":"sha256:..."}]}`)
	flags.String("precondition-json-file", "", "Read the precondition JSON from FILE, or - for stdin")
	flags.String("summary", "", "Version summary")
	flags.String("summary-file", "", "Read the version summary from FILE, or - for stdin")
	flags.Int64("delete-count", 0, "The delete count your read printed")
	cmd.MarkFlagsMutuallyExclusive("ops-json", "ops-json-file")
	cmd.MarkFlagsMutuallyExclusive("summary", "summary-file")
	cmd.MarkFlagsMutuallyExclusive("precondition-json", "precondition-json-file")
	r.Add(group, cmd, dispatchcli.Command{Tool: editTool, Run: runEdit, Guards: map[string]dispatchcli.Guard{"create-edit": guardEdit}, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Edit a live document in one ordered batch. Use replace or delete with quoted text, insert with an anchor, move or delete with a block ID, " +
			"retype to change a paragraph or typed block, and delete_row or delete_column with a table ID and a zero-based index from dispatch read --blocks. " +
			"Each operation sees the changes of the ones before it. An edit that removes text it does not quote needs a token in the precondition: " +
			"read the document with dispatch read and send its Document token. The command refuses, before it sends the edit, a delete or retype that would " +
			"remove an ask block whose ask is still open.",
		Input: "REF is KEY (the issue's spec), KEY/artifact/SLUG, PROJECT/artifact/SLUG, a dispatch:// or web address of a document, or an artifact ID, " +
			"with no @vN. --ops-json or --ops-json-file is required; each operation takes only op, find, with, occurrence, markdown, after, before, into, " +
			"block, index, type and attributes. --ops-json-file, --summary-file and --precondition-json-file read up to 1,048,576 bytes.",
		Flags: map[string]clikit.FlagDetails{
			"ops-json": {FileForm: "--ops-json-file"}, "summary": {FileForm: "--summary-file"},
			"precondition-json": {FileForm: "--precondition-json-file"},
		},
		Output: "The operations applied and the version written, the checks of new ask blocks, the document token and delete count, advice, and the write's recipients.",
		Errors: "Missing or malformed operations, a REF with @vN, or an input past its byte limit exits 2 before a request. An edit that would remove an ask block " +
			"whose ask is still open exits 1 with OPEN_ASK_BLOCKS and sends no edit. A REF that matches no document, a stale token or delete count, and the " +
			"server's other refusals print the problem on stderr.",
		Authority: "Uses the caller's Dispatch credential.",
		Examples: []clikit.Example{{
			Command: `dispatch artifact edit DSP-1/artifact/spec --ops-json '[{"op":"replace","find":"natively","with":"in place"}]'`, Class: "fake",
		}},
	}})
}
