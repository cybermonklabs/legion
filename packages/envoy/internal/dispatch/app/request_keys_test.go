//go:build testhooks

package app_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/requestkeys"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestWhatArrivedOfAKeyedBodyIsReadWithItsOwnTypes sends half of an upload and calls the read on a
// composed server with the output that its operation declares.
func TestWhatArrivedOfAKeyedBodyIsReadWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	served := apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux
	client, address := calledAs(t, "alice", served)
	issue := apitest.CreateArtifactIssue(t, served)
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "arriving.bin"}, "arriving.bin",
		"application/octet-stream", bytes.Repeat([]byte("a"), 1<<10))
	if err != nil {
		t.Fatal(err)
	}
	whole := body.Bytes()
	half := len(whole) / 2
	sent, arriving := io.Pipe()
	upload := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", sent)
	upload.ContentLength = int64(len(whole))
	upload.Header.Set("Content-Type", bodyType)
	upload.Header.Set(identity.UserHeader, "alice")
	upload.Header.Set(contracts.IdempotencyKeyHeader, "arriving")
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		served.ServeHTTP(httptest.NewRecorder(), upload)
	}()
	testcleanup.Add(t, func() {
		arriving.CloseWithError(io.ErrUnexpectedEOF)
		testwait.Receive(t, "the upload to end", answered)
	})
	if _, err := arriving.Write(whole[:half]); err != nil {
		t.Fatal(err)
	}
	read := testwait.Until(t, "the read to answer the half that arrived", func() (routing.Answer[requestkeys.ReceivedAnswer], bool) {
		answer, err := apptest.Call(t.Context(), requestkeys.Received, client, address, requestkeys.ReceivedInput{Key: "arriving"})
		return answer, err == nil && answer.Output.Body.Received == int64(half)
	})
	if read.Output.Body.Length != upload.ContentLength || read.Header.Get("Cache-Control") != "private, no-store" {
		t.Errorf("the read answers %+v with the headers %v, want the length %d and a Cache-Control of private, no-store", read.Output, read.Header, upload.ContentLength)
	}
}
