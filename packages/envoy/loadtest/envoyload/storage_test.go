package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The object the spike wrote, read and listed for testdata/captured/storage, and the body it
// wrote.
const (
	capturedBucket     = "bucket-1"
	capturedPrefix     = "results/identity-7/envoy-harness/spike-20261209-234456/3995220c-32c4-486a-8606-ecc900e95ee1/storage-test/"
	capturedObject     = capturedPrefix + "object.txt"
	capturedGeneration = int64(1796860749247196)
	capturedBody       = "the spike storage test object\n"
	testToken          = "test-token"
)

// capturedBytes reads one committed file under testdata/captured.
func capturedBytes(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "captured", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// capturedStorageAnswer reads a captured storage answer and its HTTP status.
func capturedStorageAnswer(t *testing.T, name string) ([]byte, int) {
	t.Helper()
	status, err := strconv.Atoi(strings.TrimSpace(string(capturedBytes(t, "storage/"+name+".status"))))
	if err != nil {
		t.Fatalf("%s.status: %v", name, err)
	}
	return capturedBytes(t, "storage/"+name+".json"), status
}

type staticTokens string

func (s staticTokens) Token(context.Context) (string, error) { return string(s), nil }

func checkCapturedObject(t *testing.T, what string, got StorageObject) {
	t.Helper()
	created := time.Date(2026, time.December, 9, 23, 59, 9, 253_000_000, time.UTC)
	if !got.TimeCreated.Equal(created) || !got.Updated.Equal(created) {
		t.Errorf("%s: created %v and updated %v, want both %v", what, got.TimeCreated, got.Updated, created)
	}
	got.TimeCreated, got.Updated = time.Time{}, time.Time{}
	want := StorageObject{
		ID:             capturedBucket + "/" + capturedObject + "/1796860749247196",
		Name:           capturedObject,
		Bucket:         capturedBucket,
		Generation:     capturedGeneration,
		Metageneration: 1,
		ContentType:    "text/plain",
		Size:           30,
		MD5Hash:        "h2y7HMzcgjHcyk7WOhcklA==",
		CRC32C:         "vYZDIw==",
	}
	if got != want {
		t.Errorf("%s: got %+v, want %+v", what, got, want)
	}
}

func checkStorageError(t *testing.T, what string, err error, status int, reason string) {
	t.Helper()
	var apiErr *StorageAPIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("%s: got %v, want a *StorageAPIError", what, err)
	}
	if apiErr.Status != status || apiErr.Code != status || !slices.Equal(apiErr.Reasons, []string{reason}) || apiErr.Message == "" {
		t.Errorf("%s: got %+v, want status and code %d with reason %s and a message", what, apiErr, status, reason)
	}
	if got := errors.Is(err, ErrPreconditionFailed); got != (status == http.StatusPreconditionFailed) {
		t.Errorf("%s: errors.Is(ErrPreconditionFailed) = %v", what, got)
	}
	if got := errors.Is(err, ErrNotFound); got != (status == http.StatusNotFound) {
		t.Errorf("%s: errors.Is(ErrNotFound) = %v", what, got)
	}
}

func storageTestClient(srv *httptest.Server) *StorageClient {
	return &StorageClient{
		BaseURL:       srv.URL + "/storage/v1",
		UploadBaseURL: srv.URL + "/upload/storage/v1",
		HTTPClient:    srv.Client(),
		Tokens:        staticTokens(testToken),
	}
}

func writeAnswer(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func TestTheStorageClientParsesCapturedAnswers(t *testing.T) {
	t.Parallel()

	insertAnswer, insertStatus := capturedStorageAnswer(t, "insert")
	getAnswer, getStatus := capturedStorageAnswer(t, "get")
	listAnswer, listStatus := capturedStorageAnswer(t, "list")
	preconditionAnswer, preconditionStatus := capturedStorageAnswer(t, "precondition-failed")
	missingAnswer, missingStatus := capturedStorageAnswer(t, "missing-generation")
	if insertStatus != http.StatusOK || getStatus != http.StatusOK || listStatus != http.StatusOK {
		t.Fatalf("insert, get and list answered %d, %d and %d, want 200", insertStatus, getStatus, listStatus)
	}
	if preconditionStatus != http.StatusPreconditionFailed || missingStatus != http.StatusNotFound {
		t.Fatalf("precondition-failed and missing-generation answered %d and %d, want 412 and 404", preconditionStatus, missingStatus)
	}
	objectPath := "/storage/v1/b/" + capturedBucket + "/o/" + url.PathEscape(capturedObject)
	listPath := "/storage/v1/b/" + capturedBucket + "/o"

	t.Run("parse", func(t *testing.T) {
		t.Parallel()
		for name, answer := range map[string][]byte{"insert": insertAnswer, "get": getAnswer} {
			obj, err := ParseStorageObject(answer)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			checkCapturedObject(t, name, obj)
		}
		list, err := ParseStorageList(listAnswer)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 1 || len(list.Prefixes) != 0 || list.NextPageToken != "" {
			t.Fatalf("list: got %+v, want one object and no prefix or next page", list)
		}
		checkCapturedObject(t, "list", list.Items[0])
		checkStorageError(t, "precondition-failed", ParseStorageError(preconditionStatus, preconditionAnswer), http.StatusPreconditionFailed, "conditionNotMet")
		checkStorageError(t, "missing-generation", ParseStorageError(missingStatus, missingAnswer), http.StatusNotFound, "notFound")
		if _, err := ParseStorageObject(missingAnswer); err == nil {
			t.Error("ParseStorageObject read an error answer as an object")
		}
		plain := ParseStorageError(http.StatusBadGateway, []byte("upstream connect error\n"))
		if plain.Code != http.StatusBadGateway || plain.Message != "upstream connect error" || len(plain.Reasons) != 0 {
			t.Errorf("a body that is not a storage error: got %+v", plain)
		}
	})

	t.Run("object ref", func(t *testing.T) {
		t.Parallel()
		data, err := json.Marshal(ObjectRef{Object: "storage-test/object.txt", Bytes: 30, SHA256: "a2a87c5b6a6e1f6954cf43a226b8d7ed179082f25c4b277a6781cc838971807b", ObjectGeneration: "1796860749247196"})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"object":"storage-test/object.txt","bytes":30,"sha256":"a2a87c5b6a6e1f6954cf43a226b8d7ed179082f25c4b277a6781cc838971807b","object_generation":"1796860749247196"}`
		if string(data) != want {
			t.Errorf("got %s, want %s", data, want)
		}
	})

	t.Run("serve", func(t *testing.T) {
		t.Parallel()
		var inserts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
				t.Errorf("%s %s: Authorization %q", r.Method, r.URL, got)
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			q := r.URL.Query()
			switch {
			case r.Method == http.MethodPost && r.URL.EscapedPath() == "/upload/storage/v1/b/"+capturedBucket+"/o":
				body, err := io.ReadAll(r.Body)
				if err != nil || q.Get("uploadType") != "media" || q.Get("name") != capturedObject || q.Get("ifGenerationMatch") != "0" ||
					r.Header.Get("Content-Type") != "text/plain" || string(body) != capturedBody {
					t.Errorf("insert %s of %s with body %q", r.URL, r.Header.Get("Content-Type"), body)
					http.Error(w, "bad insert", http.StatusBadRequest)
					return
				}
				if inserts.Add(1) == 1 {
					writeAnswer(w, insertStatus, insertAnswer)
					return
				}
				writeAnswer(w, preconditionStatus, preconditionAnswer)
			case r.Method == http.MethodGet && r.URL.EscapedPath() == objectPath:
				switch {
				case q.Get("generation") != strconv.FormatInt(capturedGeneration, 10):
					writeAnswer(w, missingStatus, missingAnswer)
				case q.Get("alt") == "media":
					_, _ = io.WriteString(w, capturedBody)
				default:
					writeAnswer(w, getStatus, getAnswer)
				}
			case r.Method == http.MethodGet && r.URL.EscapedPath() == listPath:
				if q.Get("prefix") != capturedPrefix || q.Get("delimiter") != "/" || q.Has("pageToken") {
					t.Errorf("list %s", r.URL)
				}
				writeAnswer(w, listStatus, listAnswer)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		client := storageTestClient(srv)
		ctx := t.Context()

		inserted, err := client.InsertOnce(ctx, capturedBucket, capturedObject, "text/plain", []byte(capturedBody))
		if err != nil {
			t.Fatal(err)
		}
		checkCapturedObject(t, "insert", inserted)
		_, err = client.InsertOnce(ctx, capturedBucket, capturedObject, "text/plain", []byte(capturedBody))
		checkStorageError(t, "second insert", err, http.StatusPreconditionFailed, "conditionNotMet")

		meta, err := client.GetMeta(ctx, capturedBucket, capturedObject, capturedGeneration)
		if err != nil {
			t.Fatal(err)
		}
		checkCapturedObject(t, "get", meta)
		data, meta, err := client.GetBytes(ctx, capturedBucket, capturedObject, capturedGeneration)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != capturedBody {
			t.Errorf("read %q, want %q", data, capturedBody)
		}
		checkCapturedObject(t, "read", meta)

		_, err = client.GetMeta(ctx, capturedBucket, capturedObject, 1)
		checkStorageError(t, "get of a missing generation", err, http.StatusNotFound, "notFound")
		_, _, err = client.GetBytes(ctx, capturedBucket, capturedObject, 1)
		checkStorageError(t, "read of a missing generation", err, http.StatusNotFound, "notFound")

		list, err := client.List(ctx, capturedBucket, capturedPrefix, "/")
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 1 {
			t.Fatalf("list: got %+v, want one object", list)
		}
		checkCapturedObject(t, "list", list.Items[0])
	})

	t.Run("list pages and changed bytes", func(t *testing.T) {
		t.Parallel()
		firstPage := `{"kind":"storage#objects","prefixes":["` + capturedPrefix + `sub/"],"nextPageToken":"page-2"}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == listPath && q.Get("pageToken") == "":
				writeAnswer(w, http.StatusOK, []byte(firstPage))
			case r.Method == http.MethodGet && r.URL.EscapedPath() == listPath && q.Get("pageToken") == "page-2":
				writeAnswer(w, listStatus, listAnswer)
			case r.Method == http.MethodGet && r.URL.EscapedPath() == objectPath && q.Get("alt") == "media":
				_, _ = io.WriteString(w, strings.ToUpper(capturedBody))
			case r.Method == http.MethodGet && r.URL.EscapedPath() == objectPath:
				writeAnswer(w, getStatus, getAnswer)
			case r.Method == http.MethodPost:
				writeAnswer(w, insertStatus, insertAnswer)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		client := storageTestClient(srv)
		ctx := t.Context()

		list, err := client.List(ctx, capturedBucket, capturedPrefix, "/")
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 1 || !slices.Equal(list.Prefixes, []string{capturedPrefix + "sub/"}) || list.NextPageToken != "" {
			t.Fatalf("list of two pages: got %+v", list)
		}
		checkCapturedObject(t, "list of two pages", list.Items[0])

		if _, _, err := client.GetBytes(ctx, capturedBucket, capturedObject, 0); err == nil || !strings.Contains(err.Error(), "MD5") {
			t.Errorf("a read of other bytes of the same size: got %v, want an MD5 error", err)
		}
		if _, err := client.InsertOnce(ctx, capturedBucket, capturedObject, "text/plain", []byte("short")); err == nil || !strings.Contains(err.Error(), "bytes") {
			t.Errorf("an insert the stored size disagrees with: got %v, want a size error", err)
		}
	})

	t.Run("metadata token", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/denied" || r.Method != http.MethodGet || r.Header.Get("Metadata-Flavor") != "Google" {
				http.Error(w, "missing Metadata-Flavor:Google header", http.StatusForbidden)
				return
			}
			body, _ := json.Marshal(map[string]any{"access" + "_token": testToken, "expires_in": 3599, "token_type": "Bearer"})
			writeAnswer(w, http.StatusOK, body)
		}))
		defer srv.Close()

		token, err := MetadataTokenSource{URL: srv.URL, HTTPClient: srv.Client()}.Token(t.Context())
		if err != nil || token != testToken {
			t.Fatalf("got %q, %v, want %q", token, err, testToken)
		}
		if _, err := (MetadataTokenSource{URL: srv.URL + "/denied", HTTPClient: srv.Client()}).Token(t.Context()); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("a 403 answer: got %v, want an error naming it", err)
		}
	})
}
