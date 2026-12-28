package routes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	rumForwardPath = "/api/v2/rum/forward"
	rumIntakePath  = "/api/v2/rum"

	maxRUMBodyBytes = 3*(256+16)*1024 + 49
)

type RUMConfig struct {
	ApplicationID string  `json:"applicationId"`
	ClientToken   string  `json:"clientToken"`
	Site          string  `json:"site"`
	Env           string  `json:"env"`
	IntakeOrigin  url.URL `json:"-"`
}

var rumClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (r *router) forwardRUM(w http.ResponseWriter, req *http.Request) {
	if _, ok := r.login(w, req); !ok {
		return
	}
	intake := r.ctx.rumIntakeURL
	if intake.Host == "" {
		writeCodeError(w, http.StatusServiceUnavailable, "RUM is not configured", "RUM_DISABLED")
		return
	}

	query, err := url.ParseQuery(req.URL.RawQuery)
	forward := query["ddforward"]
	if err != nil || len(forward) != 1 {
		refuseRUMTarget(w)
		return
	}
	target, err := url.Parse(forward[0])
	if err != nil || target.IsAbs() || target.Host != "" || target.User != nil ||
		target.EscapedPath() != rumIntakePath || strings.Contains(forward[0], "#") {
		refuseRUMTarget(w)
		return
	}
	intake.RawQuery, intake.ForceQuery = target.RawQuery, target.ForceQuery

	if req.ContentLength > maxRUMBodyBytes {
		refuseRUMSize(w)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxRUMBodyBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			refuseRUMSize(w)
		} else {
			writeCodeError(w, apicode.RequestBodyUnreadable.Status(), "could not read RUM request body", apicode.RequestBodyUnreadable.Name())
		}
		return
	}

	ctx := context.WithoutCancel(req.Context())
	// The body may outlast the sign-in it came with, so its person is judged again once it is in.
	if _, ok := r.login(w, req.WithContext(ctx)); !ok {
		return
	}

	out, err := http.NewRequestWithContext(ctx, http.MethodPost, intake.String(), bytes.NewReader(body))
	if err == nil {
		if contentType := req.Header.Get("Content-Type"); contentType != "" {
			out.Header.Set("Content-Type", contentType)
		}
		if response, err := rumClient.Do(out); err == nil {
			defer func() { _ = response.Body.Close() }()
			w.WriteHeader(response.StatusCode)
			return
		}
	}
	writeCodeError(w, http.StatusBadGateway, "could not reach RUM intake", "RUM_INTAKE_UNAVAILABLE")
}

func refuseRUMTarget(w http.ResponseWriter) {
	writeCodeError(w, apicode.InvalidQuery.Status(), "ddforward must name /api/v2/rum exactly once, with no origin or fragment", apicode.InvalidQuery.Name())
}

func refuseRUMSize(w http.ResponseWriter) {
	writeCodeError(w, apicode.RequestTooLarge.Status(), fmt.Sprintf("RUM request body exceeds %d bytes", maxRUMBodyBytes), apicode.RequestTooLarge.Name())
}
