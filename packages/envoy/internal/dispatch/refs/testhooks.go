//go:build testhooks

package refs

import (
	"context"
	"os"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GateKeepsKindsEnvForTest names node kinds, with a space between them, that the gate (gateKeeps)
// keeps the predicate of, as if the store admitted `author` on them too. Statements are rendered
// once for a process, so a test sets it for a child process.
const GateKeepsKindsEnvForTest = "DISPATCH_TEST_GATE_KEEPS_KINDS"

func init() {
	named := strings.Fields(os.Getenv(GateKeepsKindsEnvForTest))
	if len(named) == 0 {
		return
	}
	storeAdmitsAuthor = sync.OnceValues(func() ([]string, string) {
		kinds := append(graphstore.AuthorOnlyKinds(), named...)
		return kinds, store.QuoteLiterals(kinds)
	})
}

type keptCountHooks struct {
	// BeforeCommit runs inside a unit that counted asks, after it wrote their counts and deleted
	// their marks and before it commits.
	BeforeCommit func(asks []string)
}

func (h keptCountHooks) runBeforeCommit(asks []string) {
	if h.BeforeCommit != nil {
		h.BeforeCommit(asks)
	}
}

type staleExcerptsSeams struct {
	batch   int
	locked  func(tx pgx.Tx, documents []string)
	between func(documents []string)
}

type staleExcerptsSeamsKey struct{}

func withStaleExcerptsSeams(ctx context.Context, seams staleExcerptsSeams) context.Context {
	return context.WithValue(ctx, staleExcerptsSeamsKey{}, seams)
}

func staleExcerptsSeamsOf(ctx context.Context) staleExcerptsSeams {
	seams, _ := ctx.Value(staleExcerptsSeamsKey{}).(staleExcerptsSeams)
	return seams
}

func (s staleExcerptsSeams) runBeforeFirstBatch(size *int) {
	if s.batch > 0 {
		*size = s.batch
	}
}

func (s staleExcerptsSeams) runAfterOwnersLocked(tx pgx.Tx, documents []string) {
	if s.locked != nil {
		s.locked(tx, documents)
	}
}

func (s staleExcerptsSeams) runAfterBatch(documents []string) {
	if len(documents) > 0 && s.between != nil {
		s.between(documents)
	}
}

// CountStatement is a test's rewrite of a count's statement: given the statement this build sends
// for toKind's addresses (backlinkCountSQL), with the kinds it excludes and whether it binds one
// address as itself, it answers the statement to send in its place, which binds the same
// parameters. Tests compare route answers against frozen statements from main at 16d6d3e2 and
// 1c54deae, and use the frozen statements as slow controls for count plan checks.
type CountStatement func(statement, toKind string, excludeKinds []string, one bool) string

// countStatementKey is the context key WithCountStatement stores a rewrite under.
type countStatementKey struct{}

// WithCountStatement is ctx with rewrite, which every count read under it (BacklinkCounts,
// QueueBacklinkCounts) sends its statement through. Only a test sets it: no code of Dispatch
// does, so every count a deployment reads is backlinkCountSQL's.
func WithCountStatement(ctx context.Context, rewrite CountStatement) context.Context {
	return context.WithValue(ctx, countStatementKey{}, rewrite)
}

func runBeforeCountStatement(ctx context.Context, statement *string, toKind string, excludeKinds []string, one bool) {
	if rewrite, ok := ctx.Value(countStatementKey{}).(CountStatement); ok {
		*statement = rewrite(*statement, toKind, excludeKinds, one)
	}
}

// BacklinkCounts is QueueBacklinkCounts's count without the edges of excludeKinds, sent on q as a
// pipeline of its own.
func BacklinkCounts(
	ctx context.Context,
	q BatchQueryer,
	who model.Actor,
	toKind string,
	ids []string,
	excludeKinds []string,
) (map[string]int, error) {
	counts := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, excludeKinds)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	queueCountStatement(batch, toKind, statement, args, counts)
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return counts, nil
}

// ReadByEveryReader is whether the access rule of kind admits every reader (everyReader): no
// project, document or person holds a node of it from anyone.
func ReadByEveryReader(kind string) bool {
	entry, held := nodeRegistry[kind]
	return held && entry.access != nil && entry.access("id", false, func() string { return "$1" }) == everyRowTrue
}
