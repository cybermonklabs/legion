//go:build testhooks

package routes_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/logtest"
)

const coldFeedComments = 200

func coldFeedDisplayCache(filler json.RawMessage, round int) {
	pmdoc.PutStoredDisplayTree(pmdoc.TextSum("a cold feed benchmark's display cache filler "+strconv.Itoa(round)),
		pmdoc.DisplayLatest, filler)
}

func coldFeedAnswers(s *api.ServerForTest) {
	(*api.ServerListAnswersForTest(s)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
}

func coldFeedUnstoredTrees(b *testing.B, database *store.Store) {
	b.Helper()
	if _, err := database.Pool.Exec(b.Context(), `delete from text_trees`); err != nil {
		b.Fatalf("empty the stored trees: %v", err)
	}
}

func coldFeedFiller() json.RawMessage {
	return make(json.RawMessage, pmdoc.DisplayTreeLongestKept())
}

func BenchmarkTheActivityFeedsColdRead(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))

	handler, database, _, server := testserver.NewRegisteredTestServer(b, testserver.TestServerOptions{})
	benchmarkFeedProject(b, database, "FEED")
	target := benchmarkCommentFeed(b, handler, coldFeedComments)
	api.ServerDetachedForTest(server).Wait()
	filler := coldFeedFiller()
	for _, read := range []struct {
		name     string
		trees    bool
		cached   bool
		unstored bool
	}{
		{name: "with trees", trees: true},
		{name: "without trees"},
		{name: "with trees, the trees cached", trees: true, cached: true},
		{name: "with trees, the table empty", trees: true, unstored: true},
	} {
		b.Run(read.name, func(b *testing.B) {
			b.ReportAllocs()
			round := 0
			for b.Loop() {
				b.StopTimer()
				round++
				coldFeedAnswers(server)
				if !read.cached {
					coldFeedDisplayCache(filler, round)
				}
				if read.unstored {
					coldFeedUnstoredTrees(b, database)
				}
				b.StartTimer()
				response := benchmarkFeedRead(b, handler, target, read.trees)
				if response.Code != http.StatusOK {
					b.Fatalf("GET %s = %d, want 200", target, response.Code)
				}
			}
		})
	}
}

func BenchmarkTheActivityFeedsColdStages(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))

	handler, database, _, server := testserver.NewRegisteredTestServer(b, testserver.TestServerOptions{})
	benchmarkFeedProject(b, database, "FEED")
	key := benchmarkColdFeedIssue(b, handler)
	api.ServerDetachedForTest(server).Wait()
	ctx := b.Context()
	events, err := api.ServerReadEventsForTest(server, ctx, model.Actor{}, core.IssueOwnerForTest(key), *core.NewEventListOptionsForTest(core.EventListOptionsFieldsForTest{Descending: true, Limit: coldFeedComments}))
	if err != nil {
		b.Fatalf("read the feed of %s: %v", key, err)
	}
	if len(events) != coldFeedComments {
		b.Fatalf("the feed of %s holds %d events, want %d", key, len(events), coldFeedComments)
	}
	entries := core.EventDisplayTextsForTest(nil, events...)
	keys := make([]texttrees.Key, 0, len(entries))
	seen := make(map[texttrees.Key]struct{}, len(entries))
	for _, entry := range entries {
		if entry.Mode != pmdoc.DisplayBody {
			b.Fatalf("the feed of %s carries a non-body text (mode %d), which these steps do not read", key, entry.Mode)
		}
		textKey := texttrees.Key{Sum: pmdoc.TextSum(entry.Text), Mode: entry.Mode}
		if _, repeated := seen[textKey]; repeated {
			continue
		}
		seen[textKey] = struct{}{}
		keys = append(keys, textKey)
	}
	table := texttrees.New(database.Pool)
	stored, err := table.ReadKeys(ctx, keys)
	if err != nil {
		b.Fatalf("read the stored trees of %s: %v", key, err)
	}
	if len(stored) != len(keys) {
		b.Fatalf("the table holds %d of the feed's %d trees, want all of them", len(stored), len(keys))
	}
	filler := coldFeedFiller()

	b.Run("the texts of the page", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			reader := core.BuiltDisplayTreesForTest(b.Context(), true)
			core.AttachEventTreesForTest(events, reader)
			if len(core.DisplayTreeReaderTextsForTest(reader)) != len(keys) {
				b.Fatalf("the page registered %d texts, want %d", len(core.DisplayTreeReaderTextsForTest(reader)), len(keys))
			}
		}
	})

	b.Run("the priming query", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := table.ReadKeys(ctx, keys); err != nil {
				b.Fatalf("read the stored trees: %v", err)
			}
		}
	})

	b.Run("the cache puts", func(b *testing.B) {
		b.ReportAllocs()
		round := 0
		for b.Loop() {
			b.StopTimer()
			round++
			pmdoc.PutStoredDisplayTree(pmdoc.TextSum("a cold stage benchmark's filler "+strconv.Itoa(round)),
				pmdoc.DisplayLatest, filler)
			b.StartTimer()
			for _, held := range keys {
				pmdoc.PutStoredDisplayTree(held.Sum, held.Mode, stored[held])
			}
		}
	})

	b.Run("the trees of the answer", func(b *testing.B) {
		b.ReportAllocs()
		shaped := make([]model.Event, len(events))
		for _, held := range keys {
			pmdoc.PutStoredDisplayTree(held.Sum, held.Mode, stored[held])
		}
		for b.Loop() {
			copy(shaped, events)
			reader := core.BuiltDisplayTreesForTest(b.Context(), true)
			core.AttachEventTreesForTest(shaped, reader)
			core.DisplayTreeReaderResolveForTest(reader)
		}
	})

	withTrees := make([]model.Event, len(events))
	copy(withTrees, events)
	shaping := core.BuiltDisplayTreesForTest(b.Context(), true)
	core.AttachEventTreesForTest(withTrees, shaping)
	core.DisplayTreeReaderResolveForTest(shaping)
	plain, err := core.EncodeListAnswerForTest(events)
	if err != nil {
		b.Fatalf("encode the feed without trees: %v", err)
	}
	treed, err := core.EncodeListAnswerForTest(withTrees)
	if err != nil {
		b.Fatalf("encode the feed with trees: %v", err)
	}

	for _, answer := range []struct {
		name    string
		events  []model.Event
		encoded core.ListAnswerBytesForTest
	}{
		{"with trees", withTrees, treed},
		{"without trees", events, plain},
	} {
		b.Run("the JSON encode/"+answer.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := core.EncodeListAnswerForTest(answer.events); err != nil {
					b.Fatalf("encode the feed: %v", err)
				}
			}
			b.ReportMetric(float64(len(answer.encoded)), "B/answer")
		})
		b.Run("the gzip/"+answer.name, func(b *testing.B) {
			b.ReportAllocs()
			compressed, err := core.GzipListAnswerForTest(answer.encoded)
			if err != nil {
				b.Fatalf("compress the feed: %v", err)
			}
			for b.Loop() {
				if _, err := core.GzipListAnswerForTest(answer.encoded); err != nil {
					b.Fatalf("compress the feed: %v", err)
				}
			}
			b.ReportMetric(float64(len(compressed)), "B/answer")
		})
	}

	b.Run("the trees read from the markdown", func(b *testing.B) {
		b.ReportAllocs()
		round := 0
		for b.Loop() {
			b.StopTimer()
			round++
			coldFeedDisplayCache(filler, round)
			b.StartTimer()
			for _, entry := range entries {
				if tree := pmdoc.DisplayTreeToStore(entry.Text, pmdoc.DisplayBody); tree == nil {
					b.Fatalf("no tree of %q", entry.Text)
				}
			}
		}
	})
}

func benchmarkColdFeedIssue(b *testing.B, handler http.Handler) string {
	b.Helper()
	key := benchmarkFeedIssue(b, handler, "A cold feed of comments")
	for index := range coldFeedComments {
		benchmarkFeedWrite(b, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": benchmarkFeedComment + "\n\nComment " + strconv.Itoa(index) + ".",
		}, http.StatusCreated)
	}
	benchmarkFeedTarget(b, handler, key, map[string]int{"comment.created": coldFeedComments})
	return key
}
