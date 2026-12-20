package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseInstall is the install line's time the release waits after.
const releaseInstall = int64(1_797_000_000_000_000_000)

func releaseAt(ms int64) int64 { return releaseInstall + ms*int64(time.Millisecond) }

// releaseUncounted are answers that did not begin inside the read, as a poll's file holds them: a
// 200 that began at the install line's time, the refilling 503 that began 5 ms after it, and a 200
// the poll could not decode.
func releaseUncounted(t testing.TB) string {
	return releasePollLines(t,
		rereadAnswer(releaseAt(0), releaseAt(20)),
		observation{List: "sessions", Start: releaseAt(5), End: releaseAt(7), Status: http.StatusServiceUnavailable, RetryAfter: refillingRetryAfter, Error: refillingMessage, Code: refillingCode},
		observation{List: "sessions", Start: releaseAt(3), End: releaseAt(9), Status: http.StatusOK, Transport: "undecodable 200: unexpected end of JSON input"},
	)
}

// releaseCounted is the first answer that began inside the read: a 200 that began 2 ms after the
// install line.
var releaseCounted = rereadAnswer(releaseAt(2), releaseAt(31))

// releasePollLines is a poll's file of answers, one line each as runPoll writes them.
func releasePollLines(t testing.TB, answers ...observation) string {
	t.Helper()
	var b strings.Builder
	for _, o := range answers {
		line, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func releaseArgs(poll, release, timeout string) []string {
	return []string{"-obs", poll, "-after-ns", strconv.FormatInt(releaseInstall, 10), "-release", release, "-timeout", timeout}
}

func appendReleasePoll(t testing.TB, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func wantNoRelease(t testing.TB, path, when string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: the release file is there (%v), want none", when, err)
	}
}

// wantReleased fails t unless the release file exists and the release printed the counted
// answer's end, then a time from began to ended.
func wantReleased(t testing.TB, path, printed string, began, ended int64) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the release file: %v", err)
	}
	var end, created int64
	if _, err := fmt.Sscanf(printed, "%d %d\n", &end, &created); err != nil {
		t.Fatalf("the release printed %q: %v", printed, err)
	}
	if end != releaseCounted.End {
		t.Fatalf("the release printed the end %d, want the counted answer's, %d", end, releaseCounted.End)
	}
	if created < began || created > ended {
		t.Fatalf("the release printed the creation time %d, want one from %d to %d, while it ran", created, began, ended)
	}
}

func TestReleaseCreatesTheFileForTheFirstAnswerThatBeganInsideTheRead(t *testing.T) {
	dir := t.TempDir()
	poll, release := filepath.Join(dir, "poll.jsonl"), filepath.Join(dir, "release")
	appendReleasePoll(t, poll, releaseUncounted(t)+releasePollLines(t, releaseCounted))
	var out bytes.Buffer
	began := time.Now().UnixNano()
	if err := releaseWhenObserved(releaseArgs(poll, release, "1m"), &out); err != nil {
		t.Fatalf("release: %v", err)
	}
	wantReleased(t, release, out.String(), began, time.Now().UnixNano())
}

// The release file at the end cannot show whether the release read the poll's file again as it
// grew, so after each write, while nothing countable is in the file, the test lets the release
// read it again and reads that it has neither returned nor released; and once the answer inside
// the read is whole, that it has released within 10 ms, since it reads the file at least that
// often.
func TestReleaseFollowsAPollFileWrittenAfterItStarts(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		dir := t.TempDir()
		poll, release := filepath.Join(dir, "poll.jsonl"), filepath.Join(dir, "release")
		var out bytes.Buffer
		done, ended := make(chan error, 1), make(chan struct{})
		began := time.Now().UnixNano()
		go func() {
			defer close(ended)
			done <- releaseWhenObserved(releaseArgs(poll, release, "1m"), &out)
		}()
		// A bubble's goroutines end before it does: after a failure, the release ends at its timeout.
		t.Cleanup(func() { <-ended })
		following := func(when string) {
			t.Helper()
			testwait.Idle(t, 50*time.Millisecond, "the release's 2 ms pause between two reads of the poll's file: 50 ms is 25 of those pauses, so it has read the file again since the write")
			select {
			case err := <-done:
				t.Fatalf("%s: the release returned %v, want it still following the poll's file", when, err)
			default:
			}
			wantNoRelease(t, release, when)
		}

		following("before the poll's file exists")
		appendReleasePoll(t, poll, releaseUncounted(t))
		following("with no answer inside the read")
		counted := releasePollLines(t, releaseCounted)
		appendReleasePoll(t, poll, counted[:len(counted)/2])
		following("with the answer inside the read half written")

		appendReleasePoll(t, poll, counted[len(counted)/2:])
		testwait.Idle(t, 10*time.Millisecond, "the release's 2 ms pause between two reads of the poll's file: in 10 ms, the most the release lets pass between two reads, it has read the counted answer")
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("release: %v", err)
			}
		default:
			t.Fatal("the release had not returned 10 ms after the answer inside the read was whole in the poll's file")
		}
		wantReleased(t, release, out.String(), began, time.Now().UnixNano())
	})
}

func TestReleaseTimesOutWithoutAnAnswerInsideTheRead(t *testing.T) {
	dir := t.TempDir()
	poll, release := filepath.Join(dir, "poll.jsonl"), filepath.Join(dir, "release")
	appendReleasePoll(t, poll, releaseUncounted(t))
	err := runRelease(releaseArgs(poll, release, "50ms"))
	if err == nil || !strings.Contains(err.Error(), poll) {
		t.Fatalf("release with no answer inside the read = %v, want an error naming %s", err, poll)
	}
	wantNoRelease(t, release, "after the timeout")
}
