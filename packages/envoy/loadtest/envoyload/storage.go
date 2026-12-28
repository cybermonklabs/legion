package envoyload

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MetadataTokenURL is where a pod or a VM reads the access token of its service account.
const MetadataTokenURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"

// The Cloud Storage JSON API: object reads and lists go to DefaultStorageBaseURL, uploads to
// DefaultStorageUploadBaseURL.
const (
	DefaultStorageBaseURL       = "https://storage.googleapis.com/storage/v1"
	DefaultStorageUploadBaseURL = "https://storage.googleapis.com/upload/storage/v1"
)

const (
	maxErrorMessage = 512
	maxErrorAnswer  = 1 << 20
)

const storageRequestLimit = 2 * time.Minute

// ErrPreconditionFailed is the 412 answer: an insert found the object already written.
var ErrPreconditionFailed = errors.New("storage: precondition failed")

// ErrNotFound is the 404 answer: no object, or no object of that generation.
var ErrNotFound = errors.New("storage: not found")

// TokenSource gives the OAuth access token of one storage request.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// MetadataTokenSource reads a fresh token from the metadata server at each call, so no token
// outlives the request it signs. URL is MetadataTokenURL where empty; HTTPClient is
// http.DefaultClient where nil.
type MetadataTokenSource struct {
	URL        string
	HTTPClient *http.Client
}

// Token reads the service account's access token.
func (m MetadataTokenSource) Token(ctx context.Context) (string, error) {
	tokenURL := m.URL
	if tokenURL == "" {
		tokenURL = MetadataTokenURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", fmt.Errorf("metadata token: %w", err)
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := httpClientOr(m.HTTPClient).Do(req)
	if err != nil {
		return "", fmt.Errorf("metadata token: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("metadata token: reading the answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("metadata token: HTTP %d: %s", resp.StatusCode, clipMessage(data))
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return "", fmt.Errorf("metadata token: %w", err)
	}
	if answer.AccessToken == "" {
		return "", errors.New("metadata token: the answer has no access_token")
	}
	return answer.AccessToken, nil
}

// StorageObject is the part of a Cloud Storage object resource the harness reads.
type StorageObject struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Bucket         string    `json:"bucket"`
	Generation     int64     `json:"generation,string"`
	Metageneration int64     `json:"metageneration,string"`
	ContentType    string    `json:"contentType"`
	Size           uint64    `json:"size,string"`
	MD5Hash        string    `json:"md5Hash"`
	CRC32C         string    `json:"crc32c"`
	TimeCreated    time.Time `json:"timeCreated"`
	Updated        time.Time `json:"updated"`
}

// StorageList is the objects of a list, every page joined. Prefixes are the names cut at the
// delimiter after the prefix.
type StorageList struct {
	Items         []StorageObject `json:"items"`
	Prefixes      []string        `json:"prefixes"`
	NextPageToken string          `json:"nextPageToken"`
}

// ObjectRef is one write-once object of an attempt, as results-v1.schema.json's object_ref:
// Object is its name relative to the attempt's folder.
type ObjectRef struct {
	Object           string `json:"object"`
	Bytes            uint64 `json:"bytes"`
	SHA256           string `json:"sha256"`
	ObjectGeneration string `json:"object_generation"`
}

// StorageAPIError is an answer outside 2xx. Status is the HTTP status; Code is the body's
// error.code, or Status where the body has none; Reasons are the body's error.errors[].reason.
type StorageAPIError struct {
	Status  int
	Code    int
	Message string
	Reasons []string
}

func (e *StorageAPIError) Error() string {
	msg := fmt.Sprintf("storage: HTTP %d", e.Status)
	if len(e.Reasons) > 0 {
		msg += " (" + strings.Join(e.Reasons, ", ") + ")"
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// Is makes a 412 answer ErrPreconditionFailed and a 404 answer ErrNotFound.
func (e *StorageAPIError) Is(target error) bool {
	switch target {
	case ErrPreconditionFailed:
		return e.Status == http.StatusPreconditionFailed
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	}
	return false
}

// ParseStorageObject reads an object resource. It refuses one without a name, a bucket or a
// generation, as an error body is.
func ParseStorageObject(data []byte) (StorageObject, error) {
	var obj StorageObject
	if err := json.Unmarshal(data, &obj); err != nil {
		return StorageObject{}, fmt.Errorf("storage object: %w", err)
	}
	if err := obj.validate(); err != nil {
		return StorageObject{}, err
	}
	return obj, nil
}

func (o StorageObject) validate() error {
	switch {
	case o.Name == "":
		return errors.New("storage object: no name")
	case o.Bucket == "":
		return fmt.Errorf("storage object %q: no bucket", o.Name)
	case o.Generation <= 0:
		return fmt.Errorf("storage object %q: no generation", o.Name)
	}
	return nil
}

// ParseStorageList reads one page of a list.
func ParseStorageList(data []byte) (StorageList, error) {
	var list StorageList
	if err := json.Unmarshal(data, &list); err != nil {
		return StorageList{}, fmt.Errorf("storage list: %w", err)
	}
	for _, obj := range list.Items {
		if err := obj.validate(); err != nil {
			return StorageList{}, fmt.Errorf("storage list: %w", err)
		}
	}
	return list, nil
}

// ParseStorageError reads an answer outside 2xx. A body that is not a storage error is kept,
// clipped, as the message.
func ParseStorageError(status int, data []byte) *StorageAPIError {
	apiErr := &StorageAPIError{Status: status, Code: status}
	var body struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &body) != nil || (body.Error.Code == 0 && body.Error.Message == "") {
		apiErr.Message = clipMessage(data)
		return apiErr
	}
	if body.Error.Code != 0 {
		apiErr.Code = body.Error.Code
	}
	apiErr.Message = body.Error.Message
	for _, e := range body.Error.Errors {
		if e.Reason != "" {
			apiErr.Reasons = append(apiErr.Reasons, e.Reason)
		}
	}
	return apiErr
}

// StorageClient calls the Cloud Storage JSON API. BaseURL is DefaultStorageBaseURL and
// UploadBaseURL DefaultStorageUploadBaseURL where empty; HTTPClient is http.DefaultClient where
// nil; a nil Tokens sends no Authorization header.
type StorageClient struct {
	BaseURL       string
	UploadBaseURL string
	HTTPClient    *http.Client
	Tokens        TokenSource
}

// InsertOnce writes an object only where none of that name exists (ifGenerationMatch=0): a
// second write is ErrPreconditionFailed. It checks the stored size and MD5 against data.
func (c *StorageClient) InsertOnce(ctx context.Context, bucket, object, contentType string, data []byte) (StorageObject, error) {
	q := url.Values{"uploadType": {"media"}, "name": {object}, "ifGenerationMatch": {"0"}}
	target := orDefault(c.UploadBaseURL, DefaultStorageUploadBaseURL) + "/b/" + url.PathEscape(bucket) + "/o?" + q.Encode()
	answer, err := c.do(ctx, http.MethodPost, target, contentType, bytes.NewReader(data))
	if err != nil {
		return StorageObject{}, fmt.Errorf("storage insert %s/%s: %w", bucket, object, err)
	}
	obj, err := ParseStorageObject(answer)
	if err != nil {
		return StorageObject{}, fmt.Errorf("storage insert %s/%s: %w", bucket, object, err)
	}
	if err := checkStoredContent(obj, data); err != nil {
		return StorageObject{}, fmt.Errorf("storage insert %s/%s: %w", bucket, object, err)
	}
	return obj, nil
}

// GetMeta reads an object's resource at a generation, or its live generation where generation
// is 0.
func (c *StorageClient) GetMeta(ctx context.Context, bucket, object string, generation int64) (StorageObject, error) {
	q, err := generationQuery(generation)
	if err != nil {
		return StorageObject{}, fmt.Errorf("storage get %s/%s: %w", bucket, object, err)
	}
	answer, err := c.do(ctx, http.MethodGet, c.objectURL(bucket, object, q), "", nil)
	if err != nil {
		return StorageObject{}, fmt.Errorf("storage get %s/%s: %w", bucket, object, err)
	}
	obj, err := ParseStorageObject(answer)
	if err != nil {
		return StorageObject{}, fmt.Errorf("storage get %s/%s: %w", bucket, object, err)
	}
	return obj, nil
}

// GetBytes reads an object's resource as GetMeta does, then its bytes at the resource's
// generation, never more than the resource's size, and checks them against that size and its MD5.
func (c *StorageClient) GetBytes(ctx context.Context, bucket, object string, generation int64) ([]byte, StorageObject, error) {
	return c.GetBytesUpTo(ctx, bucket, object, generation, math.MaxInt64-1)
}

// GetBytesUpTo is GetBytes for an object of at most limit bytes: it refuses a larger one by its
// resource, before it reads a byte of it.
func (c *StorageClient) GetBytesUpTo(ctx context.Context, bucket, object string, generation int64, limit uint64) ([]byte, StorageObject, error) {
	obj, err := c.GetMeta(ctx, bucket, object, generation)
	if err != nil {
		return nil, StorageObject{}, err
	}
	if obj.Size > limit {
		return nil, StorageObject{}, fmt.Errorf("storage read %s/%s: the object has %d bytes, more than the %d it may have", bucket, object, obj.Size, limit)
	}
	q, err := generationQuery(obj.Generation)
	if err != nil {
		return nil, StorageObject{}, fmt.Errorf("storage read %s/%s: %w", bucket, object, err)
	}
	q.Set("alt", "media")
	data, err := c.doUpTo(ctx, http.MethodGet, c.objectURL(bucket, object, q), "", nil, int64(obj.Size)+1)
	if err != nil {
		return nil, StorageObject{}, fmt.Errorf("storage read %s/%s: %w", bucket, object, err)
	}
	if err := checkStoredContent(obj, data); err != nil {
		return nil, StorageObject{}, fmt.Errorf("storage read %s/%s: %w", bucket, object, err)
	}
	return data, obj, nil
}

// List reads every page of the objects under prefix; a non-empty delimiter returns the names
// cut at it as Prefixes.
func (c *StorageClient) List(ctx context.Context, bucket, prefix, delimiter string) (StorageList, error) {
	var all StorageList
	pageToken := ""
	for {
		q := url.Values{}
		if prefix != "" {
			q.Set("prefix", prefix)
		}
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		target := orDefault(c.BaseURL, DefaultStorageBaseURL) + "/b/" + url.PathEscape(bucket) + "/o" + encodeQuery(q)
		answer, err := c.do(ctx, http.MethodGet, target, "", nil)
		if err != nil {
			return StorageList{}, fmt.Errorf("storage list %s/%s: %w", bucket, prefix, err)
		}
		page, err := ParseStorageList(answer)
		if err != nil {
			return StorageList{}, fmt.Errorf("storage list %s/%s: %w", bucket, prefix, err)
		}
		all.Items = append(all.Items, page.Items...)
		all.Prefixes = append(all.Prefixes, page.Prefixes...)
		if page.NextPageToken == "" {
			return all, nil
		}
		pageToken = page.NextPageToken
	}
}

func (c *StorageClient) objectURL(bucket, object string, q url.Values) string {
	return orDefault(c.BaseURL, DefaultStorageBaseURL) + "/b/" + url.PathEscape(bucket) + "/o/" + url.PathEscape(object) + encodeQuery(q)
}

func (c *StorageClient) do(ctx context.Context, method, target, contentType string, body io.Reader) ([]byte, error) {
	return c.doUpTo(ctx, method, target, contentType, body, math.MaxInt64)
}

func (c *StorageClient) doUpTo(ctx context.Context, method, target, contentType string, body io.Reader, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, storageRequestLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Tokens != nil {
		token, err := c.Tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpClientOr(c.HTTPClient).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	refused := resp.StatusCode < 200 || resp.StatusCode > 299
	if refused {
		limit = maxErrorAnswer
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("reading the answer: %w", err)
	}
	if refused {
		return nil, ParseStorageError(resp.StatusCode, data)
	}
	return data, nil
}

func checkStoredContent(obj StorageObject, data []byte) error {
	if obj.Size != uint64(len(data)) {
		return fmt.Errorf("the object has %d bytes, not the %d sent or read", obj.Size, len(data))
	}
	if obj.MD5Hash == "" {
		return nil
	}
	sum := md5.Sum(data)
	if got := base64.StdEncoding.EncodeToString(sum[:]); got != obj.MD5Hash {
		return fmt.Errorf("the object's MD5 is %s, not the %s of the bytes sent or read", obj.MD5Hash, got)
	}
	return nil
}

func generationQuery(generation int64) (url.Values, error) {
	q := url.Values{}
	switch {
	case generation < 0:
		return nil, fmt.Errorf("generation %d is negative", generation)
	case generation > 0:
		q.Set("generation", strconv.FormatInt(generation, 10))
	}
	return q, nil
}

func encodeQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func httpClientOr(client *http.Client) *http.Client {
	if client == nil {
		return http.DefaultClient
	}
	return client
}

func clipMessage(data []byte) string {
	msg := strings.TrimSpace(string(data))
	if len(msg) > maxErrorMessage {
		msg = strings.ToValidUTF8(msg[:maxErrorMessage], "") + "..."
	}
	return msg
}
