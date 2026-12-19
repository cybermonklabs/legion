package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// benchToken is the bearer the drive's requests carry in these tests, which the stand-in echoes.
const benchToken = "bench-bearer-0123456789abcdef"

// refusingServer answers every request with status and a body that echoes the request's bearer
// and quotes a URL with made-up credentials, and answers its base URL.
func refusingServer(t *testing.T, status int) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "%s refused; %s", r.Header.Get("Authorization"), redacttest.Words)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestABoardRefusalPrintsItsWordsAsTheRuleReadsThem: the server, or whatever answers in its place,
// refuses the GET of the board with 403, its body echoing the drive's bearer and quoting a URL
// with made-up credentials. readBoard's error names the refusal with each credential redacted
// (redact.Answer.Words). It printed the body as it came. Captures legionbench.answer-words/board.
func TestABoardRefusalPrintsItsWordsAsTheRuleReadsThem(t *testing.T) {
	t.Parallel()
	_, err := readBoard(t.Context(), driveOptions{url: refusingServer(t, http.StatusForbidden), project: "BENCH"}, benchToken)
	if err == nil || !strings.Contains(err.Error(), "GET the board answered 403: ") {
		t.Fatalf("readBoard = %v, want the 403 named", err)
	}
	redacttest.RequireNoPiece(t, "legionbench.answer-words/board", err.Error(), benchToken)
}

// TestAnEventRefusalPrintsItsWordsAsTheRuleReadsThem: the server, or whatever answers in its
// place, refuses an event's PATCH with 400, its body echoing the drive's bearer and quoting a URL
// with made-up credentials. The FAIL line appendEvents prints names the refusal with each
// credential redacted (redact.Answer.Words), and the event is no event of the judgement. It
// printed the body as it came. Captures legionbench.answer-words/event.
func TestAnEventRefusalPrintsItsWordsAsTheRuleReadsThem(t *testing.T) {
	// Not parallel: it sets the whole process's standard output (os.Stdout), where report prints.
	o := driveOptions{url: refusingServer(t, http.StatusBadRequest), rate: 1}
	r := &report{prefix: "bench"}
	var events []appended
	printed := stdout(t, func() {
		events = appendEvents(t.Context(), r, o, benchToken, []card{{Key: "BENCH-1", Title: "a card"}}, 1, time.Now())
	})
	if len(events) != 0 || r.failed != 1 || !strings.Contains(printed, "FAIL bench event 1 on BENCH-1 answered 400: ") {
		t.Fatalf("appendEvents = %v with %d failed, printed %q; want no event and the 400's FAIL line", events, r.failed, printed)
	}
	redacttest.RequireNoPiece(t, "legionbench.answer-words/event", printed, benchToken)
}

// stdout is what run printed on the process's standard output.
func stdout(t *testing.T, run func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	printed := make(chan []byte)
	go func() {
		data, _ := io.ReadAll(read)
		printed <- data
	}()
	saved := os.Stdout
	os.Stdout = write
	run()
	os.Stdout = saved
	_ = write.Close()
	data := <-printed
	_ = read.Close()
	return string(data)
}
