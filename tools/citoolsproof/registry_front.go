package citoolsproof

import (
	"bytes"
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
	regRequests  []regRequest
	regErrors    []error
	regTransport *http.Transport
}

func regNewFront(backend, repository, token string) *regFront {
	return &regFront{regBackend: backend, regPackage: repository, regToken: token,
		regAssets: make(map[string][]byte), regTransport: &http.Transport{Proxy: nil,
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

func (front *regFront) regRecord(phase, source string, request *http.Request, status int, headers http.Header) {
	item := regRequest{Phase: phase, Source: source, Method: request.Method, Path: request.URL.Path,
		Status: status, Authorization: request.Header.Get("Authorization") != "",
		Digest: headers.Get("Docker-Content-Digest"), Media: headers.Get("Content-Type")}
	if location, err := url.Parse(headers.Get("Location")); err == nil {
		item.LocationAbsolute, item.LocationQuery = location.IsAbs(), location.RawQuery != ""
	}
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regRequests = append(front.regRequests, item)
}

func (front *regFront) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	front.regMutex.Lock()
	phase, fault := front.regPhase, front.regFault
	asset, isAsset := front.regAssets[request.URL.Path]
	front.regMutex.Unlock()
	if request.URL.Path == "/token" && front.regBackend != "" {
		writer.Header().Set("Content-Type", "application/json")
		front.regRecord(phase, "front", request, 200, writer.Header())
		_ = json.NewEncoder(writer).Encode(map[string]string{"token": front.regToken})
		return
	}
	if isAsset {
		status := http.StatusOK
		if asset == nil {
			status = http.StatusNotFound
		}
		writer.Header().Set("Content-Length", fmt.Sprint(len(asset)))
		front.regRecord(phase, "fixture-origin", request, status, writer.Header())
		writer.WriteHeader(status)
		if request.Method != "HEAD" {
			_, _ = writer.Write(asset)
		}
		return
	}
	if !strings.HasPrefix(request.URL.Path, "/v2/") || front.regBackend == "" {
		front.regRecord(phase, "front", request, 404, nil)
		http.NotFound(writer, request)
		return
	}
	matched := request.Method == fault.regMethod && strings.Contains(request.URL.Path, fault.regPath)
	if matched && fault.regTransport != "" {
		front.regRecord(phase, "front", request, 0, nil)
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
		front.regRecord(phase, "front", request, fault.regStatus, writer.Header())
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
					front.regRecord(phase, "owned-fault", deletion, deleted.StatusCode, deleted.Header)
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
	front.regRecord(phase, "front", request, response.StatusCode, response.Header)
	writer.WriteHeader(response.StatusCode)
	if request.Method != "HEAD" {
		_, _ = io.Copy(writer, response.Body)
	}
}

func (front *regFront) regError(err error) {
	front.regMutex.Lock()
	defer front.regMutex.Unlock()
	front.regErrors = append(front.regErrors, err)
}
