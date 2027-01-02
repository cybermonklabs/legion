package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addRelated(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "related", Short: "Find work related to a draft.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("project", "", "Project to check")
	flags.String("title", "", "Draft title")
	flags.String("title-file", "", "Read the draft title from FILE, or - for stdin")
	flags.String("text", "", "Draft text")
	flags.String("text-file", "", "Read the draft text from FILE, or - for stdin")
	flags.StringSlice("exclude-issue", nil, "Exclude the items of these issues")
	flags.Bool("keywords-only", false, "Search by keywords alone")
	cmd.MarkFlagsMutuallyExclusive("title", "title-file")
	cmd.MarkFlagsMutuallyExclusive("text", "text-file")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_related", Run: runRelated, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: "dispatch", Right: clikit.NoRight,
		Description: "Check a draft title or text for related issues, documents and asks.",
		Input:       "Read stdin when a file input is -. Give at most one input from stdin.",
		Flags:       map[string]clikit.FlagDetails{"title": {FileForm: "--title-file"}, "text": {FileForm: "--text-file"}},
		Output:      "Related matches and how Dispatch found them.",
		Fields:      []string{"project", "suggestions", "/suggestions/outcome", "/suggestions/search", "/suggestions/search_note", "/suggestions/related", "/suggestions/other_projects", "/suggestions/missing", "/suggestions/search_query"},
		Authority:   "Uses the caller's Dispatch credential and checks only records it can read.",
		Examples:    []clikit.Example{{Command: "dispatch related --project DSP --title 'Cache miss'", Class: "fake"}},
	}})
}
