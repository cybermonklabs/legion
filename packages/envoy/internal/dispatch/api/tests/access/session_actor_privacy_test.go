//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	hiddenWriterSession = "session-hidden-item-writer"
	hiddenWriterTitle   = "Hidden writer's own title"
	hiddenWriterCwd     = "/hidden/writer/checkout"
)

func namesHiddenWriter(body string) string {
	for _, secret := range []string{hiddenWriterSession, hiddenWriterTitle, hiddenWriterCwd, `"` + apitest.PrivateTestProject + `"`} {
		if strings.Contains(body, secret) {
			return secret
		}
	}
	return ""
}

func TestAnswersHideSessionActorsHoweverTheyAreWritten(t *testing.T) {
	t.Parallel()
	const (
		actor  = `{"kind":"session","id":"` + hiddenWriterSession + `","project":"` + apitest.PrivateTestProject + `"}`
		system = `{"kind":"system","id":"dispatch"}`
		body   = `{"author":` + actor + `,"body":"Readable"}`
		tagged = `"the-tag-of-the-unredacted-body"`
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.MakePrivate(t)
	if settled, err := store.RecordSessionUse(t.Context(), rig.Database.Pool, store.SessionUse{
		Session: hiddenWriterSession, Person: apitest.BrokerTestPerson, Project: apitest.PrivateTestProject, Projects: []string{apitest.PrivateTestProject}, Broker: true,
	}); err != nil || !settled {
		t.Fatalf("record the holder's use of the private project: settled=%t error=%v", settled, err)
	}
	served := rig.Served
	readBy := func(ctx context.Context, viewer model.Viewer) context.Context {
		return served.RequestContext(core.WithHeldViewer(ctx, viewer))
	}
	outsider := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}
	send := func(viewer model.Viewer, etag string, write http.HandlerFunc) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/comments/readable", nil)
		request = request.WithContext(readBy(request.Context(), viewer))
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		served.HideSessionActors(write)(response, request)
		return response
	}
	raw := func(header, value string, chunks ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if header != "" {
				w.Header().Set(header, value)
			}
			for _, chunk := range chunks {
				_, _ = io.WriteString(w, chunk)
			}
		}
	}
	for _, row := range []struct {
		name   string
		write  http.HandlerFunc
		status int
		hides  bool
	}{
		{"WriteJSON", func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, json.RawMessage(body)) }, http.StatusOK, true},
		{"raw chunks", raw("", "", body[:20], body[20:]), http.StatusOK, true},
		{"a body of a stated length", raw("Content-Length", "120", body), http.StatusOK, true},
		{"a person's JSON file", raw("Content-Disposition", `attachment; filename="notes.json"`, body), http.StatusOK, false},
		{"an answer already compressed", raw("Content-Encoding", "gzip", body), http.StatusOK, false},
		{"a list already projected", func(w http.ResponseWriter, _ *http.Request) {
			core.WriteListAnswerBytesForTest(w, false, core.ListAnswerBytesForTest(body))
		}, http.StatusOK, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bare := httptest.NewRecorder()
			own := httptest.NewRequest(http.MethodGet, "/", nil)
			row.write(bare, own.WithContext(readBy(own.Context(), model.Viewer{Open: true})))
			for _, viewer := range []model.Viewer{{Open: true}, {Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}}} {
				if got := send(viewer, "", row.write); got.Code != row.status || got.Body.String() != bare.Body.String() || got.Header().Get("Content-Length") != bare.Header().Get("Content-Length") {
					t.Errorf("a reader of every actor gets %d %s, want the handler's own %s", got.Code, got.Body, bare.Body)
				}
			}
			got := send(outsider, "", row.write)
			if secret := namesHiddenWriter(got.Body.String()); got.Code != row.status || (secret == "") != row.hides || strings.Contains(got.Body.String(), system) != row.hides {
				t.Errorf("an outsider gets %d and reads %q in %s, want the actor hidden=%t", got.Code, secret, got.Body, row.hides)
			}
			if row.hides && got.Header().Get("Content-Length") != "" {
				t.Errorf("the answer states the length of the body it replaced: %v", got.Header())
			}
		})
	}
	first := send(outsider, "", raw("ETag", tagged, body))
	tag := first.Header().Get("ETag")
	if tag == "" || tag == tagged || !strings.Contains(first.Body.String(), system) {
		t.Fatalf("the redacted answer is tagged %q: %s", tag, first.Body)
	}
	if again := send(outsider, tag, raw("ETag", tagged, body)); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Errorf("the redacted answer's own tag is answered %d %s, want 304", again.Code, again.Body)
	}
	if inside := send(model.Viewer{Open: true}, "", raw("ETag", tagged, body)); inside.Header().Get("ETag") != tagged {
		t.Errorf("a reader of every row lost the handler's tag: %q", inside.Header().Get("ETag"))
	}
}

// TestARefusalStandsWhereItsReaderCannotBeResolved holds that finishing an answer turns no refusal into
// a server error, as where a stalled body has ended the request's context. A session that the
// refusal names is hidden, since nothing shows that the reader may see it.
func TestARefusalStandsWhereItsReaderCannotBeResolved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	ended, end := context.WithCancel(t.Context())
	end()
	for name, body := range map[string]any{
		"a refusal that names nobody": core.IssueClaimedError{Code: "ISSUE_CLAIMED"},
		"a refusal that names a session": core.IssueClaimedError{Claim: &model.IssueClaim{
			Actor: model.Actor{Kind: "session", ID: hiddenWriterSession, Project: new(apitest.PrivateTestProject)}, At: time.Unix(0, 0).UTC(),
		}, Code: "ISSUE_CLAIMED"},
	} {
		reported := new(atomic.Pointer[string])
		unread := context.WithValue(ended, apitest.ExpectsLostReader{}, reported)
		request := core.RequestWithViewer(httptest.NewRequestWithContext(unread, http.MethodPost, "/api/v1/issues/TEST-1/claim", nil), model.BrowserActor(apitest.BrokerTestPerson))
		response := httptest.NewRecorder()
		rig.Served.HideSessionActors(func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusConflict, body) })(response, request)
		if secret := namesHiddenWriter(response.Body.String()); response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != "ISSUE_CLAIMED" || secret != "" {
			t.Errorf("%s: %d %s, which names %q; want its own 409 with the session hidden", name, response.Code, response.Body, secret)
		}
		if name == "a refusal that names a session" && reported.Load() == nil {
			t.Errorf("%s: nobody reported that the answer was built without a reader", name)
		}
		if _, err := rig.Served.RequestViewer(request.Context()); err == nil {
			t.Fatalf("%s: the reader was resolved after the request ended, so the test shows nothing", name)
		}
	}
}
