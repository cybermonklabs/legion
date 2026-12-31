package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const githubFakeFile = "github-fake.json"

type githubFakeWindow struct {
	URL   string             `json:"url"`
	From  *githubfake.Counts `json:"from,omitempty"`
	To    *githubfake.Counts `json:"to,omitempty"`
	Error string             `json:"error,omitempty"`
}

func readGitHubFakeWindow(ctx context.Context, client *http.Client, url string, from, to time.Time, until func(context.Context, time.Time) bool) githubFakeWindow {
	read := func(at time.Time) (*githubfake.Counts, error) {
		if !until(ctx, at) {
			return nil, fmt.Errorf("the run ended before %s", at.UTC().Format(time.RFC3339))
		}
		body, err := getOK(ctx, client, strings.TrimSuffix(url, "/")+githubfake.CountsPath)
		if err != nil {
			return nil, err
		}
		defer func() { _ = body.Close() }()
		var counts githubfake.Counts
		if err := json.NewDecoder(body).Decode(&counts); err != nil {
			return nil, fmt.Errorf("the GitHub fake's counts at %s: %w", at.UTC().Format(time.RFC3339), err)
		}
		return &counts, nil
	}
	window := githubFakeWindow{URL: url}
	fromCounts, err := read(from)
	if err != nil {
		window.Error = err.Error()
		return window
	}
	toCounts, err := read(to)
	if err != nil {
		window.Error = err.Error()
		return window
	}
	window.From, window.To = fromCounts, toCounts
	return window
}

func githubFakeProcessReason(from, to *githubfake.Counts) string {
	switch {
	case from == nil || to == nil:
		return "the GitHub fake's process identity is missing at one end of the window"
	case from.Started.IsZero() || to.Started.IsZero():
		return "the GitHub fake's counts name no process start at one or both ends of the window"
	case !from.Started.Equal(to.Started):
		return fmt.Sprintf("the GitHub fake's process changed in the window: started %s at its start and %s at its end; no complete joined process history was recorded",
			from.Started.UTC().Format(time.RFC3339Nano), to.Started.UTC().Format(time.RFC3339Nano))
	default:
		return ""
	}
}

func graphQLPricingWindow(from, to *githubfake.Counts) (*githubfake.GraphQLPricing, string) {
	if from == nil || to == nil {
		return nil, ""
	}
	if reason := githubFakeProcessReason(from, to); reason != "" {
		return nil, reason
	}
	start, end := from.GraphQLPricing, to.GraphQLPricing
	switch {
	case start == nil && end == nil:
		return nil, "the GitHub fake's counts carry no GraphQL pricing metadata at the window's start and at its end"
	case start == nil:
		return nil, "the GitHub fake's counts carry no GraphQL pricing metadata at the window's start"
	case end == nil:
		return nil, "the GitHub fake's counts carry no GraphQL pricing metadata at the window's end"
	case start.TableSHA256 == "" && end.TableSHA256 == "":
		break
	case start.TableSHA256 == "":
		return nil, "the GitHub fake loaded no GraphQL cost table: its table hash is empty at the window's start"
	case end.TableSHA256 == "":
		return nil, "the GitHub fake loaded no GraphQL cost table: its table hash is empty at the window's end"
	case start.TableSHA256 != end.TableSHA256:
		return nil, fmt.Sprintf("the GraphQL cost table hash changed in the window: %s at its start and %s at its end", start.TableSHA256, end.TableSHA256)
	}
	priced, reason := requestsAdded(start.Priced, end.Priced, "priced GraphQL requests by kind")
	if reason != "" {
		return nil, reason
	}
	unpriced, reason := requestsAdded(start.Unpriced, end.Unpriced, "unpriced GraphQL requests by fingerprint")
	if reason != "" {
		return nil, reason
	}
	window := &githubfake.GraphQLPricing{TableSHA256: end.TableSHA256, Priced: priced, Unpriced: unpriced}
	if start.Formula == end.Formula {
		window.Formula = end.Formula
	}
	if end.TableSHA256 == "" {
		reason = "the GitHub fake loaded no GraphQL cost table: its table hash is empty at the window's start and at its end"
	}
	if len(unpriced) == 0 || window.Formula != "" {
		return window, reason
	}
	named := make([]string, 0, len(unpriced))
	for _, fingerprint := range sortedKeys(unpriced) {
		named = append(named, fmt.Sprintf("%s: %d", fingerprint, unpriced[fingerprint]))
	}
	if reason != "" {
		reason += "; "
	}
	return window, reason + "the window holds unpriced GraphQL requests, by fingerprint: " + strings.Join(named, ", ")
}

func pricedByFormula(p *githubfake.GraphQLPricing) string {
	if p == nil || p.Formula == "" || len(p.Unpriced) == 0 {
		return ""
	}
	table, formula := 0, 0
	for _, n := range p.Priced {
		table += n
	}
	for _, n := range p.Unpriced {
		formula += n
	}
	return fmt.Sprintf("%d of the window's %d GraphQL requests match no entry of the cost table and are charged what GitHub's published formula gives their text (%s)", formula, table+formula, p.Formula)
}

func requestsAdded(from, to map[string]int, noun string) (map[string]int, string) {
	for _, key := range sortedKeys(from) {
		if to[key] < from[key] {
			return nil, fmt.Sprintf("the GitHub fake's %s decreased in the window: %s went from %d to %d", noun, key, from[key], to[key])
		}
	}
	added := make(map[string]int, len(to))
	for key, count := range to {
		if window := count - from[key]; window > 0 {
			added[key] = window
		}
	}
	return added, ""
}

func backwardsGraphQLPoints(from, to *githubfake.Counts) string {
	for _, label := range sortedKeys(to.Installations) {
		start, end := from.Installations[label].GraphQL.Charged, to.Installations[label].GraphQL.Charged
		if end < start {
			return fmt.Sprintf("the GitHub fake's GraphQL points charged decreased in the window: %s went from %d to %d", label, start, end)
		}
	}
	return ""
}
