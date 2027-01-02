//go:build editorengine

package inboxspeed_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	rows    = 100
	rounds  = 200
	unmade  = 10
	stamped = 6
)

type found struct {
	Code []struct {
		Start int  `json:"start"`
		End   int  `json:"end"`
		Block bool `json:"block"`
	} `json:"code"`
	Links []struct {
		Open  int `json:"open"`
		Words int `json:"words"`
		Close int `json:"close"`
	} `json:"links"`
}

type counts struct {
	calls int
	texts int
	bytes int
	spent time.Duration
}

type speed struct {
	guard sync.Mutex
	counts
}

func (s *speed) take() counts {
	s.guard.Lock()
	defer s.guard.Unlock()
	taken := s.counts
	s.counts = counts{}
	return taken
}

func inV8(engine *editorengine.Engine, spent *speed) doctext.Codec {
	return doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			began := time.Now()
			type piece struct {
				Markdown string `json:"markdown"`
				Place    string `json:"place"`
			}
			request := struct {
				Op     string  `json:"op"`
				Pieces []piece `json:"pieces"`
			}{Op: "find places"}
			size := 0
			for _, asked := range pieces {
				place := "whole"
				if asked.Place == doctext.Inside {
					place = "inside"
				}
				size += len(asked.Markdown)
				request.Pieces = append(request.Pieces, piece{asked.Markdown, place})
			}
			encoded, err := json.Marshal(request)
			if err != nil {
				return nil, err
			}
			answer, err := engine.Call(ctx, encoded)
			if err != nil {
				return nil, err
			}
			var read []found
			if err := json.Unmarshal([]byte(answer), &read); err != nil || len(read) != len(pieces) {
				return nil, fmt.Errorf("%w: %d texts are answered with %.300s", doctext.ErrUnavailable, len(pieces), answer)
			}
			places := make([]doctext.Places, len(read))
			for index, one := range read {
				for _, code := range one.Code {
					places[index].Code = append(places[index].Code, text.CodeRange{Start: code.Start, End: code.End, Block: code.Block})
				}
				for _, link := range one.Links {
					places[index].Links = append(places[index].Links, text.LinkRange{Open: link.Open, Words: link.Words, Close: link.Close})
				}
			}
			spent.guard.Lock()
			defer spent.guard.Unlock()
			spent.calls, spent.texts, spent.bytes, spent.spent = spent.calls+1, spent.texts+len(pieces), spent.bytes+size, spent.spent+time.Since(began)
			return places, nil
		},
	}
}

// TestMain runs the tests with the harness of the API tests.
func TestMain(m *testing.M) { os.Exit(testserver.RunTests(m)) }

func body(row int, issue string) string {
	words := strings.Repeat(fmt.Sprintf("The run of row %d reads `go.mod` and **writes** the table. ", row), 2)
	link := fmt.Sprintf("[the plan of the move, part %d](dispatch://%s/spec) says why", row, issue)
	lead := fmt.Sprintf("r%04d: ", 0) + words
	if short := 145 - len(lead); short > 0 {
		lead += strings.Repeat("a", short)
	}
	return lead[:145] + " " + link + ".\n\n- " + strings.Repeat("A point with `code` and [a link](https://example.com/page). ", 12) +
		"\n- Another point.\n\n```\nmake all\n```\n"
}

func TestTheInboxOfAHundredRowsInTime(t *testing.T) {
	engine, err := editorengine.New(editorengine.Config{Instances: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"the Go reader", "the editor in V8"} {
		var spent speed
		options := testserver.TestServerOptions{}
		if by != "the Go reader" {
			options.DocumentsTestOptions = apitest.DocumentsTestOptions{Text: inV8(engine, &spent)}
		}
		handler, database, _ := testserver.NewTestServer(t, options)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A full Inbox", "A spec").Key
		for row := range rows {
			root := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": body(2*row, issue)}, "alice")
			apitest.SessionComment(t, handler, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": body(2*row+1, issue), "reply_to": root.ID})
		}
		stamp := func(round int) {
			if _, err := database.Pool.Exec(t.Context(), `update comments set body = $1 || substr(body, $2)`, fmt.Sprintf("r%04d:", round), stamped+1); err != nil {
				t.Fatal(err)
			}
		}
		read := func() (time.Duration, string) {
			began := time.Now()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox", nil, "alice")
			took := time.Since(began)
			if response.Code != http.StatusOK {
				t.Fatalf("read the Inbox: status=%d body=%s", response.Code, response.Body)
			}
			return took, response.Body.String()
		}
		var fresh, kept, called []time.Duration
		for round := range unmade + rounds {
			stamp(round + 1)
			spent.take()
			first, page := read()
			one := spent.take()
			second, _ := read()
			two := spent.take()
			if round < unmade {
				continue
			}
			fresh, kept, called = append(fresh, first), append(kept, second), append(called, one.spent)
			if round == unmade {
				shown := apitest.GetMyReplies(t, handler, "alice", "?limit=100")
				if threads := strings.Count(page, `"kind":"thread"`); threads != rows {
					t.Fatalf("the Inbox shows %d threads, want %d: %.600s", threads, rows, page)
				}
				t.Logf("%s: %d rows, %d bytes; the first read asks %d calls for %d texts of %d bytes, the second %d calls", by, rows, len(page), one.calls, one.texts, one.bytes, two.calls)
				t.Logf("%s: first row %q / %q", by, shown.Rows[0].Subject, shown.Rows[0].Reply.FirstLine)
			}
		}
		for _, part := range []struct {
			name  string
			times []time.Duration
		}{{"none kept", fresh}, {"all kept", kept}, {"of it the calls", called}} {
			slices.Sort(part.times)
			at := func(share float64) time.Duration {
				return part.times[int(share*float64(len(part.times)-1))].Round(10 * time.Microsecond)
			}
			t.Logf("MEASURED %s, %s: p50 %v, p95 %v, p99 %v, max %v", by, part.name, at(.5), at(.95), at(.99), at(1))
		}
	}
}
