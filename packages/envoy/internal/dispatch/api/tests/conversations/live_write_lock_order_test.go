//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestProjectDocumentUploadAndAConcurrentWriteBothFinish(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(f *apitest.UploadRaceFixture, ctx context.Context, token string) *httptest.ResponseRecorder
		want  int
	}{
		{
			name: "conditional edit",
			write: func(f *apitest.UploadRaceFixture, ctx context.Context, token string) *httptest.ResponseRecorder {
				return f.Request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.Document.ID+"/edits", map[string]any{
					"ops":          []map[string]string{{"op": "replace", "find": "before", "with": "edited"}},
					"precondition": map[string]string{"document": token},
				})
			},
			want: http.StatusConflict,
		},
		{
			name: "unconditional edit",
			write: func(f *apitest.UploadRaceFixture, ctx context.Context, _ string) *httptest.ResponseRecorder {
				return f.Request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.Document.ID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "before", "with": "edited"}},
				})
			},
			want: http.StatusOK,
		},
		{
			name: "anchored comment",
			write: func(f *apitest.UploadRaceFixture, ctx context.Context, _ string) *httptest.ResponseRecorder {
				return f.Request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.Document.ID+"/comments", map[string]any{
					"body":   "Why before?",
					"anchor": map[string]string{"artifact": f.Document.Slug, "quote": "before"},
				})
			},
			want: http.StatusCreated,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewUploadRaceFixture(t)
			token := apitest.ReadDocumentPrecondition(t, f.Handler, f.Document.ID).Token
			ctx, cancel := context.WithCancel(context.Background())
			testcleanup.Add(t, cancel)

			f.Persistence.HoldNextAppend()
			uploads := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				uploads <- f.Request(ctx, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
					"name": f.Document.Name, "content": "before\n\nuploaded",
					"precondition": map[string]string{"document": token},
				})
			}()
			f.Persistence.WaitHeld(t)
			writes := make(chan *httptest.ResponseRecorder, 1)
			go func() { writes <- test.write(f, ctx, token) }()
			if response, early := storetest.AwaitWriterInMemory(t, f.Database, test.name+" behind the upload", writes); early {
				t.Fatalf("%s answered while the upload was held: status=%d body=%s", test.name, response.Code, response.Body.String())
			}
			f.Persistence.Release()

			upload := apitest.AwaitWithin(t, uploads, cancel, "project document upload")
			write := apitest.AwaitWithin(t, writes, cancel, test.name)
			if upload.Code != http.StatusCreated {
				t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
			}
			if write.Code != test.want {
				t.Fatalf("%s: status=%d body=%s, want %d", test.name, write.Code, write.Body.String(), test.want)
			}
		})
	}
}
