package fanouttest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// ProjectRecordsToken is the one bearer a ProjectRecords answers: fan-out's own Dispatch
// credential, its projected ServiceAccount token, as the stand-in takes it.
const ProjectRecordsToken = "fanout-dispatch-token"

// ProjectRecords stands in for Dispatch's project records as fan-out reads each project's
// visibility from them: Dispatch's membership answer, GET /api/v1/projects/{key}/membership asked
// with no person, served only to a request that presents ProjectRecordsToken, as Dispatch serves it
// only to an account DISPATCH_ACCESS_ACCOUNTS lists. A project answers the whole answer, its
// visibility and the revision of the record that set it as Set gave them, a closing project as
// Dispatch answers one, public with closing true, and closing absent otherwise; 404
// PROJECT_NOT_FOUND before Set; 503 DATABASE_UNAVAILABLE while Fail holds it; 503
// VISIBILITY_NOT_READY with Retry-After: 1 for as many reads as NotReady names; and nothing until
// its request ends while Hang holds it. Any other bearer is 401 UNAUTHORIZED, and a request naming a
// person 400. Requests counts the reads of each project.
type ProjectRecords struct {
	// URL is the stand-in's base URL.
	URL string

	mu       sync.Mutex
	records  map[string]projectRecord
	failing  map[string]bool
	hanging  map[string]bool
	notReady map[string]int
	requests map[string]int
}

// projectRecord is one project's visibility and the revision of its record that set it.
type projectRecord struct {
	visibility string
	revision   uint64
}

// StartProjectRecords serves a ProjectRecords that holds no project until t ends.
func StartProjectRecords(t testing.TB) *ProjectRecords {
	t.Helper()
	r := &ProjectRecords{records: map[string]projectRecord{}, failing: map[string]bool{}, hanging: map[string]bool{}, notReady: map[string]int{}, requests: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects/{key}/membership", r.membership)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	r.URL = server.URL
	return r
}

// Set makes project's record give visibility, public, private, closing or any other word, set by
// the record's revision, from the next read on, and ends its failure or hang.
func (r *ProjectRecords) Set(project, visibility string, revision uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[project] = projectRecord{visibility: visibility, revision: revision}
	delete(r.failing, project)
	delete(r.hanging, project)
}

// Fail makes project's reads answer 503 from the next read on.
func (r *ProjectRecords) Fail(project string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing[project] = true
}

// Hang makes project's reads answer nothing until their requests end, from the next read on.
func (r *ProjectRecords) Hang(project string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hanging[project] = true
}

// NotReady makes project's next n reads answer 503 VISIBILITY_NOT_READY with Retry-After: 1, as a
// starting Dispatch process answers while it has not raised every project's visibility revision.
func (r *ProjectRecords) NotReady(project string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notReady[project] = n
}

// Requests is how many reads of project the stand-in received.
func (r *ProjectRecords) Requests(project string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[project]
}

func (r *ProjectRecords) membership(w http.ResponseWriter, req *http.Request) {
	project := req.PathValue("key")
	if req.Header.Get("Authorization") != "Bearer "+ProjectRecordsToken {
		refuse(w, http.StatusUnauthorized, "UNAUTHORIZED")
		return
	}
	if req.URL.Query().Has("person") {
		refuse(w, http.StatusBadRequest, "INVALID_QUERY")
		return
	}
	r.mu.Lock()
	r.requests[project]++
	record, held := r.records[project]
	failing, hanging, notReady := r.failing[project], r.hanging[project], r.notReady[project] > 0
	if notReady {
		r.notReady[project]--
	}
	r.mu.Unlock()
	switch {
	case hanging:
		<-req.Context().Done()
		return
	case notReady:
		w.Header().Set("Retry-After", "1")
		refuse(w, http.StatusServiceUnavailable, "VISIBILITY_NOT_READY")
		return
	case failing:
		refuse(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
		return
	case !held:
		refuse(w, http.StatusNotFound, "PROJECT_NOT_FOUND")
		return
	}
	answer := map[string]any{
		"project": project, "visibility": record.visibility, "visibility_revision": record.revision,
		"owner": "owner@example.com", "person": "", "member_kind": "none", "visible": record.visibility == "public",
		"holder": false, "slack_channels": []string{}, "slack_channels_changed_at": nil,
	}
	if record.visibility == "closing" {
		answer["visibility"], answer["closing"], answer["visible"] = "public", true, true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// refuse answers status with Dispatch's refusal body naming code.
func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": "the stand-in of Dispatch refuses this read"})
}
