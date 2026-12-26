package files

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"
	htransport "google.golang.org/api/transport/http"
)

type GCS struct {
	bucket *storage.BucketHandle
}

var _ Store = (*GCS)(nil)

var healthProbeSHA = strings.Repeat("0", 64)

func NewGCS(ctx context.Context, bucket string, opts ...option.ClientOption) (*GCS, error) {
	if err := CheckGCSBucket(bucket); err != nil {
		return nil, err
	}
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
	client, err := storage.NewClient(ctx, option.WithHTTPClient(hc), option.WithEndpoint(endpoint),
		option.WithoutAuthentication(), storage.WithJSONReads(), storage.WithDisabledClientMetrics())
	if err != nil {
		return nil, fmt.Errorf("open the Google Cloud Storage client for the file store: %w", err)
	}
	return &GCS{bucket: client.Bucket(bucket)}, nil
}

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
	writer.ChunkSize = 0
	writer.ContentType = mediaType(mime)
	writer.SendCRC32C = true
	writer.CRC32C = crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli))
	writer.MD5 = md5Sum[:]
	_, _ = writer.Write(body)
	err := writer.Close()
	if err == nil || gcsStatus(err) == http.StatusPreconditionFailed {
		return nil
	}
	return fmt.Errorf("put file %s: %w", sha, err)
}

func (s *GCS) Get(ctx context.Context, sha string) (*Object, error) {
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(OpenTimeout, cancel)
	reader, err := s.bucket.Object(Key(sha)).NewReader(ctx, storage.WithDisableReaderChecksum())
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
	if size > MaxObjectSize {
		_ = reader.Close()
		cancel()
		return nil, fmt.Errorf("get file %s: %d bytes, limit %d", sha, size, MaxObjectSize)
	}
	return &Object{
		Body: NewVerifyingReader(&cancelOnClose{ReadCloser: reader, cancel: cancel}, sha, size),
		Size: size,
	}, nil
}

func (s *GCS) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, HealthTimeout)
	defer cancel()
	_, err := s.bucket.Object(Key(healthProbeSHA)).Attrs(ctx)
	if err == nil || isGCSNotFound(err) {
		return nil
	}
	return fmt.Errorf("read an object's metadata in bucket %s: %w", s.bucket.BucketName(), gcsObjectError(err))
}

func gcsStatus(err error) int {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return 0
}

func gcsObjectError(err error) error {
	var apiErr *googleapi.Error
	if errors.Is(err, storage.ErrObjectNotExist) && errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound {
		return apiErr
	}
	return err
}

func isGCSNotFound(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound {
		return false
	}
	return !strings.Contains(apiErr.Message+" "+apiErr.Body, "bucket does not exist")
}
