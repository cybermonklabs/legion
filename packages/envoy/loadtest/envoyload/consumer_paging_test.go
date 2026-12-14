package envoyload

import (
	"bytes"
	"context"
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

// consumerGone is the server's answer to a CONSUMER.INFO of a consumer it does not hold.
var consumerGone = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":404,"err_code":10014,"description":"consumer not found"}}`)

// requireStoredReply fails t unless raw references want, stored byte for byte.
func requireStoredReply(t *testing.T, store memoryStore, raw *ObjectRef, storageErr string, want []byte) {
	t.Helper()
	if raw == nil || storageErr != "" {
		t.Fatalf("reply evidence = %+v, %q; want the stored reply", raw, storageErr)
	}
	data, err := store.ReadObject(context.Background(), raw.Object, raw.ObjectGeneration)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("stored reply = %q (%v), want exact reply %q", data, err, want)
	}
	if raw.SHA256 != sha256Hex(want) || raw.Bytes != uint64(len(want)) || raw.ObjectGeneration == "" {
		t.Fatalf("reply reference = %+v, want the exact reply's hash, length and generation", raw)
	}
}

func requireConsumerPage(t *testing.T, store memoryStore, page consumerPageRecord, want []byte) {
	t.Helper()
	requireStoredReply(t, store, page.Raw, page.Error, want)
}

// loadNames is the consumer names load-<from> up to, not including, load-<to>.
func loadNames(from, to int) []string {
	names := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		names = append(names, fmt.Sprintf("load-%04d", i))
	}
	return names
}

// consumerListReply is a CONSUMER.LIST answer at offset with an info for each of names.
func consumerListReply(t *testing.T, total, offset int, names, missing []string, offline map[string]string) []byte {
	t.Helper()
	infos := make([]*jetstream.ConsumerInfo, 0, len(names))
	for _, name := range names {
		infos = append(infos, &jetstream.ConsumerInfo{Name: name, Stream: bus.Stream, NumPending: 7})
	}
	raw, err := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.consumer_list_response", "total": total,
		"offset": offset, "limit": 256, "consumers": infos, "missing": missing, "offline": offline})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// sentNames is the name of each send server took, sorted.
func sentNames(server *sampledConsumerServer) []string {
	var names []string
	for _, send := range server.sentRequests() {
		names = append(names, send.name)
	}
	slices.Sort(names)
	return names
}

// A page's positions are its distinct names: an all-peers-offline placeholder and its missing name
// are one position, and so is a name listed twice. Only a page whose positions reach the server's
// limit of 256 has another page read after it. Each missing name is read once with CONSUMER.INFO,
// a consumer the server no longer holds is recorded as gone, and an offline name fails the sample.
func TestConsumerPagingCountsDistinctMissingNamesAndOfflinePlaceholders(t *testing.T) {
	t.Parallel()
	for _, healthy := range []int{253, 254} {
		t.Run(fmt.Sprintf("%d healthy infos", healthy), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				positions := healthy + 2
				infos := make([]*jetstream.ConsumerInfo, 0, healthy)
				for _, name := range loadNames(0, healthy) {
					infos = append(infos, &jetstream.ConsumerInfo{Name: name, Stream: bus.Stream})
				}
				healthyInfos, err := json.Marshal(infos)
				if err != nil {
					t.Fatal(err)
				}
				page := fmt.Appendf(nil, ` {"type":"io.nats.jetstream.api.v1.consumer_list_response", "total":%d,"offset":0,"limit":256,"consumers":[{"config":{"name":"b"}},{"stream_name":"ENVOY_NOTIFICATIONS","name":"c"},%s],"missing":["b","b","c"],"offline":{"c":"unsupported consumer"},"extra":{"kept":true}} `,
					positions, healthyInfos[1:len(healthyInfos)-1])
				info := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","stream_name":"ENVOY_NOTIFICATIONS","name":"b","config":{"durable_name":"b"},"num_pending":7}`)
				server := &sampledConsumerServer{script: map[string][]sampledReply{
					"STREAM.INFO":            {{total: positions}},
					"CONSUMER.LIST offset 0": {{raw: page}},
					"CONSUMER.INFO b":        {{raw: info}, {raw: info}},
					"CONSUMER.INFO c":        {{raw: consumerGone}, {raw: consumerGone}},
				}}
				wantSends := []string{"CONSUMER.INFO b", "CONSUMER.INFO c", "CONSUMER.LIST offset 0", "STREAM.INFO"}
				if positions == 256 {
					server.script["CONSUMER.LIST offset 256"] = []sampledReply{{raw: []byte(`{"total":256,"offset":256,"limit":256,"consumers":[]}`)}}
					wantSends = []string{"CONSUMER.INFO b", "CONSUMER.INFO c", "CONSUMER.LIST offset 0", "CONSUMER.LIST offset 256", "STREAM.INFO"}
				}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 {
					t.Fatalf("sample = %v after %v, want an immediate incomplete read for the offline name", err, time.Since(start))
				}
				if sends := sentNames(server); !slices.Equal(sends, wantSends) {
					t.Fatalf("sends = %v, want each of %v once", sends, wantSends)
				}
				record := sampledRecords(t, store, 1)[0]
				if want := append(loadNames(0, healthy), "b"); !slices.Equal(sampledNames(record), want) || record.Error != err.Error() || len(record.Pages) != len(wantSends)-3 {
					t.Fatalf("sample = %v, %q, %d pages; want the healthy infos, b's direct info, the incomplete error and each answered page",
						sampledNames(record), record.Error, len(record.Pages))
				}
				requireConsumerPage(t, store, record.Pages[0], page)
				if page := record.Pages[0]; page.Request != "CONSUMER.LIST offset 0" || page.Total != positions || page.Offset != 0 || page.Limit != 256 || page.ConsumerInfos != positions || !slices.Equal(page.Missing, []string{"b", "b", "c"}) || page.Offline["c"] != "unsupported consumer" {
					t.Fatalf("first page metadata = %+v, want its complete raw missing/offline metadata", page)
				}
				if len(record.DirectReads) != 2 {
					t.Fatalf("direct reads = %+v, want b's and c's", record.DirectReads)
				}
				for i, want := range []struct {
					name  string
					gone  bool
					reply []byte
				}{{"b", false, info}, {"c", true, consumerGone}} {
					read := record.DirectReads[i]
					if read.Name != want.name || read.Request != "CONSUMER.INFO "+want.name || read.Gone != want.gone {
						t.Fatalf("direct read %d = %+v, want %s gone %t", i, read, want.name, want.gone)
					}
					requireStoredReply(t, store, read.Raw, read.Error, want.reply)
				}
				if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
					t.Fatalf("consumer reads = %+v, want one missed sample, not a healthy complete read", w.consumerReads)
				}
			})
		})
	}
}

// A standalone server lists 256 healthy infos and, beyond that limit, the offline and missing names
// among them, so its next page repeats infos the first page held. Both pages are requested together
// from STREAM.INFO's count; each consumer enters the sample once, each missing name is read once
// directly, and the offline name fails the sample.
func TestConsumerPagingCountsOfflineNamesBeyondTheStandaloneInfoLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		missing := loadNames(0, 8)
		first := consumerListReply(t, 264, 0, loadNames(8, 264), missing, map[string]string{"load-0000": "unsupported consumer"})
		next := consumerListReply(t, 264, 256, loadNames(256, 264), nil, nil)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":              {{total: 264}},
			"CONSUMER.LIST offset 0":   {{raw: first}},
			"CONSUMER.LIST offset 256": {{raw: next}},
		}}
		wantSends := []string{}
		for _, name := range missing {
			server.script["CONSUMER.INFO "+name] = []sampledReply{{}, {}}
			wantSends = append(wantSends, "CONSUMER.INFO "+name)
		}
		wantSends = append(wantSends, "CONSUMER.LIST offset 0", "CONSUMER.LIST offset 256", "STREAM.INFO")
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		names := sampledNames(record)
		slices.Sort(names)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 || !slices.Equal(names, loadNames(0, 264)) || len(record.Pages) != 2 || len(record.DirectReads) != 8 || w.consumerReads.Missed != 1 {
			t.Fatalf("standalone read = %v after %v, values %v, %d pages, %d direct reads, reads %+v; want each of the 264 consumers once in an incomplete read",
				err, time.Since(start), names, len(record.Pages), len(record.DirectReads), w.consumerReads)
		}
		if sends := sentNames(server); !slices.Equal(sends, wantSends) {
			t.Fatalf("sends = %v, want each of %v once", sends, wantSends)
		}
		for _, send := range server.sentRequests() {
			if strings.HasPrefix(send.name, "CONSUMER.LIST ") && !send.began.Equal(start) {
				t.Fatalf("send %+v, want both pages requested together at the sample's start %v", send, start)
			}
		}
		requireConsumerPage(t, store, record.Pages[0], first)
		requireConsumerPage(t, store, record.Pages[1], next)
	})
}

// TestConsumerPagingAtScaleOne2169 reads the scale-1 population of 2169 consumers, and the 2140 of
// the captured three-server run, within the unchanged ten-second bound. Every page of a sample is
// requested together from STREAM.INFO's consumer count and sent once, and each missing name is read
// once with CONSUMER.INFO, so pages that each wait out the server's four-second gather complete the
// sample. The controls each fail it.
func TestConsumerPagingAtScaleOne2169(t *testing.T) {
	t.Parallel()
	captured := capturedBytes(t, "reads/013611-cluster-consumer-list-offset-0.json")
	if sum := sha256Hex(captured); sum != "45ae0e1266204498fabf0d72a49f0b35ff5ed2422f30fd03f8ab5bc0a9e2eb06" {
		t.Fatalf("captured page 0 has SHA-256 %s, want the stored reply's", sum)
	}
	const gather, direct = 4 * time.Second, 100 * time.Millisecond
	firsts := []int{0, 256, 512, 768, 1024, 1280, 1536, 1792, 2048} // the first consumer of each page
	for _, tc := range []struct {
		name                    string
		captured                bool // page 0 is the captured reply, of a total of 2140
		pageDelay, infoDelay    time.Duration
		missing, offline        []int    // consumers a page answers in missing, and those among them also offline
		gone, unanswered        []string // missing names CONSUMER.INFO answers not found, or never answers
		late                    []int    // offsets of pages answered after the bound
		fails                   string   // "", "incomplete" or "deadline"
		took                    time.Duration
		values, pages, requests int
		present, absent         []string
	}{
		{name: "healthy", values: 2169, pages: 9, requests: 10},
		{name: "missing and offline", missing: []int{0, 1, 2, 3, 4, 5, 6, 7}, offline: []int{0}, fails: "incomplete",
			values: 2169, pages: 9, requests: 18, present: []string{"load-0000", "load-0007"}},
		{name: "captured page 0 with four-second answers", captured: true, pageDelay: gather, infoDelay: direct, took: gather + direct,
			values: 2140, pages: 9, requests: 12, present: []string{"s-load-session-00000235", "s-load-session-00000237"}},
		{name: "a missing name on every four-second page", pageDelay: gather, infoDelay: direct, missing: firsts, gone: []string{"load-2048"},
			took: gather + direct, values: 2168, pages: 9, requests: 19, absent: []string{"load-2048"}},
		{name: "control: an unanswered direct read", pageDelay: gather, infoDelay: direct, missing: firsts, unanswered: []string{"load-0256"},
			fails: "deadline", took: bus.RequestTimeout, values: 2168, pages: 9, requests: 19, absent: []string{"load-0256"}},
		{name: "control: an offline name", pageDelay: gather, infoDelay: direct, missing: firsts, offline: []int{256},
			fails: "incomplete", took: gather + direct, values: 2169, pages: 9, requests: 19},
		{name: "control: a page answered after the bound", pageDelay: gather, late: []int{2048},
			fails: "deadline", took: bus.RequestTimeout, values: 2048, pages: 8, requests: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				population, directNames := 2169, []string{}
				if tc.captured {
					population, directNames = 2140, []string{"s-load-session-00000235", "s-load-session-00000237"}
				}
				server := &sampledConsumerServer{script: map[string][]sampledReply{"STREAM.INFO": {{total: population}}}}
				replies := map[int][]byte{}
				var unanswered []string
				for offset := 0; offset < population; offset += 256 {
					reply := captured
					if !tc.captured || offset > 0 {
						var names, missing []string
						var offline map[string]string
						for i := offset; i < min(offset+256, population); i++ {
							name := fmt.Sprintf("load-%04d", i)
							if !slices.Contains(tc.missing, i) {
								names = append(names, name)
								continue
							}
							missing = append(missing, name)
							directNames = append(directNames, name)
							if slices.Contains(tc.offline, i) {
								offline = map[string]string{name: "unsupported consumer"}
							}
						}
						reply = consumerListReply(t, population, offset, names, missing, offline)
					}
					replies[offset] = reply
					request, delay := fmt.Sprintf("CONSUMER.LIST offset %d", offset), tc.pageDelay
					if slices.Contains(tc.late, offset) {
						delay = bus.RequestTimeout + time.Second
						unanswered = append(unanswered, request)
					}
					server.script[request] = []sampledReply{{delay: delay, raw: reply}, {raw: reply}}
				}
				for _, name := range directNames {
					request := "CONSUMER.INFO " + name
					switch {
					case slices.Contains(tc.unanswered, name):
						unanswered = append(unanswered, request)
					case slices.Contains(tc.gone, name):
						server.script[request] = []sampledReply{{delay: tc.infoDelay, raw: consumerGone}}
					default:
						server.script[request] = []sampledReply{{delay: tc.infoDelay}}
					}
				}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				took := time.Since(start)
				record := sampledRecords(t, store, 1)[0]
				missed := 1
				switch tc.fails {
				case "":
					missed = 0
					if err != nil || record.Error != "" {
						t.Fatalf("sample = %v, %q; want a complete sample", err, record.Error)
					}
				case "incomplete":
					if err == nil || errors.Is(err, context.DeadlineExceeded) || record.Error != err.Error() {
						t.Fatalf("sample = %v, %q; want an incomplete read, not a timeout or a healthy read", err, record.Error)
					}
				case "deadline":
					if !errors.Is(err, context.DeadlineExceeded) || record.Error != err.Error() {
						t.Fatalf("sample = %v, %q; want the ten-second bound", err, record.Error)
					}
				}
				if took != tc.took || w.consumerReads.Reads != 1 || w.consumerReads.Missed != missed {
					t.Fatalf("sample took %v with reads %+v; want %v and %d missed", took, w.consumerReads, tc.took, missed)
				}
				sends := map[string]int{}
				for _, send := range server.sentRequests() {
					sends[send.name]++
					page, info := strings.HasPrefix(send.name, "CONSUMER.LIST "), strings.HasPrefix(send.name, "CONSUMER.INFO ")
					if !send.locked || page && !send.began.Equal(start) || info && !send.began.Equal(start.Add(tc.pageDelay)) {
						t.Fatalf("send %+v; want every page sent together at the sample's start %v, each direct read once its page answered, all under authReloadMu", send, start)
					}
				}
				for name, n := range sends {
					if n != 1 {
						t.Fatalf("%s was sent %d times, want once", name, n)
					}
				}
				if len(sends) != tc.requests || len(record.Requests) != tc.requests {
					t.Fatalf("%d requests sent, %d recorded; want %d", len(sends), len(record.Requests), tc.requests)
				}
				for _, request := range record.Requests {
					if request.Sends != 1 || (request.AnsweredAt == nil) != slices.Contains(unanswered, request.Name) {
						t.Fatalf("request %+v; want one send, answered unless it is one of %v", request, unanswered)
					}
				}
				if len(record.Pages) != tc.pages {
					t.Fatalf("sample has %d pages, want %d", len(record.Pages), tc.pages)
				}
				for i, page := range record.Pages {
					if page.Offset != i*256 || page.Total != population || page.Request != fmt.Sprintf("CONSUMER.LIST offset %d", i*256) {
						t.Fatalf("page %d = %+v, want offset %d in the unchanged population", i, page, i*256)
					}
					requireConsumerPage(t, store, page, replies[page.Offset])
				}
				names := map[string]bool{}
				for _, name := range sampledNames(record) {
					names[name] = true
				}
				if len(record.Values) != tc.values || len(names) != tc.values {
					t.Fatalf("sample has %d values, %d distinct; want %d distinct", len(record.Values), len(names), tc.values)
				}
				for _, name := range tc.present {
					if !names[name] {
						t.Fatalf("sample lacks %s", name)
					}
				}
				for _, name := range tc.absent {
					if names[name] {
						t.Fatalf("sample holds %s, which has no info from the server", name)
					}
				}
				if len(record.DirectReads) != len(directNames)-len(tc.unanswered) {
					t.Fatalf("direct reads = %+v, want one for each answered name of %v", record.DirectReads, directNames)
				}
				for _, read := range record.DirectReads {
					if read.Request != "CONSUMER.INFO "+read.Name || read.Gone != slices.Contains(tc.gone, read.Name) || read.Raw == nil || read.Error != "" {
						t.Fatalf("direct read %+v, want its stored answer, gone only for %v", read, tc.gone)
					}
					if read.Gone {
						requireStoredReply(t, store, read.Raw, read.Error, consumerGone)
					}
				}
			})
		})
	}
}

// A page at an offset below its total that holds no position fails the sample at once, and is not
// requested again. Page 0's total, reaching past it, is what requests that page.
func TestConsumerPagingStopsWhenAPageMakesNoProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		raw := []byte(`{"total":300,"offset":256,"limit":256,"consumers":[]}`)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":              {{}},
			"CONSUMER.LIST offset 0":   {{names: []string{"a"}, total: 300}},
			"CONSUMER.LIST offset 256": {{raw: raw}, {raw: raw}},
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

// Each answered page and direct read is stored after the timed sample, outside its duration and
// under the caller's context, and the record with both validates against the schema.
func TestConsumerPagingStoresRawPagesAfterTheTimedSample(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{total: 2}},
			"CONSUMER.LIST offset 0": {{raw: []byte(`{"total":2,"offset":0,"limit":256,"consumers":[{"name":"a"}],"missing":["b"]}`)}},
			"CONSUMER.INFO b":        {{}},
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
		if !slices.Equal(sampledNames(record), []string{"a", "b"}) || len(record.Pages) != 1 || record.Pages[0].Raw == nil || len(record.DirectReads) != 1 || record.DirectReads[0].Raw == nil {
			t.Fatalf("sample = %+v, want a's info from the page and b's from its stored direct read", record)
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
