package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/cybermonklabs/legion/tools/bazelci/bucket/bucketfake"
	"github.com/cybermonklabs/legion/tools/bazelci/s3record"
	"google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// This is a protocol test of the release executable, not a build of bazel-remote's source.
// CI and Bazel must supply BAZEL_REMOTE_BIN through the existing CI-tools pin.
func TestBazelRemoteRecorderMatchesBucketLog(t *testing.T) {
	binary := os.Getenv("BAZEL_REMOTE_BIN")
	if binary == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" || os.Getenv("CI") != "" || os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("BAZEL_REMOTE_BIN must name the pinned bazel-remote release executable in CI and Bazel")
		}
		t.Skip("set BAZEL_REMOTE_BIN to the pinned bazel-remote release executable (see testdata/replay/README.md)")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	// The neutral endpoint must not be localhost: Go bypasses HTTP_PROXY for loopback hosts.
	const endpoint = "s3.us-east-1.example.com"
	signed := signedBy(t, h.fake)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Host != endpoint || !strings.HasPrefix(r.URL.Path, "/"+testBucket+"/") {
			t.Errorf("upstream request lost TLS, signed host or bucket path: TLS=%t host=%q path=%q", r.TLS != nil, r.Host, r.URL.Path)
		}
		if r.Header.Get("X-Forwarded-For") != "" {
			t.Error("the proxy added X-Forwarded-For")
		}
		signed.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	transport := s3record.DefaultUpstream()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != endpoint+":443" {
			return nil, fmt.Errorf("unexpected upstream address %q", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	// httptest's certificate names example.com. Validate that certificate, with no insecure TLS.
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	t.Cleanup(transport.CloseIdleConnections)
	recorder, err := s3record.Open(h.record, "bazel-remote")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := recorder.Close(); err != nil {
			t.Error(err)
		}
	})
	proxy := httptest.NewServer(s3record.NewProxy(s3record.ProxyOptions{
		Endpoint: endpoint, Bucket: testBucket, Upstream: transport, Recorder: recorder,
	}))
	t.Cleanup(proxy.Close)
	conn := startRecorderBazelRemote(t, binary, endpoint, proxy.URL)
	cas := repb.NewContentAddressableStorageClient(conn)
	stream := bytestream.NewByteStreamClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	localData := bytes.Repeat([]byte("local-only blob\n"), 8192)
	bucketData := bytes.Repeat([]byte("bucket-only blob\n"), 8192)
	absentData := []byte("absent blob\n")
	digest := func(data []byte) *repb.Digest {
		return &repb.Digest{Hash: fmt.Sprintf("%x", sha256.Sum256(data)), SizeBytes: int64(len(data))}
	}
	local, remote, absent := digest(localData), digest(bucketData), digest(absentData)
	key := func(d *repb.Digest) string { return "cas/" + d.Hash[:2] + "/" + d.Hash }
	h.fake.Put(key(remote), bucketData, nil, nil, time.Time{})
	update, err := cas.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{{Digest: local, Data: localData}},
	})
	if err != nil || len(update.GetResponses()) != 1 || update.GetResponses()[0].GetStatus().GetCode() != int32(codes.OK) {
		t.Fatalf("prime local-only blob: response=%v error=%v", update, err)
	}
	if _, ok := h.fake.Object(key(local)); ok {
		t.Fatal("local-only blob reached the bucket despite --num_uploaders=0")
	}

	check := func(phase string, added int) {
		t.Helper()
		records, files, err := s3record.ReadDir(h.record)
		if err != nil || files != 1 {
			t.Fatalf("%s: record files=%d error=%v", phase, files, err)
		}
		requests := h.fake.Requests()
		if err := compareRecorderRequests(records, requests); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		t.Logf("%s: bucket requests=%d recorder requests=%d (added %d)", phase, len(requests), len(records), added)
	}
	check("BatchUpdateBlobs local-only", 0)
	if got := len(h.fake.Requests()); got != 0 {
		t.Fatalf("local-only prime sent %d upstream requests", got)
	}
	find := func(name string, d *repb.Digest, missing bool, added int) {
		t.Helper()
		before := len(h.fake.Requests())
		resp, err := cas.FindMissingBlobs(ctx, &repb.FindMissingBlobsRequest{BlobDigests: []*repb.Digest{d}})
		if err != nil {
			t.Fatalf("FindMissingBlobs %s: %v", name, err)
		}
		want := []*repb.Digest(nil)
		if missing {
			want = []*repb.Digest{d}
		}
		if !slices.EqualFunc(resp.MissingBlobDigests, want, func(a, b *repb.Digest) bool { return proto.Equal(a, b) }) {
			t.Fatalf("FindMissingBlobs %s: missing=%v want=%v", name, resp.MissingBlobDigests, want)
		}
		if got := len(h.fake.Requests()) - before; got != added {
			t.Fatalf("FindMissingBlobs %s: added %d upstream requests, want %d", name, got, added)
		}
		check("FindMissingBlobs "+name, added)
	}
	read := func(name string, d *repb.Digest, want []byte, code codes.Code, added int) {
		t.Helper()
		before := len(h.fake.Requests())
		reader, err := stream.Read(ctx, &bytestream.ReadRequest{ResourceName: fmt.Sprintf("blobs/%s/%d", d.Hash, d.SizeBytes)})
		var data bytes.Buffer
		for err == nil {
			var response *bytestream.ReadResponse
			response, err = reader.Recv()
			if response != nil {
				data.Write(response.Data)
			}
		}
		if err == io.EOF {
			err = nil
		}
		if status.Code(err) != code || !bytes.Equal(data.Bytes(), want) {
			t.Fatalf("ByteStream.Read %s: code=%s bytes=%d want code=%s bytes=%d: %v", name, status.Code(err), data.Len(), code, len(want), err)
		}
		if got := len(h.fake.Requests()) - before; got != added {
			t.Fatalf("ByteStream.Read %s: added %d upstream requests, want %d", name, got, added)
		}
		check("ByteStream.Read "+name, added)
	}
	find("local-only", local, false, 0)
	read("local-only first", local, localData, codes.OK, 0)
	read("local-only repeated", local, localData, codes.OK, 0)
	find("bucket-only", remote, false, 1)
	find("absent", absent, true, 1)
	read("bucket-only download", remote, bucketData, codes.OK, 1)
	// Remove the only upstream copy. A repeated successful read must now use the local cache.
	h.fake.Delete(key(remote))
	read("downloaded now local-only", remote, bucketData, codes.OK, 0)
	find("downloaded now local-only", remote, false, 0)
	read("absent", absent, nil, codes.NotFound, 1)
	find("absent repeated", absent, true, 1)
	if writes := h.fake.Writes(); len(writes) != 0 {
		t.Fatalf("reader wrote to bucket: %v", writes)
	}
	records, _, err := s3record.ReadDir(h.record)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		t.Logf("c-replay match %d: %s %s status=%d request_bytes=%d response_bytes=%d", i+1, r.Method, r.Key, r.Status, r.RequestBytes, r.ResponseBytes)
	}
	t.Logf("request-record directory: %s (one file: bazel-remote.jsonl)", h.record)
}

// startRecorderBazelRemote uses unix sockets so the release binds its own listeners without a
// reserve-and-release TCP port race. Kill and Wait apply only to the process this test starts.
func startRecorderBazelRemote(t *testing.T, binary, endpoint, proxyURL string) *grpc.ClientConn {
	t.Helper()
	dir, err := os.MkdirTemp("", "br-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	logPath := filepath.Join(dir, "bazel-remote.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	socket := filepath.Join(dir, "grpc.sock")
	cmd := exec.Command(binary,
		"--dir="+filepath.Join(dir, "cache"), "--max_size=1", "--storage_mode=uncompressed",
		"--grpc_address=unix://"+socket, "--http_address=unix://"+filepath.Join(dir, "http.sock"),
		"--s3.endpoint="+endpoint, "--s3.bucket="+testBucket, "--s3.region="+testRegion,
		"--s3.auth_method=access_key", "--s3.bucket_lookup_type=path", "--s3.disable_ssl", "--num_uploaders=0")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "HOME=" + dir, "GOMAXPROCS=2",
		"HTTP_PROXY=" + proxyURL, "HTTPS_PROXY=", "NO_PROXY=",
		"BAZEL_REMOTE_S3_ACCESS_KEY_ID=" + testAccessKey,
		"BAZEL_REMOTE_S3_SECRET_ACCESS_KEY=" + testSecretKey,
		"BAZEL_REMOTE_S3_SESSION_TOKEN=" + testSessionToken,
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("bazel-remote output:\n%s", data)
		}
	})
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := repb.NewCapabilitiesClient(conn).GetCapabilities(ctx, &repb.GetCapabilitiesRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatalf("bazel-remote gRPC readiness: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	_, version, found := strings.Cut(string(data), "bazel-remote built with ")
	version, _, _ = strings.Cut(version, "\n")
	t.Logf("release executable startup: bazel-remote built with %s", version)
	if !found || !strings.Contains(version, " v2.6.4.") {
		t.Fatalf("expected the pinned bazel-remote v2.6.4 release, startup:\n%s", data)
	}
	return conn
}

// compareRecorderRequests uses the stand-in's independent measurements, without sorting or
// dropping any request. Local hits have no bucket request and therefore cannot have a record.
func compareRecorderRequests(records []s3record.Record, requests []bucketfake.Request) error {
	if len(records) != len(requests) {
		return fmt.Errorf("recorder has %d requests, bucket has %d", len(records), len(requests))
	}
	for i, r := range records {
		want := requests[i]
		if r.Method != want.Method || r.Key != want.Key || r.Status != want.Status ||
			r.RequestBytes != want.RequestBytes || r.ResponseBytes != want.ResponseBytes ||
			!slices.Equal(r.Query, want.Query) || r.ErrorCode != want.ErrorCode || r.Error != want.Error {
			return fmt.Errorf("request %d: recorder=%+v bucket=%+v", i+1, r, want)
		}
	}
	return nil
}
