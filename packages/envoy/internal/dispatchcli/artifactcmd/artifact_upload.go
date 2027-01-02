package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const (
	uploadTool         = "dispatch_artifact"
	contentFileLimit   = 26_214_400
	markdownMaxBytes   = 1 << 20
	pictureUploadMax   = 25 * 1024 * 1024
	pathReadLimit      = 64 << 20
	markdownTooLarge   = "a markdown document is at most 1 MiB; a larger file is stored as a binary artifact under another content type"
	artifactSourceRule = "Use at most one of path and content. Only the CLI reads a local path. Omit both to create a new empty document under an unused name. " +
		"Missing or blank inline content cannot create an issue's plan or Verification document. This check does not apply to Markdown file uploads, even zero-byte ones."
	artifactOwnerRule  = "Use one of issue or project and give the upload's name."
	documentIsMarkdown = "a document stores Markdown, so parsing can join lines of other text such as JSONL"
)

func addUpload(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "upload", Short: "Attach a document, picture or file to an issue or project.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("issue", "", "Issue key or owner/repo#number that holds the upload (default LEGION_ISSUE)")
	flags.String("project", "", "Project key for an unlinked document")
	flags.String("name", "", "Artifact filename shown in Dispatch")
	flags.String("path", "", "Upload this local file")
	flags.String("content", "", "Store this text as Markdown")
	flags.String("content-file", "", "Read the Markdown from FILE, or - for stdin")
	flags.Bool("force", false, "Write the next version if the name already exists")
	flags.String("precondition-json", "", `Token of the version this upload replaces: {"document":"sha256:..."}`)
	flags.String("precondition-json-file", "", "Read the precondition JSON from FILE, or - for stdin")
	flags.String("summary", "", "Version summary")
	flags.String("summary-file", "", "Read the version summary from FILE, or - for stdin")
	flags.Int64("delete-count", 0, "The delete count your read printed")
	cmd.MarkFlagsMutuallyExclusive("content", "content-file")
	cmd.MarkFlagsMutuallyExclusive("summary", "summary-file")
	cmd.MarkFlagsMutuallyExclusive("precondition-json", "precondition-json-file")
	r.Add(group, cmd, dispatchcli.Command{Tool: uploadTool, Run: runUpload, Guards: map[string]dispatchcli.Guard{"upload-issue-artifact": guardUpload, "upload-project-artifact": guardUpload}, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Attach a document, picture or file to an issue or project. Use dispatch artifact edit to change part of a live document. " +
			artifactSourceRule + " To replace a whole artifact, use --force with --precondition-json and the Document token that dispatch read prints. " +
			"A Markdown document holds at most 1 MiB, and a file or picture 25 MiB. The command checks how Dispatch stores inline Markdown from --content, " +
			"--content-file or stdin before it uploads: it sends text that differs only in a final line feed as written, sends the stored text when only the " +
			"order of a typed block's attributes differs and names each such block, and refuses any other difference, listing each line that differs. " +
			"Markdown from --path skips that check.",
		Input: "--content-file - reads stdin, up to 26,214,400 bytes; Markdown over 1,048,576 bytes exits 1 with CAP_EXCEEDED. --summary-file and " +
			"--precondition-json-file read up to 1,048,576 bytes. Give at most one input from stdin.",
		Flags: map[string]clikit.FlagDetails{
			"content": {FileForm: "--content-file"}, "summary": {FileForm: "--summary-file"},
			"precondition-json": {FileForm: "--precondition-json-file"},
		},
		Output: "The version written, its kind and its dispatch:// reference, any line for a block whose attribute order changed, the write's advice and its recipients.",
		Errors: "A wrong flag, an input past its byte limit, a name already held without --force, or inline Markdown that Dispatch would store differently " +
			"(other than a final line feed or the order of a typed block's attributes) exits 2 before the upload. Markdown over 1,048,576 bytes, or a file " +
			"or picture over the server's file limit, exits 1 with CAP_EXCEEDED; text with a NUL character or bytes that are not UTF-8 exits 1. The server's " +
			"refusals, such as PRECONDITION_REQUIRED for an upload with no token over a readable document, print the problem on stderr.",
		Authority: "Uses the caller's Dispatch credential.",
		Examples:  []clikit.Example{{Command: "dispatch artifact upload --issue DSP-1 --name design.md --content-file design.md", Class: "fake"}},
	}})
}
