// Package speedcorpus writes the API tests' speed corpora: databases of production's counts and
// widths that the listing and read tests measure plans and buffer reads on. It imports no testing
// package, so a program that is no test, the Bazel action that archives a server holding a corpus
// (cmd/buildspeedcorpus), runs the same writes as a test's Fill.
package speedcorpus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Writer is the actor of each row a corpus writes.
const Writer = `{"kind":"user","id":"alice"}`

var (
	ProjectColumns = []string{"key", "name", "default_assignee", "next_number", "created_at"}
	NodeColumns    = []string{
		"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event",
	}
	TupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

// CopyRows copies rows into table's columns in one transaction with no statement timeout, and
// fails where fewer rows landed.
func CopyRows(ctx context.Context, database *store.Store, table string, columns []string, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	var landed int64
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		landed, err = tx.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
		return err
	}); err != nil {
		return fmt.Errorf("copy %d rows into %s: %w", len(rows), table, err)
	}
	if landed != int64(len(rows)) {
		return fmt.Errorf("%d of %d rows landed in %s", landed, len(rows), table)
	}
	return nil
}

// Project is a projects row (ProjectColumns) whose next number follows its issues.
func Project(key string, issues int, at time.Time) []any {
	return []any{key, key + " project", "alice", issues + 1, at}
}

// PriorityNode is a live priority's priority_nodes row (NodeColumns).
func PriorityNode(id, title, description, owner, rank string, at time.Time) ([]any, error) {
	attributes, err := json.Marshal(map[string]string{
		prioritystore.AttributeTitle:       title,
		prioritystore.AttributeDescription: description,
		prioritystore.AttributeOwner:       owner,
		prioritystore.AttributeRank:        rank,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the attributes of %s: %w", id, err)
	}
	return []any{
		prioritystore.KindPriority, id, prioritystore.KindPriority, prioritystore.VisibilityProject,
		prioritystore.StateLive, string(attributes), at, Writer, prioritystore.NoEvent,
	}, nil
}

// AdvancesTuple is the asserted priority_tuples row (TupleColumns) of issueKey advancing priority.
func AdvancesTuple(issueKey, priority string, at time.Time) []any {
	return []any{
		prioritystore.KindIssue, issueKey, prioritystore.RelationAdvances,
		prioritystore.KindPriority, priority, at, Writer, prioritystore.NoEvent, true,
	}
}

// RetractedAdvancesTuple is AdvancesTuple, retracted.
func RetractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	tuple := AdvancesTuple(issueKey, priority, at)
	tuple[slices.Index(TupleColumns, "asserted")] = false
	return tuple
}

// IssueKey is the key of project's issue number.
func IssueKey(project string, number int) string {
	return fmt.Sprintf("%s-%d", project, number)
}

// Rank is the rank of the issue at index, in index order.
func Rank(index int) string {
	return fmt.Sprintf("%08d", index)
}
