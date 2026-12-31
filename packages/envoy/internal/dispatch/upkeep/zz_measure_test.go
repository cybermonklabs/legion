package upkeep_test

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func TestZZMeasureABatchOfLargeTexts(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	const issues = 300
	for range issues {
		f.create(t, "A large spec", "Small.")
	}
	drain(t, w, f)
	exec(t, f.Pool, `update artifact_versions v set markdown = body.text from (
		select a.id, (select string_agg(md5(a.id::text || n), '') from generate_series(1, 28125) n) as text from artifacts a where a.is_primary
	) body where v.artifact_id = body.id`)
	t.Logf("marks with text: %d, bytes: %s", number(t, f, `select count(*) from search_upkeep_marks where source = 'issue_text' and source = any($1)`, upkeep.OwnSources),
		textAt(t, f, `select sum(octet_length(markdown))::text from artifact_versions`))
	exec(t, f.Pool, `create table before_the_batch as select 1`)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	started := time.Now()
	batches := 0
	for {
		more, err := w.Batch(t.Context())
		must(t, err)
		batches++
		if !more {
			break
		}
	}
	took := time.Since(started)
	close(stop)
	<-done
	runtime.ReadMemStats(&after)
	t.Errorf("MEASURED batches=%d took=%s heap before=%d MiB peak=%d MiB allocated=%d MiB sys before=%d MiB after=%d MiB",
		batches, took, before.HeapAlloc>>20, peak.Load()>>20, (after.TotalAlloc-before.TotalAlloc)>>20, before.Sys>>20, after.Sys>>20)
	t.Logf("queued %d rows, %s bytes, wrong hashes %d", number(t, f, `select count(*) from embedding_queue where kind = 'issue'`),
		textAt(t, f, `select sum(octet_length(text_snapshot))::text from embedding_queue where kind = 'issue'`),
		number(t, f, `select count(*) from embedding_queue where kind = 'issue' and content_hash <> encode(sha256(convert_to(text_snapshot, 'UTF8')), 'hex')`))
}
