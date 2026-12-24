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

const replayBase = "https://replay.invalid"

func ReplayName(dir, path string) string { return filepath.Join(dir, url.PathEscape(path)) }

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
