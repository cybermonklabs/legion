package citoolsproof

import (
	"bytes"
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

var (
	mirrorUploads  = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/$`)
	mirrorUpload   = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/([^/]+)$`)
	mirrorBlob     = regexp.MustCompile(`^/v2/(.+)/blobs/(sha256:[0-9a-f]{64})$`)
	mirrorManifest = regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)
)

// mirrorBodyLimit bounds the upload body the origin reads to record its digest; the copier's
// layers are a few megabytes.
const mirrorBodyLimit = 64 << 20

// The registry faults a case asks for by writing flags/<name>, each a regFault of the front. A
// case writes at most one of these, and either Location form beside it.
var mirrorFaults = []struct {
	mirrorFlag  string
	mirrorFault regFault
}{
	{"blob-head-404", regFault{regMethod: http.MethodHead, regPath: "/blobs/sha256:", regStatus: http.StatusNotFound}},
	{"upload-500", regFault{regMethod: http.MethodPost, regPath: "/blobs/uploads/", regStatus: http.StatusInternalServerError}},
	{"manifest-put-500", regFault{regMethod: http.MethodPut, regPath: "/manifests/", regStatus: http.StatusInternalServerError}},
	{"location-unusable", regFault{regMethod: http.MethodPost, regPath: "/blobs/uploads/", regBadLocation: true}},
}

type mirrorOrigin struct {
	mirrorState string
	mirrorPull  string
	mirrorPush  string
	mirrorBasic string
	mirrorFront *regFront
	mirrorMu    sync.Mutex
}

// NewMirrorOrigin serves the copier harness's origin in front of the Distribution registry at
// backend, which owns every blob, upload and manifest. What Distribution cannot be is added
// here: the registry's token service and Bearer challenges with the harness's three dummy
// credentials, the release host under /github from state/assets, a store a blob HEAD redirects
// to, the faults and Location forms state/flags asks for, and state/requests.log, one line per
// request naming the credential class it carried, never a credential's value. Each request
// rereads those files. With no backend, every registry request is answered 404.
func NewMirrorOrigin(state, backend, pull, push, basic string) http.Handler {
	origin := &mirrorOrigin{mirrorState: state, mirrorPull: pull, mirrorPush: push, mirrorBasic: basic}
	if backend != "" {
		origin.mirrorFront = regNewFront(backend, "", "")
	}
	return origin
}

func (origin *mirrorOrigin) mirrorFlag(name string) bool {
	_, err := os.Stat(filepath.Join(origin.mirrorState, "flags", name))
	return err == nil
}

func (origin *mirrorOrigin) mirrorFault() regFault {
	var fault regFault
	for _, each := range mirrorFaults {
		if origin.mirrorFlag(each.mirrorFlag) {
			fault = each.mirrorFault
			break
		}
	}
	fault.regWholeLocation = origin.mirrorFlag("absolute-location")
	fault.regBareLocation = origin.mirrorFlag("no-query-location")
	return fault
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

// mirrorReceipt is what a line records of an answer that carries bytes: its status and, for a
// 200 whose whole body the client was sent, the SHA-256 of the bytes served.
func mirrorReceipt(status int, served string) string {
	if served == "" {
		return strconv.Itoa(status)
	}
	return fmt.Sprintf("%d sha256:%s", status, served)
}

func (origin *mirrorOrigin) mirrorAdmitted(writer http.ResponseWriter, request *http.Request, carried, kind, what, repository string, write bool) bool {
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

// mirrorRelay hands one request to the front, with the faults the flags ask for, and answers the
// front's record of it. It is false where the relay to Distribution failed: the front met an
// error, or made no one record of the request, as it makes none of a relay it could not finish.
func (origin *mirrorOrigin) mirrorRelay(writer http.ResponseWriter, request *http.Request, body []byte) (regRequest, bool) {
	if origin.mirrorFront == nil {
		mirrorAnswer(writer, request, http.StatusNotFound, []byte("no registry behind this origin\n"))
		return regRequest{}, false
	}
	origin.mirrorFront.regSetPhase("", origin.mirrorFault())
	if body != nil {
		request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	}
	mark := origin.mirrorFront.regMarkNow()
	origin.mirrorFront.ServeHTTP(writer, request)
	record, err := origin.mirrorFront.regOne(mark)
	return record, err == nil
}

func mirrorQueryValue(query url.Values, name string) string {
	for _, value := range query[name] {
		if value != "" {
			return value
		}
	}
	return ""
}

func (origin *mirrorOrigin) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	// A request's relay and log entry form one observation for the harness.
	origin.mirrorMu.Lock()
	defer origin.mirrorMu.Unlock()
	path, _, _ := strings.Cut(request.RequestURI, "?")
	carried := origin.mirrorCarried(request)
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		origin.mirrorRead(writer, request, path, carried)
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, mirrorBodyLimit))
		if err != nil {
			mirrorAnswer(writer, request, http.StatusBadRequest, nil)
			return
		}
		origin.mirrorWrite(writer, request, path, carried, body)
	default:
		mirrorAnswer(writer, request, http.StatusNotImplemented, nil)
	}
}

func (origin *mirrorOrigin) mirrorRead(writer http.ResponseWriter, request *http.Request, path, carried string) {
	head := request.Method == http.MethodHead
	if head && origin.mirrorFlag("store") {
		origin.mirrorRelayed(fmt.Sprintf("HEAD store %s %s", path, carried), writer, request, nil)
		return
	}
	if path == "/token" {
		scope := mirrorQueryValue(request.URL.Query(), "scope")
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
		body, err := os.ReadFile(filepath.Join(origin.mirrorState, "assets", rest))
		if err != nil {
			origin.mirrorRecord(fmt.Sprintf("%s asset /%s %s %s", request.Method, rest, carried, mirrorReceipt(http.StatusNotFound, "")))
			mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such asset\n"))
			return
		}
		served := ""
		if !head {
			served = regSHA(body)
		}
		origin.mirrorRecord(fmt.Sprintf("%s asset /%s %s %s", request.Method, rest, carried, mirrorReceipt(http.StatusOK, served)))
		mirrorAnswer(writer, request, http.StatusOK, body)
		return
	}
	kind, match := "blob", mirrorBlob.FindStringSubmatch(path)
	if match == nil {
		kind, match = "manifest", mirrorManifest.FindStringSubmatch(path)
	}
	if match == nil {
		origin.mirrorRecord(fmt.Sprintf("%s %s %s", request.Method, path, carried))
		mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such path\n"))
		return
	}
	what := match[2]
	if !origin.mirrorAdmitted(writer, request, carried, kind, what, match[1], false) {
		return
	}
	line := fmt.Sprintf("%s %s %s %s", request.Method, kind, what, carried)
	if kind == "blob" && head {
		if redirect, err := os.ReadFile(filepath.Join(origin.mirrorState, "flags", "blob-head-redirect")); err == nil {
			origin.mirrorRecord(line)
			writer.Header().Set("Location", strings.TrimSpace(string(redirect)))
			mirrorAnswer(writer, request, http.StatusFound, nil)
			return
		}
	}
	record, relayed := origin.mirrorRelay(writer, request, nil)
	switch {
	case !relayed:
		line += " relay-failed"
	case !head:
		line += " " + mirrorReceipt(record.Status, record.Served)
	}
	origin.mirrorRecord(line)
}

func (origin *mirrorOrigin) mirrorWrite(writer http.ResponseWriter, request *http.Request, path, carried string, body []byte) {
	if match := mirrorUploads.FindStringSubmatch(path); match != nil && request.Method == http.MethodPost {
		if origin.mirrorAdmitted(writer, request, carried, "upload", "-", match[1], true) {
			origin.mirrorRelayed("POST upload "+carried, writer, request, body)
		}
		return
	}
	if match := mirrorUpload.FindStringSubmatch(path); match != nil && request.Method != http.MethodPost {
		if !origin.mirrorAdmitted(writer, request, carried, "blob", "-", match[1], true) {
			return
		}
		digest := mirrorDigest(body)
		record, relayed := origin.mirrorRelay(writer, request, body)
		if !relayed {
			origin.mirrorRecord(fmt.Sprintf("%s blob %s %s relay-failed", request.Method, digest, carried))
			return
		}
		line := fmt.Sprintf("%s blob %s %s state=%s", request.Method, digest, carried, record.UploadState)
		if claimed := mirrorQueryValue(request.URL.Query(), "digest"); request.Method == http.MethodPut && claimed != digest {
			line += " claimed " + claimed
		}
		origin.mirrorRecord(line)
		return
	}
	if match := mirrorManifest.FindStringSubmatch(path); match != nil && request.Method == http.MethodPut {
		if origin.mirrorAdmitted(writer, request, carried, "manifest", match[2], match[1], true) {
			origin.mirrorRelayed(fmt.Sprintf("PUT manifest %s %s", match[2], carried), writer, request, body)
		}
		return
	}
	origin.mirrorRecord(fmt.Sprintf("%s %s %s", request.Method, path, carried))
	mirrorAnswer(writer, request, http.StatusNotFound, []byte("no such path\n"))
}

// mirrorRelayed relays one request whose line records no status, marking a relay that failed.
func (origin *mirrorOrigin) mirrorRelayed(line string, writer http.ResponseWriter, request *http.Request, body []byte) {
	if _, relayed := origin.mirrorRelay(writer, request, body); !relayed {
		line += " relay-failed"
	}
	origin.mirrorRecord(line)
}

func mirrorDigest(body []byte) string {
	return "sha256:" + regSHA(body)
}
