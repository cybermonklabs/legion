package agentedits_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	editRoute = "/api/v1/artifacts/{id}/edits"
	editPath  = "/api/v1/artifacts/00000000-0000-4000-8000-000000000000/edits"
	hidden    = "a \"hidden\" value"
)

// servedEdit is the line that the server writes for one answered edit.
func servedEdit(t *testing.T, form func(io.Writer) slog.Handler) string {
	t.Helper()
	var logged strings.Builder
	clk := clocktest.New(time.Now())
	handler := accesslog.HandlerOn(editRoute, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindSession, hidden)
		clk.Advance(1403 * time.Millisecond)
		w.WriteHeader(http.StatusConflict)
	}), clk, slog.New(form(&logged)), nil)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, editPath, nil)
	request.Header.Set("User-Agent", hidden)
	request.Host = "hidden.example.test"
	handler.ServeHTTP(httptest.NewRecorder(), request)
	return logged.String()
}

func text(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }

func read(log string) ([]agentedits.Line, error) {
	var lines []agentedits.Line
	err := agentedits.Read(strings.NewReader(log), func(line agentedits.Line) { lines = append(lines, line) })
	return lines, err
}

func TestTheReadKeepsTheMeasuredFieldsOfAServedEdit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		line func(t *testing.T) string
	}{
		{"a line of this build", func(t *testing.T) string { return servedEdit(t, logging.NewCloudHandler) }},
		{"a line of an older build", func(t *testing.T) string { return servedEdit(t, text) }},
		{"a jsonPayload of Cloud Logging", func(t *testing.T) string {
			return strings.Replace(servedEdit(t, logging.NewCloudHandler), `"severity":"INFO",`, "", 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := time.Now().Truncate(time.Millisecond)
			logged := row.line(t)
			lines, err := read("\n" + logged + "\n")
			if err != nil || len(lines) != 1 {
				t.Fatalf("read %d lines of\n%s\nwith %v, want the one line", len(lines), logged, err)
			}
			got := lines[0]
			if got.At.Before(before) || got.At.After(time.Now()) {
				t.Errorf("the edit ended at %v, want a time of this test, from %v on", got.At, before)
			}
			got.At = time.Time{}
			want := agentedits.Line{
				Message: accesslog.Message, Method: http.MethodPost, Route: editRoute, Path: editPath,
				CallerKind: accesslog.KindSession, Status: http.StatusConflict, Elapsed: 1403 * time.Millisecond,
			}
			if got != want {
				t.Errorf("read %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheReadKeepsTheCausesOfAnAgentEditsLine(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]func(io.Writer) slog.Handler{"this build": logging.NewCloudHandler, "an older build": text} {
		var logged strings.Builder
		slog.New(form(&logged)).Info(agentedits.AgentEditMessage, "path", "warm", "whole_causes", "verbatim text,schema install")
		lines, err := read(logged.String())
		if err != nil || len(lines) != 1 {
			t.Fatalf("%s: read %d lines with %v, want one", name, len(lines), err)
		}
		if got := lines[0]; got.Message != agentedits.AgentEditMessage || got.Path != "warm" || got.WholeCauses != "verbatim text,schema install" {
			t.Errorf("%s: read %+v, want the edit's path and its two causes", name, got)
		}
	}
}

func TestARefusedLineNamesItsNumberAndNothingItHolds(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]func(io.Writer) slog.Handler{"this build": logging.NewCloudHandler, "an older build": text} {
		whole := servedEdit(t, form)
		cut, _, found := strings.Cut(whole, "hidden")
		if !found {
			t.Fatalf("%s: the line holds no hidden value to cut at:\n%s", name, whole)
		}
		lines, err := read(whole + whole + cut + "\n" + whole)
		if err == nil || len(lines) != 2 {
			t.Fatalf("%s: read %d lines with %v, want the two whole lines before the cut one and a refusal", name, len(lines), err)
		}
		if got, want := err.Error(), "line 3: it is no line of the server's log"; got != want {
			t.Errorf("%s: refused with %q, want %q", name, got, want)
		}
	}
}
