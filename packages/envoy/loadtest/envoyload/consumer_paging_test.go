package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

var consumerGone = []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":404,"err_code":10014,"description":"consumer not found"}}`)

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

func loadNames(from, to int) []string {
	names := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		names = append(names, fmt.Sprintf("load-%04d", i))
	}
	return names
}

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
// requested together from STREAM.INFO's consumer count, and each missing name is read with
// CONSUMER.INFO, so pages that each wait out the server's four-second gather complete the sample
// with each request sent once. The controls each fail it, a page answered after the bound sent once
// more five seconds in and a direct read with no answer sent again each second.
func TestConsumerPagingAtScaleOne2169(t *testing.T) {
	t.Parallel()
	captured := capturedBytes(t, "reads/013611-cluster-consumer-list-offset-0.json")
	if sum := sha256Hex(captured); sum != "45ae0e1266204498fabf0d72a49f0b35ff5ed2422f30fd03f8ab5bc0a9e2eb06" {
		t.Fatalf("captured page 0 has SHA-256 %s, want the stored reply's", sum)
	}
	const gather, direct = 4 * time.Second, 100 * time.Millisecond
	firsts := []int{0, 256, 512, 768, 1024, 1280, 1536, 1792, 2048}
	for _, tc := range []struct {
		name                    string
		captured                bool
		pageDelay, infoDelay    time.Duration
		missing, offline        []int
		gone, unanswered        []string
		late                    []int
		fails                   string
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
					again := sampledReply{raw: reply}
					if slices.Contains(tc.late, offset) {
						delay = bus.RequestTimeout + time.Second
						again.delay = delay
						unanswered = append(unanswered, request)
					}
					server.script[request] = []sampledReply{{delay: delay, raw: reply}, again}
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
				sends := map[string][]time.Time{}
				for _, send := range server.sentRequests() {
					if !send.locked {
						t.Fatalf("send %+v began without authReloadMu held", send)
					}
					sends[send.name] = append(sends[send.name], send.began)
				}
				if len(sends) != tc.requests || len(record.Requests) != tc.requests {
					t.Fatalf("%d requests sent, %d recorded; want %d", len(sends), len(record.Requests), tc.requests)
				}
				for name, began := range sends {
					first, again, times := start, 5*time.Second, 1
					switch info := strings.HasPrefix(name, "CONSUMER.INFO "); {
					case info && slices.Contains(unanswered, name):
						first, again, times = start.Add(tc.pageDelay), time.Second, int((bus.RequestTimeout-tc.pageDelay)/time.Second)
					case info:
						first = start.Add(tc.pageDelay)
					case slices.Contains(unanswered, name):
						times = 2
					}
					var want []time.Time
					for i := range times {
						want = append(want, first.Add(time.Duration(i)*again))
					}
					if !slices.EqualFunc(began, want, time.Time.Equal) {
						t.Fatalf("%s was sent at %v, want at %v", name, began, want)
					}
				}
				for _, request := range record.Requests {
					if request.Sends != len(sends[request.Name]) || (request.AnsweredAt == nil) != slices.Contains(unanswered, request.Name) {
						t.Fatalf("request %+v; want each of its %d sends, answered unless it is one of %v", request, len(sends[request.Name]), unanswered)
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

func streamConsumers(stream string, names ...string) []*jetstream.ConsumerInfo {
	infos := make([]*jetstream.ConsumerInfo, 0, len(names))
	for _, name := range names {
		infos = append(infos, &jetstream.ConsumerInfo{Stream: stream, Name: name, Config: jetstream.ConsumerConfig{Durable: name}, NumPending: 7})
	}
	return infos
}

func streamConsumersReply(total, offset int, infos []*jetstream.ConsumerInfo, missing ...string) []byte {
	return workloadRaw(map[string]any{"type": "io.nats.jetstream.api.v1.consumer_list_response", "total": total,
		"offset": offset, "limit": 256, "consumers": infos, "missing": missing})
}

// A sample reads the consumers of every stream that the server names at that sample. Each stream but
// the notification stream has its first page requested as soon as the names answer, and that page's
// total asks for the rest, so a stream with more consumers than a page holds is read whole. Each
// answer is stored as it came, one consumer name on two streams is two consumers, and no consumer of
// another stream counts as a reader of the notifications.
func TestASampleReadsTheConsumersOfEveryStream(t *testing.T) {
	t.Parallel()
	const sessions, roles = "KV_envoy_sessions", "KV_envoy_roles"
	synctest.Test(t, func(t *testing.T) {
		watchers := loadNames(0, 257)
		names := streamNamesAnswer(bus.Stream, roles, sessions)
		names.delay = 100 * time.Millisecond
		pages := map[string][]byte{
			bus.Stream + " 0":    streamConsumersReply(1, 0, streamConsumers(bus.Stream, "listener-machine-0")),
			roles + " 0":         streamConsumersReply(0, 0, nil),
			sessions + " 0":      streamConsumersReply(257, 0, streamConsumers(sessions, watchers[:255]...), watchers[255]),
			sessions + " 256":    streamConsumersReply(257, 256, streamConsumers(sessions, "listener-machine-0")),
			sessions + " direct": workloadRaw(streamConsumers(sessions, watchers[255])[0]),
		}
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.NAMES":                               {names},
			"STREAM.INFO":                                {{total: 1}},
			"CONSUMER.LIST offset 0":                     {{raw: pages[bus.Stream+" 0"]}},
			roles + " CONSUMER.LIST offset 0":            {{raw: pages[roles+" 0"]}},
			sessions + " CONSUMER.LIST offset 0":         {{raw: pages[sessions+" 0"]}},
			sessions + " CONSUMER.LIST offset 256":       {{raw: pages[sessions+" 256"]}},
			sessions + " CONSUMER.INFO " + watchers[255]: {{raw: pages[sessions+" direct"]}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if err != nil || time.Since(start) != names.delay {
			t.Fatalf("sample = %v after %v, want every stream read %v in", err, time.Since(start), names.delay)
		}
		for _, sent := range server.sent() {
			want := start
			if sent.name != "STREAM.NAMES" && sent.name != "STREAM.INFO" && sent.name != "CONSUMER.LIST offset 0" {
				want = start.Add(names.delay)
			}
			if !sent.began.Equal(want) || !sent.locked {
				t.Errorf("%s was sent at %v, locked %t; want %v under authReloadMu", sent.name, sent.began, sent.locked, want)
			}
		}
		if sent := server.sent(); len(sent) != len(server.script) {
			t.Errorf("the sample sent %+v, want each request of the script once", sent)
		}
		record := sampledRecords(t, store, 1)[0]
		held := map[string][]string{}
		for _, info := range record.Values {
			held[info.Stream] = append(held[info.Stream], info.Name)
		}
		slices.Sort(held[sessions])
		wantSessions := append(slices.Clone(watchers[:256]), "listener-machine-0")
		slices.Sort(wantSessions)
		if len(held) != 2 || !slices.Equal(held[bus.Stream], []string{"listener-machine-0"}) || !slices.Equal(held[sessions], wantSessions) {
			t.Errorf("the sample names %d consumers of %s, %d of %s and streams %d; want 1, 257 and no other", len(held[bus.Stream]), bus.Stream, len(held[sessions]), sessions, len(held))
		}
		if len(record.names) != 1 || record.names[0].Stream != "" || record.names[0].AnsweredAt == nil {
			t.Fatalf("stream names requests = %+v, want the one, answered", record.names)
		}
		requireStoredReply(t, store, record.names[0].SendRecords[0].Raw, "", names.raw)
		var kept []string
		for _, page := range record.Pages {
			key := fmt.Sprintf("%s %d", page.Stream, page.Offset)
			kept = append(kept, key)
			requireConsumerPage(t, store, page, pages[key])
		}
		if want := []string{bus.Stream + " 0", roles + " 0", sessions + " 0", sessions + " 256"}; !slices.Equal(kept, want) {
			t.Errorf("the sample keeps the pages %v, want %v", kept, want)
		}
		if len(record.DirectReads) != 1 || record.DirectReads[0].Stream != sessions || record.DirectReads[0].Name != watchers[255] {
			t.Fatalf("direct reads = %+v, want the missing consumer of %s", record.DirectReads, sessions)
		}
		requireStoredReply(t, store, record.DirectReads[0].Raw, "", pages[sessions+" direct"])
		at := record.At
		want := workloadRaw(map[string]R3StreamReads{bus.Stream: {1, &at, 1}, roles: {1, &at, 0}, sessions: {1, &at, 257}})
		if got := workloadRaw(w.consumerReads.Streams); !bytes.Equal(got, want) {
			t.Errorf("consumer_reads.streams = %s, want %s", got, want)
		}
		if reads := w.streamReads.summarize(nil, nil); reads[StreamReadListener].Consumers != 1 || reads[StreamReadService].Consumers != 0 || reads[StreamReadSession].Consumers != 0 {
			t.Errorf("stream_reads counts %+v, want the notification stream's one listener durable alone", reads)
		}
		if lifetimes := w.ledger.ServiceConsumerInventory(start, start.Add(time.Hour)); len(lifetimes) != 1 {
			t.Errorf("the recipient ledger holds the consumers %+v, want the notification stream's one alone", lifetimes)
		}
		if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(sampledLine(t, store, 0)); err != nil {
			t.Fatalf("the sample violates its schema: %v", err)
		}
	})
}

// Another stream's page keeps the sample's bound: one that never answers makes the sample a miss at
// ten seconds, with the notification stream's consumers kept, and the error names the stream.
func TestASampleMissesWhereAnotherStreamsPageDoesNotAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.NAMES":           {streamNamesAnswer(bus.Stream, "KV_envoy_roles")},
			"STREAM.INFO":            {{total: 1}},
			"CONSUMER.LIST offset 0": {{names: []string{"load-a"}, total: 1}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if !isSampleMissed(err) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "KV_envoy_roles") || time.Since(start) != bus.RequestTimeout {
			t.Fatalf("sample = %v after %v, want a miss at the bound that names KV_envoy_roles", err, time.Since(start))
		}
		record := sampledRecords(t, store, 1)[0]
		if !slices.Equal(sampledNames(record), []string{"load-a"}) || w.consumerReads.Missed != 1 || len(w.consumerReads.Streams) != 0 {
			t.Fatalf("sample = %+v, reads %+v; want load-a kept in one missed read that counts for no stream", record, w.consumerReads)
		}
	})
}

// A stream that an earlier sample read, or that the harness made, and that the server names no more
// fails the step: the sampler's error names it and is no missed sample.
func TestAStreamTheServerNamesNoMoreFailsTheStep(t *testing.T) {
	t.Parallel()
	const roles, sessions = "KV_envoy_roles", "KV_envoy_sessions"
	synctest.Test(t, func(t *testing.T) {
		page := []sampledReply{{names: []string{"load-a"}, total: 1}, {names: []string{"load-a"}, total: 1}, {names: []string{"load-a"}, total: 1}}
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.NAMES":                       {streamNamesAnswer(bus.Stream, roles, sessions), streamNamesAnswer(bus.Stream, roles), streamNamesAnswer(bus.Stream, sessions)},
			"STREAM.INFO":                        {{total: 1}, {total: 1}, {total: 1}},
			"CONSUMER.LIST offset 0":             page,
			roles + " CONSUMER.LIST offset 0":    {{}, {}},
			sessions + " CONSUMER.LIST offset 0": {{}, {}},
		}}
		w, _ := consumerSampler(t, server)
		defer w.conn.Close()
		if _, err := w.sampleConsumers(t.Context(), time.Time{}); err != nil {
			t.Fatalf("first sample = %v, want each stream read", err)
		}
		for _, gone := range []string{sessions, roles} {
			_, err := w.sampleConsumers(t.Context(), time.Time{})
			if err == nil || isSampleMissed(err) || !strings.Contains(err.Error(), gone) {
				t.Fatalf("sample = %v, missed %t; want an error that ends the step and names %s", err, isSampleMissed(err), gone)
			}
		}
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

// Each answered send, STREAM.NAMES', STREAM.INFO's, the page's and the direct read's, is stored after the timed
// sample, outside its duration and under the caller's context, and the record validates against
// the schema. They are stored beside each other: the next sample waits for the last of them, and a
// sample of a large run holds too many to store in turn within its interval.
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
		var mu sync.Mutex
		writes := 0
		w.oc.Recorder.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			if strings.HasPrefix(object, "reads/") {
				mu.Lock()
				requireReloadLockFree(t, w)
				server.mu.Lock()
				if len(server.made) != 4 {
					t.Errorf("raw storage began after sends %+v, want every NATS read finished first", server.made)
				}
				server.mu.Unlock()
				writes++
				mu.Unlock()
				time.Sleep(11 * time.Second)
				if err := ctx.Err(); err != nil {
					t.Errorf("raw storage inherited the timed sample's ended context: %v", err)
				}
			}
			return store.InsertOnce(ctx, object, contentType, data)
		})
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if err != nil || writes != 4 || time.Since(start) != 11*time.Second || record.DurationMS == nil || *record.DurationMS != 0 || !record.At.Equal(start) || w.consumerReads.Missed != 0 {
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
		var writes atomic.Int64
		w.oc.Recorder.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			if strings.HasPrefix(object, "reads/") {
				writes.Add(1)
				return ObjectRef{}, failed
			}
			return store.InsertOnce(ctx, object, contentType, data)
		})
		_, err := w.sampleConsumers(t.Context(), time.Time{})
		record := sampledRecords(t, store, 1)[0]
		if !errors.Is(err, failed) || writes.Load() != 3 || len(record.Pages) != 1 || len(record.Values) != 1 || w.consumerReads.Missed != 0 {
			t.Fatalf("sample = %v, writes %d, record %+v, reads %+v; want the failed uploads of STREAM.NAMES', STREAM.INFO's and the page's answers without losing the timed read", err, writes.Load(), record, w.consumerReads)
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

type windowConsumer struct{ name, leader string }

var windowLed = []windowConsumer{{"load-a", "nats-0"}, {"load-b", "nats-1"}, {"load-c", "nats-0"}}

type windowAnswer struct {
	delay     time.Duration
	consumers []windowConsumer
	count     int
	buckets   map[string][]windowConsumer
}

type windowRead struct {
	server       string
	began, ended time.Time
	pages        [][]byte
	beside       bool
}

type windowMonitors struct {
	t         *testing.T
	script    map[string][]windowAnswer
	varz      map[string][]time.Duration
	varzName  map[string]string
	mu        sync.Mutex
	reads     []*windowRead
	varzReads []*windowRead
}

func (m *windowMonitors) read(ctx context.Context, server StepServer, path string) ([]byte, error) {
	if path == "/varz" {
		return m.readVarz(ctx, server.Name)
	}
	query, offset, _ := strings.Cut(path, "&offset=")
	if query != "/jsz?accounts=true&streams=true&consumers=true&config=true&limit=1024" {
		m.t.Errorf("%s was read at %q, want the step collector's /jsz query or /varz", server.Name, path)
		return nil, errors.New("not the step collector's /jsz query")
	}
	m.mu.Lock()
	var current *windowRead
	earlier := 0
	for _, read := range m.reads {
		if read.server == server.Name {
			earlier++
			if read.ended.IsZero() {
				current = read
			}
		}
	}
	if offset != "0" {
		defer m.mu.Unlock()
		if current == nil {
			m.t.Errorf("%s was read at %q outside a read", server.Name, path)
			return nil, errors.New("no read in flight")
		}
		page := workloadRaw(map[string]any{"server_id": "ID-" + server.Name, "now": time.Now().UTC(), "total": 1})
		current.pages = append(current.pages, page)
		current.ended = time.Now()
		return page, nil
	}
	read := &windowRead{server: server.Name, began: time.Now(), beside: current != nil}
	m.reads = append(m.reads, read)
	script := m.script[server.Name]
	m.mu.Unlock()
	unanswered := func(err error) ([]byte, error) {
		m.mu.Lock()
		read.ended = time.Now()
		m.mu.Unlock()
		return nil, err
	}
	if earlier >= len(script) {
		<-ctx.Done()
		return unanswered(ctx.Err())
	}
	answer := script[earlier]
	timer := time.NewTimer(answer.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return unanswered(ctx.Err())
	case <-timer.C:
	}
	page := windowPage(server.Name, answer)
	m.mu.Lock()
	read.pages = append(read.pages, page)
	m.mu.Unlock()
	return page, nil
}

func (m *windowMonitors) served(server string) []windowRead {
	synctest.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	var reads []windowRead
	for _, read := range m.reads {
		if read.server == server {
			reads = append(reads, *read)
		}
	}
	return reads
}

func (m *windowMonitors) readVarz(ctx context.Context, server string) ([]byte, error) {
	m.mu.Lock()
	read := &windowRead{server: server, began: time.Now()}
	earlier := 0
	for _, r := range m.varzReads {
		if r.server == server {
			earlier++
		}
	}
	m.varzReads = append(m.varzReads, read)
	script := m.varz[server]
	m.mu.Unlock()
	delay := unanswered
	if earlier < len(script) {
		delay = script[earlier]
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		m.mu.Lock()
		read.ended = time.Now()
		m.mu.Unlock()
		return nil, ctx.Err()
	case <-timer.C:
	}
	answer := workloadRaw(map[string]any{"server_id": "ID-" + server, "server_name": cmp.Or(m.varzName[server], server), "now": time.Now().UTC()})
	m.mu.Lock()
	read.ended, read.pages = time.Now(), [][]byte{answer}
	m.mu.Unlock()
	return answer, nil
}

func (m *windowMonitors) servedVarz(server string) []windowRead {
	synctest.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	var reads []windowRead
	for _, read := range m.varzReads {
		if read.server == server {
			reads = append(reads, *read)
		}
	}
	return reads
}

func windowEntry(server string, c windowConsumer) map[string]any {
	cluster := map[string]any{"name": "envoy-load", "raft_group": "C-R3F-" + c.name, "system_account": true, "traffic_account": "SYS"}
	if c.leader != "" {
		cluster["leader"] = c.leader
	}
	replicas := []any{}
	for _, peer := range []string{"nats-0", "nats-1", "nats-2"} {
		if peer != server {
			replicas = append(replicas, map[string]any{"name": peer, "current": peer != "nats-2", "active": 250000000, "peer": "peer-" + peer})
		}
	}
	cluster["replicas"] = replicas
	return map[string]any{"stream_name": bus.Stream, "name": c.name, "created": "2026-12-14T08:07:17.123456789Z",
		"config": map[string]any{"durable_name": c.name, "name": c.name, "deliver_policy": "by_start_sequence", "opt_start_seq": 1,
			"ack_policy": "explicit", "ack_wait": 60000000000, "max_deliver": -1, "num_replicas": 0},
		"delivered": map[string]any{"consumer_seq": 2, "stream_seq": 9}, "ack_floor": map[string]any{"consumer_seq": 1, "stream_seq": 8},
		"num_ack_pending": 1, "num_redelivered": 0, "num_waiting": 0, "num_pending": 0, "cluster": cluster, "ts": "2026-12-14T08:21:03.5Z"}
}

func windowPage(server string, answer windowAnswer) []byte {
	entries := []any{}
	for _, c := range answer.consumers {
		entries = append(entries, windowEntry(server, c))
	}
	count := answer.count
	if count == 0 {
		count = len(answer.consumers)
	}
	streams := []any{map[string]any{"name": bus.Stream, "state": map[string]any{"messages": 9, "consumer_count": count}, "consumer_detail": entries}}
	for _, bucket := range slices.Sorted(maps.Keys(answer.buckets)) {
		watchers := []any{}
		for _, c := range answer.buckets[bucket] {
			entry := windowEntry(server, c)
			entry["stream_name"] = bucket
			entry["cluster"].(map[string]any)["replicas"] = []any{}
			watchers = append(watchers, entry)
		}
		streams = append(streams, map[string]any{"name": bucket, "state": map[string]any{"messages": 9, "consumer_count": len(watchers)}, "consumer_detail": watchers})
	}
	return workloadRaw(map[string]any{"server_id": "ID-" + server, "now": time.Now().UTC(), "total": 1, "account_details": []any{
		map[string]any{"name": "ENVOY", "id": "ENVOY", "stream_detail": streams}}})
}

func windowSampler(t *testing.T, server *sampledConsumerServer, monitors *windowMonitors) (*loadWorkload, memoryStore) {
	t.Helper()
	w, store := consumerSampler(t, server)
	monitors.t = t
	w.opts.ReadStep = monitors.read
	w.opts.Servers = []WorkloadServer{{Name: "nats-0"}, {Name: "nats-1"}, {Name: "nats-2", ControlDir: t.TempDir()}}
	return w, store
}

func plantKill(t *testing.T, w *loadWorkload) time.Time {
	t.Helper()
	node := &workloadTestNode{dir: w.opts.Servers[2].ControlDir, answer: func(command string) nodeAnswer {
		return nodeAnswer{Command: command, At: time.Now().UTC()}
	}}
	ctx, stop := context.WithCancel(t.Context())
	var serving sync.WaitGroup
	serving.Go(func() { node.serve(ctx, nil) })
	began := time.Now()
	err := (workloadNodes{w}).KillServer(ctx, "nats-2")
	stop()
	serving.Wait()
	if err != nil {
		t.Fatalf("kill nats-2: %v", err)
	}
	return began
}

func plantRestart(t *testing.T, w *loadWorkload, release <-chan struct{}) (time.Time, error) {
	node := &workloadTestNode{dir: w.opts.Servers[2].ControlDir, answer: func(command string) nodeAnswer {
		return nodeAnswer{Command: command, At: time.Now().UTC()}
	}}
	ctx, stop := context.WithCancel(t.Context())
	var serving sync.WaitGroup
	serving.Go(func() {
		node.serve(ctx, func(ctx context.Context) bool {
			select {
			case <-release:
				return true
			case <-ctx.Done():
				return false
			}
		})
	})
	err := (workloadNodes{w}).RestartServer(ctx, "nats-2")
	completed := time.Now()
	stop()
	serving.Wait()
	return completed, err
}

func sampledLine(t *testing.T, store memoryStore, part int) map[string]any {
	t.Helper()
	data, err := store.ReadObject(context.Background(), fmt.Sprintf("events-%d.jsonl", part), "")
	if err != nil {
		t.Fatal(err)
	}
	var line struct {
		Value map[string]any `json:"value"`
	}
	if err := json.Unmarshal(data, &line); err != nil {
		t.Fatal(err)
	}
	return line.Value
}

// A planted kill opens the consumer sampler's kill window when the harness asks the node for the
// kill. From then on each sample reads the /jsz of the two servers the kill left running, and the
// API not at all, until the first sample whose answers name, for every consumer, one leader on a
// server the kill left running: that sample keeps the time the window ended, and the next sample
// reads the API again, as the sample before the kill did. A consumer with no leader yet, one the
// answers name the killed server for, and one the two survivors name different leaders for each
// keep the window open.
func TestAKillWindowRunsFromTheKillToTheFirstAnswersThatNameALiveLeaderForEveryConsumer(t *testing.T) {
	t.Parallel()
	names := []string{"load-a", "load-b", "load-c"}
	for _, tc := range []struct {
		name         string
		nats0, nats1 windowConsumer
	}{
		{"a consumer with no leader yet", windowConsumer{"load-b", ""}, windowConsumer{"load-b", ""}},
		{"a consumer led by the killed server", windowConsumer{"load-b", "nats-2"}, windowConsumer{"load-b", "nats-2"}},
		{"survivors naming different leaders", windowConsumer{"load-b", "nats-0"}, windowConsumer{"load-b", "nats-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				electing := func(b windowConsumer) []windowConsumer { return []windowConsumer{windowLed[0], b, windowLed[2]} }
				server := &sampledConsumerServer{script: map[string][]sampledReply{
					"STREAM.INFO":            {{total: 3}, {total: 3}},
					"CONSUMER.LIST offset 0": {{names: names, total: 3}, {names: names, total: 3}},
				}}
				monitors := &windowMonitors{script: map[string][]windowAnswer{
					"nats-0": {{delay: time.Second, consumers: electing(tc.nats0)}, {delay: time.Second, consumers: windowLed}},
					"nats-1": {{delay: time.Second, consumers: electing(tc.nats1)}, {delay: 2 * time.Second, consumers: windowLed}},
				}}
				w, store := windowSampler(t, server, monitors)
				defer w.conn.Close()
				var starts []time.Time
				sample := func() {
					t.Helper()
					start, err := w.sampleConsumers(t.Context(), time.Time{})
					if err != nil {
						t.Fatalf("sample %d = %v, want a complete sample", len(starts), err)
					}
					starts = append(starts, start)
				}
				sample()
				time.Sleep(time.Second)
				killed := plantKill(t, w)
				sample()
				sample()
				sample()
				records := sampledRecords(t, store, 4)
				for _, i := range []int{0, 3} {
					if r := records[i]; r.Source != "api" || r.KillWindow != nil || len(r.JszReads) != 0 || len(r.Requests) != 2 || len(r.Pages) != 1 || !slices.Equal(sampledNames(r), names) {
						t.Fatalf("sample %d = %+v, want an API read of the three consumers with no kill window", i, r)
					}
				}
				for _, i := range []int{1, 2} {
					r := records[i]
					if r.Source != "jsz" || len(r.Requests) != 0 || len(r.Pages) != 0 || len(r.DirectReads) != 0 || !slices.Equal(sampledNames(r), names) {
						t.Fatalf("sample %d = %+v, want a /jsz read of the three consumers and no API row", i, r)
					}
					if window := r.KillWindow; window == nil || !window.StartedAt.Equal(killed) || !slices.Equal(window.Killed, []string{"nats-2"}) {
						t.Fatalf("sample %d kill window = %+v, want nats-2's from %v", i, window, killed)
					}
					if len(r.JszReads) != 2 || r.JszReads[0].Server != "nats-0" || r.JszReads[1].Server != "nats-1" {
						t.Fatalf("sample %d jsz reads = %+v, want one of nats-0 and one of nats-1", i, r.JszReads)
					}
				}
				if ended := records[1].KillWindow.EndedAt; ended != nil {
					t.Fatalf("the window ended at %v, at answers that name no one live leader for load-b", ended)
				}
				if ended, want := records[2].KillWindow.EndedAt, starts[2].Add(2*time.Second); ended == nil || !ended.Equal(want) || !records[2].At.Equal(want) {
					t.Fatalf("the window ended at %v, want %v, when the last answer naming a live leader for every consumer came", ended, want)
				}
				if sends := sentNames(server); !slices.Equal(sends, []string{"CONSUMER.LIST offset 0", "CONSUMER.LIST offset 0", "STREAM.INFO", "STREAM.INFO"}) {
					t.Fatalf("API sends = %v, want only those of the samples outside the window", sends)
				}
				for _, name := range []string{"nats-0", "nats-1"} {
					if reads := monitors.served(name); len(reads) != 2 || !reads[0].began.Equal(starts[1]) || !reads[1].began.Equal(starts[2]) {
						t.Fatalf("%s served %+v, want one read in each window sample", name, reads)
					}
				}
				if reads := monitors.served("nats-2"); len(reads) != 0 {
					t.Fatalf("the killed server was read: %+v", reads)
				}
			})
		})
	}
}

// The sample in flight when a kill opens the window gives up its API read, keeps none of its rows,
// and reads the survivors' /jsz within what is left of its own ten-second bound: survivors that
// answer four seconds after a kill three seconds into the sample complete it at seven seconds, and
// survivors that answer eight seconds after the kill leave it missed at ten.
func TestTheSampleInFlightAtAKillReadsTheSurvivorsJszWithinItsOwnBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		delay time.Duration
		took  time.Duration
		fails bool
	}{
		{"survivors answering within the bound", 4 * time.Second, 7 * time.Second, false},
		{"survivors answering past the bound", 8 * time.Second, bus.RequestTimeout, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &sampledConsumerServer{script: map[string][]sampledReply{"STREAM.INFO": {{total: 3}}}}
				monitors := &windowMonitors{script: map[string][]windowAnswer{
					"nats-0": {{delay: tc.delay, consumers: windowLed}},
					"nats-1": {{delay: tc.delay, consumers: windowLed}},
				}}
				w, store := windowSampler(t, server, monitors)
				defer w.conn.Close()
				type sampled struct {
					start time.Time
					err   error
				}
				done := make(chan sampled, 1)
				go func() {
					start, err := w.sampleConsumers(t.Context(), time.Time{})
					done <- sampled{start, err}
				}()
				time.Sleep(3 * time.Second)
				killed := plantKill(t, w)
				got := <-done
				record := sampledRecords(t, store, 1)[0]
				requireSampleTiming(t, record, got.start, tc.took)
				if made := server.sentRequests(); len(made) != 2 || made[0].name != "STREAM.INFO" || made[1].name != "CONSUMER.LIST offset 0" || !made[1].began.Equal(got.start) {
					t.Fatalf("API sends = %+v, want the stream read and page 0, each sent once before the kill", made)
				}
				if record.Source != "jsz" || len(record.Requests) != 0 || len(record.Pages) != 0 || len(record.DirectReads) != 0 {
					t.Fatalf("sample = %+v, want a /jsz sample that keeps no row of its unanswered API read", record)
				}
				if window := record.KillWindow; window == nil || !window.StartedAt.Equal(killed) || !killed.Equal(got.start.Add(3*time.Second)) {
					t.Fatalf("kill window = %+v, want one from the kill at %v", window, killed)
				}
				if len(record.JszReads) != 2 {
					t.Fatalf("jsz reads = %+v, want one of each survivor", record.JszReads)
				}
				for _, read := range record.JszReads {
					if len(read.Pages) == 0 || !read.Pages[0].StartedAt.Equal(killed) {
						t.Fatalf("%s read = %+v, want its first page begun at the kill", read.Server, read)
					}
				}
				missed := 0
				if tc.fails {
					missed = 1
					if !errors.Is(got.err, context.DeadlineExceeded) || record.Error != got.err.Error() {
						t.Fatalf("sample = %v, %q; want a miss at its own ten-second bound", got.err, record.Error)
					}
					for _, read := range record.JszReads {
						if read.Error == nil || read.Pages[0].CompletedAt != nil || read.Pages[0].Object != nil {
							t.Fatalf("%s read = %+v, want its page unanswered at the bound", read.Server, read)
						}
					}
				} else if got.err != nil || record.Error != "" || !slices.Equal(sampledNames(record), []string{"load-a", "load-b", "load-c"}) {
					t.Fatalf("sample = %v, %q, %v; want the three consumers of the survivors' answers", got.err, record.Error, sampledNames(record))
				}
				if w.consumerReads.Reads != 1 || w.consumerReads.Missed != missed {
					t.Fatalf("consumer reads = %+v, want one read, %d missed", w.consumerReads, missed)
				}
				requireReloadLockFree(t, w)
			})
		})
	}
}

// In a /jsz sample num_pending, num_waiting and cluster.leader are null, not a follower's values,
// and every other field of each consumer is kept as the first survivor that names it answered it.
// Each page is stored as it came, after the timed sample, with its start and end times, and the
// line holds to its schema.
func TestAJszSampleRecordsTheLeadersOwnFieldsAsNullAndEveryOtherFieldAsAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		monitors := &windowMonitors{script: map[string][]windowAnswer{
			"nats-0": {{delay: time.Second, consumers: windowLed[:2]}},
			"nats-1": {{delay: 2 * time.Second, consumers: windowLed}},
		}}
		server := &sampledConsumerServer{}
		w, store := windowSampler(t, server, monitors)
		defer w.conn.Close()
		plantKill(t, w)
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if err != nil || time.Since(start) != 2*time.Second {
			t.Fatalf("sample = %v after %v, want a complete sample once both survivors answered", err, time.Since(start))
		}
		value := sampledLine(t, store, 0)
		if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(value); err != nil {
			t.Fatalf("the /jsz sample violates its schema: %v", err)
		}
		values, _ := value["values"].([]any)
		if len(values) != len(windowLed) {
			t.Fatalf("values = %v, want one of each of the three consumers", values)
		}
		for i, c := range windowLed {
			from := "nats-0"
			if i == 2 {
				from = "nats-1"
			}
			want := windowEntry(from, c)
			want["num_pending"], want["num_waiting"] = nil, nil
			want["cluster"].(map[string]any)["leader"] = nil
			if got, wantRaw := workloadRaw(values[i]), workloadRaw(want); !bytes.Equal(got, wantRaw) {
				t.Fatalf("value %d = %s, want %s's entry with null num_pending, num_waiting and cluster.leader: %s", i, got, from, wantRaw)
			}
		}
		record := sampledRecords(t, store, 1)[0]
		if len(record.JszReads) != 2 {
			t.Fatalf("jsz reads = %+v, want one of each survivor", record.JszReads)
		}
		for i, name := range []string{"nats-0", "nats-1"} {
			read, served := record.JszReads[i], monitors.served(name)
			if read.Server != name || read.Error != nil || len(read.Pages) != 2 || len(served) != 1 || len(served[0].pages) != 2 {
				t.Fatalf("%s read = %+v, served %d reads; want both answered pages of its one read", name, read, len(served))
			}
			answered := start.Add(monitors.script[name][0].delay)
			for j, page := range read.Pages {
				began := start
				if j == 1 {
					began = answered
				}
				if !page.StartedAt.Equal(began) || page.CompletedAt == nil || !page.CompletedAt.Equal(answered) || page.Error != nil {
					t.Fatalf("%s page %d = %+v, want begun at %v and answered at %v", name, j, page, began, answered)
				}
				requireStoredReply(t, store, page.Object, "", served[0].pages[j])
			}
		}
		if made := server.sentRequests(); len(made) != 0 {
			t.Fatalf("API sends = %+v, want none inside the window", made)
		}
		values[0].(map[string]any)["num_pending"] = 0
		if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(value); err == nil {
			t.Fatal("the schema takes a /jsz sample that records a follower's num_pending")
		}
	})
}

// A server counts a stream's consumers before it lists them, so one that ends in between is counted
// and named by no answer. The sample reads the survivors again within its bound, and is the read
// that names every consumer it counts; each read stays in its record.
func TestAKillWindowSampleReadsAgainWhereAConsumerEndsWhileAServerAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ended := windowAnswer{delay: time.Second, consumers: windowLed[:2]}
		ending := ended
		ending.count = 3
		monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": {ended, ended}, "nats-1": {ending, ended}}}
		w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
		defer w.conn.Close()
		plantKill(t, w)
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if took := time.Since(start); err != nil || took != 2*time.Second+jszReadAgain {
			t.Fatalf("sample = %v after %v, want the second read's answer", err, took)
		}
		record := sampledRecords(t, store, 1)[0]
		if record.Error != "" || !slices.Equal(sampledNames(record), []string{"load-a", "load-b"}) || len(record.JszReads) != 4 || record.JszRounds != 2 ||
			record.KillWindow == nil || record.KillWindow.EndedAt == nil {
			t.Fatalf("sample = %+v, want both reads of each survivor, the two consumers left and its window ended", record)
		}
		if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 0 {
			t.Fatalf("consumer reads = %+v, want one read and none missed", w.consumerReads)
		}
	})
}

// Each control fails a sample in a kill window: a survivor that does not answer within the
// ten-second bound, and a consumer the stream's consumer_count holds that no answer names in any
// read the bound leaves room for.
func TestAKillWindowSampleFailsWhereASurvivorDoesNotAnswerOrNoAnswerNamesAConsumer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		script   map[string][]windowAnswer
		deadline bool
		took     time.Duration
		values   []string
		unnamed  bool
	}{
		{name: "control: a survivor that does not answer", script: map[string][]windowAnswer{"nats-0": {{delay: time.Second, consumers: windowLed}}},
			deadline: true, took: bus.RequestTimeout, values: []string{"load-a", "load-b", "load-c"}},
		{name: "control: a consumer no answer names", script: map[string][]windowAnswer{
			"nats-0": slices.Repeat([]windowAnswer{{delay: 900 * time.Millisecond, consumers: windowLed[:2], count: 3}}, 9),
			"nats-1": slices.Repeat([]windowAnswer{{delay: 900 * time.Millisecond, consumers: windowLed[:2], count: 3}}, 9),
		}, deadline: true, took: bus.RequestTimeout, values: []string{"load-a", "load-b"}, unnamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				monitors := &windowMonitors{script: tc.script}
				w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
				defer w.conn.Close()
				plantKill(t, w)
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				took := time.Since(start)
				if err == nil || errors.Is(err, context.DeadlineExceeded) != tc.deadline || took != tc.took {
					t.Fatalf("sample = %v after %v, want a miss after %v (at the bound: %t)", err, took, tc.took, tc.deadline)
				}
				record := sampledRecords(t, store, 1)[0]
				if record.Source != "jsz" || record.Error != err.Error() || !slices.Equal(sampledNames(record), tc.values) || record.KillWindow == nil || record.KillWindow.EndedAt != nil {
					t.Fatalf("sample = %+v, want the missed /jsz sample with %v from the answers, its window still open", record, tc.values)
				}
				if (record.JszRounds == 9) != tc.unnamed {
					t.Fatalf("the sample made %d reads, want nine where a consumer went unnamed and one otherwise", record.JszRounds)
				}
				if errors.Is(err, errConsumerUnnamed) != tc.unnamed {
					t.Fatalf("sample = %v, want it to say a consumer went unnamed: %t", err, tc.unnamed)
				}
				if !tc.unnamed {
					if read := record.JszReads[1]; read.Server != "nats-1" || read.Error == nil || len(read.Pages) != 1 || read.Pages[0].CompletedAt != nil {
						t.Fatalf("nats-1 read = %+v, want its one page unanswered", read)
					}
				}
				if w.consumerReads.Reads != 1 || w.consumerReads.Missed != 1 {
					t.Fatalf("consumer reads = %+v, want one missed read", w.consumerReads)
				}
			})
		})
	}
}

// A survivor serves one of the sampler's /jsz reads at a time. A read still unanswered when the
// next sample is due fails that sample, which starts no second read beside it (the control of a
// second read started beside an unanswered one); once the server has answered, the next sample
// reads it again.
func TestASurvivorServesOneSamplerJszReadAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		monitors := &windowMonitors{script: map[string][]windowAnswer{
			"nats-0": {{delay: time.Second, consumers: windowLed}, {delay: time.Second, consumers: windowLed}},
			"nats-1": {{delay: 12 * time.Second, consumers: windowLed}, {delay: time.Second, consumers: windowLed}},
		}}
		w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
		defer w.conn.Close()
		plantKill(t, w)
		late, err := w.sampleConsumers(t.Context(), time.Time{})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(late) != bus.RequestTimeout {
			t.Fatalf("sample = %v after %v, want a miss at the bound while nats-1 has not answered", err, time.Since(late))
		}
		beside, err := w.sampleConsumers(t.Context(), late)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(beside) != 0 {
			t.Fatalf("control: sample = %v after %v, want an immediate miss while nats-1's read is unanswered", err, time.Since(beside))
		}
		for _, name := range []string{"nats-0", "nats-1"} {
			if reads := monitors.served(name); len(reads) != 1 {
				t.Fatalf("control: %s served %+v, want no read begun beside nats-1's unanswered one", name, reads)
			}
		}
		time.Sleep(3 * time.Second)
		if reads := monitors.served("nats-1"); !reads[0].ended.Equal(late.Add(12 * time.Second)) {
			t.Fatalf("nats-1's read ended at %v, want its answer at %v", reads[0].ended, late.Add(12*time.Second))
		}
		next, err := w.sampleConsumers(t.Context(), beside)
		if err != nil || time.Since(next) != time.Second {
			t.Fatalf("sample = %v after %v, want a complete sample once nats-1 has answered", err, time.Since(next))
		}
		for _, name := range []string{"nats-0", "nats-1"} {
			reads := monitors.served(name)
			if len(reads) != 2 || !reads[1].began.Equal(next) || reads[0].beside || reads[1].beside {
				t.Fatalf("%s served %+v, want two reads, never one beside another", name, reads)
			}
		}
		records := sampledRecords(t, store, 3)
		if r := records[1]; r.Source != "jsz" || len(r.JszReads) != 1 || r.JszReads[0].Server != "nats-1" || len(r.JszReads[0].Pages) != 0 || r.JszReads[0].Error == nil {
			t.Fatalf("control sample = %+v, want nats-1's unanswered read as its error and no page", r)
		}
		if w.consumerReads.Reads != 3 || w.consumerReads.Missed != 2 {
			t.Fatalf("consumer reads = %+v, want three reads, two missed", w.consumerReads)
		}
	})
}

func watcherPage(bucket string, watchers ...windowConsumer) []byte {
	infos := []*jetstream.ConsumerInfo{}
	for _, c := range watchers {
		infos = append(infos, &jetstream.ConsumerInfo{Stream: bucket, Name: c.name, Cluster: &jetstream.ClusterInfo{Name: "envoy-load", Leader: c.leader}})
	}
	return streamConsumersReply(len(infos), 0, infos)
}

// In a kill window a sample names the consumers of every stream the survivors hold, a bucket's
// watchers among them, each of which one server alone keeps. A watcher whose only copy is on the
// killed server is on no survivor, so no answer can name it: the window records it from the last API
// sample before the kill, and stays open until that server serves again, however soon each consumer
// the answers name has a live leader. The next sample reads the API of every stream again.
func TestAKillWindowCoversTheConsumersOfEveryStream(t *testing.T) {
	t.Parallel()
	const bucket = "KV_envoy_sessions"
	synctest.Test(t, func(t *testing.T) {
		streams := streamNamesAnswer(bus.Stream, bucket)
		info, page := sampledReply{total: 3}, sampledReply{names: []string{"load-a", "load-b", "load-c"}, total: 3}
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.NAMES":           {streams, streams},
			"STREAM.INFO":            {info, info},
			"CONSUMER.LIST offset 0": {page, page},
			bucket + " CONSUMER.LIST offset 0": {
				{raw: watcherPage(bucket, windowConsumer{"watch-0", "nats-0"}, windowConsumer{"watch-1", "nats-1"}, windowConsumer{"watch-2", "nats-2"})},
				{raw: watcherPage(bucket, windowConsumer{"watch-0", "nats-0"}, windowConsumer{"watch-1", "nats-1"})},
			},
		}}
		answer := func(watchers ...windowConsumer) []windowAnswer {
			return slices.Repeat([]windowAnswer{{delay: time.Second, consumers: windowLed, buckets: map[string][]windowConsumer{bucket: watchers}}}, 3)
		}
		monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": answer(windowConsumer{"watch-0", "nats-0"}), "nats-1": answer(windowConsumer{"watch-1", "nats-1"})},
			varz: map[string][]time.Duration{"nats-2": {0}}}
		w, store := windowSampler(t, server, monitors)
		defer w.conn.Close()
		w.opts.HTTP = &http.Client{Transport: workloadTestAnswer{}}
		sample := func() {
			t.Helper()
			if _, err := w.sampleConsumers(t.Context(), time.Time{}); err != nil {
				t.Fatalf("sample = %v, want a complete sample", err)
			}
		}
		sample()
		plantKill(t, w)
		sample()
		release := make(chan struct{})
		close(release)
		if _, err := plantRestart(t, w, release); err != nil {
			t.Fatalf("restart nats-2: %v", err)
		}
		sample()
		if err := (workloadNodes{w}).WaitServer(t.Context(), "nats-2"); err != nil {
			t.Fatalf("wait for nats-2: %v", err)
		}
		served := time.Now()
		sample()
		sample()
		records := sampledRecords(t, store, 5)
		for i, record := range records[1:4] {
			byStream := map[string][]string{}
			for _, info := range record.Values {
				byStream[info.Stream] = append(byStream[info.Stream], info.Name)
			}
			if record.Source != "jsz" || !slices.Equal(byStream[bus.Stream], []string{"load-a", "load-b", "load-c"}) || !slices.Equal(byStream[bucket], []string{"watch-0", "watch-1"}) {
				t.Fatalf("window sample %d reads %s and names %v; want the three consumers and the survivors' two watchers from /jsz", i, record.Source, byStream)
			}
			window := record.KillWindow
			if want := []soleCopy{{Stream: bucket, Name: "watch-2", Server: "nats-2"}}; window == nil || !slices.Equal(window.SoleCopies, want) || (window.EndedAt != nil) != (i == 2) {
				t.Fatalf("window sample %d has the window %+v; want watch-2 alone on nats-2, and the window ended only once nats-2 serves again", i, window)
			}
		}
		if restarted := records[3].KillWindow.Restarted; len(restarted) != 1 || restarted[0].ServesAt == nil || !restarted[0].ServesAt.Equal(served) {
			t.Errorf("the window's restarts are %+v, want nats-2 serving again at %v", restarted, served)
		}
		if last := records[4]; last.Source != "api" || len(last.Pages) != 2 || last.Pages[1].Stream != bucket {
			t.Errorf("the sample after the window = %+v, want the API's pages of both streams", last)
		}
		if reads := w.consumerReads.Streams; reads[bus.Stream].Reads != 5 || reads[bucket].Reads != 5 || reads[bucket].MostConsumers != 3 {
			t.Errorf("consumer_reads.streams = %s, want each stream in each of the five samples", workloadRaw(reads))
		}
		requireWindowLinesHoldTheirSchema(t, store, 5)
	})
}

// A stream that no survivor's /jsz holds fails the step in a kill window as it does outside one.
func TestAKillWindowSampleNamesAStreamNoSurvivorHolds(t *testing.T) {
	t.Parallel()
	const bucket = "KV_envoy_sessions"
	synctest.Test(t, func(t *testing.T) {
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.NAMES":                     {streamNamesAnswer(bus.Stream, bucket)},
			"STREAM.INFO":                      {{total: 1}},
			"CONSUMER.LIST offset 0":           {{names: []string{"load-a"}, total: 1}},
			bucket + " CONSUMER.LIST offset 0": {{}},
		}}
		monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": {{consumers: windowLed}}, "nats-1": {{consumers: windowLed}}}}
		w, _ := windowSampler(t, server, monitors)
		defer w.conn.Close()
		if _, err := w.sampleConsumers(t.Context(), time.Time{}); err != nil {
			t.Fatalf("sample before the kill = %v, want a complete one", err)
		}
		plantKill(t, w)
		if _, err := w.sampleConsumers(t.Context(), time.Time{}); err == nil || isSampleMissed(err) || !strings.Contains(err.Error(), bucket) {
			t.Fatalf("sample = %v, missed %t; want an error that ends the step and names %s", err, isSampleMissed(err), bucket)
		}
	})
}

const unanswered = time.Hour

func streamInfoAnswer(consumers int) []byte {
	return workloadRaw(map[string]any{"type": "io.nats.jetstream.api.v1.stream_info_response", "config": map[string]any{"name": bus.Stream},
		"state": map[string]any{"messages": 1, "consumer_count": consumers}})
}

func requireSends(t *testing.T, store memoryStore, request ConsumerReadRequest, start time.Time, began, answered []time.Duration, raws [][]byte) {
	t.Helper()
	if request.Sends != len(began) || len(request.SendRecords) != len(began) || !request.StartedAt.Equal(start.Add(began[0])) {
		t.Fatalf("%s = %+v, want %d sends, the first at %v", request.Name, request, len(began), began[0])
	}
	var first *time.Time
	for i, send := range request.SendRecords {
		if !send.StartedAt.Equal(start.Add(began[i])) {
			t.Fatalf("%s send %d began at %v, want %v", request.Name, i, send.StartedAt.Sub(start), began[i])
		}
		if answered[i] < 0 {
			if send.AnsweredAt != nil || send.Raw != nil {
				t.Fatalf("%s send %d = %+v, want no answer", request.Name, i, send)
			}
			continue
		}
		if send.AnsweredAt == nil || !send.AnsweredAt.Equal(start.Add(answered[i])) {
			t.Fatalf("%s send %d = %+v, want its answer at %v", request.Name, i, send, answered[i])
		}
		if first == nil || send.AnsweredAt.Before(*first) {
			first = send.AnsweredAt
		}
		requireStoredReply(t, store, send.Raw, send.Error, raws[i])
	}
	if (first == nil) != (request.AnsweredAt == nil) || first != nil && !request.AnsweredAt.Equal(*first) {
		t.Fatalf("%s answered at %v, want its first send's answer at %v", request.Name, request.AnsweredAt, first)
	}
}

// A STREAM.INFO or CONSUMER.INFO that no server answers within a second is sent again, once a
// second, and the first answer of any send is the one the sample uses. An info request answered
// only on its third send completes the sample, and each send is recorded with its start, its
// answer's time and its raw answer, including an earlier send's answer that came after a later
// send's, which the sample does not use.
func TestAnInfoRequestWithNoAnswerIsSentAgainEachSecond(t *testing.T) {
	t.Parallel()
	info := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","stream_name":"ENVOY_NOTIFICATIONS","name":"load-b","config":{"durable_name":"load-b"},"num_pending":7}`)
	page := consumerListReply(t, 2, 0, []string{"load-a"}, []string{"load-b"}, nil)
	for _, tc := range []struct {
		name     string
		script   map[string][]sampledReply
		request  int
		began    []time.Duration
		answered []time.Duration
		raws     [][]byte
		took     time.Duration
	}{
		{name: "STREAM.INFO answered on its third send", script: map[string][]sampledReply{
			"STREAM.INFO":            {{delay: unanswered}, {delay: unanswered}, {delay: 100 * time.Millisecond, raw: streamInfoAnswer(2)}},
			"CONSUMER.LIST offset 0": {{raw: page}},
			"CONSUMER.INFO load-b":   {{raw: info}},
		}, request: 0, began: []time.Duration{0, time.Second, 2 * time.Second}, answered: []time.Duration{-1, -1, 2100 * time.Millisecond},
			raws: [][]byte{nil, nil, streamInfoAnswer(2)}, took: 2100 * time.Millisecond},
		{name: "CONSUMER.INFO answered on its third send", script: map[string][]sampledReply{
			"STREAM.INFO":            {{raw: streamInfoAnswer(2)}},
			"CONSUMER.LIST offset 0": {{raw: page}},
			"CONSUMER.INFO load-b":   {{delay: unanswered}, {delay: unanswered}, {delay: 100 * time.Millisecond, raw: info}},
		}, request: 2, began: []time.Duration{0, time.Second, 2 * time.Second}, answered: []time.Duration{-1, -1, 2100 * time.Millisecond},
			raws: [][]byte{nil, nil, info}, took: 2100 * time.Millisecond},
		{name: "an earlier send answering after a later one", script: map[string][]sampledReply{
			"STREAM.INFO":            {{delay: 2500 * time.Millisecond, raw: streamInfoAnswer(300)}, {delay: 200 * time.Millisecond, raw: streamInfoAnswer(2)}},
			"CONSUMER.LIST offset 0": {{delay: 2 * time.Second, raw: page}},
			"CONSUMER.INFO load-b":   {{raw: info}},
		}, request: 0, began: []time.Duration{0, time.Second}, answered: []time.Duration{2500 * time.Millisecond, 1200 * time.Millisecond},
			raws: [][]byte{streamInfoAnswer(300), streamInfoAnswer(2)}, took: 3200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &sampledConsumerServer{script: tc.script}
				w, store := consumerSampler(t, server)
				defer w.conn.Close()
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				if err != nil || time.Since(start) != tc.took {
					t.Fatalf("sample = %v after %v, want a complete sample after %v", err, time.Since(start), tc.took)
				}
				record := sampledRecords(t, store, 1)[0]
				names := []string{"CONSUMER.LIST offset 0", "CONSUMER.INFO load-b"}
				if len(record.Requests) != 3 || record.Requests[1].Name != names[0] || record.Requests[2].Name != names[1] {
					t.Fatalf("requests = %+v, want STREAM.INFO, page 0 and load-b's direct read", record.Requests)
				}
				requireSends(t, store, record.Requests[tc.request], start, tc.began, tc.answered, tc.raws)
				if !slices.Equal(sampledNames(record), []string{"load-a", "load-b"}) || len(record.Pages) != 1 || len(record.DirectReads) != 1 {
					t.Fatalf("sample = %+v, want load-a from the one page asked for and load-b from its direct read", record)
				}
				if page, read := record.Requests[1].SendRecords[0], record.Requests[2].SendRecords[len(record.Requests[2].SendRecords)-1]; record.Pages[0].Raw == nil || *record.Pages[0].Raw != *page.Raw || record.DirectReads[0].Raw == nil || *record.DirectReads[0].Raw != *read.Raw {
					t.Fatalf("page %+v and direct read %+v, want each to reference the stored answer its request used", record.Pages[0], record.DirectReads[0])
				}
				for _, send := range server.sentRequests() {
					if !send.locked {
						t.Fatalf("send %+v began without authReloadMu held", send)
					}
				}
				value := sampledLine(t, store, 0)
				if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(value); err != nil {
					t.Fatalf("the sample violates its schema: %v", err)
				}
			})
		})
	}
}

// A CONSUMER.LIST page that no server answers within a second of the server's four-second gather is
// sent once more, never before, so two gathers of one page never overlap: a page whose first send
// has no answer and whose second send, five seconds after the first, answers after a gather
// completes the sample at nine seconds, with both sends recorded.
func TestAPageWithNoAnswerIsSentOnceMoreAfterTheGather(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		page := consumerListReply(t, 1, 0, []string{"load-a"}, nil, nil)
		server := &sampledConsumerServer{script: map[string][]sampledReply{
			"STREAM.INFO":            {{total: 1}},
			"CONSUMER.LIST offset 0": {{delay: unanswered}, {delay: 4 * time.Second, raw: page}},
		}}
		w, store := consumerSampler(t, server)
		defer w.conn.Close()
		start, err := w.sampleConsumers(t.Context(), time.Time{})
		if err != nil || time.Since(start) != 9*time.Second {
			t.Fatalf("sample = %v after %v, want a complete sample at nine seconds", err, time.Since(start))
		}
		made := server.sentRequests()
		if len(made) != 3 || made[2].name != "CONSUMER.LIST offset 0" || !made[2].began.Equal(start.Add(5*time.Second)) {
			t.Fatalf("sends = %+v, want page 0 sent once more five seconds after its first send", made)
		}
		record := sampledRecords(t, store, 1)[0]
		requireSends(t, store, record.Requests[1], start, []time.Duration{0, 5 * time.Second}, []time.Duration{-1, 9 * time.Second}, [][]byte{nil, page})
		if len(record.Pages) != 1 || record.Pages[0].Raw == nil || *record.Pages[0].Raw != *record.Requests[1].SendRecords[1].Raw || !slices.Equal(sampledNames(record), []string{"load-a"}) {
			t.Fatalf("sample = %+v, want load-a from the second send's stored answer", record)
		}
	})
}

// Each control fails the sample: an info request that no send answers to the ten-second bound,
// sent each second until then, and a page due to be sent again before the server's gather time
// ends, which the sample fails at rather than send it and start a second gather.
func TestASampleFailsWhereAnInfoRequestStaysUnansweredOrAPageIsSentAgainInItsGather(t *testing.T) {
	t.Parallel()
	t.Run("control: an info request unanswered to the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			server := &sampledConsumerServer{script: map[string][]sampledReply{
				"STREAM.INFO":            {{total: 2}},
				"CONSUMER.LIST offset 0": {{raw: consumerListReply(t, 2, 0, []string{"load-a"}, []string{"load-b"}, nil)}},
			}}
			w, store := consumerSampler(t, server)
			defer w.conn.Close()
			start, err := w.sampleConsumers(t.Context(), time.Time{})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != bus.RequestTimeout {
				t.Fatalf("sample = %v after %v, want a miss at the bound", err, time.Since(start))
			}
			record := sampledRecords(t, store, 1)[0]
			var began, answered []time.Duration
			for i := range 10 {
				began, answered = append(began, time.Duration(i)*time.Second), append(answered, -1)
			}
			requireSends(t, store, record.Requests[2], start, began, answered, make([][]byte, 10))
			if w.consumerReads.Missed != 1 || record.Error != err.Error() {
				t.Fatalf("sample = %+v, reads %+v; want one missed read", record, w.consumerReads)
			}
		})
	})
	t.Run("control: a page sent again before the gather time ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			server := &sampledConsumerServer{script: map[string][]sampledReply{
				"STREAM.INFO":            {{total: 1}},
				"CONSUMER.LIST offset 0": {{delay: unanswered}, {names: []string{"load-a"}, total: 1}},
			}}
			w, store := consumerSampler(t, server)
			defer w.conn.Close()
			w.listResendAfter = 2 * time.Second
			start, err := w.sampleConsumers(t.Context(), time.Time{})
			if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
				t.Fatalf("sample = %v after %v, want a miss once page 0 is due again two seconds into its gather", err, time.Since(start))
			}
			if made := server.sentRequests(); len(made) != 2 {
				t.Fatalf("sends = %+v, want page 0 sent once, never during its gather", made)
			}
			if record := sampledRecords(t, store, 1)[0]; record.Error != err.Error() || record.Requests[1].Sends != 1 || w.consumerReads.Missed != 1 {
				t.Fatalf("sample = %+v, reads %+v; want one missed read with its error and page 0's one send", record, w.consumerReads)
			}
		})
	})
}

var windowOnKilled = []windowConsumer{{"load-a", "nats-0"}, {"load-b", "nats-2"}, {"load-c", "nats-1"}}

func requireWindowLinesHoldTheirSchema(t *testing.T, store memoryStore, n int) {
	t.Helper()
	for part := range n {
		if err := resultsSchema(t, "#/$defs/consumer_sample").Validate(sampledLine(t, store, part)); err != nil {
			t.Fatalf("sample %d violates its schema: %v", part, err)
		}
	}
}

// A leader the survivors' answers name on the killed server is live only once the harness's
// restart of that server has completed and the server has answered a read of its own since then,
// since during an election a follower's cluster.leader can still name the killed server. Such a
// leader keeps the window open while the restart is under way, and once it has completed while
// the restarted server's /varz has not answered; the first sample in which that /varz answers ends
// the window. The /jsz reads still come from the survivors alone.
//
// The answer counts only in a sample whose cut it came by, the survivors' last answer. One that
// comes after the cut, before the sample collects its read, keeps the window open and is not kept
// as the server's answer, though its read is recorded as it came; one at the cut ends the window;
// an answer that names another server counts in no sample.
func TestALeaderOnTheKilledServerIsLiveOnceItsRestartCompletedAndItAnswered(t *testing.T) {
	t.Parallel()
	t.Run("from the first sample its /varz answers in", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			answers := []windowAnswer{{delay: time.Second, consumers: windowOnKilled}, {delay: time.Second, consumers: windowOnKilled}, {delay: time.Second, consumers: windowOnKilled}}
			monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": answers, "nats-1": answers},
				varz: map[string][]time.Duration{"nats-2": {unanswered, 200 * time.Millisecond}}}
			w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
			defer w.conn.Close()
			plantKill(t, w)
			type restart struct {
				at  time.Time
				err error
			}
			release, restarted := make(chan struct{}), make(chan restart, 1)
			go func() {
				at, err := plantRestart(t, w, release)
				restarted <- restart{at, err}
			}()
			var starts []time.Time
			sample := func() {
				t.Helper()
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				if err != nil {
					t.Fatalf("sample %d = %v, want a complete sample", len(starts), err)
				}
				starts = append(starts, start)
			}
			sample()
			close(release)
			done := <-restarted
			if done.err != nil {
				t.Fatalf("restart nats-2: %v", done.err)
			}
			sample()
			sample()
			records := sampledRecords(t, store, 3)
			if during := records[0]; during.KillWindow == nil || during.KillWindow.EndedAt != nil || len(during.KillWindow.Restarted) != 0 || len(during.RestartReads) != 0 {
				t.Fatalf("sample during the restart = %+v, want the window open, no restart and no read of nats-2", during)
			}
			unread := records[1]
			if window := unread.KillWindow; window == nil || window.EndedAt != nil || len(window.Restarted) != 1 || window.Restarted[0].Server != "nats-2" ||
				!window.Restarted[0].RestartedAt.Equal(done.at) || window.Restarted[0].AnsweredAt != nil {
				t.Fatalf("sample after the restart = %+v, want the window open with nats-2's restart at %v and no answer", window, done.at)
			}
			if reads := unread.RestartReads; len(reads) != 1 || reads[0].Server != "nats-2" || !reads[0].Read.StartedAt.Equal(starts[1]) || reads[0].Read.CompletedAt != nil || reads[0].Read.Error == nil {
				t.Fatalf("restart reads = %+v, want nats-2's /varz begun with the sample and unanswered when it ended", reads)
			}
			answeredAt := starts[2].Add(200 * time.Millisecond)
			answered := records[2]
			if window := answered.KillWindow; window == nil || window.EndedAt == nil || !window.EndedAt.Equal(starts[2].Add(time.Second)) ||
				len(window.Restarted) != 1 || window.Restarted[0].AnsweredAt == nil || !window.Restarted[0].AnsweredAt.Equal(answeredAt) {
				t.Fatalf("sample after nats-2 answered = %+v, want the window ended at the survivors' answers and nats-2 answered at %v", window, answeredAt)
			}
			reads := answered.RestartReads
			if len(reads) != 1 || reads[0].Read.CompletedAt == nil || !reads[0].Read.CompletedAt.Equal(answeredAt) || reads[0].Read.Error != nil {
				t.Fatalf("restart reads = %+v, want nats-2's /varz answered at %v", reads, answeredAt)
			}
			varz := monitors.servedVarz("nats-2")
			if len(varz) != 2 {
				t.Fatalf("nats-2's /varz was read %d times, want once in each sample after its restart", len(varz))
			}
			requireStoredReply(t, store, reads[0].Read.Object, "", varz[1].pages[0])
			if jsz := monitors.served("nats-2"); len(jsz) != 0 {
				t.Fatalf("the killed server's /jsz was read: %+v", jsz)
			}
			requireWindowLinesHoldTheirSchema(t, store, 3)
		})
	})
	for _, tc := range []struct {
		name       string
		varz       time.Duration
		answeredBy string
		afterCut   func()
		live       bool
	}{
		{"an answer after the cut keeps the window open", 1100 * time.Millisecond, "", func() { synctest.Sleep(200 * time.Millisecond) }, false},
		{"an answer at the cut ends the window", time.Second, "", synctest.Wait, true},
		{"an answer that names another server keeps the window open", 200 * time.Millisecond, "nats-1", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				answers := []windowAnswer{{delay: time.Second, consumers: windowOnKilled}}
				monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": answers, "nats-1": answers},
					varz: map[string][]time.Duration{"nats-2": {tc.varz}}, varzName: map[string]string{"nats-2": tc.answeredBy}}
				w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
				defer w.conn.Close()
				plantKill(t, w)
				release := make(chan struct{})
				close(release)
				if _, err := plantRestart(t, w, release); err != nil {
					t.Fatalf("restart nats-2: %v", err)
				}
				w.afterKillWindowCut = tc.afterCut
				start, err := w.sampleConsumers(t.Context(), time.Time{})
				if err != nil {
					t.Fatalf("sample = %v, want a complete sample", err)
				}
				cut, answered := start.Add(time.Second), start.Add(tc.varz)
				record := sampledRecords(t, store, 1)[0]
				reads := record.RestartReads
				if len(reads) != 1 || reads[0].Server != "nats-2" {
					t.Fatalf("restart reads = %+v, want nats-2's one /varz read", reads)
				}
				switch completed := reads[0].Read.CompletedAt; {
				case tc.answeredBy != "":
					if completed != nil || reads[0].Read.Error == nil {
						t.Fatalf("restart read = %+v, want it refused for the other server's name", reads[0])
					}
				case completed == nil || !completed.Equal(answered) || reads[0].Read.Error != nil:
					t.Fatalf("restart read = %+v, want it answered at %v, as it came", reads[0], answered)
				default:
					requireStoredReply(t, store, reads[0].Read.Object, "", monitors.servedVarz("nats-2")[0].pages[0])
				}
				window := record.KillWindow
				if window == nil || len(window.Restarted) != 1 {
					t.Fatalf("kill window = %+v, want nats-2's restart", window)
				}
				open, _ := w.currentKillWindow()
				if tc.live {
					if window.EndedAt == nil || !window.EndedAt.Equal(cut) || window.Restarted[0].AnsweredAt == nil || !window.Restarted[0].AnsweredAt.Equal(cut) || open != nil {
						t.Fatalf("kill window = %+v, still open %t; want it ended at the cut %v by nats-2's answer at it", window, open != nil, cut)
					}
				} else if window.EndedAt != nil || window.Restarted[0].AnsweredAt != nil || open == nil || open.Restarted[0].AnsweredAt != nil {
					t.Fatalf("kill window = %+v, kept %+v; want both open, with nats-2 not answered by the cut %v", window, open, cut)
				}
				requireWindowLinesHoldTheirSchema(t, store, 1)
			})
		})
	}
}

// The window still ends at the first sample at which every consumer's leader is on a live server.
// Once the restarted server has answered its /varz, a sample whose answers name no leader for one
// consumer keeps the window open, and the next sample, whose answers name each leader on a
// survivor or the restarted server, ends it without reading that server again.
func TestAKillWindowEndsAtTheFirstSampleWhoseLeadersAreAllOnLiveServers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		partly := []windowConsumer{{"load-a", "nats-0"}, {"load-b", "nats-2"}, {"load-c", ""}}
		answers := []windowAnswer{{delay: time.Second, consumers: partly}, {delay: time.Second, consumers: windowOnKilled}}
		monitors := &windowMonitors{script: map[string][]windowAnswer{"nats-0": answers, "nats-1": answers},
			varz: map[string][]time.Duration{"nats-2": {100 * time.Millisecond}}}
		w, store := windowSampler(t, &sampledConsumerServer{}, monitors)
		defer w.conn.Close()
		plantKill(t, w)
		release := make(chan struct{})
		close(release)
		if _, err := plantRestart(t, w, release); err != nil {
			t.Fatalf("restart nats-2: %v", err)
		}
		first, err := w.sampleConsumers(t.Context(), time.Time{})
		if err != nil {
			t.Fatalf("first sample = %v, want a complete sample", err)
		}
		second, err := w.sampleConsumers(t.Context(), first)
		if err != nil {
			t.Fatalf("second sample = %v, want a complete sample", err)
		}
		answeredAt := first.Add(100 * time.Millisecond)
		records := sampledRecords(t, store, 2)
		if window := records[0].KillWindow; window == nil || window.EndedAt != nil || len(window.Restarted) != 1 || window.Restarted[0].AnsweredAt == nil ||
			!window.Restarted[0].AnsweredAt.Equal(answeredAt) || len(records[0].RestartReads) != 1 {
			t.Fatalf("first sample = %+v, want the window open for load-c, with nats-2 answered at %v", records[0], answeredAt)
		}
		if window := records[1].KillWindow; window == nil || window.EndedAt == nil || !window.EndedAt.Equal(second.Add(time.Second)) ||
			len(window.Restarted) != 1 || window.Restarted[0].AnsweredAt == nil || !window.Restarted[0].AnsweredAt.Equal(answeredAt) || len(records[1].RestartReads) != 0 {
			t.Fatalf("second sample = %+v, want the window ended at its answers, nats-2 not read again", records[1])
		}
		if varz := monitors.servedVarz("nats-2"); len(varz) != 1 {
			t.Fatalf("nats-2's /varz was read %d times, want once", len(varz))
		}
		requireWindowLinesHoldTheirSchema(t, store, 2)
	})
}
