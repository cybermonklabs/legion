//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARoundTripWithoutNewDocumentRefusesInTheReplacementUploadsOwnWords(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	for index, test := range testserver.RoundTripRefusals(t) {
		if test.Scope != apitest.UploadScope {
			continue
		}
		t.Run(test.Name, func(t *testing.T) {
			for _, kind := range test.Sent {
				name := fmt.Sprintf("held-%d-%s.md", index, kind)
				held := apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{"name": name, "content": "Held.\n"}, "alice")
				if held.Code != http.StatusCreated {
					t.Fatalf("upload %s: status=%d body=%.300s, want 201", name, held.Code, held.Body.String())
				}
				id := apitest.ArtifactIDNamed(t, handler, uploads, name)
				var replaced *httptest.ResponseRecorder
				if kind == "file" {
					replaced = apitest.MultipartRequest(t, handler, uploads, map[string]string{"name": name, "precondition": apitest.UploadBaseField(t, handler, id)},
						name, "text/markdown", []byte(test.Text), "alice")
				} else {
					replaced = apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]any{
						"name": name, "content": test.Text, "precondition": apitest.UploadBase(t, handler, id),
					}, "alice")
				}
				roundTrip := apitest.RoundTripOf(t, handler, kind, test.Text, false)
				code, _ := testserver.RefusalOf(t, replaced)
				tripCode, _ := testserver.RefusalOf(t, roundTrip)
				if replaced.Code == http.StatusCreated || replaced.Code == http.StatusOK {
					t.Fatalf("the %s replacement of %s was stored (%d), want it refused", kind, name, replaced.Code)
				}
				if roundTrip.Code != replaced.Code || tripCode != code {
					t.Errorf("the %s round trip without new_document answers %d %s, want the replacement upload's %d %s",
						kind, roundTrip.Code, tripCode, replaced.Code, code)
				}
			}
		})
	}
}
