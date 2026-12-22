package github

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// replayBase is the base of a replaying client's requests, which never reach a network.
const replayBase = "https://replay.invalid"

// ReplayName is the file of dir that answers a GET of path (with its query), as the client sends
// it: /repos/<owner>/<repo>/actions/artifacts?name=ci-results-1&per_page=100&page=1. The file holds
// the body that `gh api` prints for that path; an artifact's …/zip file holds its archive.
func ReplayName(dir, path string) string { return filepath.Join(dir, url.PathEscape(path)) }

// NewReplayClient is a client of the repository repo that reads every answer from the files of
// dir that ReplayName names, and answers 404 for a request with no file.
func NewReplayClient(dir, repo string) *Client {
	return &Client{base: replayBase, repo: repo, http: &http.Client{Transport: replay(dir)}, now: time.Now, sleep: sleep}
}

type replay string

func (dir replay) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.EscapedPath()
	if req.URL.RawQuery != "" {
		path += "?" + req.URL.RawQuery
	}
	resp := &http.Response{Request: req, Header: http.Header{}, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	data, err := os.ReadFile(ReplayName(string(dir), path))
	switch {
	case req.Method != http.MethodGet:
		resp.StatusCode, resp.Status, data = http.StatusMethodNotAllowed, "405 Method Not Allowed", nil
	case os.IsNotExist(err):
		resp.StatusCode, resp.Status, data = http.StatusNotFound, "404 Not Found", nil
	case err != nil:
		return nil, err
	default:
		resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
	}
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(data)), int64(len(data))
	return resp, nil
}
