package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
)

// If this test fails because it is brittle, delete it.
func TestAV1ConditionalReadAnswersIfNoneMatchAsItDidBefore(t *testing.T) {
	t.Parallel()
	t.Run("present", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		key := issueWithComments(t, handler, "VONEINM", 1)
		awaitSettledDocuments(t, database)
		for _, target := range []string{
			"/api/v1/issues/" + key + "/comments",
			"/api/v1/issues/" + key + "/events",
			"/api/v1/issues/" + key + "/references",
		} {
			t.Run(target, func(t *testing.T) { requireV1FieldReadAsAtTheBase(t, handler, target) })
		}
	})
	t.Run("at a cut", func(t *testing.T) {
		t.Parallel()
		world, takeCut := newAsOfThreadWorld(t, "VONEASOF")
		world.comment(t, map[string]any{"body": "Written before the cut."})
		cut := takeCut()
		sqltest.AwaitDatabasePast(t, world.served.deps.Store, cut.Time())
		requireV1FieldReadAsAtTheBase(t, world.handler, withAsOf(t, "/api/v1/issues/"+world.issue+"/events", cut))
	})
}

func requireV1FieldReadAsAtTheBase(t *testing.T, handler http.Handler, target string) {
	t.Helper()
	first := listRead(t, handler, target, listReadOptions{})
	tag := listETagOf(t, first, "GET "+target)
	requireNotModified(t, listRead(t, handler, target, listReadOptions{etag: tag}), tag,
		"GET "+target+" naming its own tag alone, as at the base")
	for _, row := range []struct {
		name   string
		values []string
	}{
		{"a star", []string{"*"}},
		{"its tag marked weak", []string{"W/" + tag}},
		{"a list naming its tag", []string{`"other", ` + tag}},
		{"two field lines, the second its tag", []string{`"other"`, tag}},
	} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		for _, value := range row.values {
			request.Header.Add("If-None-Match", value)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		if answer.Code != http.StatusOK || !bytes.Equal(answer.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("GET %s naming %s (If-None-Match %q) answered %d with %d bytes, want 200 with the %d bytes it "+
				"answered without, as at the base", target, row.name, row.values, answer.Code, answer.Body.Len(),
				first.Body.Len())
		}
	}
}
