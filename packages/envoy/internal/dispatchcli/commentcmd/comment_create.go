package commentcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const commentGroup = "Comment on issues and documents, and write to agents."

func addCommentCreate(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "create", Short: "Comment on an issue, or write to one agent.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("issue", "", "Issue key or owner/repo#n; defaults to LEGION_ISSUE")
	flags.String("session", "", "Bare session ID for a post in that agent's own conversation, with no issue")
	flags.String("body", "", "The comment")
	flags.String("body-file", "", "Read the comment from FILE, or - for stdin")
	flags.StringArray("mention", nil, "A role:<name>, session:<id> or person:<login> target; repeat for more")
	flags.String("delivery", "", "How agents receive the post: btw, aside or steer; required with --session")
	flags.StringArray("image", nil, "A picture to attach; repeat for more")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	cmd.MarkFlagsMutuallyExclusive("issue", "session")
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_comment", Run: runCommentCreate, Guards: commentGuards(), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Comment on an issue, or with --session ID --delivery btw|aside|steer write to one agent in its own conversation. The signed-in person writes a post to an agent, and the output names in whose name it was written. Until every production replica serves POST /api/v2/agents/{session_id}/comments, the route check refuses --session with SERVER_LACKS_OPERATION and sends nothing.",
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}, "delivery": {Values: []string{"btw", "aside", "steer"}}},
		Output:      "The comment, whether the session follows its issue, the advice of the write, or for --session how its delivery went and the writer; then the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag before any request. Exit 1 gives Dispatch's refusal, SERVER_LACKS_OPERATION from the route check, or an --image, which this build does not upload.",
		Authority:   authority + " --session needs the person scope.",
		Examples: []clikit.Example{
			{Command: "dispatch comment create --issue DSP-1 --body 'The route table is ready for review.'", Class: "fake"},
			{Command: "dispatch comment create --session 01234567-0000-4000-8000-000000000001 --delivery aside --body 'The replica check finished.'", Class: "fake"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}

func commentGuards() map[string]dispatchcli.Guard {
	pass := func(context.Context, dispatchcli.Exec, dispatchcli.StepInput) error { return nil }
	return map[string]dispatchcli.Guard{"create-document-comment": pass, "reply-direct-comment": pass}
}
