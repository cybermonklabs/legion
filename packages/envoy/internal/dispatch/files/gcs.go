package files

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"
	htransport "google.golang.org/api/transport/http"
)

// GCS is a Store over one Google Cloud Storage bucket, through the JSON API. It needs exactly two
// permissions on the bucket, storage.objects.create and storage.objects.get (roles/storage.objectCreator
// and roles/storage.objectViewer cover them), and never overwrites or deletes an object: every
// write carries a create-only precondition, and no call it makes deletes.
type GCS struct {
	bucket *storage.BucketHandle
}

var _ Store = (*GCS)(nil)

// healthProbeSHA names the key Healthy reads: an object no upload writes, since no body's
// SHA-256 is 64 zeros. Its absence is the answer a healthy bucket gives.
var healthProbeSHA = strings.Repeat("0", 64)

// NewGCS stores files in bucket with Application Default Credentials: on GKE, the pod's Workload
// Identity principal; elsewhere GOOGLE_APPLICATION_CREDENTIALS or a gcloud login. Dispatch finds
// the credentials here and the client fetches a token on the first request. opts let tests point
// the HTTP client at a loopback bucket (filestest.ServeGCS); a deployment passes none.
func NewGCS(ctx context.Context, bucket string, opts ...option.ClientOption) (*GCS, error) {
	if err := CheckGCSBucket(bucket); err != nil {
		return nil, err
	}
	// Set up the authenticated transport with the JSON API's endpoints and Dispatch's scope.
	// The storage client must use that transport and endpoint, even when an emulator is set.
	transportOptions := make([]option.ClientOption, 0, len(opts)+5)
	transportOptions = append(transportOptions, option.WithScopes(storage.ScopeReadWrite))
	transportOptions = append(transportOptions, opts...)
	transportOptions = append(transportOptions,
		internaloption.WithDefaultEndpoint("https://storage.googleapis.com/storage/v1/"),
		internaloption.WithDefaultEndpointTemplate("https://storage.UNIVERSE_DOMAIN/storage/v1/"),
		internaloption.WithDefaultMTLSEndpoint("https://storage.mtls.googleapis.com/storage/v1/"),
		internaloption.EnableNewAuthLibrary(),
	)
	hc, endpoint, err := htransport.NewClient(ctx, transportOptions...)
	if err != nil {
		return nil, fmt.Errorf("open the Google Cloud Storage client for the file store: %w", err)
	}
	// JSON reads preserve the 404 body that distinguishes a missing bucket from a missing object.
	client, err := storage.NewClient(ctx, option.WithHTTPClient(hc), option.WithEndpoint(endpoint),
		option.WithoutAuthentication(), storage.WithJSONReads(), storage.WithDisabledClientMetrics())
	if err != nil {
		return nil, fmt.Errorf("open the Google Cloud Storage client for the file store: %w", err)
	}
	return &GCS{bucket: client.Bucket(bucket)}, nil
}

// Put writes body under its hash unless the bucket already holds it, within WriteTimeout. It reads
// the key's metadata first, so the bytes of a file uploaded again are not sent again; then it
// writes in one request with ifGenerationMatch=0, so a concurrent writer that stored the key in
// between makes GCS answer 412, which is the object already held, and nothing is ever
// overwritten. The write carries the body's CRC32C and MD5 in its metadata, which GCS checks
// before it stores the object. The object's content type is the media type alone, as S3's.
func (s *GCS) Put(ctx context.Context, sha, mime string, body []byte) error {
	if len(body) > MaxObjectSize {
		return fmt.Errorf("put file %s: %d bytes, limit %d", sha, len(body), MaxObjectSize)
	}
	if got := SHA256(body); got != sha {
		return fmt.Errorf("put file %s: the body hashes to %s", sha, got)
	}
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	object := s.bucket.Object(Key(sha))
	switch _, err := object.Attrs(ctx); {
	case err == nil:
		return nil
	case !isGCSNotFound(err):
		return fmt.Errorf("read file %s's metadata: %w", sha, gcsObjectError(err))
	}
	md5Sum := md5.Sum(body)
	writer := object.If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	// Zero sends the body and its metadata in one multipart request, rather than a resumable upload.
	writer.ChunkSize = 0
	writer.ContentType = mediaType(mime)
	writer.SendCRC32C = true
	writer.CRC32C = crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli))
	writer.MD5 = md5Sum[:]
	// Writes are asynchronous; Close reports the result of the upload.
	_, _ = writer.Write(body)
	err := writer.Close()
	if err == nil || gcsStatus(err) == http.StatusPreconditionFailed {
		return nil
	}
	return fmt.Errorf("put file %s: %w", sha, err)
}

// Get opens the object under sha. The request that fetches its headers is bounded by
// OpenTimeout; the body is read at the caller's pace and bounded by ctx alone, and closing it ends
// the request. The body is verified as it is read (VerifyingReader).
func (s *GCS) Get(ctx context.Context, sha string) (*Object, error) {
	return s.get(ctx, s.bucket.Object(Key(sha)), sha, MaxObjectSize)
}

// ReadWithin verifies and reads a private object within the caller's archive size bound.
func (s *GCS) ReadWithin(ctx context.Context, sha string, limit int64) ([]byte, error) {
	return s.readWithin(ctx, s.bucket.Object(Key(sha)), sha, limit)
}

var archivePrefix = regexp.MustCompile(`^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$`)

// ArchiveReader reads generation-pinned, content-addressed objects in the configured archive prefix.
func (s *GCS) ArchiveReader(prefix string) (func(context.Context, string, int64, int64) ([]byte, error), error) {
	if !archivePrefix.MatchString(prefix) {
		return nil, errors.New("archive reader requires a relative object prefix")
	}
	return func(ctx context.Context, sha string, generation, limit int64) ([]byte, error) {
		if generation <= 0 || len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
			return nil, errors.New("archive read requires a SHA-256 digest and a positive object generation")
		}
		key := prefix + "/sha256/" + sha
		return s.readWithin(ctx, s.bucket.Object(key).Generation(generation), sha, limit)
	}, nil
}

func (s *GCS) readWithin(ctx context.Context, handle *storage.ObjectHandle, sha string, limit int64) ([]byte, error) {
	object, err := s.get(ctx, handle, sha, limit)
	if err != nil {
		return nil, err
	}
	defer object.Body.Close()
	return io.ReadAll(object.Body)
}

func (s *GCS) get(ctx context.Context, handle *storage.ObjectHandle, sha string, limit int64) (*Object, error) {
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(OpenTimeout, cancel)
	// VerifyingReader checks the SHA-256 from the key; the SDK need not also check CRC32C.
	reader, err := handle.NewReader(ctx, storage.WithDisableReaderChecksum())
	timer.Stop()
	if err != nil {
		cancel()
		if isGCSNotFound(err) {
			return nil, fmt.Errorf("get file %s: %w", sha, ErrNotFound)
		}
		return nil, fmt.Errorf("get file %s: %w", sha, gcsObjectError(err))
	}
	size := reader.Attrs.Size
	if size < 0 {
		_ = reader.Close()
		cancel()
		return nil, fmt.Errorf("get file %s: no content length", sha)
	}
	if size > limit {
		_ = reader.Close()
		cancel()
		return nil, fmt.Errorf("get file %s: %d bytes, limit %d", sha, size, limit)
	}
	return &Object{
		Body: NewVerifyingReader(&cancelOnClose{ReadCloser: reader, cancel: cancel}, sha, size),
		Size: size,
	}, nil
}

// Healthy reads the metadata of a key no upload writes, within HealthTimeout, which needs only
// storage.objects.get: GCS answering that the object does not exist is a healthy bucket, while a
// bucket that does not exist, a missing grant or a credential that does not work each fail here
// rather than on the next upload alone. Reading the bucket's own metadata would need
// storage.buckets.get, which the store's grant does not carry.
func (s *GCS) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, HealthTimeout)
	defer cancel()
	_, err := s.bucket.Object(Key(healthProbeSHA)).Attrs(ctx)
	if err == nil || isGCSNotFound(err) {
		return nil
	}
	return fmt.Errorf("read an object's metadata in bucket %s: %w", s.bucket.BucketName(), gcsObjectError(err))
}

// gcsStatus is the HTTP status of a GCS error, or 0 for an error that carries none.
func gcsStatus(err error) int {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return 0
}

// The JSON client wraps all 404s in ErrObjectNotExist. Keep the original error and text when
// passing a 404 through as a store failure.
func gcsObjectError(err error) error {
	var apiErr *googleapi.Error
	if errors.Is(err, storage.ErrObjectNotExist) && errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound {
		return apiErr
	}
	return err
}

// isGCSNotFound reports whether err is GCS saying the object is absent. GCS answers a missing
// object and a missing bucket alike, 404 with the reason notFound, and tells them apart only in
// the message ("No such object: …" against "The specified bucket does not exist."), which a media
// download carries as its plain-text body; a missing bucket is a store failure, never an absent
// file, so it is not read as one. A caller without storage.objects.get gets 403 for both.
func isGCSNotFound(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound {
		return false
	}
	return !strings.Contains(apiErr.Message+" "+apiErr.Body, "bucket does not exist")
}
