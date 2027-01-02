//go:build testhooks

package app_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func scratchRead(path, person string, headers ...string) scratchRequest {
	return scratchRequest{method: http.MethodGet, path: path, person: person, headers: headers}
}

// TestTheScratchFormsProveThemselves sends each request to an operation of the scratch module and
// to the same operation served as a row of package api's table: the two answer alike, down to the
// headers, the bytes and where a stream is flushed, and so does the operation's client call. A stream
// is flushed once more than it has frames, by the access-log layer as the handler returns.
func TestTheScratchFormsProveThemselves(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	client, address := forms.called(t)

	t.Run("the raw answer", func(t *testing.T) {
		t.Parallel()
		const stored, file = "{ \"hues\": [\"red & <blue>\"] }\n", "red & <blue>\n"
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/scratch/palettes/dusk"
			forms.answers(t, prefix+", JSON bytes", scratchRead(path, "alice"), http.StatusOK, stored)
			forms.answers(t, prefix+", JSON bytes for a client that wants a page", scratchRead(path, "alice", "Accept", "text/html"), http.StatusOK, stored)
			forms.answers(t, prefix+", a file", scratchRead(path+"?download=true", "alice"), http.StatusOK, file)
			forms.answers(t, prefix+", a missing name", scratchRead(prefix+"/scratch/palettes/"+scratchhandlers.Missing, "alice"), http.StatusNotFound, `{"code":"NOT_FOUND",`)
			forms.answers(t, prefix+", an unknown query key", scratchRead(path+"?size=2", "alice"), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`)
			forms.answers(t, prefix+", no caller", scratchRead(path, ""), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`)
			forms.same(t, prefix+", compressed", scratchRead(path, "alice", "Accept-Encoding", "gzip"))
		}
		tag := forms.same(t, "a tagged read", scratchRead("/api/v2/scratch/palettes/dusk", "alice")).Header().Get("ETag")
		matching := forms.answers(t, "its tag sent back", scratchRead("/api/v2/scratch/palettes/dusk", "alice", "If-None-Match", tag), http.StatusNotModified, "")
		if tag == "" || matching.Body.Len() != 0 {
			t.Errorf("the row answered its own tag %q with %q, want no body", tag, matching.Body)
		}

		answer, err := apptest.Call(t.Context(), scratchops.ReadPalette, client, address, []string{"dusk"}, scratchops.PaletteQuery{Download: true}, nil)
		if err != nil || string(answer.Output.Body) != file || answer.Output.ContentType != "text/plain; charset=utf-8" {
			t.Errorf("the called operation answered %+v, %v, want the file", answer.Output, err)
		}
	})

	t.Run("the stream", func(t *testing.T) {
		t.Parallel()
		coats := []string{"id: 1\ndata: primer\n\n", "id: 2\ndata: red & <blue>\n\n", "id: 3\ndata: varnish\n\n"}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/scratch/paints/red/coats"
			for _, resumed := range []struct {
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
				row := forms.same(t, prefix+", "+resumed.why, scratchRead(path, "alice", resumed.headers...))
				flushes := []int{0}
				for _, frame := range resumed.want {
					flushes = append(flushes, flushes[len(flushes)-1]+len(frame))
				}
				flushes = append(flushes, flushes[len(flushes)-1])
				if row.Code != http.StatusOK || row.Header().Get("Content-Type") != "text/event-stream" ||
					row.Body.String() != strings.Join(resumed.want, "") || !slices.Equal(row.flushes, flushes) {
					t.Errorf("%s, %s: the row answered %d %v %q, flushed at %v, want each frame of %q flushed as it is written, at %v",
						prefix, resumed.why, row.Code, row.Header(), row.Body, row.flushes, resumed.want, flushes)
				}
				t.Logf("%s, %s: both flushed at the bytes %v", prefix, resumed.why, row.flushes)
			}
			forms.answers(t, prefix+", a missing paint", scratchRead(prefix+"/scratch/paints/"+scratchhandlers.Missing+"/coats", "alice"), http.StatusNotFound, `{"code":"NOT_FOUND",`)
			forms.answers(t, prefix+", no caller", scratchRead(path, ""), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`)
		}

		answer, err := apptest.Call(t.Context(), scratchops.WatchCoats, client, address, []string{"red"}, nil, nil)
		var frames []string
		for _, frame := range answer.Frames {
			frames = append(frames, string(frame))
		}
		if err != nil || !slices.Equal(frames, coats) {
			t.Errorf("the called operation streamed %q, %v, want %q", frames, err, coats)
		}
	})

	t.Run("JSON or events by Accept", func(t *testing.T) {
		t.Parallel()
		const json = `{"name":"dusk","pigments":["red \u0026 \u003cblue\u003e","white"]}` + "\n"
		frames := []string{"event: draft\ndata: [\"red \\u0026 \\u003cblue\\u003e\"]\n\n", "event: draft\ndata: [\"red \\u0026 \\u003cblue\\u003e\",\"white\"]\n\n", "event: end\ndata: {}\n\n"}
		events := []string{"Accept", routing.EventStreamType}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/scratch/paints/dusk/mix"
			for _, accept := range []string{"", "*/*", "text/html", "text/event-stream;q=0"} {
				row := forms.same(t, prefix+", JSON for "+accept, scratchRead(path, "alice", "Accept", accept))
				if row.Code != http.StatusOK || row.Body.String() != json || !slices.Contains(row.Header().Values("Vary"), "Accept") {
					t.Errorf("%s accepting %q: the row answered %d %v %q, want %q, which varies by Accept", prefix, accept, row.Code, row.Header(), row.Body, json)
				}
			}
			for name, want := range map[string][]string{"dusk": frames, scratchhandlers.Spoiled: frames[:1]} {
				row := forms.same(t, prefix+", the events of "+name, scratchRead(prefix+"/scratch/paints/"+name+"/mix", "alice", events...))
				if row.Code != http.StatusOK || row.Header().Get("Content-Type") != routing.EventStreamType || row.Body.String() != strings.Join(want, "") || len(row.flushes) < len(want)+1 {
					t.Errorf("%s: the row answered the events of %s with %d %v %q, flushed at %v, want %q, each flushed",
						prefix, name, row.Code, row.Header(), row.Body, row.flushes, want)
				}
				t.Logf("%s, the events of %s: both flushed at the bytes %v", prefix, name, row.flushes)
			}
			forms.same(t, prefix+", the events for a client that takes gzip", scratchRead(path, "alice", append(events, "Accept-Encoding", "gzip")...))
			for why, headers := range map[string][]string{"JSON": nil, "events": events} {
				forms.answers(t, prefix+", a missing paint, "+why, scratchRead(prefix+"/scratch/paints/"+scratchhandlers.Missing+"/mix", "alice", headers...), http.StatusNotFound, `{"code":"NOT_FOUND",`)
				forms.answers(t, prefix+", no caller, "+why, scratchRead(path, "", headers...), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`)
			}
		}
		const path = "/api/v2/scratch/paints/dusk/mix"
		tag := forms.same(t, "a tagged mix", scratchRead(path, "alice")).Header().Get("ETag")
		if matching := forms.answers(t, "its tag sent back", scratchRead(path, "alice", "If-None-Match", tag), http.StatusNotModified, ""); tag == "" || matching.Body.Len() != 0 {
			t.Errorf("the row answered its own tag %q with %q, want no body", tag, matching.Body)
		}
		forms.answers(t, "the events beside that tag", scratchRead(path, "alice", append(events, "If-None-Match", tag)...), http.StatusOK, frames[0])

		answer, err := apptest.Call(t.Context(), scratchops.ReadMix, client, address, []string{"dusk"}, nil, nil)
		if want := (scratchops.Mix{Name: "dusk", Pigments: []string{"red & <blue>", "white"}}); err != nil || !reflect.DeepEqual(answer.Output.Value(), want) {
			t.Errorf("the called operation answered %+v, %v, want %+v", answer.Output, err, want)
		}
	})

	t.Run("the list read", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"/api/v1/projects/ACME/scratch-paints", "/api/v2/projects/BRONZE/scratch-paints"} {
			project := strings.Split(path, "/")[4]
			items := func(names ...string) string {
				var page strings.Builder
				for index, name := range names {
					if index > 0 {
						page.WriteString(",")
					}
					fmt.Fprintf(&page, `{"name":"%s %s",`, project, name)
				}
				return page.String()
			}
			for _, listed := range []struct{ query, first string }{
				{"", items("blue")},
				{"?issue=" + project + "-1", items("red")},
				{"?issue=", items("green")},
				{"?shade=light", items("blue")},
				{"?shade=none", items("red")},
				{"?name=" + project + "+red&name=" + project + "+green", items("green")},
				{"?sort=-name", items("red")},
				{"?sort=issue", items("green")},
				{"?limit=1&offset=2", items("red")},
			} {
				forms.answers(t, path+listed.query, scratchRead(path+listed.query, "alice"), http.StatusOK, `{"items":[`+listed.first)
			}
			forms.answers(t, path+", no matching paint", scratchRead(path+"?name=zinc", "alice"), http.StatusOK, `{"items":[],"total":0,"limit":2,"offset":0}`)
			forms.answers(t, path+", a limit past its bound", scratchRead(path+"?limit=11", "alice"), http.StatusBadRequest, `{"code":"INVALID_LIMIT",`)
			forms.answers(t, path+", an issue given twice", scratchRead(path+"?issue=A&issue=B", "alice"), http.StatusBadRequest, `{"code":"INVALID_QUERY",`)
		}
		const path = "/api/v2/projects/ACME/scratch-paints"
		tag := forms.same(t, "a tagged list", scratchRead(path, "alice")).Header().Get("ETag")
		if matching := forms.answers(t, "its tag sent back", scratchRead(path, "alice", "If-None-Match", tag), http.StatusNotModified, ""); tag == "" || matching.Body.Len() != 0 {
			t.Errorf("the row answered its own tag %q with %q, want no body", tag, matching.Body)
		}
		for _, project := range []string{"HIDDEN", "MISSING"} {
			forms.answers(t, "the project "+project, scratchRead("/api/v2/projects/"+project+"/scratch-paints", "alice"), http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND",`)
		}

		answer, err := apptest.Call(t.Context(), scratchops.ListPaints, client, address, []string{"ACME"}, scratchops.ListPaintsQuery{
			Limit: 5, Issue: new(""), Sort: routing.QuerySort{Field: "name"},
		}, nil)
		want := scratchops.PaintPage{Items: []scratchops.ListedPaint{{Name: "ACME green", Shade: "dark"}}, Total: 1, Limit: 5}
		if err != nil || !reflect.DeepEqual(answer.Output.Body, want) {
			t.Errorf("the called operation answered %+v, %v, want %+v", answer.Output, err, want)
		}
	})

	t.Run("the upload", func(t *testing.T) {
		t.Parallel()
		bytesOf := []byte("\x00\xffred & <blue>\n")
		var form bytes.Buffer
		parts := multipart.NewWriter(&form)
		part, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="dusk.png"`}, "Content-Type": {"image/png"},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(bytesOf)
		if err := parts.WriteField("name", "dusk"); err != nil {
			t.Fatal(err)
		}
		if err := parts.Close(); err != nil {
			t.Fatal(err)
		}
		stored := `"content":"` + base64.StdEncoding.EncodeToString(bytesOf) + `"`
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/projects/ACME/scratch-swatches"
			upload := func(body string, headers ...string) scratchRequest {
				return scratchRequest{method: http.MethodPost, path: path, person: "alice", body: body, headers: headers}
			}
			forms.answers(t, prefix+", as JSON", upload(`{"name":"dusk","content":"red"}`), http.StatusCreated,
				`{"name":"dusk","file_name":"","content_type":"","content":"cmVk","by":"alice","write_recipients":{`)
			forms.answers(t, prefix+", with no content", upload(`{"name":"dusk"}`), http.StatusBadRequest, `{"code":"INVALID_BODY",`)
			keyed := []string{"Content-Type", parts.FormDataContentType(), "Idempotency-Key", "a-swatch" + strings.ReplaceAll(prefix, "/", "-")}
			first := forms.answers(t, prefix+", as a file", upload(form.String(), keyed...), http.StatusCreated,
				`{"name":"dusk","file_name":"dusk.png","content_type":"image/png",`+stored)
			again := forms.answers(t, prefix+", the file again under its key", upload(form.String(), keyed...), http.StatusCreated, first.Body.String())
			if again.Header().Get("Idempotency-Replayed") != "?1" {
				t.Errorf("%s: the row's second answer under one key has the headers %v, want it replayed", prefix, again.Header())
			}
		}

		answer, err := apptest.Call(t.Context(), scratchops.AddSwatch, client, address, []string{"ACME"}, nil, scratchops.NewSwatch{Name: "dusk", Content: new("red")})
		if want := (scratchops.Swatch{Name: "dusk", Content: []byte("red"), By: "alice"}); err != nil || !reflect.DeepEqual(answer.Output.Body, want) || answer.WriteRecipients == nil {
			t.Errorf("the called operation answered %+v with the recipients %s, %v, want %+v with its recipients", answer.Output, answer.WriteRecipients, err, want)
		}
		file := routing.UploadFile{Name: "dusk.png", ContentType: "image/png", Content: bytesOf}
		answer, err = apptest.Call(t.Context(), scratchops.AddSwatch, client, address, []string{"ACME"}, nil, routing.Upload{Fields: scratchops.NewSwatch{Name: "dusk"}, File: file})
		if want := (scratchops.Swatch{Name: "dusk", FileName: file.Name, ContentType: file.ContentType, Content: file.Content, By: "alice"}); err != nil || !reflect.DeepEqual(answer.Output.Body, want) {
			t.Errorf("the called operation answered the upload of a file with %+v, %v, want %+v", answer.Output, err, want)
		}
	})

	t.Run("the read with its own reader", func(t *testing.T) {
		t.Parallel()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			path := prefix + "/projects/ACME/scratch-drying"
			for _, read := range []struct {
				why, query string
				status     int
				starting   string
			}{
				{"an unknown key", "?hours=2&colour=red", http.StatusOK, `{"hours":2,"issue":null}`},
				{"an empty filter", "?hours=2&issue=", http.StatusOK, `{"hours":2,"issue":""}`},
				{"a filter", "?hours=2&issue=ACME-1", http.StatusOK, `{"hours":2,"issue":"ACME-1"}`},
				{"a fractional window", "?hours=1.5", http.StatusOK, `{"hours":1.5,"issue":null}`},
				{"no window", "", http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"hours must be a number"}`},
				{"a malformed query", "?hours=%zz", http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"the query is not readable"}`},
			} {
				forms.answers(t, prefix+", "+read.why, scratchRead(path+read.query, "alice"), read.status, read.starting)
			}
			forms.answers(t, prefix+", a malformed query with no caller", scratchRead(path+"?hours=%zz", ""), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`)
			forms.answers(t, prefix+", a malformed query of a missing project", scratchRead(prefix+"/projects/MISSING/scratch-drying?hours=%zz", "alice"),
				http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND",`)
			forms.answers(t, prefix+", a malformed query with another project's credential",
				scratchRequest{method: http.MethodGet, path: prefix + "/projects/HIDDEN/scratch-drying?hours=%zz", token: ofACME},
				http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND",`)
		}

		answer, err := apptest.Call(t.Context(), scratchops.ReadDrying, client, address, []string{"ACME"}, scratchops.DryingQuery{Hours: "1.5"}, nil)
		if err != nil || answer.Output.Body.Hours != 1.5 || answer.Output.Body.Issue != nil {
			t.Errorf("the called operation answered %+v, %v, want 1.5 hours and no issue", answer.Output, err)
		}
	})
}
