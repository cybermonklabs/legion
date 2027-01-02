//go:build testhooks

package searchkit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type copyRecordArgument struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    string `json:"value"`
}

func copyRecordArguments(arguments []any) []copyRecordArgument {
	described := make([]copyRecordArgument, len(arguments))
	for at, argument := range arguments {
		value := fmt.Sprintf("%v", argument)
		if raw, ok := argument.([]byte); ok {
			value = string(raw)
		}
		described[at] = copyRecordArgument{Position: at + 1, Type: fmt.Sprintf("%T", argument), Value: value}
	}
	return described
}

func copyRecord(t *testing.T, name, sql string, arguments []any, more map[string]any) {
	line, err := json.Marshal(map[string]any{"name": name, "sql": sql, "args": copyRecordArguments(arguments), "more": more})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("RECORD-JSON " + string(line))
}

func TestRecordTheSplitStatementsForTheCopy(t *testing.T) {
	ctx := context.Background()
	engine := searchEngine{ranked: "alpha & beta", conditions: ""}
	viewer := model.Viewer{Person: "reader", Open: false, Restricted: true, Sees: []string{"PA", "PB"}, Lists: []string{}}
	forms := map[string]SearchParameters{
		"every":   {Text: "alpha beta", Kinds: SearchNoKind, Limit: 20, lists: SearchKindLists, Viewer: viewer},
		"project": {Text: "alpha beta", Project: "PA", Kinds: SearchNoKind, Limit: 20, lists: SearchKindLists, Viewer: viewer},
	}
	copyRecord(t, "engine", searchEngineReadingSQL, []any{"alpha beta"}, map[string]any{"ranked_words_max": SearchRankedWordsMax})
	copyRecord(t, "shares", searchBM25ProjectShares, []any{[]string{"PA"}}, map[string]any{"wide_share": searchBM25WideShare, "total_cap": searchTotalCap})
	copyRecord(t, "screen", searchCallerSeesSQL, []any{[]string{"issue"}, []string{"PA-1"}}, nil)
	copyRecord(t, "keyed_page", searchKeyedPageSQL, nil, nil)
	copyRecord(t, "plan_settings", searchBM25ReadPlanSettings, nil, map[string]any{"reset": searchBM25ReadPlanReset})
	for name, p := range forms {
		copyRecord(t, name+"/scan", "", nil, map[string]any{"read_scan": p.readScan(searchKeywordScan), "every_project_restricted": p.everyProjectOfARestrictedMember(), "names_projects": p.namesProjects()})
		for _, path := range []searchBM25Path{searchBM25Wide, searchBM25Narrow} {
			read, names := p.bm25Read(path, SearchWordsAlone)
			arguments := searchBM25ReadArguments(p, engine, names)
			copyRecord(t, fmt.Sprintf("%s/pick/%d", name, path), read, arguments, map[string]any{"names": names, "path": p.readPathName(path)})
			copyRecord(t, fmt.Sprintf("%s/pick_without/%d", name, path), p.bm25ReadWithout(path, len(arguments)), nil, nil)
		}
		read := searchBM25Read{engine: engine, lists: []string{"keyword"}, kinds: []string{"issue"}, ids: []string{"PA-1"}, written: []time.Time{time.Unix(0, 0).UTC()}}
		statement := p.keywordStatement()
		step, ok := searchKeyedStepOf(statement)
		base := searchQueryArguments(ctx, p)
		page := searchBM25StatementArguments(append([]any(nil), base...), p.beforeCount(read), false)
		copyRecord(t, name+"/rank", step.keys, page, map[string]any{"found": ok, "own": step.own, "count": step.count, "base_len": len(base)})
		keyed := appendSearchOrigins(ctx, []any{page[0], json.RawMessage(`[]`), p.Limit, p.queryReading().FirstTerm(), headlineOptions, p.Offset,
			refs.VisibilityArg(p.Who), access.VisibilityArgument(p.Viewer)}, p.Trees)
		copyRecord(t, name+"/keyed_page_args", "", append(keyed, int64(0)), nil)
		set, reset := p.countScan()
		copyRecord(t, name+"/count_keys", p.bm25CountKeys(), append(searchBM25CountArguments(p, engine), []string{}, []string{}, int64(searchTotalCap+1)),
			map[string]any{"set": set, "reset": reset, "author_first": p.countsAuthorFirst()})
	}
	t.Fail()
}
