package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	wiresearch "github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type searchHit = wiresearch.SearchResult[issues.Actor, wiresearch.RelatedAsk, json.RawMessage, json.RawMessage]

func runSearch(ctx context.Context, x dispatchcli.Exec, args []string) error {
	flags := x.Command().Flags()
	inline, _ := flags.GetString("query")
	file, _ := flags.GetString("query-file")
	if len(args) > 0 {
		if flags.Changed("query") || flags.Changed("query-file") {
			return clikit.Usage("Give search words or --query or --query-file, once.")
		}
		inline = strings.Join(args, " ")
	}
	query, err := x.ReadText("query", inline, file)
	if err != nil {
		return err
	}
	if strings.TrimSpace(query) == "" {
		return clikit.Usage("Give search words, --query TEXT or --query-file FILE.")
	}
	project, _ := flags.GetString("project")
	kinds, _ := flags.GetStringSlice("kind")
	limit, _ := flags.GetInt("limit")
	offset, _ := flags.GetInt("offset")
	asOf, _ := flags.GetString("as-of")
	if limit < 1 || limit > 50 {
		return clikit.Usage("--limit must be from 1 to 50.")
	}
	if offset < 0 {
		return clikit.Usage("--offset must be zero or greater.")
	}
	if asOf != "" {
		parameters := wiresearch.HistoricalSearchQuery{Q: query, Project: project, Kind: kinds, Limit: limit, Offset: offset, AsOf: asOf}
		var result wiresearch.SearchResponse[searchHit]
		_, err := x.Step(ctx, "search-result-at-cut", dispatchcli.StepInput{Query: parameters.Values()}, &result)
		if err != nil {
			return err
		}
		output := wiresearch.SearchResultsV2[searchHit]{
			Page:      dispatchwire.Page[searchHit]{Items: result.Results, Total: result.Total, Limit: result.Limit, Offset: result.Offset},
			Reachable: result.Reachable, TotalCapped: result.TotalCapped, TookMS: result.TookMS, Degraded: result.Degraded,
			RerankFallback: result.RerankFallback, Query: result.Query, SearchID: result.SearchID,
			Filters: wiresearch.SearchFiltersV2{Project: searchProjects(result.Filters.Project), Status: result.Filters.Status, Author: result.Filters.Author},
		}
		body, err := json.Marshal(output)
		if err != nil {
			return err
		}
		return x.Print(clikit.List, body, formatSearch(query, output))
	}
	parameters := wiresearch.SearchResultsV2Query{Q: query, Project: searchProjects(project), Kind: kinds, Limit: limit, Offset: offset}
	var result wiresearch.SearchResultsV2[searchHit]
	answer, err := x.Step(ctx, "search-result", dispatchcli.StepInput{Query: parameters.Values()}, &result)
	if err != nil {
		return err
	}
	return x.Print(clikit.List, answer.Body, formatSearch(query, result))
}

func searchProjects(project string) []string {
	if project == "" {
		return []string{}
	}
	return []string{project}
}

func formatSearch(query string, result wiresearch.SearchResultsV2[searchHit]) string {
	var out strings.Builder
	count := len(result.Items)
	if count == 0 && result.Total == 0 {
		fmt.Fprintf(&out, "No results for %q.\n", query)
	} else {
		total := strconv.Itoa(max(result.Total, result.Reachable))
		if result.TotalCapped {
			total += "+"
		}
		fmt.Fprintf(&out, "%s results for %q (showing %d-%d of %s, %d ms)\n", total, query, min(result.Offset+1, result.Offset+count), result.Offset+count, total, result.TookMS)
	}
	switch result.Degraded {
	case "meaning_timeout":
		out.WriteString("Searched by keyword only: meaning search timed out.\n")
	case "embedder_unavailable":
		out.WriteString("Searched by keyword only: meaning search was unavailable for this request.\n")
	case "indexes_building":
		out.WriteString("Search indexes are still being built after a deploy: keyword results may miss or misrank items.\n")
	case "meaning_partial":
		out.WriteString("Part of the meaning search did not run: some results were found by keyword only.\n")
	}
	switch result.RerankFallback {
	case "timed_out":
		out.WriteString("Kept the original result order: reranking timed out.\n")
	case "failed":
		out.WriteString("Kept the original result order: reranking failed.\n")
	}
	if result.Query.Broadened {
		out.WriteString("Search broadened: no result met the query conditions. These matches use its words without those conditions.\n")
	}
	if n := result.Query.WordsLeftOut; n > 0 {
		fmt.Fprintf(&out, "Keyword ranking left out %d words.\n", n)
	}
	for _, hit := range result.Items {
		fmt.Fprintln(&out, formatSearchMatch(hit.Owner, hit.Kind, hit.Snippet, hit.Href))
		if hit.Ask != nil {
			fmt.Fprintf(&out, "  Answer state: %s\n", hit.Ask.State)
		}
	}
	if count > 0 && result.Offset+count < result.Reachable {
		fmt.Fprintf(&out, "Next page: offset %d.\n", result.Offset+count)
	} else if result.Reachable < result.Total || result.TotalCapped {
		fmt.Fprintf(&out, "The pages reach only the best matches, %d of the total. Narrow the query or name a project to reach the rest.\n", result.Reachable)
	}
	return out.String()
}

func formatSearchMatch(owner wiresearch.SearchOwner, kind, snippet, href string) string {
	label := strings.TrimSpace(fmt.Sprintf("%s [%s] %s", owner.Key, owner.Status, owner.Title))
	if owner.Kind == "document" {
		label = fmt.Sprintf("dispatch://%s/artifact/%s [document] %s", owner.Project, owner.Slug, owner.Name)
	}
	snippet = html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(snippet))
	return fmt.Sprintf("%s - %s: %s -> %s", label, kind, snippet, href)
}
