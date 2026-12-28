package filestest

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/api/option"
)

type GCS struct {
	mu             sync.Mutex
	url            string
	bucket         string
	objects        map[string]memoryObject
	requests       []string
	authorization  []string
	failNext       int
	failNextUpload int
	granted        map[string]bool
	racer          *memoryObject
}

func ServeGCS(t testing.TB, bucket string) *GCS {
	t.Helper()
	fake := &GCS{bucket: bucket, objects: map[string]memoryObject{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	fake.url = server.URL
	return fake
}

func (f *GCS) Endpoint() string {
	return f.url + "/storage/v1/"
}

func (f *GCS) ClientOptions() []option.ClientOption {
	return []option.ClientOption{option.WithEndpoint(f.Endpoint()), option.WithoutAuthentication()}
}

func (f *GCS) Grant(permissions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = map[string]bool{}
	for _, permission := range permissions {
		f.granted[permission] = true
	}
}

func (f *GCS) FailNext(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = status
}

func (f *GCS) FailNextUpload(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextUpload = status
}

func (f *GCS) Object(key string) (mime string, body []byte, held bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	object, held := f.objects[key]
	return object.mime, object.body, held
}

func (f *GCS) SetObject(key, mime string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = memoryObject{mime: mime, body: body}
}

func (f *GCS) RaceNextUpload(mime string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.racer = &memoryObject{mime: mime, body: body}
}

func (f *GCS) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *GCS) Authorizations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.authorization...)
}

func (f *GCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.authorization = append(f.authorization, r.Header.Get("Authorization"))
	query := r.URL.Query()
	media := query.Get("alt") == "media"
	if status := f.failNext; status != 0 {
		f.failNext = 0
		writeGCSError(w, media, status, "backendError", http.StatusText(status))
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/"):
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/")
		if bucket != f.bucket {
			writeGCSError(w, media, http.StatusNotFound, "notFound", "The specified bucket does not exist.")
			return
		}
		if !f.allowed("storage.objects.get") {
			writeGCSError(w, media, http.StatusForbidden, "forbidden", "caller does not have storage.objects.get access to the Google Cloud Storage object. Permission 'storage.objects.get' denied on resource (or it may not exist).")
			return
		}
		object, held := f.objects[key]
		if !held {
			writeGCSError(w, media, http.StatusNotFound, "notFound", "No such object: "+bucket+"/"+key)
			return
		}
		if media {
			w.Header().Set("Content-Type", object.mime)
			w.Header().Set("Content-Length", strconv.Itoa(len(object.body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(object.body)
			return
		}
		writeGCSObject(w, bucket, key, object)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/"):
		bucket, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/upload/storage/v1/b/"), "/o")
		if status := f.failNextUpload; status != 0 {
			f.failNextUpload = 0
			writeGCSError(w, false, status, "backendError", http.StatusText(status))
			return
		}
		if bucket != f.bucket {
			writeGCSError(w, false, http.StatusNotFound, "notFound", "The specified bucket does not exist.")
			return
		}
		if !f.allowed("storage.objects.create") {
			writeGCSError(w, false, http.StatusForbidden, "forbidden", "caller does not have storage.objects.create access to the Google Cloud Storage object. Permission 'storage.objects.create' denied on resource (or it may not exist).")
			return
		}
		if query.Get("uploadType") != "multipart" {
			writeGCSError(w, false, http.StatusBadRequest, "invalid", "this bucket takes only one-request multipart uploads, whose metadata hashes GCS checks; got uploadType="+query.Get("uploadType"))
			return
		}
		if query.Get("ifGenerationMatch") != "0" {
			writeGCSError(w, false, http.StatusBadRequest, "invalid", "an upload must carry ifGenerationMatch=0, so it never overwrites an object")
			return
		}
		metadata, body, err := readMultipartUpload(r)
		if err != nil {
			writeGCSError(w, false, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		if err := checkUploadHashes(metadata, body); err != nil {
			writeGCSError(w, false, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		if f.racer != nil {
			f.objects[metadata.Name] = *f.racer
			f.racer = nil
		}
		if _, held := f.objects[metadata.Name]; held {
			writeGCSError(w, false, http.StatusPreconditionFailed, "conditionNotMet", "At least one of the pre-conditions you specified did not hold.")
			return
		}
		f.objects[metadata.Name] = memoryObject{mime: metadata.ContentType, body: body}
		writeGCSObject(w, bucket, metadata.Name, f.objects[metadata.Name])
	default:
		writeGCSError(w, false, http.StatusMethodNotAllowed, "invalid", r.Method+" "+r.URL.Path)
	}
}

func (f *GCS) allowed(permission string) bool {
	return f.granted == nil || f.granted[permission]
}

type uploadMetadata struct {
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Crc32c      string `json:"crc32c"`
	Md5Hash     string `json:"md5Hash"`
}

func readMultipartUpload(r *http.Request) (uploadMetadata, []byte, error) {
	var metadata uploadMetadata
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" {
		return metadata, nil, fmt.Errorf("an upload's content type must be multipart/related, got %q", r.Header.Get("Content-Type"))
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	first, err := reader.NextPart()
	if err != nil {
		return metadata, nil, fmt.Errorf("read the metadata part: %w", err)
	}
	if err := json.NewDecoder(first).Decode(&metadata); err != nil {
		return metadata, nil, fmt.Errorf("decode the metadata part: %w", err)
	}
	second, err := reader.NextPart()
	if err != nil {
		return metadata, nil, fmt.Errorf("read the media part: %w", err)
	}
	body, err := io.ReadAll(second)
	if err != nil {
		return metadata, nil, fmt.Errorf("read the media part: %w", err)
	}
	if metadata.Name == "" {
		return metadata, nil, fmt.Errorf("the metadata names no object")
	}
	return metadata, body, nil
}

func checkUploadHashes(metadata uploadMetadata, body []byte) error {
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	if want := base64.StdEncoding.EncodeToString(crc); metadata.Crc32c != want {
		return fmt.Errorf("Provided CRC32C %q doesn't match calculated CRC32C %q.", metadata.Crc32c, want)
	}
	sum := md5.Sum(body)
	if want := base64.StdEncoding.EncodeToString(sum[:]); metadata.Md5Hash != want {
		return fmt.Errorf("Provided MD5 hash %q doesn't match calculated MD5 hash %q.", metadata.Md5Hash, want)
	}
	return nil
}

func writeGCSObject(w http.ResponseWriter, bucket, key string, object memoryObject) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"kind":        "storage#object",
		"name":        key,
		"bucket":      bucket,
		"generation":  "1",
		"contentType": object.mime,
		"size":        strconv.Itoa(len(object.body)),
	})
}

func writeGCSError(w http.ResponseWriter, media bool, status int, reason, message string) {
	if media {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, message)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code":    status,
		"message": message,
		"errors":  []map[string]string{{"message": message, "domain": "global", "reason": reason}},
	}})
}
