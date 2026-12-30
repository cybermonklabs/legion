//go:build testhooks

package issues_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/testwait"
)

const listingAnswerWhole = 500 * time.Millisecond

func lastListingLine(t *testing.T, logged *apitest.LogBuffer, count int) string {
	t.Helper()
	var lines []string
	testwait.Eventually(t, fmt.Sprintf("access-log line %d of the listings", count), func() bool {
		lines = accesslogtest.Lines(logged.String())
		return len(lines) >= count
	})
	return lines[count-1]
}

// TestAStreamedListingKeepsItsOwnEndPastTheWholeAnswerBound proves that the unpaged listing is
// an answer of its own kind under the server's answer boundary: its writes end at its own bound,
// counted from its start (Deps.IssueStreamBound, which DISPATCH_ISSUE_STREAM_BOUND sets, 130 s
// unset), and not at the whole-answer bound. A reader that keeps reading gets the whole listing
// long after the whole-answer bound has passed, and a reader that stops reading is cut no earlier
// than the listing's bound and within a second after it, though its first write came two thirds
// of the bound after its start.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAStreamedListingKeepsItsOwnEndPastTheWholeAnswerBound(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const issues = 300
	seedSmallStreamIssues(t, database, "OWN", issues)
	setIssueStreamBlockSize(served, 20)
	logged := apitest.CaptureLog(t)
	const path = "/api/v1/issues?project=OWN"
	options := httpanswer.Options{Bounds: httpanswer.Bounds{Whole: listingAnswerWhole}}

	t.Run("a slow reader finishes past the whole-answer bound", func(t *testing.T) {
		setIssueStreamBound(served, 10*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
			if fetch >= 2 {
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)
		server, _ := apitest.AnswerSocketServer(t, handler, options)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "alice")
		began := time.Now()
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("request the listing: %v", err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		took := time.Since(began)
		var parsed []displaymodel.IssueSummary
		if response.StatusCode != http.StatusOK || readErr != nil || json.Unmarshal(body, &parsed) != nil || len(parsed) != issues {
			t.Fatalf("a slow reader's listing answered %d with %d bytes (%v) after %s, want all %d issues: the listing was cut, as a whole answer is at its %s bound",
				response.StatusCode, len(body), readErr, took, issues, listingAnswerWhole)
		}
		if took < 2*listingAnswerWhole {
			t.Fatalf("the paced listing took %s, under twice the %s whole-answer bound, so it does not show the bound left it alone", took, listingAnswerWhole)
		}
		line := lastListingLine(t, logged, 1)
		if aborted, _ := horizontest.Field(line, "aborted"); aborted == "true" {
			t.Fatalf("the finished listing's line is aborted: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("a stalled reader is cut at the listing's bound from its start", func(t *testing.T) {
		const bound = 3 * time.Second
		const firstRead = 2 * time.Second
		setIssueStreamBound(served, bound)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 1 {
				select {
				case <-ctx.Done():
				case <-time.After(firstRead):
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)
		server, closed := apitest.AnswerSocketServer(t, handler, options)
		sent := time.Now()
		reader := bufio.NewReaderSize(apitest.SendAnswerRequest(t, server, path), 256)
		if status, err := reader.ReadString('\n'); err != nil || !strings.Contains(status, "200") {
			t.Fatalf("status line = %q (%v), want 200", status, err)
		}
		for {
			header, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read a header: %v", err)
			}
			if header == "\r\n" {
				break
			}
		}
		if _, err := reader.ReadByte(); err != nil {
			t.Fatalf("read the first body byte: %v", err)
		}
		cut := testwait.Receive(t, "the stalled listing's connection to close", closed).Sub(sent)
		if cut < bound {
			t.Fatalf("the stalled listing was cut %s after its request, before its own %s bound", cut, bound)
		}
		if cut > bound+time.Second {
			t.Fatalf("the stalled listing was cut %s after its request, more than a second past its %s bound: its end was counted from its first write, %s after its start", cut, bound, firstRead)
		}
		line := lastListingLine(t, logged, 2)
		if aborted, _ := horizontest.Field(line, "aborted"); aborted != "true" {
			t.Errorf("the cut listing's line is not aborted: %s", line)
		}
		if status, _ := horizontest.Field(line, "status"); status == "499" {
			t.Errorf("the cut listing logged status=499 (client close), want the server's cut: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})
}

// TestAStreamedListingAnswersAnErrorBeforeItsFirstWriteAsAWholeAnswer proves that the unpaged
// listing takes its own kind only at its first write: an error it answers before then is a whole
// answer, so a listing whose first read failed once the listing's own bound had passed still
// answers that error, and the error's line names write_ms and no cut.
func TestAStreamedListingAnswersAnErrorBeforeItsFirstWriteAsAWholeAnswer(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	seedSmallStreamIssues(t, database, "PRE", 4)
	setIssueStreamBound(served, time.Second)
	setIssueStreamBeforeFetch(served, func(ctx context.Context, _ int, _ pgx.Tx) error {
		<-ctx.Done()
		return errors.New("the listing's first read failed at its bound")
	})
	server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: listingAnswerWhole, Read: 300 * time.Millisecond}, Logger: logger})
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/issues?project=PRE", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("the listing whose first read failed at its bound answered nothing: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusInternalServerError || !json.Valid(body) {
		t.Fatalf("the listing whose first read failed answered %d %q (%v), want its 500 error whole", response.StatusCode, body, err)
	}
	line := testwait.Until(t, "the failed listing's access-log line", func() (string, bool) {
		for _, line := range accesslogtest.Lines(logged.String()) {
			if path, _ := horizontest.Field(line, "path"); path == "/api/v1/issues" {
				return line, true
			}
		}
		return "", false
	})
	if _, ok := horizontest.Field(line, "write_ms"); !ok {
		t.Errorf("the failed listing's line names no write_ms, so its error was not a whole answer: %s", line)
	}
	for _, field := range []string{"cut", "aborted"} {
		if value, ok := horizontest.Field(line, field); ok {
			t.Errorf("the failed listing's line names %s=%s: %s", field, value, line)
		}
	}
}
