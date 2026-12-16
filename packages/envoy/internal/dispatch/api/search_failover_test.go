package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A search whose read a failover cuts runs it again from its begin on a new connection and
// answers (beginSearchScan, store.Pool.RunReadOnly). The search's meaning statement waits on
// embeddings, which the test holds (holdMeaningStatements); the test ends the backend that waits
// with pg_terminate_backend, which answers its client SQLSTATE 57P01 as a failover's shutdown
// does, and then lets embeddings go. The search answers 200 with the issue its meaning statement
// finds. A search whose transaction runs once answers that cut 500.
func TestASearchWhoseReadAFailoverCutsRunsAgainAndAnswers(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CUT", title, spec)
	processAllPending(t, database, embedder)
	ctx := context.Background()

	release := holdMeaningStatements(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, aliceSearch(ctx, "/api/v1/search", "q=wibbleflorp"))
		answered <- recorder
	}()
	pid := testwait.UntilPolling(t, 5*time.Millisecond, "the meaning statement to wait on embeddings", func() (int32, bool) {
		var pid int32
		err := database.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and pid <> pg_backend_pid() limit 1`).Scan(&pid)
		return pid, err == nil
	})
	var terminated bool
	if err := database.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("end the backend %d that runs the search's meaning statement: %t, %v", pid, terminated, err)
	}
	release()
	requireSearchAnswered(t, testwait.Receive(t, "the search whose read a failover cut to answer", answered), "", issue.Key)
}
