package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// hopByHop are the headers that describe one connection rather than the answer (RFC 9110, section
// 7.6.1).
var hopByHop = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// liveHeader is GitHub's header as the gateway passes it on: less its hop-by-hop headers, any
// Legion- header, whose names are the gateway's own, and Content-Length, which the gateway writes
// for the body it sends.
func liveHeader(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, listed := range out.Values("Connection") {
		for name := range strings.SplitSeq(listed, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range hopByHop {
		out.Del(name)
	}
	for name := range out {
		if strings.HasPrefix(strings.ToLower(name), "legion-") {
			delete(out, name)
		}
	}
	out.Del("Content-Length")
	return out
}

// storedHeader is a live header as a kept answer carries it: less GitHub's rate-limit headers,
// since serving it moves no counter, and Date, which the server writes when it serves it.
func storedHeader(h http.Header) http.Header {
	out := h.Clone()
	for name := range out {
		if strings.HasPrefix(strings.ToLower(name), "x-ratelimit-") {
			delete(out, name)
		}
	}
	out.Del("Date")
	return out
}

// write sends got to the caller, with the source it came from, and stream after its held body.
func (s *Server) write(w http.ResponseWriter, r *http.Request, q *query, got fetched, stream io.Reader) {
	header := w.Header()
	for name, values := range got.header {
		header[name] = slices.Clone(values)
	}
	header.Set(gatewaywire.SourceHeader, string(got.source))
	if s.databaseDown() {
		header.Set(gatewaywire.DegradedHeader, "database")
	}
	switch {
	case stream != nil || (r.Method == http.MethodHead && got.source == gatewaywire.SourceGitHub):
		if got.length != "" {
			header.Set("Content-Length", got.length)
		}
	case r.Method != http.MethodHead || len(got.body) > 0:
		header.Set("Content-Length", strconv.Itoa(len(got.body)))
	}
	w.WriteHeader(got.status)
	if r.Method != http.MethodHead && bodyAllowed(got.status) {
		_, _ = w.Write(got.body)
		if stream != nil {
			_, _ = io.Copy(w, stream)
		}
	}
	s.cfg.Budget.Answered(q.read.Route.Template, string(got.source), callerKind, q.delegated.delegation.Profile, statusClass(got.status), q.read.Installation)
}

// bodyAllowed reports whether an answer of status may carry a body (RFC 9110, section 6.4.1).
func bodyAllowed(status int) bool {
	return status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusNotModified
}

func statusClass(status int) string { return strconv.Itoa(status/100) + "xx" }

// refusal is an answer the gateway makes itself: one of gatewaywire's refusal codes and a sentence
// for the person who reads it.
type refusal struct{ code, message string }

// refusalStatus is each refusal code's HTTP status.
var refusalStatus = map[string]int{
	gatewaywire.RefusalUnauthenticated:      http.StatusUnauthorized,
	gatewaywire.RefusalDelegationRefused:    http.StatusForbidden,
	gatewaywire.RefusalSourceNotServed:      http.StatusForbidden,
	gatewaywire.RefusalRepositoryOutOfScope: http.StatusForbidden,
	gatewaywire.RefusalPermissionNotHeld:    http.StatusForbidden,
	gatewaywire.RefusalPermissionsUnknown:   http.StatusForbidden,
	gatewaywire.RefusalReadOnlyGrant:        http.StatusForbidden,
	gatewaywire.RefusalAppRoute:             http.StatusForbidden,
	gatewaywire.RefusalPathRefused:          http.StatusBadRequest,
	gatewaywire.RefusalMethodNotServed:      http.StatusMethodNotAllowed,
	gatewaywire.RefusalUnknownInstallation:  http.StatusNotFound,
	gatewaywire.RefusalHeld:                 http.StatusTooManyRequests,
	gatewaywire.RefusalUpstreamUnreachable:  http.StatusBadGateway,
}

// answeredByGateway is the source the answers metric names for an answer the gateway makes itself.
const answeredByGateway = "gateway"

// refuse answers a refusal in GitHub's error shape, which gh prints, with its code in the refusal
// header. who is whatever of the caller the gateway learned before it refused, and q the read as
// far as it was decided, nil before its route was.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, who *delegated, q *query, why refusal) {
	status, ok := refusalStatus[why.code]
	if !ok {
		status = http.StatusForbidden
	}
	var route string
	var installation int64
	if q != nil {
		route, installation = q.read.Route.Template, q.read.Installation
	}
	s.cfg.Budget.Refused(why.code)
	s.cfg.Budget.Answered(route, answeredByGateway, callerKind, who.delegation.Profile, statusClass(status), installation)
	s.log.Info("github gateway: a call refused", "code", why.code, "reason", why.message, "method", r.Method, "path", r.URL.EscapedPath(),
		"caller", who.caller.Name(), "profile", who.delegation.Profile, "grant", who.delegation.Grant)
	body, err := json.Marshal(gatewaywire.Refusal{Message: why.message, Code: why.code})
	if err != nil {
		panic(err)
	}
	header := w.Header()
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set(gatewaywire.RefusalHeader, why.code)
	header.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
