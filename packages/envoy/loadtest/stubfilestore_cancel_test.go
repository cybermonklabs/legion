package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type fileStoreWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *fileStoreWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func fileStoreUploadRequest(t *testing.T, ctx context.Context, key string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli)))
	md5sum := md5.Sum(data)
	metadata, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(metadata).Encode(map[string]string{"name": key, "contentType": "image/png",
		"crc32c": base64.StdEncoding.EncodeToString(crc), "md5Hash": base64.StdEncoding.EncodeToString(md5sum[:])}); err != nil {
		t.Fatal(err)
	}
	media, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"image/png"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := media.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/upload/storage/v1/b/copy/o?uploadType=multipart&ifGenerationMatch=0", &body).WithContext(ctx)
	r.Header.Set("Content-Type", "multipart/related; boundary="+writer.Boundary())
	r.Header.Set("Authorization", "Bearer x."+base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"copy@loadtest.invalid"}`))+".y")
	return r
}

func TestFileStoreAbandonedUploadDoesNotPersist(t *testing.T) {
	t.Parallel()
	for name, data := range map[string][]byte{"stream": fileStoreStream(32), "held": []byte("private upload bytes")} {
		t.Run(name, func(t *testing.T) {
			store := newStubFileStore(stubFileStoreOptions{bucket: "copy", account: "copy@loadtest.invalid", holdBytes: int64(len(data)), latency: time.Hour}, log.New(io.Discard, "", 0))
			handler := store.handler()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting := &fileStoreWaitContext{Context: ctx, waiting: make(chan struct{})}
			request := fileStoreUploadRequest(t, waiting, "object", data)
			done := make(chan struct{})
			go func() {
				defer close(done)
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
			testwait.Receive(t, "the upload's delayed answer", waiting.waiting)
			cancel()
			testwait.Receive(t, "the abandoned upload's return", done)
			counts := httptest.NewRecorder()
			handler.ServeHTTP(counts, httptest.NewRequest(http.MethodGet, standInServedRoute, nil))
			var served map[string]standInServed
			if err := json.Unmarshal(counts.Body.Bytes(), &served); err != nil {
				t.Fatal(err)
			}
			if got := served[stubFileStoreKey]; got.Abandoned != 1 || got.Answered != 0 || got.Refused != 0 {
				t.Errorf("cancelled upload counted %+v, want one abandoned call", got)
			}
			store.opts.latency = time.Nanosecond
			get := httptest.NewRequest(http.MethodGet, "/storage/v1/b/copy/o/object?alt=media", nil)
			get.Header = request.Header.Clone()
			missing := httptest.NewRecorder()
			handler.ServeHTTP(missing, get)
			if missing.Code != http.StatusNotFound {
				t.Errorf("abandoned upload can be read: HTTP %d, body %q", missing.Code, missing.Body.Bytes())
			}
			retry := httptest.NewRecorder()
			handler.ServeHTTP(retry, fileStoreUploadRequest(t, context.Background(), "object", data))
			if retry.Code != http.StatusOK {
				t.Fatalf("retry answered HTTP %d: %s, want a new upload", retry.Code, retry.Body.String())
			}
			read := httptest.NewRecorder()
			handler.ServeHTTP(read, get)
			if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), data) {
				t.Errorf("successful upload read as HTTP %d, %q, want %q", read.Code, read.Body.Bytes(), data)
			}
		})
	}
}

func TestFileStoreConcurrentUploadsKeepCreateOnlyAndCapacityBounds(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string][]string{"same object": {"one", "one"}, "capacity": {"one", "two"}} {
		t.Run(name, func(t *testing.T) {
			data := []byte("one upload fits")
			store := newStubFileStore(stubFileStoreOptions{bucket: "copy", account: "copy@loadtest.invalid", holdBytes: int64(len(data)), latency: time.Millisecond}, log.New(io.Discard, "", 0))
			handler := store.handler()
			start := make(chan struct{})
			statuses := make(chan int, 2)
			for _, key := range keys {
				request := fileStoreUploadRequest(t, context.Background(), key, data)
				go func() {
					<-start
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					statuses <- response.Code
				}()
			}
			close(start)
			got := []int{testwait.Receive(t, "first upload", statuses), testwait.Receive(t, "second upload", statuses)}
			sort.Ints(got)
			last := http.StatusPreconditionFailed
			if name == "capacity" {
				last = http.StatusInsufficientStorage
			}
			if got[0] != http.StatusOK || got[1] != last {
				t.Errorf("concurrent uploads answered %v, want [200 %d]", got, last)
			}
			if store.heldBytes != int64(len(data)) {
				t.Errorf("held bytes %d, want exactly one upload of %d bytes", store.heldBytes, len(data))
			}
		})
	}
}
