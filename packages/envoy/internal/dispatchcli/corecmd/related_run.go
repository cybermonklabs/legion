package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	wiresearch "github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runRelated(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	project, _ := flags.GetString("project")
	title, _ := flags.GetString("title")
	titleFile, _ := flags.GetString("title-file")
	text, _ := flags.GetString("text")
	textFile, _ := flags.GetString("text-file")
	excluded, _ := flags.GetStringSlice("exclude-issue")
	keywordsOnly, _ := flags.GetBool("keywords-only")
	if strings.TrimSpace(project) == "" {
		return clikit.Usage("Give a project with --project KEY.")
	}
	if titleFile == "-" && textFile == "-" {
		return clikit.Usage("Only one of --title-file and --text-file may read stdin.")
	}
	title, err := x.ReadText("title", title, titleFile)
	if err != nil {
		return err
	}
	text, err = x.ReadText("text", text, textFile)
	if err != nil {
		return err
	}
	query := wiresearch.RelatedQuery{Include: []string{"other_projects"}}
	request := wiresearch.RelatedRequest{Title: title, Text: text, ExcludeIssues: excluded, KeywordsOnly: keywordsOnly}
	var matches wiresearch.Suggestions[wiresearch.WriteSuggestion[json.RawMessage]]
	answer, err := x.Step(ctx, "search-related", dispatchcli.StepInput{Path: map[string]string{"key": project}, Query: query.Values(), Body: request}, &matches)
	if err != nil {
		return err
	}
	result := struct {
		Project     string          `json:"project"`
		Suggestions json.RawMessage `json:"suggestions"`
	}{Project: project, Suggestions: answer.Body}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var out strings.Builder
	switch matches.Outcome {
	case "found":
		fmt.Fprintf(&out, "Related work in %s:\n", project)
	case "none":
		fmt.Fprintf(&out, "No related work found in %s.\n", project)
	default:
		fmt.Fprintf(&out, "Related check did not run in %s: %s\n", project, matches.Missing)
	}
	if matches.SearchNote != "" {
		fmt.Fprintln(&out, matches.SearchNote)
	}
	for _, match := range matches.Related {
		writeRelatedMatch(&out, match)
	}
	if len(matches.OtherProjects) > 0 {
		out.WriteString("Answered asks from other projects:\n")
		for _, match := range matches.OtherProjects {
			writeRelatedMatch(&out, match)
		}
	}
	return x.Print(clikit.Composite, body, out.String())
}

func writeRelatedMatch(out *strings.Builder, match wiresearch.WriteSuggestion[json.RawMessage]) {
	fmt.Fprintln(out, formatSearchMatch(match.Owner, match.Kind, match.Snippet, match.Href))
	if match.Ask != nil {
		fmt.Fprintf(out, "  Answer state: %s\n", match.Ask.State)
	}
}
