package mergebotgithub_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func mainRecordArtifact(id, run int64, created string, zipped []byte) map[string]any {
	return map[string]any{"id": id, "name": "main-record", "created_at": created, "size_in_bytes": len(zipped), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped)), "workflow_run": map[string]any{"id": run}}
}

func TestFlakyRecordLookupFetchesOnlyTheNewestRelevantProducer(t *testing.T) {
	t.Parallel()
	zipped := stagingZip(t, "main-record.json", recordFixture(t))
	var mu sync.Mutex
	var producers []int64
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/artifacts":
			// Listing order is deliberately oldest first. Its producer cannot affect the cutoff.
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "artifacts": []any{mainRecordArtifact(1, 10, "2026-12-08T23:59:59Z", zipped), mainRecordArtifact(2, 20, "2026-12-09T02:00:00Z", zipped)}})
		case "/repos/" + repo + "/actions/runs/10", "/repos/" + repo + "/actions/runs/20":
			id := int64(20)
			if strings.HasSuffix(r.URL.Path, "/10") {
				id = 10
			}
			mu.Lock()
			producers = append(producers, id)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "path": mergebotgithub.MainRecordWorkflow, "head_branch": "main", "head_repository": map[string]any{"full_name": repo}, "conclusion": "success"})
		case "/repos/" + repo + "/actions/artifacts/2/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/2"))
			w.WriteHeader(http.StatusFound)
		case "/storage/2":
			_, _ = w.Write(zipped)
		default:
			t.Errorf("unexpected record request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	record, err := mergebotgithub.NewFlakyRecord(client).Read(t.Context(), repo, time.Time{})
	if err != nil || !record.ReadThrough.Equal(recordTime("2026-12-09T00:00:00Z")) {
		t.Fatalf("newest record = %+v, %v", record, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(producers, []int64{20}) {
		t.Fatalf("producer reads = %v, want [20]", producers)
	}
}

func TestFlakyRecordLookupReadsASharedProducerOnce(t *testing.T) {
	t.Parallel()
	zipped := stagingZip(t, "main-record.json", recordFixture(t))
	var producerReads atomic.Int64
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "artifacts": []any{mainRecordArtifact(1, 10, "2026-12-09T01:00:00Z", zipped), mainRecordArtifact(2, 10, "2026-12-09T02:00:00Z", zipped)}})
		case "/repos/" + repo + "/actions/runs/10":
			producerReads.Add(1)
			_, _ = fmt.Fprintf(w, `{"id":10,"path":%q,"head_branch":"main","head_repository":{"full_name":%q},"conclusion":"success"}`, mergebotgithub.MainRecordWorkflow, repo)
		case "/repos/" + repo + "/actions/artifacts/1/zip", "/repos/" + repo + "/actions/artifacts/2/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/record"))
			w.WriteHeader(http.StatusFound)
		case "/storage/record":
			_, _ = w.Write(zipped)
		default:
			t.Errorf("unexpected record request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	if _, err := mergebotgithub.NewFlakyRecord(client).Read(t.Context(), repo, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := producerReads.Load(); got != 1 {
		t.Fatalf("shared producer reads = %d, want 1", got)
	}
}

func TestFlakyRecordRechecksProducerConclusionWithCachedBytes(t *testing.T) {
	t.Parallel()
	zipped := stagingZip(t, "main-record.json", recordFixture(t))
	var failed atomic.Bool
	var producerReads, downloads atomic.Int64
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{mainRecordArtifact(1, 10, "2026-12-09T02:00:00Z", zipped)}})
		case "/repos/" + repo + "/actions/runs/10":
			producerReads.Add(1)
			conclusion := "success"
			if failed.Load() {
				conclusion = "failure"
			}
			_, _ = fmt.Fprintf(w, `{"id":10,"path":%q,"head_branch":"main","head_repository":{"full_name":%q},"conclusion":%q}`, mergebotgithub.MainRecordWorkflow, repo, conclusion)
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/record"))
			w.WriteHeader(http.StatusFound)
		case "/storage/record":
			downloads.Add(1)
			_, _ = w.Write(zipped)
		default:
			t.Errorf("unexpected record request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	reader := mergebotgithub.NewFlakyRecord(client)
	if _, err := reader.Read(t.Context(), repo, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(t.Context(), repo, time.Time{}); err != nil {
		t.Fatal(err)
	}
	failed.Store(true)
	if _, err := reader.Read(t.Context(), repo, time.Time{}); err == nil {
		t.Fatal("a changed producer conclusion reused earlier eligibility")
	}
	if producerReads.Load() != 3 || downloads.Load() != 1 {
		t.Fatalf("producer reads=%d, downloads=%d; want fresh producer facts and cached bytes", producerReads.Load(), downloads.Load())
	}
}

func TestFlakyRecordByteCacheEvictsBeforeExceedingItsBound(t *testing.T) {
	t.Parallel()
	// Two 9 MiB records cannot both stay in the 16 MiB cache. Padding remains valid JSON.
	data := append(recordFixture(t), bytes.Repeat([]byte(" "), 9<<20)...)
	zipped := stagingZip(t, "main-record.json", data)
	var artifact atomic.Int64
	artifact.Store(1)
	var downloads atomic.Int64
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{mainRecordArtifact(artifact.Load(), 10, "2026-12-09T02:00:00Z", zipped)}})
		case "/repos/" + repo + "/actions/runs/10":
			_, _ = fmt.Fprintf(w, `{"id":10,"path":%q,"head_branch":"main","head_repository":{"full_name":%q},"conclusion":"success"}`, mergebotgithub.MainRecordWorkflow, repo)
		case "/repos/" + repo + "/actions/artifacts/1/zip", "/repos/" + repo + "/actions/artifacts/2/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/record"))
			w.WriteHeader(http.StatusFound)
		case "/storage/record":
			downloads.Add(1)
			_, _ = w.Write(zipped)
		default:
			t.Errorf("unexpected record request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	reader := mergebotgithub.NewFlakyRecord(client)
	for i, id := range []int64{1, 1, 2, 1} {
		artifact.Store(id)
		if _, err := reader.Read(t.Context(), repo, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if i == 1 && downloads.Load() != 1 {
			t.Fatal("unchanged artifact bytes were not cached")
		}
	}
	if got := downloads.Load(); got != 3 {
		t.Fatalf("artifact downloads = %d, want 3 after eviction", got)
	}
}
