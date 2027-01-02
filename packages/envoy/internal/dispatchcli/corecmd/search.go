package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addSearch(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "search [WORDS...]", Short: "Find matching issues, documents and posts.", Args: cobra.ArbitraryArgs}
	flags := cmd.Flags()
	flags.String("query", "", "Search text")
	flags.String("query-file", "", "Read search text from FILE, or - for stdin")
	flags.String("project", "", "Search one project")
	flags.StringSlice("kind", nil, "Search these kinds: issue, document, comment, ask, message")
	flags.Int("limit", 20, "Maximum results in one page, from 1 to 50")
	flags.Int("offset", 0, "Skip this many results")
	flags.String("as-of", "", "Search text as it stood at TIME")
	cmd.MarkFlagsMutuallyExclusive("query", "query-file")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_search", Run: runSearch, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Right: clikit.NoRight,
		Description: "Find and rank matching issues, documents, comments, asks and messages. Give words, --query or --query-file.",
		Arguments:   []clikit.Argument{{Name: "WORDS", Binding: "query", Description: "Words to search for"}},
		Flags:       map[string]clikit.FlagDetails{"query": {FileForm: "--query-file"}, "kind": {Values: []string{"issue", "document", "comment", "ask", "message"}}},
		Input:       "Read stdin when --query-file is -.", Output: "One bounded page of search results.",
		Fields:    []string{"kind", "owner", "issue", "artifact", "id", "block_id", "snippet", "snippet_tree", "snippet_tree_task_comments", "rank", "href", "edited_at", "deleted_at", "deleted_by", "ask", "author", "question_document", "/owner/key", "/owner/title"},
		Authority: "Uses the caller's Dispatch credential and searches only records it can read.",
		Examples:  []clikit.Example{{Command: "dispatch search cache miss --project DSP", Class: "fake"}},
	}})
}
