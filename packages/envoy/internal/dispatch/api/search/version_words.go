package search

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// VersionWordsBuilders is how many document versions each worker process makes the search words of at one time.
const VersionWordsBuilders = 2

const versionWordsWarnEvery = time.Minute

// RunVersionWords makes the search words of each document version whose save stored it without them
// (store.FillVersionWords), the version that waits longest first, until ctx ends. Each signal of a wake starts a pass of
// one builder, at most one each searchkit.SearchItemsWorkerGap, which goes on until no version waits. wakes are wakes on
// events.SearchQueueChannel, which every commit that appends an event signals, as each save of a document does.
//
// Two builders never take one version, in one process or in two: each passes over a version that another one works on, and
// takes the next oldest. Where every version that waits is taken, it looks again after searchkit.SearchItemsWorkerRetry,
// because nothing says that the other one stopped without its work done.
//
// A builder that finds no version it can take stores the words of one document in document_words
// (store.StoreDocumentWords), and then looks for versions again: it does so too while the versions that wait are left out
// after a failure, or another builder works on them. Documents that were saved since their rows were stored come first. The first builder of each process then takes the documents without rows, as long as the server writes less
// write-ahead log than DocumentWordsFillLogPerSecond, and logs when it has rested for ten minutes. Each process reads
// which documents wait at most once a second for each of the two kinds, because that read goes through document_search.
//
// A version whose words cannot be made is logged and left out for a time that doubles with each further failure, up to
// searchkit.SearchItemsWorkerRetryMax, while the others go on, and so is a document whose rows cannot be stored. Until its
// words are made, a search at a past time makes them from its text. While a save would make its own words because too many
// versions or too much text waits, or one waits for too long, one builder logs that each minute.
func RunVersionWords(ctx context.Context, database *store.Store, wakes [VersionWordsBuilders]<-chan struct{}) {
	documents := newDocumentWords(database, clock.Real(), database.WrittenLog)
	var builders sync.WaitGroup
	for index, wake := range wakes {
		builders.Go(func() { duty.RunWoken(ctx, versionWordsLoop(documents, wake, index == 0)) })
	}
	builders.Wait()
}

func versionWordsLoop(documents *documentWords, wake <-chan struct{}, first bool) duty.WokenLoop {
	builder := &versionWordsBuilder{database: documents.database, clock: documents.clock, documents: documents, first: first,
		retry: duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}}
	return duty.WokenLoop{Wake: wake, MinGap: searchkit.SearchItemsWorkerGap, Clock: documents.clock, Pass: builder.pass}
}

type versionWordsBuilder struct {
	database  *store.Store
	clock     clock.Clock
	documents *documentWords

	failed      []string
	failedUntil time.Time
	retry       duty.Backoff

	first  bool
	warned time.Time
}

func (b *versionWordsBuilder) pass(ctx context.Context) time.Time {
	b.documents.look()
	var others time.Time
	for ctx.Err() == nil {
		if !b.clock.Now().Before(b.failedUntil) {
			b.failed, b.failedUntil = nil, time.Time{}
		}
		waiting, err := b.database.VersionsWithoutWords(ctx, b.failed...)
		if err != nil {
			return b.after(ctx, err)
		}
		b.warn(waiting)
		if waiting.Versions == 0 {
			b.retry.Reset()
		}
		if waiting.Others == 0 && !others.IsZero() {
			b.documents.look()
			others = time.Time{}
		}
		if waiting.Others > 0 && !b.clock.Now().Before(others) {
			filled, err := b.database.FillVersionWords(ctx, b.failed...)
			switch {
			case err != nil && filled.ID == "":
				return b.after(ctx, err)
			case err != nil:
				b.failedUntil = b.after(ctx, err)
				b.failed = append(b.failed, filled.ID)
			case filled.ID == "":
				others = b.clock.Now().Add(searchkit.SearchItemsWorkerRetry)
			default:
				b.documents.look()
			}
			continue
		}
		if more, next := b.documents.storeOne(ctx, b.first); !more {
			return earliest(b.failedUntil, others, next)
		}
	}
	return time.Time{}
}

func earliest(times ...time.Time) (first time.Time) {
	for _, at := range times {
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

func (b *versionWordsBuilder) after(ctx context.Context, err error) time.Time {
	if ctx.Err() != nil {
		return time.Time{}
	}
	wait := b.retry.Next()
	slog.Error("dispatch: make the search words of a document version", "error", err, "retry", wait)
	return b.clock.Now().Add(wait)
}

func (b *versionWordsBuilder) warn(waiting store.VersionsWithoutWords) {
	now := b.clock.Now()
	if !b.first || !waiting.Full || now.Sub(b.warned) < versionWordsWarnEvery {
		return
	}
	b.warned = now
	slog.Warn("dispatch: too many document versions wait for their search words, so each save makes its own until they are made",
		"versions_at_least", waiting.Versions, "bytes_at_least", waiting.Bytes, "oldest", waiting.Oldest)
}
