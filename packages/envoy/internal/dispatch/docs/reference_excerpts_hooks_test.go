//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Two builds serve one database during a release, and the build holding the reference-excerpts
// lease cannot read a document holding an element only the newer build knows. It defers such a
// document and leaves its mentions owed, for a build that reads it, and its batches move past
// it: twenty-five such documents, more than one batch, sort before a document it reads, and that
// document still gets its excerpt.
func TestTheExcerptLeaseHolderPassesOverDocumentsHoldingNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const newer = 25
	documents := make([]string, newer+1)
	for index := range documents {
		documents[index] = createProjectDocument(t, database, fmt.Sprintf("# Document %d\n\nSee dispatch://CORE-%d here.\n", index, index+1))
		if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`,
			documents[index], fmt.Sprintf("CORE-%d", index+1)); err != nil {
			t.Fatalf("index document %d: %v", index, err)
		}
	}
	slices.Sort(documents)
	readable := documents[newer]
	service := newExcerptService(t, database, nil)
	for _, document := range documents[:newer] {
		if err := service.InjectUnknownElementForTest(ctx, document); err != nil {
			t.Fatalf("write an element this build does not know into %s: %v", document, err)
		}
		if err := service.Evict(ctx, document); err != nil {
			t.Fatalf("evict %s: %v", document, err)
		}
		if _, _, err := service.TextWithBlocks(ctx, document); !errors.Is(err, ErrDocNewerContent) {
			t.Fatalf("read %s: %v, want ErrDocNewerContent", document, err)
		}
	}
	leases := excerptLeases(t, database)
	runExcerpts(t, func(ctx context.Context) {
		service.runReferenceExcerptReconciliation(ctx, leases, nil, excerptSchedule{minGap: 100 * time.Millisecond, retryBase: time.Hour})
	})

	waitFor(t, 20*time.Second, fmt.Sprintf("the document after %d documents holding newer content to be reconciled", newer),
		func() bool { return !isOwed(t, database, readable) })
	for _, document := range documents[:newer] {
		if version := excerptVersionOf(t, database, document); version != nil {
			t.Fatalf("a document holding newer content got an excerpt at version %d, want its mention owed", *version)
		}
	}
}
