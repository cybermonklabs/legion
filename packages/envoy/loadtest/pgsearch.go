package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	searchKindUnmapped = "unmapped"
	// searchVectorsMark ends the shape of a search that also read meaning_vectors, in statements of their own.
	searchVectorsMark = "+vectors"
)

type searchStatementKind struct {
	Name    string
	Markers [][]string
	Without string
	Shapes  []string
	Routes  []string
}

var (
	keywordShapes = []string{"keyword", "keyword-degraded", "keyword-busy"}
	presentShapes = append(slices.Clone(keywordShapes), "meaning-every", "meaning-scoped", "meaning-joined")
	pastShapes    = []string{"meaning-as-of", "meaning-as-of-scoped"}
)

var searchStatementKinds = []searchStatementKind{
	{Name: "past-time", Shapes: pastShapes, Markers: [][]string{{"text_matched as materialized ("}}},
	{Name: "near-copy", Markers: [][]string{{"quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf"}}},
	{Name: "related", Routes: []string{"GET /api/v1/projects/{key}/related", "POST /api/v1/projects/{key}/related", "POST /api/v2/projects/{key}/related-searches"},
		Markers: [][]string{{"term_weights as materialized ("}, {"text_lexemes as ("}, {"s.search @@ quote_literal(l.lexeme)::tsquery"}, {"from other_project_candidates"}}},
	{Name: "meaning-vectors", Shapes: []string{searchVectorsMark}, Markers: [][]string{{"/* meaning "}}},
	{Name: "meaning-scoped", Shapes: []string{"meaning-scoped"}, Markers: [][]string{
		{"<=> $9::vector", "and e.project_key = $2"}, {"<=> $9::vector", "e.project_key = any($2::text[])"}}},
	{Name: "meaning-every", Shapes: []string{"meaning-every"}, Markers: [][]string{
		{"<=> $9::vector", "meaning_issue_unlabelled as materialized ("}, {"<=> $9::vector", "meaning_comment_candidates as ( select e.id as window_id"}}},
	{Name: "meaning-joined", Shapes: []string{"meaning-joined"}, Markers: [][]string{
		{"<=> $9::vector", "select i.key as issue_key, i.key as id, i.title as issue_title"}, {"<=> $9::vector", "meaning_comment_candidates as ( select c.issue_key, c.artifact_id"}}},
	{Name: "keyword-page", Shapes: keywordShapes, Without: " <=> ", Markers: [][]string{{"keyword_top as ("}}},
	{Name: "keyword-read", Shapes: presentShapes, Without: "keyword_top as (", Markers: [][]string{
		{"row_number() over (order by b.score, b.written_at desc, b.id)"}, {"<@> to_bm25query("}, {"builtin_words as materialized ("}}},
	{Name: "keyword-count", Shapes: presentShapes, Without: "keyword_top as (", Markers: [][]string{{"select count(*) from (select ", " from search_items s where "}}},
	{Name: "query-reading", Shapes: append(slices.Clone(presentShapes), pastShapes...), Markers: [][]string{
		{"querytree(q.full)"}, {"select numnode(websearch_to_tsquery("}, {"coalesce(sum(m.frequency), "}}},
}

var searchOperators = []string{" @@ ", " <=> ", " <@> ", "tsquery("}

func searchKindOf(query string) string {
	text := strings.Join(strings.Fields(query), " ")
	holds := func(marker string) bool { return strings.Contains(text, marker) }
	for _, kind := range searchStatementKinds {
		if kind.Without != "" && holds(kind.Without) {
			continue
		}
		if slices.ContainsFunc(kind.Markers, func(all []string) bool {
			return !slices.ContainsFunc(all, func(marker string) bool { return !holds(marker) })
		}) {
			return kind.Name
		}
	}
	if slices.ContainsFunc(searchOperators, holds) {
		return searchKindUnmapped
	}
	return ""
}

type searchCost struct {
	Kind            string  `json:"kind"`
	Calls           int64   `json:"calls"`
	ExecMs          float64 `json:"exec_ms"`
	IOMs            float64 `json:"io_ms"`
	LockMs          float64 `json:"lock_ms"`
	ParallelWorkers int64   `json:"parallel_workers"`
	ProcessorMs     float64 `json:"processor_ms"`
	PerSecond       float64 `json:"per_second"`
	Cores           float64 `json:"cores"`
}

func searchCosts(start, end []pgStatementReading, lockMs map[int64]float64, window time.Duration) ([]searchCost, error) {
	if window <= 0 {
		return nil, fmt.Errorf("the statements' window is %s, so no search has a rate", window)
	}
	before, after := sumStatementsByQueryID(start), sumStatementsByQueryID(end)
	byKind := map[string]*searchCost{}
	var faults []error
	for _, id := range sortedKeys(after) {
		s, base := after[id], before[id]
		calls := s.Calls - base.Calls
		if s.SearchKind == "" || calls == 0 {
			continue
		}
		if calls < 0 {
			faults = append(faults, fmt.Errorf("the search statement of queryid %d counts %d calls at the window's end and %d at its start: its statistics were reset", id, s.Calls, base.Calls))
			continue
		}
		if s.SearchKind == searchKindUnmapped {
			faults = append(faults, fmt.Errorf("the statement of queryid %d searches, with %d calls and %.1f ms in the window, and is of no kind that loadgen knows: %s",
				id, calls, s.TotalExecTime-base.TotalExecTime, clipText(strings.Join(strings.Fields(s.Query), " "))))
			continue
		}
		c := byKind[s.SearchKind]
		if c == nil {
			c = &searchCost{Kind: s.SearchKind}
			byKind[s.SearchKind] = c
		}
		c.Calls += calls
		c.ExecMs += s.TotalExecTime - base.TotalExecTime
		c.IOMs += s.IOTime - base.IOTime
		c.LockMs += lockMs[id]
		c.ParallelWorkers += s.ParallelWorkers - base.ParallelWorkers
	}
	var out []searchCost
	for _, kind := range searchStatementKinds {
		c := byKind[kind.Name]
		if c == nil {
			continue
		}
		processor := c.ExecMs - c.IOMs - c.LockMs
		if processor < 0 {
			faults = append(faults, fmt.Errorf("the I/O time (%.1f ms) and the lock time (%.1f ms) of %s are more than its execution time (%.1f ms), so its processor time is unknown: "+
				"the I/O time counts that of the %d parallel workers it launched, the execution time that of the leading process alone, and the lock time is sampled",
				c.IOMs, c.LockMs, c.Kind, c.ExecMs, c.ParallelWorkers))
			continue
		}
		c.ProcessorMs = processor / float64(c.Calls)
		c.PerSecond = float64(c.Calls) / window.Seconds()
		c.Cores = c.ProcessorMs * c.PerSecond / 1000
		out = append(out, *c)
	}
	return out, errors.Join(faults...)
}
