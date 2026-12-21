package gcstest_test

//ci:reads packages/envoy/scripts/testdata/audit-check/gcs-* TestGCSMetadataAndErrorShapesMatchPublicAPICaptures compares the stand with the public API captures

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/gcstest"
	"google.golang.org/api/googleapi"
	storage "google.golang.org/api/storage/v1"
)

func storageClient(t *testing.T, bucket *gcstest.GCS) *storage.Service {
	t.Helper()
	client, err := storage.NewService(t.Context(), bucket.ClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func uploadObject(key string, body []byte) *storage.Object {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	sum := md5.Sum(body)
	return &storage.Object{
		Name:        key,
		ContentType: "application/octet-stream",
		Crc32c:      base64.StdEncoding.EncodeToString(crc[:]),
		Md5Hash:     base64.StdEncoding.EncodeToString(sum[:]),
	}
}

func TestGCSRejectsMissingPreconditionAndIncorrectChecksums(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"precondition", "CRC32C", "MD5"} {
		t.Run(fault, func(t *testing.T) {
			bucket := gcstest.ServeGCS(t, "example-bucket")
			client := storageClient(t, bucket)
			body := []byte("checksummed bytes")
			object := uploadObject("rejected", body)
			switch fault {
			case "CRC32C":
				object.Crc32c = "AAAAAA=="
			case "MD5":
				object.Md5Hash = "1B2M2Y8AsgTpgAmY7PhCfg=="
			}
			call := client.Objects.Insert("example-bucket", object).Media(bytes.NewReader(body), googleapi.ChunkSize(0)).Context(t.Context())
			if fault != "precondition" {
				call.IfGenerationMatch(0)
			}
			_, err := call.Do()
			var apiErr *googleapi.Error
			if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest {
				t.Fatalf("upload without valid %s = %v; want code 400", fault, err)
			}
			if _, _, held := bucket.Object("rejected"); held {
				t.Fatal("rejected upload stored bytes")
			}
		})
	}
}

func TestGCSSeedPreservesMalformedMetadataAndCopiesInputs(t *testing.T) {
	t.Parallel()
	bucket := gcstest.ServeGCS(t, "example-bucket")
	body := []byte("malformed archive")
	metadata := map[string]string{"projection": "unknown"}
	bucket.SeedObject("malformed", gcstest.Seed{
		ContentType: "text/plain", Body: body, Metadata: metadata,
		CRC32C: "not-base64", MD5: "also-not-base64",
	})
	body[0] = '!'
	metadata["projection"] = "changed"
	client := storageClient(t, bucket)
	object, err := client.Objects.Get("example-bucket", "malformed").Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	if object.Metadata["projection"] != "unknown" || object.Crc32c != "not-base64" || object.Md5Hash != "also-not-base64" {
		t.Fatalf("seeded malformed metadata = %+v", object)
	}
	_, got, _ := bucket.Object("malformed")
	if string(got) != "malformed archive" {
		t.Fatalf("seed did not copy its body: %q", got)
	}
	got[0] = '!'
	inspected, held := bucket.Inspect("malformed")
	if !held || string(inspected.Body) != "malformed archive" {
		t.Fatal("Object exposed the bucket's mutable body")
	}
	inspected.Metadata["projection"] = "changed"
	again, _ := bucket.Inspect("malformed")
	if again.Metadata["projection"] != "unknown" {
		t.Fatal("Inspect exposed the bucket's mutable metadata")
	}
}

func TestGCSGenerationPinnedReadDoesNotReturnAReplacement(t *testing.T) {
	t.Parallel()
	bucket := gcstest.ServeGCS(t, "example-bucket")
	bucket.SetObject("key", "text/plain", []byte("original"))
	client := storageClient(t, bucket)
	original, err := client.Objects.Get("example-bucket", "key").Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	bucket.SetObject("key", "text/plain", []byte("replacement"))
	response, err := client.Objects.Get("example-bucket", "key").Generation(original.Generation).Context(t.Context()).Download()
	if response != nil {
		_ = response.Body.Close()
	}
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound {
		t.Fatalf("replaced generation read = %v; want code 404, never replacement bytes", err)
	}
}

func captured(t *testing.T, name string) ([]byte, int) {
	t.Helper()
	path := filepath.Join("..", "..", "scripts", "testdata", "audit-check", name)
	body, err := os.ReadFile(path + ".json")
	if err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile(path + ".status")
	if err != nil {
		t.Fatal(err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(status)))
	if err != nil {
		t.Fatal(err)
	}
	return body, code
}

func TestGCSMetadataAndErrorShapesMatchPublicAPICaptures(t *testing.T) {
	t.Parallel()
	const bucketName = "cloud-samples-data"
	bucket := gcstest.ServeGCS(t, bucketName)
	client := storageClient(t, bucket)
	fixture, status := captured(t, "gcs-object")
	var sample storage.Object
	if err := json.Unmarshal(fixture, &sample); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("metadata capture status = %d", status)
	}
	// The public sample is an empty object. Its recorded checksums are independent
	// known answers for the stand's checksum computation and JSON representation.
	bucket.SetObject(sample.Name, sample.ContentType, nil)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	httpClient := &http.Client{Transport: transport}
	response, err := httpClient.Get(bucket.URL() + "/storage/v1/b/" + bucketName + "/o/" + url.PathEscape(sample.Name))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var actual storage.Object
	if err := json.Unmarshal(body, &actual); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status || actual.Kind != sample.Kind || actual.Name != sample.Name || actual.Bucket != sample.Bucket ||
		actual.Size != sample.Size || actual.Crc32c != sample.Crc32c || actual.Md5Hash != sample.Md5Hash || actual.ContentType != sample.ContentType {
		t.Fatalf("stand metadata = %+v; public capture = %+v", actual, sample)
	}

	_, missing := client.Objects.Get(bucketName, "audit-check-absent-fixture-7123").Context(t.Context()).Do()
	compareErrorCapture(t, missing, "gcs-missing")
	_, collision := client.Objects.Insert(bucketName, uploadObject(sample.Name, nil)).
		Media(bytes.NewReader(nil), googleapi.ChunkSize(0)).IfGenerationMatch(0).Context(t.Context()).Do()
	compareErrorCapture(t, collision, "gcs-precondition")
}

func compareErrorCapture(t *testing.T, err error, name string) {
	t.Helper()
	fixture, status := captured(t, name)
	// Let the real SDK decode the captured envelope too. No error message is used
	// for classification: only the numeric code and structured reason/domain.
	capturedErr := googleapi.CheckResponseWithBody(&http.Response{StatusCode: status}, fixture)
	var actual, expected *googleapi.Error
	if !errors.As(err, &actual) || !errors.As(capturedErr, &expected) {
		t.Fatalf("error types: stand=%v, capture=%v", err, capturedErr)
	}
	if actual.Code != status || actual.Code != expected.Code || len(actual.Errors) != 1 || len(expected.Errors) != 1 ||
		actual.Errors[0].Reason != expected.Errors[0].Reason {
		t.Fatalf("stand error shape differs from %s: stand=%+v, capture=%+v", name, actual, expected)
	}
	var standEnvelope, capturedEnvelope struct {
		Error struct {
			Errors []struct{ Domain string }
		}
	}
	if err := json.Unmarshal([]byte(actual.Body), &standEnvelope); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fixture, &capturedEnvelope); err != nil {
		t.Fatal(err)
	}
	if len(standEnvelope.Error.Errors) != 1 || len(capturedEnvelope.Error.Errors) != 1 ||
		standEnvelope.Error.Errors[0].Domain != capturedEnvelope.Error.Errors[0].Domain {
		t.Fatalf("stand error domain differs from %s", name)
	}
}
