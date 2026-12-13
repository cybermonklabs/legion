package envoyload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func requireConsumerPage(t *testing.T, store memoryStore, page consumerPageRecord, want []byte) {
	t.Helper()
	if page.Raw == nil || page.Error != "" {
		t.Fatalf("page evidence = %+v, want the stored accepted reply", page)
	}
	data, err := store.ReadObject(context.Background(), page.Raw.Object, page.Raw.ObjectGeneration)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("stored page = %q (%v), want exact reply %q", data, err, want)
	}
	sum := sha256.Sum256(want)
	if page.Raw.SHA256 != hex.EncodeToString(sum[:]) || page.Raw.Bytes != uint64(len(want)) || page.Raw.ObjectGeneration == "" {
		t.Fatalf("page reference = %+v, want the exact reply's hash, length and generation", page.Raw)
	}
}

func TestConsumerPagingCountsDistinctMissingNamesAndOfflinePlaceholders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pages := [][]byte{
			[]byte(` {"type":"io.nats.jetstream.api.v1.consumer_list_response", "total":6,"offset":0,"limit":256,"consumers":[{"stream_name":"ENVOY_NOTIFICATIONS","name":"a"},{"config":{"name":"b"}},{"name":"c"}],"missing":["b","b","c"],"offline":{"c":"unsupported consumer"},"extra":{"kept":true}} `),
			[]byte(`{"total":6,"offset":3,"limit":256,"consumers":[{"config":{"name":"d"}},{"config":{"name":"e"}}],"missing":["d","e"]}`),
			[]byte(`{"total":6,"offset":5,"limit":256,"consumers":[{"name":"f","num_pending":7}]}`),
		}
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{raw: pages[0]}},
			"CONSUMER.LIST offset 3": {{raw: pages[1]}},
			"CONSUMER.LIST offset 5": {{raw: pages[2]}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 {
			t.Fatalf("sample = %v after %v, want an immediate incomplete read after traversing all pages", err, time.Since(start))
		}
		record := sampledRecords(t, store, 1)[0]
		if !slices.Equal(sampledNames(record), []string{"a", "f"}) || record.Error != err.Error() || len(record.Pages) != 3 {
			t.Fatalf("sample = %+v, want only healthy infos, the incomplete error and all three accepted pages", record)
		}
		wantRequests := []string{"STREAM.INFO", "CONSUMER.LIST offset 0", "CONSUMER.LIST offset 3", "CONSUMER.LIST offset 5"}
		made := server.sentRequests()
		if len(made) != len(wantRequests) {
			t.Fatalf("requests = %+v, want %v with no repeated page", made, wantRequests)
		}
		for i, request := range made {
			if request.name != wantRequests[i] {
				t.Fatalf("request %d = %s, want %s", i, request.name, wantRequests[i])
			}
		}
		for i, page := range record.Pages {
			requireConsumerPage(t, store, page, pages[i])
		}
		if page := record.Pages[0]; page.Request != wantRequests[1] || page.Total != 6 || page.Offset != 0 || page.Limit != 256 || page.ConsumerInfos != 3 || !slices.Equal(page.Missing, []string{"b", "b", "c"}) || page.Offline["c"] != "unsupported consumer" {
			t.Fatalf("first page metadata = %+v, want its complete raw missing/offline metadata", page)
		}
		if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
			t.Fatalf("consumer reads = %+v, want one missed sample, not a healthy complete read", w.consumerReads)
		}
	})
}

func TestConsumerPagingCountsOfflineNamesBeyondTheStandaloneInfoLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		infos := make([]*jetstream.ConsumerInfo, 0, 256)
		for i := 8; i < 264; i++ {
			infos = append(infos, &jetstream.ConsumerInfo{Name: fmt.Sprintf("load-%04d", i)})
		}
		missing := []string{"load-0000", "load-0001", "load-0002", "load-0003", "load-0004", "load-0005", "load-0006", "load-0007"}
		raw, err := json.Marshal(map[string]any{"total": 264, "offset": 0, "limit": 256, "consumers": infos,
			"missing": missing, "offline": map[string]string{"load-0000": "unsupported consumer"}})
		if err != nil {
			t.Fatal(err)
		}
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{raw: raw}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 || len(record.Values) != 256 || len(record.Pages) != 1 || len(server.sentRequests()) != 2 || w.consumerReads.Missed != 1 {
			t.Fatalf("standalone read = %v after %v, %d values, %d pages, reads %+v; want all 264 positions traversed in one incomplete page", err, time.Since(start), len(record.Values), len(record.Pages), w.consumerReads)
		}
		requireConsumerPage(t, store, record.Pages[0], raw)
	})
}

func TestConsumerPagingAtScaleOne2169(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"healthy", "missing and offline", "later page timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const population = 2169
				server := &sampledConsumerServer{script: map[string][]sampledReply{"STREAM.INFO": {{}}}}
				var pages [][]byte
				for offset := 0; offset < population; offset += 256 {
					var infos []*jetstream.ConsumerInfo
					var missing []string
					var offline map[string]string
					for i := offset; i < min(offset+256, population); i++ {
						name := fmt.Sprintf("load-%04d", i)
						if scenario != "healthy" && i < 8 {
							missing = append(missing, name)
							if i == 0 {
								offline = map[string]string{name: "unsupported consumer"}
							}
							continue
						}
						infos = append(infos, &jetstream.ConsumerInfo{Name: name, Stream: bus.Stream, NumPending: 7})
					}
					raw, err := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.consumer_list_response", "total": population,
						"offset": offset, "limit": 256, "consumers": infos, "missing": missing, "offline": offline})
					if err != nil {
						t.Fatal(err)
					}
					pages = append(pages, raw)
					if scenario != "later page timeout" || offset == 0 {
						server.script[fmt.Sprintf("CONSUMER.LIST offset %d", offset)] = []sampledReply{{raw: raw}}
					}
				}
				if scenario == "later page timeout" {
					server.script["CONSUMER.LIST offset 0"] = []sampledReply{
						{delay: time.Hour}, {delay: time.Hour}, {delay: time.Hour},
						{delay: 4037 * time.Millisecond, raw: pages[0]},
					}
				}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				record := sampledRecords(t, store, 1)[0]
				wantValues, wantPages, wantRequests := population, 9, 10
				if scenario != "healthy" {
					wantValues -= 8
				}
				switch scenario {
				case "healthy":
					if err != nil || record.Error != "" || w.consumerReads.Missed != 0 {
						t.Fatalf("healthy scale-1 sample = %v, %+v, reads %+v", err, record, w.consumerReads)
					}
				case "missing and offline":
					if err == nil || errors.Is(err, context.DeadlineExceeded) || w.consumerReads.Missed != 1 {
						t.Fatalf("traversed scale-1 sample = %v, reads %+v; want an incomplete read, not a timeout or healthy read", err, w.consumerReads)
					}
				case "later page timeout":
					wantValues, wantPages, wantRequests = 248, 1, 3
					if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 10*time.Second || w.consumerReads.Missed != 1 {
						t.Fatalf("scale-1 timeout = %v after %v, reads %+v; want the unchanged ten-second complete-read bound", err, time.Since(start), w.consumerReads)
					}
					if first := record.Requests[1]; first.Sends != 4 || first.AnsweredAt == nil || !first.AnsweredAt.Equal(start.Add(8522*time.Millisecond)) {
						t.Fatalf("first page = %+v, want 248 infos accepted after four sends at 8.522 seconds", first)
					}
					if last := record.Requests[len(record.Requests)-1]; last.Name != "CONSUMER.LIST offset 256" || last.AnsweredAt != nil || !last.StartedAt.Equal(start.Add(8522*time.Millisecond)) {
						t.Fatalf("last request = %+v, want the unanswered page after all 256 first-page positions with 1.478 seconds left", last)
					}
				}
				if len(record.Values) != wantValues || len(record.Pages) != wantPages || len(record.Requests) != wantRequests {
					t.Fatalf("sample has %d values, %d pages, %d requests; want %d, %d, %d", len(record.Values), len(record.Pages), len(record.Requests), wantValues, wantPages, wantRequests)
				}
				for i, page := range record.Pages {
					if page.Offset != i*256 || page.Total != population {
						t.Fatalf("page %d = %+v, want offset %d in the unchanged population", i, page, i*256)
					}
					requireConsumerPage(t, store, page, pages[i])
				}
				if scenario != "later page timeout" {
					for i, info := range record.Values {
						first := 0
						if scenario != "healthy" {
							first = 8
						}
						if want := fmt.Sprintf("load-%04d", i+first); info.Name != want {
							t.Fatalf("consumer %d = %s, want %s with no skipped or repeated name", i, info.Name, want)
						}
					}
				}
			})
		})
	}
}

func TestConsumerPagingStopsWhenAPageMakesNoProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		raw := []byte(`{"total":2,"offset":1,"limit":256,"consumers":[]}`)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{names: []string{"a"}, total: 2}},
			"CONSUMER.LIST offset 1": {{raw: raw}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if err == nil || time.Since(start) != 0 || len(server.sentRequests()) != 3 || len(record.Pages) != 2 || w.consumerReads.Missed != 1 {
			t.Fatalf("sample = %v after %v, record %+v, reads %+v; want an immediate miss without repeating the empty page", err, time.Since(start), record, w.consumerReads)
		}
		requireConsumerPage(t, store, record.Pages[1], raw)
	})
}

func TestConsumerPagingRetainsAnInvalidAcceptedReply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		raw := []byte(`{"total":"invalid","offset":0,"limit":256,"consumers":[]}`)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{raw: raw}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		_, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if err == nil || len(record.Values) != 0 || len(record.Pages) != 1 || len(server.sentRequests()) != 2 || w.consumerReads.Missed != 1 {
			t.Fatalf("invalid reply = %v, record %+v, reads %+v; want one retained rejected reply and no repeat", err, record, w.consumerReads)
		}
		requireConsumerPage(t, store, record.Pages[0], raw)
	})
}

func TestConsumerPagingStoresRawPagesAfterTheTimedSample(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{names: []string{"a"}, total: 2}},
			"CONSUMER.LIST offset 1": {{names: []string{"b"}, total: 2}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		writes := 0
		w.oc.Recorder.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			if strings.HasPrefix(object, "reads/") {
				requireReloadLockFree(t, w)
				if made := server.sentRequests(); len(made) != 3 {
					t.Fatalf("raw storage began after sends %+v, want every NATS read finished first", made)
				}
				writes++
				time.Sleep(11 * time.Second)
				if err := ctx.Err(); err != nil {
					t.Fatalf("raw storage inherited the timed sample's ended context: %v", err)
				}
			}
			return store.InsertOnce(ctx, object, contentType, data)
		})
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if err != nil || writes != 2 || time.Since(start) != 22*time.Second || record.DurationMS == nil || *record.DurationMS != 0 || !record.At.Equal(start) || w.consumerReads.Missed != 0 {
			t.Fatalf("sample = %v, writes %d, elapsed %v, record %+v; want raw uploads outside the successful zero-duration sample", err, writes, time.Since(start), record)
		}
		value, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(value, &decoded); err != nil {
			t.Fatal(err)
		}
		if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(decoded); err != nil {
			t.Fatalf("consumer sample violates its schema: %v", err)
		}
	})
}

func TestConsumerPagingPreservesMetadataWhenRawStorageFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{}},
			"CONSUMER.LIST offset 0": {{names: []string{"a"}, total: 1}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		failed := errors.New("raw evidence storage failed")
		writes := 0
		w.oc.Recorder.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			if strings.HasPrefix(object, "reads/") {
				writes++
				return ObjectRef{}, failed
			}
			return store.InsertOnce(ctx, object, contentType, data)
		})
		_, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if !errors.Is(err, failed) || writes != 1 || len(record.Pages) != 1 || len(record.Values) != 1 || w.consumerReads.Missed != 0 {
			t.Fatalf("sample = %v, writes %d, record %+v, reads %+v; want one failed upload without losing the timed read", err, writes, record, w.consumerReads)
		}
		if page := record.Pages[0]; page.Raw != nil || page.Error != failed.Error() || page.Total != 1 || page.Offset != 0 || page.Limit != 256 || page.ConsumerInfos != 1 {
			t.Fatalf("page evidence = %+v, want retained metadata and the explicit missing-raw error", page)
		}
	})
}

func TestIncompleteLoadRunPreservesNATSServerLogs(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	logFile := filepath.Join(t.TempDir(), "nats-0.log")
	run.options.Servers[0].LogFile = logFile
	var beforeFailure []byte
	run.options.SetupHooks = []NamedSetupHook{{Name: "stop-after-nats-start", Hook: func(context.Context, *SetupContext) error {
		var err error
		beforeFailure, err = os.ReadFile(logFile)
		if err != nil {
			return err
		}
		return errors.New("stop after observing the NATS server")
	}}}
	end := run.run(ctx, t, "incomplete-nats-logs")
	if end.Status != StatusIncomplete || !slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, "stop after observing the NATS server") }) {
		t.Fatalf("run ended %s with %+v, want the setup's incomplete exit", end.Status, end.Failures)
	}
	if len(beforeFailure) == 0 || !bytes.Contains(beforeFailure, []byte("Server is ready")) {
		t.Fatalf("NATS had written no ready log before the failure: %q", beforeFailure)
	}
	stored := storedEnd(t, run.store, resultsObject)
	if len(stored.Execution.Artifacts) != 1 || len(stored.Execution.MissingArtifacts) != 0 || !slices.Contains(stepNames(stored.Finalization), "shutdown_evidence") {
		t.Fatalf("finalized execution = %+v, order %+v; want the server log through shutdown evidence", stored.Execution, stored.Finalization.Order)
	}
	artifact := stored.Execution.Artifacts[0]
	data, err := run.store.ReadObject(ctx, artifact.Object, artifact.ObjectGeneration)
	if err != nil || artifact.Path != "nats-0.log" || artifact.Object != "artifacts/nats-0.log" || !bytes.HasPrefix(data, beforeFailure) || artifact.SHA256 != sha256Hex(data) {
		t.Fatalf("stored log = %+v, %q (%v); want the real server's log through the failure with its exact hash", artifact, data, err)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}
