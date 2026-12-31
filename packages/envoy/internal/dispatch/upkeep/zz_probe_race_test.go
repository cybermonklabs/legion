package upkeep_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProbeEditsBesideTheBatchesKeepHashAndTextTogether(t *testing.T) {
	for _, way := range []string{"the API", "raw statements"} {
		t.Run("bodies through "+way, func(t *testing.T) { probeRace(t, way == "the API") })
	}
}

func probeRace(t *testing.T, api bool) {
	t.Helper()
	var accepted atomic.Int32
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issues := make([]model.Issue, 6)
	for i := range issues {
		issues[i] = f.create(t, fmt.Sprintf("Race %d", i), "Small.")
	}
	drain(t, w, f)
	exec(t, f.Pool, `create table probe_writes (n bigint generated always as identity, id text, hash text, body text);
		create function probe_write() returns trigger language plpgsql as $$ begin
			insert into public.probe_writes (id, hash, body) values (new.id, new.content_hash, new.text_snapshot);
			return null; end $$;
		create trigger probe_write after insert or update on embedding_queue for each row execute function probe_write()`)
	const edits = 40
	var writers sync.WaitGroup
	for i, issue := range issues {
		writers.Go(func() {
			for n := range edits {
				<-f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": fmt.Sprintf("Race %d é 🚀 %d", i, n)})
			}
		})
		writers.Go(func() {
			doc, last := "/api/v1/artifacts/"+issue.PrimaryArtifactID, "Small."
			for n := range edits {
				if api {
					next := fmt.Sprintf("Body %d e\u0301 🚀 %d.", i, n)
					edited := <-f.asyncRequest(t, http.MethodPost, doc+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": last, "with": next}}})
					if edited.Code == http.StatusOK {
						last = next
						accepted.Add(1)
					}
					<-f.asyncRequest(t, http.MethodPost, doc+"/versions", map[string]any{"summary": "Checkpoint"})
					continue
				}
				_, err := f.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`,
					issue.PrimaryArtifactID, fmt.Sprintf("Body %d e\u0301 %d", i, n))
				if err != nil {
					t.Errorf("edit a body: %v", err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()
	batches := 0
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		if _, err := w.Batch(t.Context()); err != nil {
			t.Errorf("batch: %v", err)
		}
		batches++
	}
	drain(t, w, f)
	rows, err := f.Pool.Query(t.Context(), `select id, hash, body from probe_writes order by n`)
	must(t, err)
	var id, own, body string
	total, wrong := 0, 0
	_, err = pgx.ForEachRow(rows, []any{&id, &own, &body}, func() error {
		total++
		if hash(body) != own {
			wrong++
		}
		return nil
	})
	must(t, err)
	for _, issue := range issues {
		requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	}
	t.Logf("RACE api=%t accepted=%d batches=%d queue writes=%d with another text's hash=%d", api, accepted.Load(), batches, total, wrong)
	if wrong != 0 || total < 4*len(issues) {
		t.Errorf("%d of %d queue writes hold a text that is not the hash's", wrong, total)
	}
}
