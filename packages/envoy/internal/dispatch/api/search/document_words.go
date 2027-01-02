package search

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DocumentWordsFillLogPerSecond is how many bytes of write-ahead log the whole server may write in a second while the
// first fill of document_words goes on: the fill rests while the server writes more, whoever writes it. What was written
// beyond that is owed, and time pays it off.
const DocumentWordsFillLogPerSecond = 10 << 20

// DocumentWordsRest is how old the newest version of a saved document must be before its rows are stored. Each step writes
// to pages all over the index of document_words, so a document that is saved often costs one step and not one for each
// save. Until then a search reads the document's words as it does without rows. The first fill waits for no document.
const DocumentWordsRest = 10 * time.Minute

const (
	documentWordsReadGap       = time.Second
	documentWordsFillMostOwed  = 10 * time.Second
	documentWordsFillLook      = time.Second
	documentWordsFillWarnEvery = 10 * time.Minute
)

type documentWords struct {
	database *store.Store
	clock    clock.Clock
	pace     documentWordsPace

	reading sync.Mutex

	mutex       sync.Mutex
	saved       documentWordsList
	first       documentWordsList
	failed      []string
	failedUntil time.Time
	retry       duty.Backoff
}

type documentWordsList struct {
	due    []store.DocumentWithoutWordRows
	rested time.Time
	readAt time.Time
	stale  bool
	done   bool
}

func newDocumentWords(database *store.Store, c clock.Clock, written func(context.Context) (int64, error)) *documentWords {
	return &documentWords{database: database, clock: c, pace: documentWordsPace{clock: c, written: written},
		retry: duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}}
}

func (w *documentWords) look() {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.saved.stale, w.first.stale = true, true
}

func (w *documentWords) storeOne(ctx context.Context, fills bool) (more bool, next time.Time) {
	document, next, err := w.take(ctx, &w.saved, false)
	if err == nil && document.ArtifactID == "" && fills {
		var nextFirst time.Time
		document, nextFirst, err = w.take(ctx, &w.first, true)
		next = earliest(next, nextFirst)
	}
	switch {
	case err != nil:
		return false, w.leaveOut(ctx, document, err)
	case document.ArtifactID == "":
		return false, next
	}
	if document.First {
		wait, err := w.pace.wait(ctx)
		if err != nil || wait > 0 {
			w.giveBack(document)
		}
		if err != nil {
			return false, w.leaveOut(ctx, store.DocumentWithoutWordRows{}, err)
		}
		if wait > 0 {
			return w.clock.Sleep(ctx, min(wait, documentWordsFillLook)) == nil, time.Time{}
		}
	}
	stored, err := w.database.StoreDocumentWords(ctx, document)
	switch {
	case err != nil:
		w.leaveOut(ctx, document, err)
	case !stored:
		w.passOver(document)
	}
	return true, time.Time{}
}

func (w *documentWords) take(ctx context.Context, list *documentWordsList, first bool) (document store.DocumentWithoutWordRows, next time.Time, err error) {
	w.reading.Lock()
	defer w.reading.Unlock()
	if beside, reads := w.startRead(list); reads {
		due, err := w.database.DocumentsWithoutWordRows(ctx, first, beside...)
		w.endRead(list, due, err)
		if err != nil {
			return document, time.Time{}, err
		}
	}
	w.mutex.Lock()
	defer w.mutex.Unlock()
	switch {
	case w.allFailed():
		return document, w.failedUntil, nil
	case len(list.due) == 0 && !list.stale:
		return document, earliest(w.failedUntil, list.rested), nil
	case len(list.due) == 0:
		return document, list.readAt.Add(documentWordsReadGap), nil
	}
	document, list.due = list.due[0], list.due[1:]
	return document, time.Time{}, nil
}

func (w *documentWords) allFailed() bool {
	return len(w.failed) >= store.DocumentsWithoutWordRowsLimit
}

func (w *documentWords) startRead(list *documentWordsList) (beside []string, reads bool) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	now := w.clock.Now()
	if len(w.failed) > 0 && !now.Before(w.failedUntil) {
		w.failed, w.failedUntil = nil, time.Time{}
		w.saved.stale, w.first.stale = true, true
	}
	if !list.rested.IsZero() && !now.Before(list.rested) {
		list.stale, list.rested = true, time.Time{}
	}
	if w.allFailed() || len(list.due) > 0 || !list.stale || now.Before(list.readAt.Add(documentWordsReadGap)) {
		return nil, false
	}
	list.stale, list.readAt = false, now
	return slices.Clone(w.failed), true
}

func (w *documentWords) endRead(list *documentWordsList, due []store.DocumentWithoutWordRows, err error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if err != nil {
		list.stale = true
		return
	}
	list.due, list.rested = w.afterRest(due)
	list.stale = list.stale || len(list.due) == store.DocumentsWithoutWordRowsLimit
	list.done = len(list.due) == 0 && len(w.failed) == 0
	if w.saved.done && w.first.done {
		w.retry.Reset()
	}
}

func (w *documentWords) afterRest(documents []store.DocumentWithoutWordRows) (due []store.DocumentWithoutWordRows, next time.Time) {
	now := w.clock.Now()
	for index, document := range documents {
		if rested := document.SavedAt.Add(DocumentWordsRest); !document.First && now.Before(rested) {
			return documents[:index], rested
		}
	}
	return documents, time.Time{}
}

func (w *documentWords) giveBack(document store.DocumentWithoutWordRows) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.first.due = slices.Insert(w.first.due, 0, document)
}

func (w *documentWords) passOver(document store.DocumentWithoutWordRows) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if document.First {
		w.first.due, w.first.stale = nil, true
		return
	}
	w.saved.stale = true
}

func (w *documentWords) leaveOut(ctx context.Context, document store.DocumentWithoutWordRows, err error) time.Time {
	if ctx.Err() != nil {
		return time.Time{}
	}
	w.mutex.Lock()
	defer w.mutex.Unlock()
	wait := w.retry.Next()
	again := w.clock.Now().Add(wait)
	if document.ArtifactID != "" {
		w.failed, w.failedUntil = append(w.failed, document.ArtifactID), again
	}
	w.saved.done, w.first.done = false, false
	slog.Error("dispatch: store the search words of a document in rows", "error", err, "retry", wait)
	return again
}

type documentWordsPace struct {
	clock   clock.Clock
	written func(context.Context) (int64, error)

	last int64
	at   time.Time
	owed int64

	restsSince   time.Time
	writtenSince int64
}

func (p *documentWordsPace) wait(ctx context.Context) (time.Duration, error) {
	written, err := p.written(ctx)
	if err != nil {
		return 0, err
	}
	now := p.clock.Now()
	if !p.at.IsZero() {
		p.owed = min(max(p.owed+max(written-p.last, 0)-fillLogIn(now.Sub(p.at)), 0), fillLogIn(documentWordsFillMostOwed))
	}
	p.last, p.at = written, now
	if p.owed == 0 {
		p.restsSince = time.Time{}
		return 0, nil
	}
	p.warn(now, written)
	return time.Duration(float64(p.owed) / DocumentWordsFillLogPerSecond * float64(time.Second)), nil
}

func fillLogIn(span time.Duration) int64 {
	return int64(span.Seconds() * DocumentWordsFillLogPerSecond)
}

func (p *documentWordsPace) warn(now time.Time, written int64) {
	rested := now.Sub(p.restsSince)
	switch {
	case p.restsSince.IsZero():
	case rested < documentWordsFillWarnEvery:
		return
	default:
		slog.Warn("dispatch: the first fill of document_words rests, because the server writes more write-ahead log than the fill allows",
			"rested", rested, "bytes_per_second", int64(float64(written-p.writtenSince)/rested.Seconds()), "limit", DocumentWordsFillLogPerSecond)
	}
	p.restsSince, p.writtenSince = now, written
}
