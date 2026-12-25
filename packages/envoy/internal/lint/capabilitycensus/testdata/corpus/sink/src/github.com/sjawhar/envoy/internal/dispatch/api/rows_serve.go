package api

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The artifact and relay routes: each row but one hands the ResponseWriter to a function of
// net/http that writes the status itself; that one hands WriteJSON a status it cannot read.

// artifactRoot is the directory the stored artifacts' files are kept in.
const artifactRoot = "/srv/artifacts"

// checksUpstream is the service a write's checks are asked of.
var checksUpstream = &url.URL{Scheme: "http", Host: "checks.internal", Path: "/check"}

func (s *server) handleArtifact(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	artifact := model.Artifact{
		ID: query.Get("id"), Name: query.Get("name"), Path: query.Get("path"), Answer: query.Get("answer"),
	}
	if answerRetiredArtifact(w, r, artifact) || answerStoredStatus(w, r, artifact) {
		return
	}
	switch query.Get("as") {
	case "content":
		serveArtifactContent(w, r, artifact)
	case "file":
		serveArtifactFile(w, r, artifact)
	case "files":
		serveArtifactFromFS(w, r, artifact)
	default:
		redirectToArtifact(w, r, artifact)
	}
}

func (s *server) judgeArtifact(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: sink/notfound
func answerRetiredArtifact(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if !artifact.Retired {
		return false
	}
	http.NotFound(w, r)
	return true
}

// It hands WriteJSON a status that strconv.Atoi returns.
// corpus: sink/ow22-writejson-unread-status
func answerStoredStatus(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	status, err := strconv.Atoi(artifact.Answer)
	if err != nil || status < http.StatusBadRequest {
		return false
	}
	WriteJSON(w, status, "the artifact's stored answer")
	return true
}

// corpus: sink/servecontent
func serveArtifactContent(w http.ResponseWriter, r *http.Request, artifact model.Artifact) {
	http.ServeContent(w, r, artifact.Name, artifact.Updated, strings.NewReader(artifact.Content))
}

// corpus: sink/servefile
func serveArtifactFile(w http.ResponseWriter, r *http.Request, artifact model.Artifact) {
	http.ServeFile(w, r, filepath.Join(artifactRoot, artifact.Path))
}

// corpus: sink/servefilefs
func serveArtifactFromFS(w http.ResponseWriter, r *http.Request, artifact model.Artifact) {
	http.ServeFileFS(w, r, os.DirFS(artifactRoot), artifact.Path)
}

// It answers a write with a redirect, a 3xx.
// corpus: sink/redirect-303
func redirectToArtifact(w http.ResponseWriter, r *http.Request, artifact model.Artifact) {
	http.Redirect(w, r, "/api/v2/artifacts/"+artifact.ID, http.StatusSeeOther)
}

func (s *server) handleRelay(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("via") == "checks" {
		s.relayToChecks(w, r)
		return
	}
	answerWithinDeadline(w, r)
}

func (s *server) judgeRelay(input string) (*ruleAtCall, error) { return nil, nil }

// It passes on the upstream's status, a 403 among them.
// corpus: sink/reverse-proxy
func (s *server) relayToChecks(w http.ResponseWriter, r *http.Request) {
	httputil.NewSingleHostReverseProxy(checksUpstream).ServeHTTP(w, r)
}

// slowAnswer is a write's answer, which can take longer than the request may wait.
type slowAnswer struct{}

func (slowAnswer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, "answered")
}

// It runs a handler of the module under http.TimeoutHandler, which answers 503 past the deadline.
// corpus: sink/handler
func answerWithinDeadline(w http.ResponseWriter, r *http.Request) {
	http.TimeoutHandler(slowAnswer{}, 2*time.Second, "the answer took too long").ServeHTTP(w, r)
}
