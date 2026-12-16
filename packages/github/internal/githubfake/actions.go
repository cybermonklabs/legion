package githubfake

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
)

// SetJob makes job id of owner/repo, in status ("queued", "in_progress" or "completed"), whose log
// is log: GET /repos/{owner}/{repo}/actions/jobs/{id} answers the job, and .../logs answers 302 to
// a blob of the fake that answers log with no Authorization, as GitHub's log blobs do. Each SetJob
// moves the log to a blob of a new name.
func (s *Server) SetJob(owner, repo string, id int64, status string, log []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := make([]byte, 16)
	if _, err := rand.Read(name); err != nil {
		panic(err)
	}
	blob := "job-" + strconv.FormatInt(id, 10) + "-" + hex.EncodeToString(name)
	s.blobs[blob] = bytes.Clone(log)
	s.jobs[jobKey(strings.ToLower(owner+"/"+repo), id)] = &job{id: id, status: status, blob: blob}
}

func jobKey(repository string, id int64) string {
	return repository + "#" + strconv.FormatInt(id, 10)
}

// actionsJob answers a read of /repos/{owner}/{repo}/actions/jobs/ followed by rest: the job, or
// its log's redirect. The caller holds s.mu.
func (s *Server) actionsJob(repo *repository, rest []string) (reply, string) {
	id, err := strconv.ParseInt(rest[0], 10, 64)
	if err != nil {
		return notFound(), ""
	}
	j, ok := s.jobs[jobKey(repo.key(), id)]
	if !ok {
		return notFound(), ""
	}
	switch {
	case len(rest) == 1:
		var conclusion any
		if j.status == "completed" {
			conclusion = "success"
		}
		return jsonReply(http.StatusOK, map[string]any{"id": j.id, "status": j.status, "conclusion": conclusion}), "actions=read"
	case len(rest) == 2 && rest[1] == "logs":
		return reply{status: http.StatusFound, header: http.Header{"Location": {s.url + "/blobs/" + j.blob}}}, "actions=read"
	}
	return notFound(), ""
}

// blob answers GET /blobs/{name}, a log's bytes, to any request: what its address holds stands for
// the signature GitHub's blob addresses carry.
func (s *Server) blob(r *http.Request, segs []string) reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(segs) != 2 || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return notFound()
	}
	log, ok := s.blobs[segs[1]]
	if !ok {
		return notFound()
	}
	return reply{status: http.StatusOK, header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, body: bytes.Clone(log)}
}
