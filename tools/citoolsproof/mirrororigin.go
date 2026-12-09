package citoolsproof

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const mirrorManifestType = "application/vnd.oci.image.manifest.v1+json"

var (
	mirrorUploads  = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/$`)
	mirrorUpload   = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/([^/]+)$`)
	mirrorBlob     = regexp.MustCompile(`^/v2/(.+)/blobs/(sha256:[0-9a-f]{64})$`)
	mirrorManifest = regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)
)

type mirrorOrigin struct {
	mirrorState string
	mirrorPull  string
	mirrorPush  string
	mirrorBasic string
	mirrorMu    sync.Mutex
}

// NewMirrorOrigin serves the copier's registry, token service and release assets.
// The caller prepares blobs, manifests, assets and flags below state. Each request
// rereads those files; requests.log records credential classes, never their values.
func NewMirrorOrigin(state, pull, push, basic string) http.Handler {
	return &mirrorOrigin{mirrorState: state, mirrorPull: pull, mirrorPush: push, mirrorBasic: basic}
}

func (origin *mirrorOrigin) mirrorFlag(name string) bool {
	_, err := os.Stat(filepath.Join(origin.mirrorState, "flags", name))
	return err == nil
}

func (origin *mirrorOrigin) mirrorCarried(request *http.Request) string {
	values, present := request.Header["Authorization"]
	if !present {
		return "none"
	}
	auth := ""
	if len(values) != 0 {
		auth = values[0]
	}
	switch auth {
	case "Bearer " + origin.mirrorPull:
		return "pull-token"
	case "Bearer " + origin.mirrorPush:
		return "push-token"
	case "Basic " + origin.mirrorBasic:
		return "push-credential"
	default:
		return "other"
	}
}

func (origin *mirrorOrigin) mirrorRecord(line string) {
	file, err := os.OpenFile(filepath.Join(origin.mirrorState, "requests.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	_, writeErr := fmt.Fprintln(file, line)
	closeErr := file.Close()
	if writeErr != nil {
		panic(writeErr)
	}
	if closeErr != nil {
		panic(closeErr)
	}
}

func mirrorAnswer(writer http.ResponseWriter, request *http.Request, status int, body []byte) {
	writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writer.WriteHeader(status)
	if request.Method != http.MethodHead && len(body) != 0 {
		_, _ = writer.Write(body)
	}
}

func mirrorDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

func (origin *mirrorOrigin) mirrorAdmitted(writer http.ResponseWriter, request *http.Request, kind, what, repository string, write bool) bool {
	carried := origin.mirrorCarried(request)
	if carried == "push-token" || (!write && carried == "pull-token") {
		return true
	}
	origin.mirrorRecord(fmt.Sprintf("%s %s %s %s refused", request.Method, kind, what, carried))
	actions := "pull"
	if write {
		actions = "pull,push"
	}
	writer.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token",service="ghcr.io",scope="repository:%s:%s"`, request.Host, repository, actions))
	writer.Header().Set("Content-Type", "application/json")
	mirrorAnswer(writer, request, http.StatusUnauthorized, []byte(`{"errors":[{"code":"UNAUTHORIZED"}]}`))
	return false
}

func mirrorQueryValue(query url.Values, name, fallback string) string {
	for _, value := range query[name] {
		if value != "" {
			return value
		}
	}
	return fallback
}

func (origin *mirrorOrigin) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	// A request's file changes and log entry form one observation for the harness.
	origin.mirrorMu.Lock()
	defer origin.mirrorMu.Unlock()
	path, _, _ := strings.Cut(request.RequestURI, "?")
	carried := origin.mirrorCarried(request)
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		origin.mirrorRead(writer, request, path, carried)
	case http.MethodPost, http.MethodPut:
		body, err := io.ReadAll(io.LimitReader(request.Body, max(request.ContentLength, 0)))
		if err != nil {
			mirrorAnswer(writer, request, http.StatusBadRequest, nil)
			return
		}
		if request.Method == http.MethodPost {
			origin.mirrorStartUpload(writer, request, path, carried)
		} else {
			origin.mirrorPut(writer, request, path, carried, body)
		}
	default:
		mirrorAnswer(writer, request, http.StatusNotImplemented, nil)
	}
}

func (origin *mirrorOrigin) mirrorRead(writer http.ResponseWriter, request *http.Request, path, carried string) {
	head := request.Method == http.MethodHead
	if head && origin.mirrorFlag("store") {
		origin.mirrorRecord(fmt.Sprintf("HEAD store %s %s", path, carried))
		if match := mirrorBlob.FindStringSubmatch(path); match != nil {
			if file, err := os.Stat(filepath.Join(origin.mirrorState, "blobs", match[2])); err == nil && file.Mode().IsRegular() {
				writer.Header().Set("Content-Length", strconv.FormatInt(file.Size(), 10))
				writer.WriteHeader(http.StatusOK)
				return
			}
		}
		mirrorAnswer(writer, request, http.StatusNotFound, nil)
		return
	}
	if path == "/token" {
		scope := mirrorQueryValue(request.URL.Query(), "scope", "")
		origin.mirrorRecord(fmt.Sprintf("%s token %s %s", request.Method, scope, carried))
		token := origin.mirrorPull
		if carried == "push-credential" {
			token = origin.mirrorPush
		} else if carried != "none" {
			mirrorAnswer(writer, request, http.StatusUnauthorized, []byte("no such credential\n"))
			return
		}
		body, _ := json.Marshal(map[string]string{"token": token, "access_token": token})
		writer.Header().Set("Content-Type", "application/json")
		mirrorAnswer(writer, request, http.StatusOK, body)
		return
	}
	if rest, ok := strings.CutPrefix(path, "/github/"); ok && rest != "" {
		origin.mirrorRecord(fmt.Sprintf("%s asset /%s %s", request.Method, rest, carried))
		body, err := os.ReadFile(filepath.Join(origin.mirrorState, "assets", rest))
		if err != nil {
			mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such asset\n"))
			return
		}
		mirrorAnswer(writer, request, http.StatusOK, body)
		return
	}
	kind, directory, match := "blob", "blobs", mirrorBlob.FindStringSubmatch(path)
	if match == nil {
		kind, directory, match = "manifest", "manifests", mirrorManifest.FindStringSubmatch(path)
	}
	if match != nil {
		what := match[2]
		if !origin.mirrorAdmitted(writer, request, kind, what, match[1], false) {
			return
		}
		origin.mirrorRecord(fmt.Sprintf("%s %s %s %s", request.Method, kind, what, carried))
		if kind == "blob" && head {
			if redirect, err := os.ReadFile(filepath.Join(origin.mirrorState, "flags", "blob-head-redirect")); err == nil {
				writer.Header().Set("Location", strings.TrimSpace(string(redirect)))
				mirrorAnswer(writer, request, http.StatusFound, nil)
				return
			}
		}
		body, err := os.ReadFile(filepath.Join(origin.mirrorState, directory, what))
		if (kind == "blob" && head && origin.mirrorFlag("blob-head-404")) || err != nil {
			mirrorAnswer(writer, request, http.StatusNotFound, []byte(`{"errors":[{"code":"NOT_FOUND"}]}`))
			return
		}
		writer.Header().Set("Docker-Content-Digest", mirrorDigest(body))
		media := "application/octet-stream"
		if kind == "manifest" {
			media = mirrorManifestType
		}
		writer.Header().Set("Content-Type", media)
		mirrorAnswer(writer, request, http.StatusOK, body)
		return
	}
	origin.mirrorRecord(fmt.Sprintf("%s %s %s", request.Method, path, carried))
	mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such path\n"))
}

func (origin *mirrorOrigin) mirrorStartUpload(writer http.ResponseWriter, request *http.Request, path, carried string) {
	match := mirrorUploads.FindStringSubmatch(path)
	if match == nil {
		origin.mirrorRecord(fmt.Sprintf("POST %s %s", path, carried))
		mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such path\n"))
		return
	}
	if !origin.mirrorAdmitted(writer, request, "upload", "-", match[1], true) {
		return
	}
	origin.mirrorRecord("POST upload " + carried)
	if origin.mirrorFlag("upload-500") {
		mirrorAnswer(writer, request, http.StatusInternalServerError, []byte("this registry takes no upload\n"))
		return
	}
	location := "/v2/" + match[1] + "/blobs/uploads/fixture-upload"
	if !origin.mirrorFlag("no-query-location") {
		location += "?_state=fixture-state"
	}
	if origin.mirrorFlag("absolute-location") {
		location = "http://" + request.Host + location
	}
	if origin.mirrorFlag("location-unusable") {
		location = "http://[::1:not-a-host/v2/"
	}
	writer.Header().Set("Location", location)
	writer.Header().Set("Range", "0-0")
	mirrorAnswer(writer, request, http.StatusAccepted, nil)
}

func (origin *mirrorOrigin) mirrorPut(writer http.ResponseWriter, request *http.Request, path, carried string, body []byte) {
	if match := mirrorUpload.FindStringSubmatch(path); match != nil {
		if !origin.mirrorAdmitted(writer, request, "blob", "-", match[1], true) {
			return
		}
		claimed := mirrorQueryValue(request.URL.Query(), "digest", "")
		digest := mirrorDigest(body)
		state := mirrorQueryValue(request.URL.Query(), "_state", "none")
		line := fmt.Sprintf("PUT blob %s %s state=%s", digest, carried, state)
		if claimed != digest {
			origin.mirrorRecord(line + " claimed " + claimed)
			mirrorAnswer(writer, request, http.StatusBadRequest, []byte("the digest and the bytes disagree\n"))
			return
		}
		if err := os.WriteFile(filepath.Join(origin.mirrorState, "blobs", digest), body, 0o644); err != nil {
			panic(err)
		}
		origin.mirrorRecord(line)
		writer.Header().Set("Docker-Content-Digest", digest)
		mirrorAnswer(writer, request, http.StatusCreated, nil)
		return
	}
	if match := mirrorManifest.FindStringSubmatch(path); match != nil {
		ref := match[2]
		if !origin.mirrorAdmitted(writer, request, "manifest", ref, match[1], true) {
			return
		}
		origin.mirrorRecord(fmt.Sprintf("PUT manifest %s %s", ref, carried))
		if origin.mirrorFlag("manifest-put-500") {
			mirrorAnswer(writer, request, http.StatusInternalServerError, []byte("this registry takes no manifest\n"))
			return
		}
		digest := mirrorDigest(body)
		for _, name := range []string{ref, digest} {
			if err := os.WriteFile(filepath.Join(origin.mirrorState, "manifests", name), body, 0o644); err != nil {
				panic(err)
			}
		}
		writer.Header().Set("Docker-Content-Digest", digest)
		mirrorAnswer(writer, request, http.StatusCreated, nil)
		return
	}
	origin.mirrorRecord(fmt.Sprintf("PUT %s %s", path, carried))
	mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such path\n"))
}
