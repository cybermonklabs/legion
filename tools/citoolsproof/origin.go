package citoolsproof

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OriginRequestHeaders records presence only, never credential or header values.
type OriginRequestHeaders struct {
	Authorization      bool `json:"authorization"`
	ProxyAuthorization bool `json:"proxy_authorization"`
	Cookie             bool `json:"cookie"`
	PrivateToken       bool `json:"private_token"`
}

// OriginRecord is one JSON-lines request observation. Time is the request start
// in UTC; Path excludes the query. Route is /github/, /ghcr/, /npm/ or /url/,
// or empty for an unknown route. Row is "-" for token and unowned requests.
// Bytes counts body bytes actually written, so HEAD always records zero.
// Corrupted is true only when a changed byte was written, not merely selected.
// Only a successful GET with positive Bytes can prove a transferred payload.
type OriginRecord struct {
	Time           time.Time            `json:"time"`
	Method         string               `json:"method"`
	Path           string               `json:"path"`
	Route          string               `json:"route"`
	Row            string               `json:"row"`
	Corrupted      bool                 `json:"corrupted"`
	Status         int                  `json:"status"`
	Bytes          int64                `json:"bytes"`
	RequestHeaders OriginRequestHeaders `json:"request_headers"`
}

type originHandler struct {
	tree    *PayloadTree
	control string
	log     io.Writer
	mu      sync.Mutex
}

var originBlob = regexp.MustCompile(`^/ghcr/v2/.+/blobs/sha256:([0-9a-f]{64})$`)
var originNPM = regexp.MustCompile(`^/npm/(.+)/-/([^/]+\.tgz)$`)

// NewOrigin serves the four download seams from tree. The caller owns log and
// keeps it open until serving stops. Each request reads control again; replacing
// that file starts or ends a corruption window. Missing control means whole bytes;
// an unreadable control refuses the request.
func NewOrigin(tree *PayloadTree, control string, log io.Writer) http.Handler {
	return &originHandler{tree: tree, control: control, log: log}
}

func (origin *originHandler) resolve(requestPath string) (PayloadRow, string, bool) {
	for _, prefix := range []string{"/github/", "/url/"} {
		if !strings.HasPrefix(requestPath, prefix) {
			continue
		}
		name := payloadName(requestPath)
		for _, row := range origin.tree.Rows {
			for _, side := range []struct{ source, address string }{{row.PrimarySource, row.Primary}, {row.SecondSource, row.SecondURL}} {
				route, _ := payloadRoute(side.source)
				if route == prefix && name != "" && name == payloadName(side.address) {
					return row, name, true
				}
			}
			if prefix == "/github/" && name != "" && name == payloadName(row.MirrorFrom) {
				return row, name, true
			}
		}
		return PayloadRow{}, "", false
	}
	if blob := originBlob.FindStringSubmatch(requestPath); blob != nil {
		for _, row := range origin.tree.Rows {
			if row.Digest == blob[1] {
				return row, "sha256:" + blob[1], true
			}
		}
	}
	if npm := originNPM.FindStringSubmatch(requestPath); npm != nil {
		for _, row := range origin.tree.Rows {
			if row.NPMPackage == npm[1] && npm[2] == filepath.Base(row.NPMPackage)+"-"+row.Version+".tgz" {
				return row, npm[2], true
			}
		}
	}
	return PayloadRow{}, "", false
}

func (origin *originHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	record := OriginRecord{Time: time.Now().UTC(), Method: request.Method, Path: request.URL.EscapedPath(), Row: "-", RequestHeaders: OriginRequestHeaders{
		Authorization: request.Header.Get("Authorization") != "", ProxyAuthorization: request.Header.Get("Proxy-Authorization") != "", Cookie: request.Header.Get("Cookie") != "", PrivateToken: request.Header.Get("Private-Token") != "",
	}}
	for _, route := range []string{"/github/", "/ghcr/", "/npm/", "/url/"} {
		if strings.HasPrefix(request.URL.Path, route) {
			record.Route = route
			break
		}
	}
	defer func() {
		origin.mu.Lock()
		defer origin.mu.Unlock()
		if err := json.NewEncoder(origin.log).Encode(record); err != nil {
			fmt.Fprintf(os.Stderr, "origin request log: %v\n", err)
		}
	}()
	answer := func(status int, body string) {
		record.Status = status
		writer.Header().Set("Content-Type", "application/octet-stream")
		writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
		writer.WriteHeader(status)
		if request.Method != http.MethodHead {
			count, _ := io.WriteString(writer, body)
			record.Bytes = int64(count)
		}
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		answer(http.StatusMethodNotAllowed, "method not served\n")
		return
	}
	if request.Method == http.MethodGet && request.URL.Path == "/ghcr/token" {
		answer(http.StatusOK, "{\"token\":\"proof\"}\n")
		return
	}
	row, name, ok := origin.resolve(request.URL.Path)
	if !ok {
		answer(http.StatusNotFound, "no row is served at this path\n")
		return
	}
	record.Row = row.Name
	file, err := os.Open(filepath.Join(origin.tree.Directory, name))
	if err != nil {
		answer(http.StatusNotFound, "no payload was staged for this row\n")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		answer(http.StatusNotFound, "no regular payload was staged for this row\n")
		return
	}
	flip := int64(-1)
	if request.Method == http.MethodGet {
		rows, err := os.ReadFile(origin.control)
		if err != nil && !os.IsNotExist(err) {
			answer(http.StatusInternalServerError, "cannot read corruption control\n")
			return
		}
		for _, selected := range strings.Fields(string(rows)) {
			if selected == row.Name {
				flip = originCorruptedOffset(file, info.Size(), name, row.SecondMember)
				break
			}
		}
	}
	record.Status = http.StatusOK
	writer.Header().Set("Content-Type", "application/octet-stream")
	writer.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	writer.WriteHeader(http.StatusOK)
	if request.Method == http.MethodHead {
		return
	}
	var buffer [64 * 1024]byte
	for record.Bytes < info.Size() {
		count, readErr := file.Read(buffer[:])
		if count > 0 {
			start := record.Bytes
			changed := flip >= start && flip < start+int64(count)
			if changed {
				buffer[flip-start] ^= 1
			}
			written, writeErr := writer.Write(buffer[:count])
			record.Bytes += int64(written)
			if changed && flip < start+int64(written) {
				record.Corrupted = true
			}
			if writeErr != nil || written != count {
				return
			}
		}
		if readErr != nil {
			return
		}
	}
}

func originCorruptedOffset(file *os.File, size int64, name, member string) int64 {
	if size == 0 {
		return -1
	}
	if strings.HasSuffix(name, ".whl") || strings.HasSuffix(name, ".zip") {
		if archive, err := zip.NewReader(file, size); err == nil {
			for _, entry := range archive.File {
				if entry.Name != member || entry.CompressedSize64 == 0 {
					continue
				}
				if offset, err := entry.DataOffset(); err == nil {
					return offset + int64(entry.CompressedSize64) - 1
				}
			}
		}
	}
	return size - 1
}

// OriginReady is the sole stdout record of cmd/origin, emitted after Listen.
// Each URL is the corresponding production seam base, without a trailing slash.
type OriginReady struct {
	PID    int    `json:"pid"`
	GitHub string `json:"github"`
	GHCR   string `json:"ghcr"`
	NPM    string `json:"npm"`
	URL    string `json:"url"`
}

// NewOriginReady describes an already-bound listener's address and exact process.
func NewOriginReady(pid int, address string) OriginReady {
	base := fmt.Sprintf("http://%s", address)
	return OriginReady{PID: pid, GitHub: base + "/github", GHCR: base + "/ghcr", NPM: base + "/npm", URL: base + "/url"}
}
