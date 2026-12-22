package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readLivePriorityIDs(ctx context.Context, database *store.Store) ([]string, error) {
	nodes, err := prioritystore.List(ctx, database.Pool)
	if err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	ids := make([]string, len(nodes))
	for i, node := range nodes {
		ids[i] = node.ID
	}
	return ids, nil
}

func readPriorityCorpusSeed(ctx context.Context, database *store.Store, priorities []string) (keys, ids []string, err error) {
	rows, err := database.Pool.Query(ctx,
		`with recursive `+priorityMemberTerms+` select key, priority from members_seed order by key, priority`, priorities)
	if err != nil {
		return nil, nil, fmt.Errorf("read the relations of the corpus's priorities: %w", err)
	}
	defer rows.Close()
	keys, ids = []string{}, []string{}
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, nil, fmt.Errorf("read a relation of the corpus's priorities: %w", err)
		}
		keys, ids = append(keys, key), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the relations of the corpus's priorities: %w", err)
	}
	return keys, ids, nil
}

func readNewestEventTimes(ctx context.Context, database *store.Store, statement string, seedKeys, seedIDs, projects []string) (map[string]time.Time, error) {
	rows, err := database.Pool.Query(ctx, statement, seedKeys, seedIDs, projects)
	if err != nil {
		return nil, fmt.Errorf("run the newest event statement: %w", err)
	}
	defer rows.Close()
	times := map[string]time.Time{}
	for rows.Next() {
		var id string
		var newest *time.Time
		if err := rows.Scan(&id, &newest); err != nil {
			return nil, fmt.Errorf("read a row of the newest event statement: %w", err)
		}
		if newest == nil {
			return nil, fmt.Errorf("the newest event statement answers %s with no time", id)
		}
		if _, twice := times[id]; twice {
			return nil, fmt.Errorf("the newest event statement answers %s twice", id)
		}
		times[id] = *newest
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows of the newest event statement: %w", err)
	}
	return times, nil
}

func readPriorityNewestEvents(ctx context.Context, database *store.Store, statement string, priorities, projects []string) (map[string]time.Time, error) {
	var answer priorityReadAnswer
	if err := database.Pool.QueryRow(ctx, statement, priorities, projects).Scan(answer.targets()...); err != nil {
		return nil, fmt.Errorf("run the priorities read's statement: %w", err)
	}
	times := make(map[string]time.Time, len(answer.newest))
	for _, newest := range answer.newest {
		if newest.At == nil {
			return nil, fmt.Errorf("the priorities read's statement answers %s with no time", newest.Priority)
		}
		if _, twice := times[newest.Priority]; twice {
			return nil, fmt.Errorf("the priorities read's statement answers %s twice", newest.Priority)
		}
		times[newest.Priority] = *newest.At
	}
	return times, nil
}

// readBM25MeasurementArguments reads the page statement's inputs exactly as the search
// builds them, without draining or writing any corpus rows.
func readBM25MeasurementArguments(ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) ([]any, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the bm25 read's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25InBareTransaction(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		return nil, fmt.Errorf("run the bm25 read for %q: %w", parameters.text, err)
	}
	if read, err = countBM25(ctx, tx, parameters, read); err != nil {
		return nil, fmt.Errorf("run the capped count for %q: %w", parameters.text, err)
	}
	return searchBM25StatementArguments(arguments, read), nil
}

func readBM25InBareTransaction(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		return searchBM25Read{}, err
	}
	return readBM25(ctx, tx, parameters, bound)
}

func readSearchPath(ctx context.Context, database *store.Store, parameters searchParameters) (searchBM25Path, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		return 0, fmt.Errorf("read %q: %w", parameters.text, err)
	}
	return searchBM25PathFor(ctx, tx, parameters, engine)
}

// backlogMoveIndex is the partial index on events (issue_key, seq) whose predicate is the lateral's
// own conditions on the event: its type issue.updated, its changed list naming status, and its
// status backlog or icebox.
const backlogMoveIndex = "events_backlog_moves"

// dropBacklogMoveIndex drops backlogMoveIndex in a reading's transaction, which is rolled back: the
// setup of a reading on the schema of main, and the first statement of each control that builds
// another index under its name (backlogMoveSchemas).
const dropBacklogMoveIndex = "drop index " + backlogMoveIndex

// projectListingArguments are the arguments the listing route binds for
// `?project=<project>&moved=<moved>` (listIssues): no filter but the project, the gate of the
// move read ($14) moved, `own` ($15) false, and the two strings of the label filter's map ($16,
// $17) empty, as labelFoldMap answers them for a request that names no label. The three times it
// names none of, updated_since and the closed window's two ends, are typed nils: pgx sends one as
// null, as it sends an untyped nil, and benchtime.PreparedArguments writes one as a timestamptz
// null.
func projectListingArguments(project string, moved bool) []any {
	return []any{project, []string{}, "", (*time.Time)(nil), []string{}, false, []int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, moved, false, "", ""}
}

type analyzedNode struct {
	NodeType         string         `json:"Node Type"`
	Relationship     string         `json:"Parent Relationship,omitempty"`
	SubplanName      string         `json:"Subplan Name,omitempty"`
	RelationName     string         `json:"Relation Name,omitempty"`
	IndexName        string         `json:"Index Name,omitempty"`
	CTEName          string         `json:"CTE Name,omitempty"`
	ScanDirection    string         `json:"Scan Direction,omitempty"`
	IndexCond        string         `json:"Index Cond,omitempty"`
	Filter           string         `json:"Filter,omitempty"`
	SortKey          []string       `json:"Sort Key,omitempty"`
	Rows             float64        `json:"Actual Rows"`
	Loops            float64        `json:"Actual Loops"`
	TotalTime        float64        `json:"Actual Total Time,omitempty"`
	HeapFetches      float64        `json:"Heap Fetches,omitempty"`
	RemovedByFilter  float64        `json:"Rows Removed by Filter,omitempty"`
	RemovedByJoin    float64        `json:"Rows Removed by Join Filter,omitempty"`
	RemovedByRecheck float64        `json:"Rows Removed by Index Recheck,omitempty"`
	SharedHitBlocks  float64        `json:"Shared Hit Blocks,omitempty"`
	SharedReadBlocks float64        `json:"Shared Read Blocks,omitempty"`
	TempReadBlocks   float64        `json:"Temp Read Blocks,omitempty"`
	TempWriteBlocks  float64        `json:"Temp Written Blocks,omitempty"`
	Plans            []analyzedNode `json:"Plans,omitempty"`
}

// documentSearchSeen is the acting credential, the caller's viewer and the snippet-origin flag and
// cut every statement of this build binds after its own parameters (refs.VisibilityArg,
// access.VisibilityArgument, appendSearchOrigins): these reads act for a credential that proves no
// author, which is what a read of a corpus holding no author-private node answers for anyone, for
// the server's viewer, which sees every project, and request no display trees. Search's own two
// statements take them from searchQueryArguments; the related-item check's four are bound by hand
// here, as the check binds them.
func documentSearchSeen() []any {
	return appendSearchOrigins(context.Background(),
		[]any{refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(*model.ServerViewer)}, false)
}

// name is the node as a failure cites it: the type, and the relation or index it reads.
func (node analyzedNode) name() string {
	described := node.NodeType
	if node.RelationName != "" {
		described += " on " + node.RelationName
	}
	if node.IndexName != "" {
		described += " using " + node.IndexName
	}
	return described
}

// everyNode is every node of the plan, the CTE and subplan subtrees included.
func (node analyzedNode) everyNode() []analyzedNode {
	nodes := []analyzedNode{node}
	for _, child := range node.Plans {
		nodes = append(nodes, child.everyNode()...)
	}
	return nodes
}
