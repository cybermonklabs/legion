package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAV1ConditionalReadAnswersIfNoneMatchAsItDidBefore holds that on /api/v1 the reads that
// answer 304 to a validator of their own (answerNotModified) — an issue's comment list, its event
// feed, its references, and the event feed read at a past cut (writePastListAnswer) — compare the
// first If-None-Match field line with their tag (Header.Get): `*`, the tag marked weak, a list
// that names the tag, and two field lines whose second line is the tag answer 200 with the whole
// body, while a first field line equal to the tag answers 304. On /api/v2 the field is read by
// RFC 9110 §13.1.2, while /api/v1 keeps the comparison of the first field line so that each
// /api/v1 status stays as it is.
// If this test fails because it is brittle, delete it.
func TestAV1ConditionalReadAnswersIfNoneMatchAsItDidBefore(t *testing.T) {
	t.Parallel()
	t.Run("present", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		key := issueWithComments(t, handler, "VONEINM", 1)
		// The spec's settlement writes after the create answers, and would move the validators
		// between the reads.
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
		awaitDatabasePast(t, world.served.deps.Store, cut.Time())
		requireV1FieldReadAsAtTheBase(t, world.handler, withAsOf(t, "/api/v1/issues/"+world.issue+"/events", cut))
	})
}

// requireV1FieldReadAsAtTheBase reads target once for its tag, then holds it to /api/v1's reading
// of If-None-Match: a first field line equal to the tag answers 304, and each of the four forms
// below whose first line is not the tag — `*`, the tag marked weak, a list naming the tag, and a
// second field line naming the tag — answers 200 with the bytes the first read answered.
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
