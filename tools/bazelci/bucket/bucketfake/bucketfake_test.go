package bucketfake_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bucket/bucketfake"
)

// A body in aws-chunked encoding is stored decoded, as S3 stores it: minio-go, the client of
// bazel-remote's S3 proxy, sends each write over plain HTTP with a streaming signature, one
// signature a chunk, and a client may send unsigned chunks with a trailing checksum
// (https://docs.aws.amazon.com/AmazonS3/latest/API/sigv4-streaming.html). A body whose encoding
// does not parse is refused with S3's IncompleteBody, and nothing is written.
func TestAnAWSChunkedBodyIsStoredDecoded(t *testing.T) {
	fake := bucketfake.New("legion-cache-test")
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		key, payload, body string
		status             int
	}{
		{"signed", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "6;chunk-signature=ab12\r\nhello \r\n5;chunk-signature=cd34\r\nworld\r\n0;chunk-signature=ef56\r\n\r\n", http.StatusOK},
		{"trailer", "STREAMING-UNSIGNED-PAYLOAD-TRAILER", "b\r\nhello world\r\n0\r\nx-amz-checksum-crc32:DUoRhQ==\r\n\r\n", http.StatusOK},
		{"cut", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "6;chunk-signature=ab12\r\nhello \r\nzz;chunk-signature=cd34\r\n", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(http.MethodPut, srv.URL+"/legion-cache-test/"+c.key, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Amz-Content-Sha256", c.payload)
		req.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(len("hello world")))
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		o, ok := fake.Object(c.key)
		switch {
		case resp.StatusCode != c.status:
			t.Errorf("%s: the write answered %d, want %d", c.key, resp.StatusCode, c.status)
		case c.status == http.StatusOK && string(o.Data) != "hello world":
			t.Errorf("%s: the stand-in stored %q, want the decoded %q", c.key, o.Data, "hello world")
		case c.status != http.StatusOK && ok:
			t.Errorf("%s: a malformed body was stored as %q", c.key, o.Data)
		}
	}
	if r := fake.Requests(); len(r) != 3 || r[2].ErrorCode != "IncompleteBody" {
		t.Errorf("the requests are %+v, want the third refused with IncompleteBody", r)
	}
}
