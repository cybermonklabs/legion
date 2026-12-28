package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// scratchRows is the scratch module with each operation served as a row of package api's table.
func scratchRows() app.Module {
	return app.Module{Name: "scratch", Build: func(api.Deps) app.Built {
		var rows []api.Route
		for _, form := range scratchhandlers.Forms(scratchHooks) {
			rows = append(rows, api.TestRow(form.Binding, form.Row)...)
		}
		return app.Built{Rows: rows}
	}}
}

// scratchForms is two servers that differ only in the form in which they serve the scratch module.
type scratchForms struct {
	operations, rows http.Handler
}

func newScratchForms(t *testing.T) scratchForms {
	t.Helper()
	return scratchForms{
		operations: apptest.New(t, apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations)).Mux,
		rows:       apptest.New(t, apptest.WithModule(scratchRows())).Mux,
	}
}

// recordedAnswer is one answer as the server wrote it, with the length it had at each flush.
type recordedAnswer struct {
	*httptest.ResponseRecorder
	flushes []int
}

func (answer *recordedAnswer) Flush() {
	answer.ResponseRecorder.Flush()
	answer.flushes = append(answer.flushes, answer.Body.Len())
}

func record(handler http.Handler, request *http.Request) *recordedAnswer {
	answer := &recordedAnswer{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(answer, request)
	return answer
}

// same sends what request makes to both servers, fails the test where the two answers
// differ in anything a client can see, and answers the row's.
func (forms scratchForms) same(t *testing.T, why string, request func() *http.Request) *recordedAnswer {
	t.Helper()
	operation, row := record(forms.operations, request()), record(forms.rows, request())
	if operation.Code != row.Code || operation.Body.String() != row.Body.String() || !reflect.DeepEqual(operation.Header(), row.Header()) {
		t.Errorf("%s: the operation answered %d %v %q, and its row %d %v %q", why,
			operation.Code, operation.Header(), operation.Body, row.Code, row.Header(), row.Body)
	}
	if !slices.Equal(operation.flushes, row.flushes) {
		t.Errorf("%s: the operation flushed at the bytes %v, and its row at %v", why, operation.flushes, row.flushes)
	}
	return row
}

// scratchRead is a GET of path by person, with each header of headers, a name and a value in turn.
func scratchRead(t *testing.T, path, person string, headers ...string) func() *http.Request {
	return func() *http.Request {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if person != "" {
			request.Header.Set(identity.UserHeader, person)
		}
		for index := 0; index < len(headers); index += 2 {
			request.Header.Set(headers[index], headers[index+1])
		}
		return request
	}
}

// signedIn sends each request as person.
type signedIn struct{ person string }

func (transport signedIn) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set(identity.UserHeader, transport.person)
	return http.DefaultTransport.RoundTrip(request)
}

// called is the server of the scratch operations at an address, with a client of alice's.
func (forms scratchForms) called(t *testing.T) (*http.Client, string) {
	t.Helper()
	server := httptest.NewServer(forms.operations)
	testcleanup.Add(t, server.Close)
	return &http.Client{Transport: signedIn{"alice"}}, server.URL
}

// TestTheScratchFormsProveThemselves sends each request to an operation of the scratch module and
// to the same operation served as a row of package api's table: the two answer alike, down to the
// headers, the bytes and where a stream is flushed, and so does the operation's client call.
func TestTheScratchFormsProveThemselves(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)

	t.Run("the raw answer", func(t *testing.T) {
		t.Parallel()
		const stored, file = "{ \"hues\": [\"red & <blue>\"] }\n", "red & <blue>\n"
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/scratch/palettes/dusk"
			for _, sent := range []struct {
				why     string
				request func() *http.Request
				status  int
				answer  string
			}{
				{"JSON bytes", scratchRead(t, path, "alice"), http.StatusOK, stored},
				{"JSON bytes for a client that wants a page", scratchRead(t, path, "alice", "Accept", "text/html"), http.StatusOK, stored},
				{"a file", scratchRead(t, path+"?download=true", "alice"), http.StatusOK, file},
				{"a name with no palette", scratchRead(t, prefix+"/scratch/palettes/"+scratchhandlers.Missing, "alice"), http.StatusNotFound, `{"code":"NOT_FOUND",`},
				{"an unknown query key", scratchRead(t, path+"?size=2", "alice"), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
				{"no caller", scratchRead(t, path, ""), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
			} {
				row := forms.same(t, prefix+", "+sent.why, sent.request)
				if row.Code != sent.status || !strings.HasPrefix(row.Body.String(), sent.answer) {
					t.Errorf("%s, %s: the row answered %d %q, want %d %q", prefix, sent.why, row.Code, row.Body, sent.status, sent.answer)
				}
			}
			forms.same(t, prefix+", compressed", scratchRead(t, path, "alice", "Accept-Encoding", "gzip"))
		}
		tagged := forms.same(t, "a tagged read", scratchRead(t, "/api/v2/scratch/palettes/dusk", "alice"))
		matching := forms.same(t, "its tag sent back", scratchRead(t, "/api/v2/scratch/palettes/dusk", "alice", "If-None-Match", tagged.Header().Get("ETag")))
		if matching.Code != http.StatusNotModified || matching.Body.Len() != 0 {
			t.Errorf("the row answered its own tag %q with %d %q, want 304 and no body", tagged.Header().Get("ETag"), matching.Code, matching.Body)
		}

		client, address := forms.called(t)
		answer, err := scratchops.ReadPalette.Call(t.Context(), client, address, []string{"dusk"}, scratchops.PaletteQuery{Download: true}, nil)
		if err != nil || string(answer.Output.Body) != file || answer.Output.ContentType != "text/plain; charset=utf-8" {
			t.Errorf("the called operation answered %+v, %v, want the file", answer.Output, err)
		}
	})

	t.Run("the stream", func(t *testing.T) {
		t.Parallel()
		coats := []string{"id: 1\ndata: primer\n\n", "id: 2\ndata: red & <blue>\n\n", "id: 3\ndata: varnish\n\n"}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/scratch/paints/red/coats"
			for _, sent := range []struct {
				why     string
				headers []string
				want    []string
			}{
				{"from the start", nil, coats},
				{"after the first frame", []string{"Last-Event-ID", "1"}, coats[1:]},
				{"after the last frame", []string{"Last-Event-ID", "3"}, nil},
				{"after an id no frame has", []string{"Last-Event-ID", "tomorrow"}, coats},
				{"to a client that takes gzip", []string{"Accept-Encoding", "gzip"}, coats},
			} {
				row := forms.same(t, prefix+", "+sent.why, scratchRead(t, path, "alice", sent.headers...))
				flushes := []int{0}
				for _, frame := range sent.want {
					flushes = append(flushes, flushes[len(flushes)-1]+len(frame))
				}
				if row.Code != http.StatusOK || row.Header().Get("Content-Type") != "text/event-stream" ||
					row.Body.String() != strings.Join(sent.want, "") || !slices.Equal(row.flushes, flushes) {
					t.Errorf("%s, %s: the row answered %d %v %q, flushed at %v, want each frame of %q flushed as it is written, at %v",
						prefix, sent.why, row.Code, row.Header(), row.Body, row.flushes, sent.want, flushes)
				}
				t.Logf("%s, %s: both flushed at the bytes %v", prefix, sent.why, row.flushes)
			}
			missing := forms.same(t, prefix+", a paint with no coats", scratchRead(t, prefix+"/scratch/paints/"+scratchhandlers.Missing+"/coats", "alice"))
			if missing.Code != http.StatusNotFound || !strings.HasPrefix(missing.Body.String(), `{"code":"NOT_FOUND",`) {
				t.Errorf("%s: the row answered a paint with no coats %d %q, want 404 NOT_FOUND", prefix, missing.Code, missing.Body)
			}
			forms.same(t, prefix+", no caller", scratchRead(t, path, ""))
		}

		client, address := forms.called(t)
		answer, err := scratchops.WatchCoats.Call(t.Context(), client, address, []string{"red"}, nil, nil)
		var frames []string
		for _, frame := range answer.Frames {
			frames = append(frames, string(frame))
		}
		if err != nil || fmt.Sprintf("%q", frames) != fmt.Sprintf("%q", coats) {
			t.Errorf("the called operation streamed %q, %v, want %q", frames, err, coats)
		}
	})
}
