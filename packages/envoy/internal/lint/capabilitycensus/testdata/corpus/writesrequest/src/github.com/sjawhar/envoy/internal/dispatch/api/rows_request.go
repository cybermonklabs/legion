package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// judgeRequest judges a step of POST /api/v2/writes/request: it dumps a request whose body is the
// step's.
func (s *server) judgeRequest(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if _, err := dumpStep(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepBody is a step's body, which records each read of it.
type stepBody struct{ key string }

// A write on the pool in the Read of a module reader a request holds as its Body, which
// httputil.DumpRequest reads when it is handed the request; no entry of methodsRun narrows the
// call.
// corpus: writes/request-body-module-reader
func (body *stepBody) Read(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_body_reads (read_at) values (now())`); err != nil {
		return 0, err
	}
	return 0, io.EOF
}

func (body *stepBody) Close() error { return nil }

// dumpStep dumps a request whose body is a stepBody of the step's.
// corpus+: writes/request-body-module-reader
func dumpStep(step ruleStep) ([]byte, error) {
	req := &http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/steps"}, Header: http.Header{}}
	req.Body = &stepBody{key: step.key}
	return httputil.DumpRequest(req, true)
}
