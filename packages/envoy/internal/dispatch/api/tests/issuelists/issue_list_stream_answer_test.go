//go:build testhooks

package issuelists_test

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

type pacedListing struct {
	http.ResponseWriter
	ctx                      context.Context
	beforeHeader, afterFlush time.Duration
}

func (w *pacedListing) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *pacedListing) WriteHeader(status int) {
	w.pause(w.beforeHeader)
	w.ResponseWriter.WriteHeader(status)
}

func (w *pacedListing) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return err
	}
	w.pause(w.afterFlush)
	return nil
}

func (w *pacedListing) pause(d time.Duration) {
	select {
	case <-w.ctx.Done():
	case <-time.After(d):
	}
}

// TestAStreamedListingKeepsItsOwnEndPastTheWholeAnswerBound proves that each streamed listing is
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
	const issues, versions = 300, 320
	seedSmallStreamIssues(t, database, "OWN", issues)
	setIssueStreamBlockSize(served, 20)
	issuestest.SeedProjectArtifactStreamHistory(t, handler, database, "OWNA")
	apitest.SeedExec(t, database, "double the document's history, with long summaries", `
		insert into artifact_versions (artifact_id, number, markdown, authors, summary, created_at)
		select artifact_id, number + 160, markdown, authors, repeat('Summary ', 256), created_at
		from artifact_versions
		where artifact_id = (select artifact_id from artifact_versions where number = 160)`)
	logged := apitest.CaptureLog(t)
	options := httpanswer.Options{Bounds: httpanswer.Bounds{Whole: listingAnswerWhole}}
	paced := func(beforeHeader, afterFlush time.Duration) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(&pacedListing{ResponseWriter: w, ctx: r.Context(), beforeHeader: beforeHeader, afterFlush: afterFlush}, r)
		})
	}
	lines := 0

	for _, listing := range []struct {
		name, path string
		afterFlush time.Duration
		entries    int
		read       func([]byte) (int, error)
	}{
		{"issues", "/api/v1/issues?project=OWN", listingAnswerWhole / 5, issues, func(body []byte) (int, error) {
			var parsed []displaymodel.IssueSummary
			err := json.Unmarshal(body, &parsed)
			return len(parsed), err
		}},
		{"artifacts", "/api/v1/projects/OWNA/artifacts", 5 * listingAnswerWhole / 2, versions, func(body []byte) (int, error) {
			var parsed []struct {
				Versions []json.RawMessage `json:"versions"`
			}
			err := json.Unmarshal(body, &parsed)
			longest := 0
			for _, artifact := range parsed {
				longest = max(longest, len(artifact.Versions))
			}
			return longest, err
		}},
	} {
		t.Run(listing.name+": a slow reader finishes past the whole-answer bound", func(t *testing.T) {
			setIssueStreamBound(served, 10*time.Second)
			server, _ := apitest.AnswerSocketServer(t, paced(0, listing.afterFlush), options)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+listing.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Accept-Encoding", "identity")
			began := time.Now()
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatalf("request the listing: %v", err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			took := time.Since(began)
			entries, parseErr := listing.read(body)
			if response.StatusCode != http.StatusOK || readErr != nil || parseErr != nil || entries != listing.entries {
				t.Fatalf("a slow reader's listing answered %d with %d bytes and %d of %d entries (read: %v, parse: %v) after %s: the listing was cut, as a whole answer is at its %s bound",
					response.StatusCode, len(body), entries, listing.entries, readErr, parseErr, took, listingAnswerWhole)
			}
			if took < 2*listingAnswerWhole {
				t.Fatalf("the paced listing took %s, under twice the %s whole-answer bound, so it does not show the bound left it alone", took, listingAnswerWhole)
			}
			lines++
			line := lastListingLine(t, logged, lines)
			if aborted, _ := horizontest.Field(line, "aborted"); aborted == "true" {
				t.Fatalf("the finished listing's line is aborted: %s", line)
			}
			issuestest.RequireStreamPoolClean(t, database, 0)
		})

		t.Run(listing.name+": a stalled reader is cut at the listing's bound from its start", func(t *testing.T) {
			const bound = 3 * time.Second
			const firstWrite = 2 * time.Second
			setIssueStreamBound(served, bound)
			server, closed := apitest.AnswerSocketServer(t, paced(firstWrite, 0), options)
			sent := time.Now()
			reader := bufio.NewReaderSize(apitest.SendAnswerRequest(t, server, listing.path), 256)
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
				t.Fatalf("the stalled listing was cut %s after its request, more than a second past its %s bound: its end was counted from its first write, %s after its start", cut, bound, firstWrite)
			}
			lines++
			line := lastListingLine(t, logged, lines)
			if aborted, _ := horizontest.Field(line, "aborted"); aborted != "true" {
				t.Errorf("the cut listing's line is not aborted: %s", line)
			}
			if status, _ := horizontest.Field(line, "status"); status == "499" {
				t.Errorf("the cut listing logged status=499 (client close), want the server's cut: %s", line)
			}
			issuestest.RequireStreamPoolClean(t, database, 0)
		})
	}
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
