//go:build testhooks

package documents_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
)

func TestAnUploadedScriptIsAnsweredAsText(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	script := []byte("export const reader = document.cookie;\n")
	module := []byte("import './widget.js';\n")
	image := apitest.PngBytes("pixels")
	for _, route := range routes {
		t.Run(route.Name, func(t *testing.T) {
			declared := testserver.UploadVersions(t, handler, route.Owner, "widget.js", "text/javascript", script)
			named := testserver.UploadVersions(t, handler, route.Owner, "x.mjs", "", module)
			shot := testserver.UploadVersions(t, handler, route.Owner, "shot.png", "image/png", image)
			for _, read := range []fileVersionRead{
				{route.Version(declared, 1), "text/plain; charset=utf-8", script, `attachment; filename="widget.js"; filename*=UTF-8''widget.js`},
				{route.Version(named, 1), "text/plain; charset=utf-8", module, `attachment; filename="x.mjs"; filename*=UTF-8''x.mjs`},
				{route.Version(shot, 1), "image/png", image, `attachment; filename="shot.png"; filename*=UTF-8''shot.png`},
			} {
				requireFileVersion(t, handler, read, versionAddressCache)
				read.address += "?download=true"
				requireFileVersion(t, handler, read, downloadAddressCache)
			}
		})
	}
	t.Run("by id on /api/v2", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "FILES", "title": "Read on /api/v2", "spec": "# Read on /api/v2",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue read on /api/v2: status=%d body=%s", created.Code, created.Body.String())
		}
		owner := "/api/v2/issues/" + apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, created).Key
		for _, row := range []struct {
			name, declared, answered string
			content                  []byte
		}{
			{"widget.js", "text/javascript", "text/plain; charset=utf-8", script},
			{"x.mjs", "", "text/plain; charset=utf-8", module},
			{"shot.png", "image/png", "image/png", image},
		} {
			artifact := testserver.UploadVersions(t, handler, owner, row.name, row.declared, row.content)
			stored := sha256.Sum256(row.content)
			typeless := sha256.Sum256([]byte(hex.EncodeToString(stored[:]) + "\n" + row.name))
			typelessTag := `"` + hex.EncodeToString(typeless[:]) + `"`
			version := "/api/v2/artifacts/" + artifact.ID + "/versions/1"
			for _, address := range []string{version, version + "?download=true"} {
				what := "GET " + address + " (" + row.name + ")"
				first := testserver.ListRead(t, handler, address, apitest.ListReadOptions{})
				tag := first.Header().Get("ETag")
				if first.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), row.content) || !apitest.StrongETag(tag) {
					t.Errorf("%s answered %d with %q and ETag %q, want 200 with the version's bytes and a quoted tag", what, first.Code, first.Body.Bytes(), tag)
					continue
				}
				if got := first.Header().Get("Content-Type"); got != row.answered {
					t.Errorf("%s answered Content-Type %q, want %q", what, got, row.answered)
				}

				again := testserver.ListRead(t, handler, address, apitest.ListReadOptions{Etag: tag})
				apitest.RequireNotModified(t, again, tag, what+" naming its own tag")
				if got := again.Header().Values("Content-Type"); len(got) > 0 {
					t.Errorf("%s naming its own tag: its 304 carries Content-Type %q, want none", what, got)
				}

				if tag == typelessTag {
					t.Errorf("%s carries ETag %s, the tag of its bytes and name with no type in it", what, tag)
				}
				held := testserver.ListRead(t, handler, address, apitest.ListReadOptions{Etag: typelessTag})
				if held.Code != http.StatusOK || !bytes.Equal(held.Body.Bytes(), row.content) {
					t.Errorf("%s naming the tag with no type in it, %s, answered %d with %q, want 200 with the version's bytes",
						what, typelessTag, held.Code, held.Body.Bytes())
				} else if got := held.Header().Get("Content-Type"); got != row.answered {
					t.Errorf("%s naming the tag with no type in it answered Content-Type %q, want %q", what, got, row.answered)
				}
			}
		}
	})
}

func TestAFileVersionIsAnsweredUnderNoScriptType(t *testing.T) {
	t.Parallel()
	for stored, want := range map[string]string{
		"text/javascript":                  "text/plain; charset=utf-8",
		"text/javascript; charset=utf-8":   "text/plain; charset=utf-8",
		"Application/X-JavaScript":         "text/plain; charset=utf-8",
		" text/ecmascript ;version=5":      "text/plain; charset=utf-8",
		"text/javascript1.5":               "text/plain; charset=utf-8",
		"text/plain, text/javascript":      "text/plain; charset=utf-8",
		"text/plain":                       "text/plain",
		"application/json; charset=utf-8":  "application/json; charset=utf-8",
		"image/png":                        "image/png",
		"application/javascript-not-quite": "application/javascript-not-quite",
		"":                                 "application/octet-stream",
	} {
		if got := documents.VersionAnswerTypeForTest(stored); got != want {
			t.Errorf("versionAnswerType(%q) = %q, want %q", stored, got, want)
		}
	}
}
