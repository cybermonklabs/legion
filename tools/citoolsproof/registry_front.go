package citoolsproof

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type regFault struct {
	regMethod      string
	regPath        string
	regStatus      int
	regTransport   string
	regBadLocation bool
	regDeleteAfter string
	// The two other upload Location forms, written from the one Distribution answered: a whole
	// URL on the front's host, and a Location with no query. Distribution keeps an upload's
	// state in the Location's `_state` query, so where the front took that query off, it puts
	// Distribution's own value back on the upload's next request.
	regWholeLocation bool
	regBareLocation  bool
}

type regRequest struct {
	Phase            string `json:"phase"`
	Source           string `json:"source"`
	Method           string `json:"method"`
	Path             string `json:"path"`
	Status           int    `json:"status"`
	Authorization    bool   `json:"authorization"`
	Digest           string `json:"digest,omitempty"`
	Media            string `json:"media,omitempty"`
	LocationAbsolute bool   `json:"location_absolute,omitempty"`
	LocationQuery    bool   `json:"location_query,omitempty"`
	// Served is the SHA-256 of the bytes a GET answered with 200: the receipt of the body a
	// client received, whatever digest the request named.
	Served string `json:"served,omitempty"`
	// UploadState says what `_state` a request to an upload carried: `issued`, the value
	// Distribution wrote into that upload's Location; `none`; or `other`.
	UploadState string `json:"upload_state,omitempty"`
}

// regUpload is the `_state` Distribution wrote into one upload's Location, and whether the
// front took it off the Location the client read.
type regUpload struct {
	regState    string
	regStripped bool
}

// regFront forwards all registry operations. Only explicit faults and the dummy
// token are answered here; assets are disposable release-host fixtures.
type regFront struct {
	regMutex     sync.Mutex
	regBackend   string
	regPackage   string
	regToken     string
	regPhase     string
	regFault     regFault
	regAssets    map[string][]byte
	regUploads   map[string]regUpload
	regRequests  []regRequest
	regErrors    []error
	regTransport *http.Transport
}

func regNewFront(backend, repository, token string) *regFront {
	return &regFront{regBackend: backend, regPackage: repository, regToken: token,
		regAssets: make(map[string][]byte), regUploads: make(map[string]regUpload),
		regTransport: &http.Transport{Proxy: nil,
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 10 * time.Second}}
}

func (front *regFront) regSetPhase(phase string, fault regFault) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regPhase, front.regFault = phase, fault
}

func (front *regFront) regAsset(path string, data []byte) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regAssets[path] = data
}

func (front *regFront) regSnapshot() ([]regRequest, error) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	if len(front.regErrors) != 0 {
		return nil, fmt.Errorf("registry front: %v", front.regErrors)
	}
	return append([]regRequest(nil), front.regRequests...), nil
}

// regLatest is the record of the last request the front answered, for a caller that hands it
// one request at a time, or the failure of a relay to the backend.
func (front *regFront) regLatest() (regRequest, error) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	if len(front.regErrors) != 0 {
		return regRequest{}, fmt.Errorf("registry front: %v", front.regErrors)
	}
	if len(front.regRequests) == 0 {
		return regRequest{}, fmt.Errorf("registry front recorded no request")
	}
	return front.regRequests[len(front.regRequests)-1], nil
}

func (front *regFront) regRecord(phase, source string, request *http.Request, status int, headers http.Header, served, uploadState string) {
	item := regRequest{Phase: phase, Source: source, Method: request.Method, Path: request.URL.Path,
		Status: status, Authorization: request.Header.Get("Authorization") != "",
		Digest: headers.Get("Docker-Content-Digest"), Media: headers.Get("Content-Type"),
		Served: served, UploadState: uploadState}
	if location, err := url.Parse(headers.Get("Location")); err == nil {
		item.LocationAbsolute, item.LocationQuery = location.IsAbs(), location.RawQuery != ""
	}
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regRequests = append(front.regRequests, item)
}

// regIsUpload reports whether path names one upload, as a Location of Distribution's does.
func regIsUpload(path string) bool {
	_, upload, found := strings.Cut(path, "/blobs/uploads/")
	return found && upload != "" && !strings.Contains(upload, "/")
}

// regUploadState classifies the `_state` a request to an upload carried, and puts back the one
// the front took off that upload's Location where the request carries none.
func (front *regFront) regUploadState(request, upstream *http.Request) string {
	front.regMutex.Lock()
	issued, known := front.regUploads[request.URL.Path]
	front.regMutex.Unlock()
	sent := request.URL.Query().Get("_state")
	if sent == "" && issued.regStripped {
		query := upstream.URL.Query()
		query.Set("_state", issued.regState)
		upstream.URL.RawQuery = query.Encode()
	}
	switch {
	case sent == "":
		return "none"
	case known && sent == issued.regState:
		return "issued"
	default:
		return "other"
	}
}

// regUploadLocation keeps the `_state` of the Location Distribution answered an upload with,
// and answers the Location in the form the fault asks for, or unchanged where it asks for none.
func (front *regFront) regUploadLocation(host, location string, fault regFault) string {
	parsed, err := url.Parse(location)
	if err != nil {
		return location
	}
	state := parsed.Query().Get("_state")
	front.regMutex.Lock()
	front.regUploads[parsed.Path] = regUpload{regState: state, regStripped: fault.regBareLocation && state != ""}
	front.regMutex.Unlock()
	if !fault.regBareLocation && (!fault.regWholeLocation || parsed.IsAbs()) {
		return location
	}
	if fault.regBareLocation {
		parsed.RawQuery = ""
	}
	if fault.regWholeLocation && !parsed.IsAbs() {
		parsed.Scheme, parsed.Host = "http", host
	}
	return parsed.String()
}

func (front *regFront) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	front.regMutex.Lock()
	phase, fault := front.regPhase, front.regFault
	asset, isAsset := front.regAssets[request.URL.Path]
	front.regMutex.Unlock()
	if request.URL.Path == "/token" && front.regBackend != "" {
		writer.Header().Set("Content-Type", "application/json")
		front.regRecord(phase, "front", request, 200, writer.Header(), "", "")
		_ = json.NewEncoder(writer).Encode(map[string]string{"token": front.regToken})
		return
	}
	if isAsset {
		status := http.StatusOK
		if asset == nil {
			status = http.StatusNotFound
		}
		served := ""
		if status == http.StatusOK && request.Method == http.MethodGet {
			served = regSHA(asset)
		}
		writer.Header().Set("Content-Length", fmt.Sprint(len(asset)))
		front.regRecord(phase, "fixture-origin", request, status, writer.Header(), served, "")
		writer.WriteHeader(status)
		if request.Method != "HEAD" {
			_, _ = writer.Write(asset)
		}
		return
	}
	if !strings.HasPrefix(request.URL.Path, "/v2/") || front.regBackend == "" {
		front.regRecord(phase, "front", request, 404, nil, "", "")
		http.NotFound(writer, request)
		return
	}
	matched := request.Method == fault.regMethod && strings.Contains(request.URL.Path, fault.regPath)
	if matched && fault.regTransport != "" {
		front.regRecord(phase, "front", request, 0, nil, "", "")
		connection, buffer, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			front.regError(err)
			return
		}
		defer connection.Close()
		if fault.regTransport == "malformed" {
			_, _ = buffer.WriteString("not an HTTP response\r\n\r\n")
			_ = buffer.Flush()
		}
		return
	}
	if matched && fault.regStatus != 0 {
		writer.Header().Set("Content-Length", "0")
		front.regRecord(phase, "front", request, fault.regStatus, writer.Header(), "", "")
		writer.WriteHeader(fault.regStatus)
		return
	}
	upstream := request.Clone(request.Context())
	backend, err := url.Parse(front.regBackend)
	if err != nil {
		front.regError(err)
		writer.WriteHeader(502)
		return
	}
	upstream.URL.Scheme, upstream.URL.Host = backend.Scheme, backend.Host
	upstream.RequestURI = ""
	uploadState := ""
	if regIsUpload(request.URL.Path) {
		uploadState = front.regUploadState(request, upstream)
	}
	// Keep the front's Host so Distribution's upload Location remains on the front.
	var manifest []byte
	if request.Method == "PUT" && fault.regDeleteAfter == request.URL.Path {
		manifest, err = io.ReadAll(upstream.Body)
		if err != nil {
			front.regError(err)
			writer.WriteHeader(502)
			return
		}
		upstream.Body = io.NopCloser(bytes.NewReader(manifest))
	}
	response, err := front.regTransport.RoundTrip(upstream)
	if err != nil {
		// A client may cancel sibling requests after one injected upload refusal.
		// Only a backend failure independent of that cancellation poisons the run.
		if request.Context().Err() == nil {
			front.regError(fmt.Errorf("backend request failed"))
		}
		writer.WriteHeader(502)
		return
	}
	defer response.Body.Close()
	if location := response.Header.Get("Location"); location != "" && response.StatusCode == 202 {
		response.Header.Set("Location", front.regUploadLocation(request.Host, location, fault))
	}
	if matched && fault.regBadLocation && response.StatusCode == 202 {
		response.Header.Set("Location", "http://[invalid")
	}
	if len(manifest) != 0 && response.StatusCode == 201 {
		var object struct {
			Layers []struct {
				Digest string `json:"digest"`
			} `json:"layers"`
		}
		if err := json.Unmarshal(manifest, &object); err != nil || len(object.Layers) != 1 {
			front.regError(fmt.Errorf("post-fill fault could not read one layer"))
		} else {
			path := "/v2/" + front.regPackage + "/blobs/" + object.Layers[0].Digest
			deletion, err := http.NewRequestWithContext(request.Context(), "DELETE", front.regBackend+path, nil)
			if err == nil {
				var deleted *http.Response
				deleted, err = front.regTransport.RoundTrip(deletion)
				if err == nil {
					_, _ = io.Copy(io.Discard, deleted.Body)
					_ = deleted.Body.Close()
					front.regRecord(phase, "owned-fault", deletion, deleted.StatusCode, deleted.Header, "", "")
					if deleted.StatusCode != 202 {
						err = fmt.Errorf("owned post-fill deletion answered %d", deleted.StatusCode)
					}
				}
			}
			if err != nil {
				front.regError(err)
			}
		}
	}
	for key, values := range response.Header {
		if strings.EqualFold(key, "Connection") || strings.EqualFold(key, "Transfer-Encoding") {
			continue
		}
		writer.Header()[key] = values
	}
	writer.WriteHeader(response.StatusCode)
	served := ""
	if request.Method != "HEAD" {
		hash := sha256.New()
		_, _ = io.Copy(writer, io.TeeReader(response.Body, hash))
		if request.Method == http.MethodGet && response.StatusCode == http.StatusOK {
			served = hex.EncodeToString(hash.Sum(nil))
		}
	}
	front.regRecord(phase, "front", request, response.StatusCode, response.Header, served, uploadState)
}

func (front *regFront) regError(err error) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regErrors = append(front.regErrors, err)
}
