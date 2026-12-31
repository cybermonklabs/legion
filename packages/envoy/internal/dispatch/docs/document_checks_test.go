package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const documentChecksConnections = 3

type acquireCounts struct{ acquired, empty, canceled int64 }

func acquireCountsOf(pool *pgxpool.Pool) acquireCounts {
	stat := pool.Stat()
	return acquireCounts{acquired: stat.AcquireCount(), empty: stat.EmptyAcquireCount(), canceled: stat.CanceledAcquireCount()}
}

func TestALoadTakesNoDocumentChecksConnection(t *testing.T) {
	t.Parallel()
	if store.DocumentChecksPoolSize != documentChecksConnections {
		t.Fatalf("the pool of the document checks holds %d connections, and the tests of the short reads fill %d", store.DocumentChecksPoolSize, documentChecksConnections)
	}
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "loaded")
	appendUpdates(t, versioned, artifactID, newProofHistory(t, 101).write("A document that loads.\n"))
	checks, err := database.Pool.DocumentChecks()
	if err != nil {
		t.Fatalf("open the pool of the document checks: %v", err)
	}
	if head, err := versioned.Head(context.Background(), artifactID); err != nil || head != 1 {
		t.Fatalf("the document's head = %d, %v; want 1", head, err)
	}
	before := acquireCountsOf(checks)
	if before.acquired == 0 {
		t.Fatal("a check of the head took no connection of the pool, so the count below shows nothing")
	}
	if loaded := loadDocument(t, versioned, artifactID); loaded.Doc == nil {
		t.Fatal("the load found no document")
	}
	if _, err := versioned.Load(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's state: %v", err)
	}
	if after := acquireCountsOf(checks); after != before {
		t.Fatalf("two loads moved the counts of the document checks' pool from %+v to %+v, want no change", before, after)
	}
}
