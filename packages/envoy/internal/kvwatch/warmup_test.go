package kvwatch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// jsonLogger is a JSON logger over a buffer, the shape of the one the listener hands a watcher, and
// a reader that decodes its records back, so a test asserts a line's fields rather than its
// rendering. Nothing reaches it through slog.Default(): a line the watcher writes anywhere but its
// own logger is missing here.
func jsonLogger(t *testing.T) (*slog.Logger, func() []map[string]any) {
	t.Helper()
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger, func() []map[string]any {
		var records []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if line == "" {
				continue
			}
			record := map[string]any{}
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("decode a log record: %v (%s)", err, line)
			}
			records = append(records, record)
		}
		return records
	}
}

type lockedBuffer = logtest.Buffer

// record returns the one record whose msg is msg, failing when there is none or more than one.
func record(t *testing.T, records []map[string]any, msg string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, r := range records {
		if r["msg"] == msg {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one %q record, got %d of them in:\n%v", msg, len(found), records)
	}
	return found[0]
}

// causing is every record whose cause attribute is cause, in order: a line about a rollback, a
// recreate or a resume names its cause there, so a test reads which event a line reports from it
// rather than from the line's wording.
func causing(records []map[string]any, cause string) []map[string]any {
	var found []map[string]any
	for _, r := range records {
		if r["cause"] == cause {
			found = append(found, r)
		}
	}
	return found
}

// A cache's warm-up says what it cost and how it ended: an interest bucket can carry tens of
// thousands of delete markers behind a few live keys, every warm-up streams them all, and the
// restart's log has to say where that time went. The two counts are disjoint, like
// the role restore line's: entries are the live keys the scan delivered, delete_markers what it
// streamed past to find them.
func TestAWarmUpLogsWhatItStreamedAndThatItCompleted(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	const (
		live    = 3
		markers = 4
	)
	for i := range live {
		if _, err := kv.Put(fmt.Sprintf("live-%d", i), []byte("1")); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	for i := range markers {
		key := fmt.Sprintf("gone-%d", i)
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if err := kv.Delete(key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}

	logger, records := jsonLogger(t)
	into := newSeen()
	w := kvwatch.New("interest registry", kv, into, kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	line := record(t, records(), "interest registry cache warm-up")
	if line["level"] != "INFO" || line["outcome"] != "completed" {
		t.Fatalf("a completed warm-up logged level=%v outcome=%v, want INFO completed: %v", line["level"], line["outcome"], line)
	}
	if line["entries"] != float64(live) || line["delete_markers"] != float64(markers) {
		t.Fatalf("warm-up line entries=%v delete_markers=%v, want %d and %d: %v",
			line["entries"], line["delete_markers"], live, markers, line)
	}
	if line["bucket"] != kv.Bucket() {
		t.Fatalf("warm-up line bucket=%v, want %q", line["bucket"], kv.Bucket())
	}
	if _, ok := line["elapsed_ms"].(float64); !ok {
		t.Fatalf("warm-up line elapsed_ms=%v, want the milliseconds the scan took", line["elapsed_ms"])
	}
}

// A warm-up whose initial scan timed out says so, at WARN, and is not the watcher's error: the
// watcher is still running, so Err() stays nil and nothing - not the listener's self-health
// rebuild, not /healthz - reads it as dead. The jetstream watcher
// has no idle bound of its own, so the watcher's idle wait ends a scan that delivers nothing for
// kvwatch.ScanIdleTimeout (stallsAfter stalls one; the test fires the wait on the injected clock).
// The read is incomplete, so it completes nothing and the copy is not served; the watcher reads the
// bucket again itself after its re-read delay, and that read's warm-up line says it completed.
func TestATimedOutWarmUpSaysSoAndIsReadAgainByTheWatcher(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	for _, key := range []string{"one", "two", "three"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	logger, records := jsonLogger(t)
	into := newSeen()
	arm := &armed{}
	now := newClock()
	handle := scripted(kv, stallsAfter(1))
	w := kvwatch.New("interest registry", handle.handle(), into, kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(arm.idleFunc()), kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the scan's one record", func() bool { return into.has("one") })
	if w.Ready() {
		t.Fatal("ready while the scan was still under way")
	}
	now.advance(kvwatch.ScanIdleTimeout)
	arm.fireIdle(t)
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const warmUp = "interest registry cache warm-up"
	if timedOut := matching(records(), "WARN", warmUp); len(timedOut) != 1 || timedOut[0]["outcome"] != "timed out" {
		t.Fatalf("a timed-out warm-up logged %v, want one WARN line with outcome \"timed out\"", timedOut)
	}
	if err := w.Err(); err != nil {
		t.Fatalf("Err() = %v after a timed-out warm-up; a live watcher's cache must not read as dead", err)
	}
	if err := w.Servable(); !errors.Is(err, kvwatch.ErrRefilling) || len(into.completions()) != 0 {
		t.Fatalf("after the timed-out warm-up: Servable %v, %d reads completed; want %v and none", err, len(into.completions()), kvwatch.ErrRefilling)
	}
	// The watcher is live: a key written after the timeout still reaches the cache.
	if _, err := kv.Put("after-the-timeout", []byte("1")); err != nil {
		t.Fatalf("put after-the-timeout: %v", err)
	}
	eventually(t, "a key written after the timed-out scan", func() bool { return into.has("after-the-timeout") })

	testwait.Until(t, "the re-read to be armed", func() (int, bool) {
		waits := arm.waits()
		return waits, waits == 1
	})
	if got := arm.asked(); got != 5*time.Second {
		t.Fatalf("the re-read waits %v, want 5s", got)
	}
	arm.fireIt(t)
	eventually(t, "the re-read's completion", w.Following)
	if completed := matching(records(), "INFO", warmUp); len(completed) != 1 || completed[0]["outcome"] != "completed" || completed[0]["entries"] != float64(4) {
		t.Fatalf("the re-read logged %v, want one INFO warm-up line with outcome completed and all 4 entries", completed)
	}
	if err := w.Err(); err != nil || w.Servable() != nil || handle.watches() != 2 {
		t.Fatalf("after the re-read: Err %v, Servable %v, %d watches; want no error, served, the re-read the watcher started itself",
			err, w.Servable(), handle.watches())
	}
}

// A resumed read's warm-up line says it resumed and from which revision, and counts the records of
// its replay alone.
func TestAResumedReadLogsItsWarmUpAsResumedFromItsRevision(t *testing.T) {
	paused := newPausing(t)
	r := newResumeRig(t, []string{"a", "b"}, nil, paused.step())
	through := r.lastSeq(t)
	paused.stop()
	r.outage(time.Second)
	r.put(t, "c", "c")
	r.del(t, "a")
	r.rewatch(t)
	line := r.lastWarmUp(t)
	if line["level"] != "INFO" || line["outcome"] != "resumed" || line["from_revision"] != float64(through+1) ||
		line["entries"] != float64(1) || line["delete_markers"] != float64(1) || line["bucket"] != testBucketName {
		t.Fatalf("the resumed read's warm-up = %v, want INFO, resumed from %d, one entry and one delete marker of bucket %s", line, through+1, testBucketName)
	}
	if first := r.warmUps()[0]; first["outcome"] != "completed" || first["from_revision"] != nil {
		t.Fatalf("the start's warm-up = %v, want completed, with no from_revision", first)
	}
}
