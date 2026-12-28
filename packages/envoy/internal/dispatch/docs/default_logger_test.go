package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets the process's default logger (logtest.SetDefault), which is what it tests.
func TestAServiceWithNoLoggerWritesWhereTheDefaultPointsAtEachLine(t *testing.T) {
	ctx := context.Background()
	setDefault := func(t *testing.T) *storetest.LockedLog {
		logs, logger := testLogger(slog.LevelWarn)
		logtest.SetDefault(t, logger.Handler())
		return logs
	}
	const unstored = 9
	failed := func(artifactID string) string {
		return `level=WARN msg="dispatch: a document room failed" room=` + artifactID + ` error=unclassified`
	}
	unhashed := func(t *testing.T, artifactID string, review model.ArtifactReview) string {
		t.Helper()
		if review.ID == "" || review.ContentSHA256 != nil {
			t.Fatalf("the review of a version the document never stored = %#v, want one recorded with no content hash", review)
		}
		return fmt.Sprintf(`level=WARN msg="dispatch: review recorded with no content hash: the version names no stored text" artifact=%s version=%d review=%s`,
			artifactID, unstored, review.ID)
	}

	t.Run("a service built with no logger writes to the default set after it", func(t *testing.T) {
		service, artifactID := newTestService(t)
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load live document: %v", err)
		}
		defaults := setDefault(t)
		service.failRoom(artifactID, errors.New("a cause the log names by its class"))
		logtest.AwaitLogged(t, defaults, "the room's failure in the default set after New", failed(artifactID))
	})

	t.Run("a service built with a logger writes to it, its ledger's review included", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID := newTestServiceTo(t, logger)
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load live document: %v", err)
		}
		artifact, _, err := reviewedArtifact(ctx, service.store.Pool, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		defaults := setDefault(t)
		service.failRoom(artifactID, errors.New("a cause the log names by its class"))
		var review model.ArtifactReview
		joined(t, service, func(ctx context.Context, _ pgx.Tx) error {
			ledger := ledgerFrom(ctx)
			return ledger.Queue(func(b *store.WriteBatch) error {
				return ledger.QueueReview(b, service.events, artifact, unstored, "approved", ReviewKindPerson,
					model.Actor{Kind: "user", ID: "alice"}, nil, nil, func(written model.ArtifactReview, _ model.Event) {
						review = written
					})
			})
		})
		logtest.AwaitLogged(t, logs, "the room's failure and the review's warning in the service's logger",
			failed(artifactID), unhashed(t, artifactID, review))
		if got := defaults.Lines(artifactID); got != "" {
			t.Errorf("the default holds lines of the document of a service built with a logger:\n%s", got)
		}
	})

	t.Run("a review queued with no ledger writes to the default set after it", func(t *testing.T) {
		database, artifact := reviewHashFixture(t)
		defaults := setDefault(t)
		review, _ := writeHashReview(t, database, artifact, unstored)
		logtest.AwaitLogged(t, defaults, "the review's warning in the default set before it was queued",
			unhashed(t, artifact.ID, review))
	})
}
